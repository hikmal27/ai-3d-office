package service

// Phase 4: kerja AI Engine yang aman diulang.
//
// Antrean Redis bersifat at-least-once: pesan bisa ganda (retry, reconciler, worker mati di
// tengah). Idempotensi ditegakkan di SINI, bukan di antrean: worker harus mengklaim tugas
// sebelum mengerjakannya, dan klaim hanya diberikan bila tugas memang perlu dikerjakan dan
// tidak sedang dipegang worker lain (lease belum kedaluwarsa).

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

const (
	minLease          = 10 * time.Second
	maxLease          = time.Hour
	maxArtifactChars  = 200_000
	maxMessageChars   = 4000
	maxTaskMessages   = 200
	reconcileQuietFor = time.Minute
	redispatchAfter   = 5 * time.Minute
)

// ------------------------------------------------------------------ model --

type ApprovalRequest struct {
	ID        string  `json:"id"`
	TaskID    string  `json:"task_id"`
	StepKey   string  `json:"step_key"`
	Title     string  `json:"title"`
	AgentID   *string `json:"agent_id"`
	Status    string  `json:"status"`
	Note      *string `json:"note"`
	DecidedBy *string `json:"decided_by"`
	CreatedAt Time    `json:"created_at"`
	DecidedAt *Time   `json:"decided_at"`
}

const approvalSelect = `
	SELECT id, task_id, step_key, title, agent_id, status, note, decided_by, created_at, decided_at
	FROM approval_requests`

func scanApproval(r pgx.Row) (ApprovalRequest, error) {
	var x ApprovalRequest
	err := r.Scan(&x.ID, &x.TaskID, &x.StepKey, &x.Title, &x.AgentID, &x.Status, &x.Note, &x.DecidedBy, &x.CreatedAt, &x.DecidedAt)
	return x, err
}

type Artifact struct {
	ID         string  `json:"id"`
	TaskID     *string `json:"task_id"`
	AgentRunID *string `json:"agent_run_id"`
	Kind       string  `json:"kind"`
	Name       string  `json:"name"`
	MimeType   *string `json:"mime_type"`
	SizeBytes  *int64  `json:"size_bytes"`
	CreatedAt  Time    `json:"created_at"`
	// Hanya diisi oleh GET /artifacts/:id.
	Content *string `json:"content,omitempty"`
}

const artifactSelect = `SELECT id, task_id, agent_run_id, kind, name, mime_type, size_bytes, created_at FROM artifacts`

func scanArtifact(r pgx.Row) (Artifact, error) {
	var x Artifact
	err := r.Scan(&x.ID, &x.TaskID, &x.AgentRunID, &x.Kind, &x.Name, &x.MimeType, &x.SizeBytes, &x.CreatedAt)
	return x, err
}

type Message struct {
	ID            string  `json:"id"`
	SenderKind    string  `json:"sender_kind"`
	SenderAgentID *string `json:"sender_agent_id"`
	Content       string  `json:"content"`
	CreatedAt     Time    `json:"created_at"`
}

type Event struct {
	ID          string          `json:"id"`
	WorkspaceID string          `json:"workspace_id"`
	Sequence    int64           `json:"sequence"`
	Type        string          `json:"type"`
	Payload     json.RawMessage `json:"payload"`
	CreatedAt   Time            `json:"created_at"`
}

func taskExtras(ctx context.Context, q querier, d *TaskDetail) error {
	var err error
	rows, err := q.Query(ctx, approvalSelect+` WHERE task_id = $1 ORDER BY created_at, step_key`, d.Task.ID)
	if d.ApprovalRequests, err = collect(rows, err, scanApproval); err != nil {
		return err
	}
	rows, err = q.Query(ctx, artifactSelect+` WHERE task_id = $1 ORDER BY created_at, name`, d.Task.ID)
	if d.Artifacts, err = collect(rows, err, scanArtifact); err != nil {
		return err
	}
	rows, err = q.Query(ctx, `
		SELECT * FROM (
			SELECT m.id, m.sender_kind, m.sender_agent_id, m.content, m.created_at
			FROM messages m JOIN conversations c ON c.id = m.conversation_id
			WHERE c.task_id = $1 ORDER BY m.created_at DESC, m.id DESC LIMIT $2
		) x ORDER BY created_at, id`, d.Task.ID, maxTaskMessages)
	d.Messages, err = collect(rows, err, func(r pgx.Row) (Message, error) {
		var m Message
		err := r.Scan(&m.ID, &m.SenderKind, &m.SenderAgentID, &m.Content, &m.CreatedAt)
		return m, err
	})
	return err
}

// ------------------------------------------------------------------ lease --

type leaseState struct {
	Owner   *string
	Expired bool
}

func readLease(ctx context.Context, tx pgx.Tx, id string) (leaseState, error) {
	var l leaseState
	err := tx.QueryRow(ctx, `SELECT lease_owner, COALESCE(lease_expires_at < now(), true) FROM tasks WHERE id = $1`, id).
		Scan(&l.Owner, &l.Expired)
	return l, err
}

// alive: lease masih berlaku. Selama itu TIDAK ADA yang boleh mengklaim, termasuk pemiliknya
// sendiri (pesan ganda di worker yang sama tidak boleh menjalankan tugas dua kali). Worker yang
// restart memakai id baru dan menunggu lease lama kedaluwarsa.
func (l leaseState) alive() bool {
	return l.Owner != nil && !l.Expired
}

func leaseDuration(seconds int) (time.Duration, error) {
	d := time.Duration(seconds) * time.Second
	if d < minLease || d > maxLease {
		return 0, invalid("lease_seconds harus antara %d dan %d", int(minLease.Seconds()), int(maxLease.Seconds()))
	}
	return d, nil
}

func validWorker(w string) error {
	if strings.TrimSpace(w) == "" || utf8.RuneCountInString(w) > 200 {
		return invalid("worker_id wajib diisi, maksimal 200 karakter")
	}
	return nil
}

type ClaimInput struct {
	WorkerID     string `json:"worker_id"`
	LeaseSeconds int    `json:"lease_seconds"`
	// Penanggung jawab untuk tugas QUEUED yang belum punya (AI Engine menunjuk supervisor).
	AssigneeAgentID *string `json:"assignee_agent_id"`
}

type ClaimResult struct {
	Claimed bool `json:"claimed"`
	// Alasan bila tidak diklaim (untuk log worker; pesan antrean tetap di-ACK).
	Reason string `json:"reason,omitempty"`
	// start: QUEUED → RUNNING. recover: RUNNING/IN_REVIEW yang lease-nya kosong/kedaluwarsa
	// (worker sebelumnya mati atau melepas untuk retry). resume: BLOCKED yang semua langkahnya
	// sudah diputuskan.
	Mode    string  `json:"mode,omitempty"`
	Task    *Task   `json:"task,omitempty"`
	RunID   *string `json:"run_id"`
	Attempt int     `json:"attempt"`
	// Keputusan persetujuan per step_key (mode resume).
	Decisions map[string]bool `json:"decisions,omitempty"`
}

// ClaimTask memberi lease kepada satu worker. Panggilan ganda dengan pesan yang sama aman:
// yang kalah mendapat claimed=false dan cukup meng-ACK pesannya.
func (s *Service) ClaimTask(ctx context.Context, id string, in ClaimInput) (ClaimResult, error) {
	if err := validWorker(in.WorkerID); err != nil {
		return ClaimResult{}, err
	}
	lease, err := leaseDuration(in.LeaseSeconds)
	if err != nil {
		return ClaimResult{}, err
	}
	var out ClaimResult
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		l, err := readLease(ctx, tx, id)
		if err != nil {
			return err
		}
		if l.alive() {
			reason := "sedang dikerjakan worker lain"
			if *l.Owner == in.WorkerID {
				reason = "sedang dikerjakan worker ini"
			}
			out = ClaimResult{Reason: reason}
			return nil
		}
		switch t.Status {
		case contract.TaskQueued:
			if err := assignIfMissing(ctx, tx, ws, id, &t, in.AssigneeAgentID); err != nil {
				return err
			}
			if _, err := transition(ctx, tx, id, t, contract.TaskRunning, TransitionInput{Reason: "diambil AI Engine"}); err != nil {
				return err
			}
			out.Mode = "start"
		case contract.TaskRunning, contract.TaskInReview:
			out.Mode = "recover"
		case contract.TaskBlocked:
			var total, pending int
			if err := tx.QueryRow(ctx, `
				SELECT count(*), count(*) FILTER (WHERE status = 'PENDING') FROM approval_requests WHERE task_id = $1`, id).
				Scan(&total, &pending); err != nil {
				return err
			}
			if total == 0 {
				out = ClaimResult{Reason: "tugas BLOCKED bukan karena persetujuan langkah"}
				return nil
			}
			if pending > 0 {
				out = ClaimResult{Reason: "menunggu persetujuan"}
				return nil
			}
			rows, err := tx.Query(ctx, `SELECT step_key, status = 'APPROVED' FROM approval_requests WHERE task_id = $1`, id)
			if err != nil {
				return err
			}
			out.Decisions = map[string]bool{}
			for rows.Next() {
				var k string
				var ok bool
				if err := rows.Scan(&k, &ok); err != nil {
					rows.Close()
					return err
				}
				out.Decisions[k] = ok
			}
			rows.Close()
			if _, err := transition(ctx, tx, id, t, contract.TaskRunning, TransitionInput{Reason: "persetujuan diputuskan"}); err != nil {
				return err
			}
			out.Mode = "resume"
		default:
			out = ClaimResult{Reason: "status " + t.Status + ", tidak ada yang dikerjakan"}
			return nil
		}

		if err := tx.QueryRow(ctx, `
			UPDATE tasks SET lease_owner = $2, lease_expires_at = now() + $3::interval, attempts = attempts + 1
			WHERE id = $1 RETURNING attempts`, id, in.WorkerID, lease.String()).Scan(&out.Attempt); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			UPDATE agent_runs SET attempt = $3, worker_id = $2 WHERE task_id = $1 AND status = 'RUNNING' RETURNING id`,
			id, in.WorkerID, out.Attempt).Scan(&out.RunID); err != nil && err != pgx.ErrNoRows {
			return err
		}
		if out.RunID == nil { // IN_REVIEW: run terakhir sudah ditutup saat masuk review
			_ = tx.QueryRow(ctx, `SELECT id FROM agent_runs WHERE task_id = $1 ORDER BY started_at DESC, id DESC LIMIT 1`, id).Scan(&out.RunID)
		}
		if out.Mode == "recover" {
			if _, err := emit(ctx, tx, ws, "task.progress", map[string]any{
				"task_id": id, "message": "dilanjutkan worker lain", "attempt": out.Attempt, "worker_id": in.WorkerID,
			}); err != nil {
				return err
			}
		}
		task, err := getTask(ctx, tx, id)
		out.Task, out.Claimed = &task, true
		return err
	})
	return out, err
}

type HeartbeatInput struct {
	WorkerID     string `json:"worker_id"`
	LeaseSeconds int    `json:"lease_seconds"`
}

type HeartbeatResult struct {
	Status string `json:"status"`
	// LeaseOK false: lease diambil worker lain (dianggap mati) — berhenti tanpa melapor.
	LeaseOK bool `json:"lease_ok"`
	// Cancel: tugas dibatalkan atau sudah berakhir — berhenti di titik aman berikutnya.
	Cancel bool `json:"cancel"`
}

// HeartbeatTask memperpanjang lease dan membawa sinyal berhenti (cooperative stop).
func (s *Service) HeartbeatTask(ctx context.Context, id string, in HeartbeatInput) (HeartbeatResult, error) {
	if err := validWorker(in.WorkerID); err != nil {
		return HeartbeatResult{}, err
	}
	lease, err := leaseDuration(in.LeaseSeconds)
	if err != nil {
		return HeartbeatResult{}, err
	}
	var out HeartbeatResult
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas"); err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		out.Status = t.Status
		if contract.IsTerminalTaskStatus(t.Status) {
			out.Cancel = true
			return nil
		}
		l, err := readLease(ctx, tx, id)
		if err != nil {
			return err
		}
		// Lease kosong di tugas BLOCKED/IN_REVIEW yang masih dipegang worker ini wajar
		// (dilepas oleh transisi); lease milik worker lain berarti kita sudah dianggap mati.
		if l.Owner != nil && *l.Owner != in.WorkerID {
			return nil
		}
		out.LeaseOK = true
		if l.Owner != nil {
			_, err = tx.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() + $2::interval WHERE id = $1`, id, lease.String())
		}
		return err
	})
	return out, err
}

// ReleaseTask melepas lease (worker berhenti untuk retry). Lease milik worker lain tidak
// disentuh.
func (s *Service) ReleaseTask(ctx context.Context, id, workerID string) error {
	if err := validWorker(workerID); err != nil {
		return err
	}
	if _, err := workspaceOf(ctx, s.pool, "tasks", id, "task_not_found", "tugas"); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE tasks SET lease_owner = NULL, lease_expires_at = NULL WHERE id = $1 AND lease_owner = $2`, id, workerID)
	return err
}

// --------------------------------------------------------------- progress --

type ProgressInput struct {
	Percent *int    `json:"percent"`
	Message string  `json:"message"`
	AgentID *string `json:"agent_id"`
}

func (s *Service) ReportProgress(ctx context.Context, id string, in ProgressInput) (Task, error) {
	msg := strings.TrimSpace(in.Message)
	if msg == "" || utf8.RuneCountInString(msg) > 500 {
		return Task{}, invalid("message wajib diisi, maksimal 500 karakter")
	}
	if in.Percent != nil && (*in.Percent < 0 || *in.Percent > 100) {
		return Task{}, invalid("percent harus antara 0 dan 100")
	}
	var out Task
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if contract.IsTerminalTaskStatus(t.Status) {
			return conflict("tugas sudah %s", t.Status)
		}
		if in.AgentID != nil {
			if err := mustBelong(ctx, tx, "agents", *in.AgentID, ws, "agent_id"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET progress_percent = COALESCE($2, progress_percent), progress_message = $3, updated_at = now()
			WHERE id = $1`, id, in.Percent, msg); err != nil {
			return err
		}
		if _, err := emit(ctx, tx, ws, "task.progress", map[string]any{
			"task_id": id, "percent": in.Percent, "message": msg, "agent_id": in.AgentID,
		}); err != nil {
			return err
		}
		out, err = getTask(ctx, tx, id)
		return err
	})
	return out, err
}

// -------------------------------------------------------------- approvals --

type ApprovalStepInput struct {
	Key     string  `json:"key"`
	Title   string  `json:"title"`
	AgentID *string `json:"agent_id"`
}

type RequestApprovalInput struct {
	Steps  []ApprovalStepInput `json:"steps"`
	Reason string              `json:"reason"`
	RunID  *string             `json:"run_id"`
}

// RequestApproval (internal): RUNNING → BLOCKED dan mencatat langkah yang menunggu keputusan.
// Diulang dengan langkah yang sama (setelah retry) tidak menggandakan permintaan.
func (s *Service) RequestApproval(ctx context.Context, id string, in RequestApprovalInput) ([]ApprovalRequest, error) {
	if len(in.Steps) == 0 || len(in.Steps) > 20 {
		return nil, invalid("steps wajib berisi 1–20 langkah")
	}
	for _, st := range in.Steps {
		if n := utf8.RuneCountInString(strings.TrimSpace(st.Key)); n == 0 || n > 40 {
			return nil, invalid("key langkah wajib diisi, maksimal 40 karakter")
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(st.Title)); n == 0 || n > 200 {
			return nil, invalid("title langkah wajib diisi, maksimal 200 karakter")
		}
	}
	if utf8.RuneCountInString(in.Reason) > 5000 {
		return nil, invalid("reason maksimal 5000 karakter")
	}
	var out []ApprovalRequest
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.Status != contract.TaskRunning && t.Status != contract.TaskBlocked {
			return conflict("persetujuan langkah hanya untuk tugas RUNNING (sekarang %s)", t.Status)
		}
		for _, st := range in.Steps {
			if st.AgentID != nil {
				if err := mustBelong(ctx, tx, "agents", *st.AgentID, ws, "agent_id"); err != nil {
					return err
				}
			}
			var reqID string
			err := tx.QueryRow(ctx, `
				INSERT INTO approval_requests (workspace_id, task_id, step_key, title, agent_id)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT (task_id, step_key) DO NOTHING RETURNING id`,
				ws, id, strings.TrimSpace(st.Key), strings.TrimSpace(st.Title), st.AgentID).Scan(&reqID)
			if err == pgx.ErrNoRows {
				continue // sudah diminta sebelumnya
			}
			if err != nil {
				return err
			}
			if _, err := emit(ctx, tx, ws, "approval.requested", map[string]any{
				"task_id": id, "approval_request_id": reqID, "step_key": st.Key, "title": st.Title, "agent_id": st.AgentID,
			}); err != nil {
				return err
			}
		}
		if t.Status == contract.TaskRunning {
			if _, err := transition(ctx, tx, id, t, contract.TaskBlocked, TransitionInput{Reason: in.Reason, RunID: in.RunID}); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, approvalSelect+` WHERE task_id = $1 ORDER BY created_at, step_key`, id)
		out, err = collect(rows, err, scanApproval)
		return err
	})
	return out, err
}

type DecideApprovalInput struct {
	Decision string `json:"decision"` // approved | rejected
	Note     string `json:"note"`
}

// DecideApproval (admin): bila tidak ada lagi langkah yang menunggu, tugas dikirim ke antrean
// supaya AI Engine melanjutkannya dari checkpoint.
func (s *Service) DecideApproval(ctx context.Context, a Actor, id string, in DecideApprovalInput) (ApprovalRequest, error) {
	status := map[string]string{"approved": "APPROVED", "rejected": "REJECTED"}[in.Decision]
	if status == "" {
		return ApprovalRequest{}, invalid("decision harus approved atau rejected")
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > 2000 {
		return ApprovalRequest{}, invalid("note maksimal 2000 karakter")
	}
	if !isUUID(id) {
		return ApprovalRequest{}, newErr(http.StatusNotFound, "approval_not_found", "permintaan persetujuan tidak ditemukan")
	}
	var out ApprovalRequest
	var resume *QueuedTask
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var ws, taskID, cur string
		err := tx.QueryRow(ctx, `SELECT workspace_id, task_id, status FROM approval_requests WHERE id = $1 FOR UPDATE`, id).
			Scan(&ws, &taskID, &cur)
		if err == pgx.ErrNoRows {
			return newErr(http.StatusNotFound, "approval_not_found", "permintaan persetujuan tidak ditemukan")
		}
		if err != nil {
			return err
		}
		if _, err := authorize(ctx, tx, a, ws, RoleAdmin, "approval_not_found", "permintaan persetujuan"); err != nil {
			return err
		}
		if cur != "PENDING" {
			return newErr(http.StatusConflict, "already_decided", "langkah ini sudah diputuskan (%s)", cur)
		}
		var noteArg any
		if note != "" {
			noteArg = note
		}
		if _, err := tx.Exec(ctx, `
			UPDATE approval_requests SET status = $2, note = $3, decided_by = $4, decided_at = now() WHERE id = $1`,
			id, status, noteArg, a.UserID); err != nil {
			return err
		}
		if out, err = scanApproval(tx.QueryRow(ctx, approvalSelect+` WHERE id = $1`, id)); err != nil {
			return err
		}
		seq, err := emit(ctx, tx, ws, "approval.decided", map[string]any{
			"task_id": taskID, "approval_request_id": id, "step_key": out.StepKey, "decision": in.Decision, "by": a.UserID,
		})
		if err != nil {
			return err
		}
		var pending int
		var taskStatus string
		if err := tx.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM approval_requests WHERE task_id = $1 AND status = 'PENDING'), status
			FROM tasks WHERE id = $1`, taskID).Scan(&pending, &taskStatus); err != nil {
			return err
		}
		if pending == 0 && taskStatus == contract.TaskBlocked {
			resume = &QueuedTask{TaskID: taskID, WorkspaceID: ws, Sequence: seq, Kind: "resume"}
		}
		return nil
	})
	if err == nil && resume != nil {
		s.publishQueued(ctx, *resume)
	}
	return out, err
}

// -------------------------------------------------------------- artifacts --

type ArtifactInput struct {
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	MimeType string  `json:"mime_type"`
	Content  string  `json:"content"`
	RunID    *string `json:"run_id"`
}

// SaveArtifact (internal): artifact diidentifikasi (tugas, nama); menyimpan ulang memperbarui.
func (s *Service) SaveArtifact(ctx context.Context, taskID string, in ArtifactInput) (Artifact, error) {
	kind, name := strings.TrimSpace(in.Kind), strings.TrimSpace(in.Name)
	if n := utf8.RuneCountInString(kind); n == 0 || n > 40 {
		return Artifact{}, invalid("kind wajib diisi, maksimal 40 karakter")
	}
	if n := utf8.RuneCountInString(name); n == 0 || n > 200 {
		return Artifact{}, invalid("name wajib diisi, maksimal 200 karakter")
	}
	if in.Content == "" || utf8.RuneCountInString(in.Content) > maxArtifactChars {
		return Artifact{}, invalid("content wajib diisi, maksimal %d karakter", maxArtifactChars)
	}
	if in.RunID != nil && !isUUID(*in.RunID) {
		return Artifact{}, invalid("run_id tidak valid")
	}
	mime := strings.TrimSpace(in.MimeType)
	if mime == "" {
		mime = "text/plain"
	}
	var out Artifact
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", taskID, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		if in.RunID != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE id = $1 AND task_id = $2)`, *in.RunID, taskID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return invalid("run_id bukan run milik tugas ini")
			}
		}
		if out, err = scanArtifact(tx.QueryRow(ctx, `
			INSERT INTO artifacts (workspace_id, task_id, agent_run_id, kind, name, mime_type, content, size_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (task_id, name) WHERE task_id IS NOT NULL DO UPDATE
			   SET agent_run_id = EXCLUDED.agent_run_id, kind = EXCLUDED.kind, mime_type = EXCLUDED.mime_type,
			       content = EXCLUDED.content, size_bytes = EXCLUDED.size_bytes, created_at = now()
			RETURNING id, task_id, agent_run_id, kind, name, mime_type, size_bytes, created_at`,
			ws, taskID, in.RunID, kind, name, mime, in.Content, len(in.Content))); err != nil {
			return err
		}
		_, err = emit(ctx, tx, ws, "artifact.created", map[string]any{"task_id": taskID, "artifact": out})
		return err
	})
	return out, err
}

func (s *Service) GetArtifact(ctx context.Context, a Actor, id string) (Artifact, error) {
	ws, err := workspaceOf(ctx, s.pool, "artifacts", id, "artifact_not_found", "artifact")
	if err != nil {
		return Artifact{}, err
	}
	if _, err := authorize(ctx, s.pool, a, ws, RoleViewer, "artifact_not_found", "artifact"); err != nil {
		return Artifact{}, err
	}
	var x Artifact
	err = s.pool.QueryRow(ctx, `
		SELECT id, task_id, agent_run_id, kind, name, mime_type, size_bytes, created_at, content FROM artifacts WHERE id = $1`, id).
		Scan(&x.ID, &x.TaskID, &x.AgentRunID, &x.Kind, &x.Name, &x.MimeType, &x.SizeBytes, &x.CreatedAt, &x.Content)
	return x, err
}

// --------------------------------------------------------- pesan agent --

type AgentMessageInput struct {
	TaskID    string  `json:"task_id"`
	ToAgentID *string `json:"to_agent_id"`
	Content   string  `json:"content"`
}

// PostAgentMessage (internal): pesan antar-agent dalam percakapan tugas (agent.message).
func (s *Service) PostAgentMessage(ctx context.Context, agentID string, in AgentMessageInput) (Message, error) {
	content := strings.TrimSpace(in.Content)
	if content == "" || utf8.RuneCountInString(content) > maxMessageChars {
		return Message{}, invalid("content wajib diisi, maksimal %d karakter", maxMessageChars)
	}
	var out Message
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "agents", agentID, "agent_not_found", "agent")
		if err != nil {
			return err
		}
		if err := mustBelong(ctx, tx, "tasks", in.TaskID, ws, "task_id"); err != nil {
			return err
		}
		if in.ToAgentID != nil {
			if err := mustBelong(ctx, tx, "agents", *in.ToAgentID, ws, "to_agent_id"); err != nil {
				return err
			}
		}
		var conv string
		if err := tx.QueryRow(ctx, `
			INSERT INTO conversations (workspace_id, task_id, title)
			SELECT $1, $2, left(title, 200) FROM tasks WHERE id = $2
			ON CONFLICT (task_id) WHERE task_id IS NOT NULL DO UPDATE SET title = conversations.title
			RETURNING id`, ws, in.TaskID).Scan(&conv); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO messages (workspace_id, conversation_id, sender_kind, sender_agent_id, content)
			VALUES ($1, $2, 'agent', $3, $4) RETURNING id, sender_kind, sender_agent_id, content, created_at`,
			ws, conv, agentID, content).Scan(&out.ID, &out.SenderKind, &out.SenderAgentID, &out.Content, &out.CreatedAt); err != nil {
			return err
		}
		preview := content
		if utf8.RuneCountInString(preview) > 500 {
			preview = string([]rune(preview)[:500])
		}
		_, err = emit(ctx, tx, ws, "agent.message", map[string]any{
			"task_id": in.TaskID, "message_id": out.ID, "agent_id": agentID, "to_agent_id": in.ToAgentID, "content": preview,
		})
		return err
	})
	return out, err
}

// ------------------------------------------------------------------ retry --

// RetryTask (member): tugas FAILED tidak dihidupkan lagi (ADR-004, terminal). Dibuat tugas
// baru dengan isi yang sama dan retry_of_task_id, lalu langsung dijalankan (QUEUED, atau
// AWAITING_APPROVAL bila butuh persetujuan).
func (s *Service) RetryTask(ctx context.Context, a Actor, id string) (Task, error) {
	var out Task
	var queued *QueuedTask
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		if _, err := authorize(ctx, tx, a, ws, RoleMember, "task_not_found", "tugas"); err != nil {
			return err
		}
		old, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if old.Status != contract.TaskFailed {
			return conflict("hanya tugas FAILED yang bisa diulang (sekarang %s)", old.Status)
		}
		var newID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO tasks (workspace_id, title, description, priority, assignee_agent_id, requires_approval, created_by, retry_of_task_id)
			SELECT workspace_id, title, description, priority, assignee_agent_id, requires_approval, $2, id FROM tasks WHERE id = $1
			RETURNING id`, id, a.UserID).Scan(&newID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_dependencies (workspace_id, task_id, parent_task_id)
			SELECT workspace_id, $2, parent_task_id FROM task_dependencies WHERE task_id = $1`, id, newID); err != nil {
			return err
		}
		created, err := getTask(ctx, tx, newID)
		if err != nil {
			return err
		}
		if _, err := emit(ctx, tx, ws, "task.created", map[string]any{"task": created}); err != nil {
			return err
		}
		if _, err := emit(ctx, tx, ws, "task.retried", map[string]any{"task_id": id, "new_task_id": newID, "by": a.UserID}); err != nil {
			return err
		}
		nt, err := lockTask(ctx, tx, newID)
		if err != nil {
			return err
		}
		to := contract.TaskQueued
		if nt.RequiresApproval {
			to = contract.TaskAwaitingApproval
		}
		seq, err := transition(ctx, tx, newID, nt, to, TransitionInput{Reason: "ulangan dari tugas gagal"})
		if err != nil {
			return err
		}
		if to == contract.TaskQueued {
			queued = &QueuedTask{TaskID: newID, WorkspaceID: ws, Sequence: seq}
		}
		out, err = getTask(ctx, tx, newID)
		return err
	})
	if err == nil && queued != nil {
		s.publishQueued(ctx, *queued)
	}
	return out, err
}

// ----------------------------------------------------------------- events --

type EventQuery struct {
	After  int64
	Limit  int
	TaskID string
	Type   string
}

// ListEvents: log event workspace berurutan menurut sequence; `after` untuk menyusul
// (dasar WebSocket Phase 5: snapshot lalu event setelah last_sequence).
func (s *Service) ListEvents(ctx context.Context, a Actor, workspaceID string, q EventQuery) ([]Event, int64, error) {
	if _, err := s.authorizeWorkspace(ctx, s.pool, a, workspaceID, RoleViewer); err != nil {
		return nil, 0, err
	}
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	if q.TaskID != "" && !isUUID(q.TaskID) {
		return nil, 0, invalid("task_id tidak valid")
	}
	if q.Type != "" && !contract.IsEventType(q.Type) {
		return nil, 0, invalid("type tidak dikenal")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, sequence, event_type, payload, created_at FROM agent_events
		WHERE workspace_id = $1 AND sequence > $2
		  AND ($3 = '' OR payload->>'task_id' = $3 OR payload->'task'->>'id' = $3)
		  AND ($4 = '' OR event_type = $4)
		ORDER BY sequence LIMIT $5`, workspaceID, q.After, q.TaskID, q.Type, q.Limit)
	events, err := collect(rows, err, func(r pgx.Row) (Event, error) {
		var e Event
		err := r.Scan(&e.ID, &e.WorkspaceID, &e.Sequence, &e.Type, &e.Payload, &e.CreatedAt)
		return e, err
	})
	if err != nil {
		return nil, 0, err
	}
	var last int64
	err = s.pool.QueryRow(ctx, `SELECT last_sequence FROM workspaces WHERE id = $1`, workspaceID).Scan(&last)
	return events, last, err
}

// ------------------------------------------------------------- reconciler --

// Reconcile mengirim ulang tugas yang perlu dikerjakan tetapi mungkin tidak punya pesan di
// antrean: publish gagal (Redis mati), lease kedaluwarsa (worker mati dan pesannya sudah
// di-ACK), atau persetujuan selesai saat pesan resume hilang. Duplikat aman karena klaim.
func (s *Service) Reconcile(ctx context.Context) (int, error) {
	if !s.queue.Enabled() {
		return 0, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.workspace_id, w.last_sequence FROM tasks t JOIN workspaces w ON w.id = t.workspace_id
		WHERE t.archived_at IS NULL
		  AND t.updated_at < now() - $1::interval
		  AND (t.dispatched_at IS NULL OR t.dispatched_at < now() - $2::interval)
		  AND (
		       t.status = 'QUEUED'
		    OR (t.status IN ('RUNNING', 'IN_REVIEW') AND (t.lease_expires_at IS NULL OR t.lease_expires_at < now()))
		    OR (t.status = 'BLOCKED' AND t.lease_owner IS NULL
		        AND EXISTS (SELECT 1 FROM approval_requests r WHERE r.task_id = t.id)
		        AND NOT EXISTS (SELECT 1 FROM approval_requests r WHERE r.task_id = t.id AND r.status = 'PENDING'))
		  )
		ORDER BY t.updated_at LIMIT 100`, reconcileQuietFor.String(), redispatchAfter.String())
	tasks, err := collect(rows, err, func(r pgx.Row) (QueuedTask, error) {
		q := QueuedTask{Kind: "reconcile"}
		err := r.Scan(&q.TaskID, &q.WorkspaceID, &q.Sequence)
		return q, err
	})
	if err != nil {
		return 0, err
	}
	for _, t := range tasks {
		s.publishQueued(ctx, t)
	}
	return len(tasks), nil
}
