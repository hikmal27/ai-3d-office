package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

const maxParents = 20

func listTasks(ctx context.Context, q querier, workspaceID string) ([]Task, error) {
	rows, err := q.Query(ctx, taskSelect+` WHERE t.workspace_id = $1 ORDER BY t.created_at, t.id`, workspaceID)
	return collect(rows, err, scanTask)
}

func getTask(ctx context.Context, q querier, id string) (Task, error) {
	return scanTask(q.QueryRow(ctx, taskSelect+` WHERE t.id = $1`, id))
}

func (s *Service) ListTasks(ctx context.Context, a Actor, workspaceID string) ([]Task, error) {
	if _, err := s.authorizeWorkspace(ctx, s.pool, a, workspaceID, RoleViewer); err != nil {
		return nil, err
	}
	return listTasks(ctx, s.pool, workspaceID)
}

type CreateTaskInput struct {
	WorkspaceID      string   `json:"workspace_id"`
	Title            string   `json:"title"`
	Description      *string  `json:"description"`
	Priority         *int     `json:"priority"`
	AssigneeAgentID  *string  `json:"assignee_agent_id"`
	RequiresApproval bool     `json:"requires_approval"`
	ParentTaskIDs    []string `json:"parent_task_ids"`
}

// CreateTask membuat task berstatus PENDING. Penanggung jawab dan prasyarat harus milik
// workspace yang sama (diperiksa di sini dan ditegakkan lagi oleh FK komposit).
func (s *Service) CreateTask(ctx context.Context, a Actor, in CreateTaskInput) (Task, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" || len([]rune(title)) > 200 {
		return Task{}, invalid("title wajib diisi, maksimal 200 karakter")
	}
	desc, err := optText(in.Description, "description", 5000)
	if err != nil {
		return Task{}, err
	}
	priority := 0
	if in.Priority != nil {
		if *in.Priority < -100 || *in.Priority > 100 {
			return Task{}, invalid("priority harus antara -100 dan 100")
		}
		priority = *in.Priority
	}
	if in.AssigneeAgentID != nil && *in.AssigneeAgentID == "" {
		in.AssigneeAgentID = nil
	}
	parents := slices.Compact(slices.Sorted(slices.Values(in.ParentTaskIDs)))
	if len(parents) > maxParents {
		return Task{}, invalid("maksimal %d prasyarat", maxParents)
	}

	var out Task
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := s.authorizeWorkspace(ctx, tx, a, in.WorkspaceID, RoleMember); err != nil {
			return err
		}
		if in.AssigneeAgentID != nil {
			if err := mustBelong(ctx, tx, "agents", *in.AssigneeAgentID, in.WorkspaceID, "assignee_agent_id"); err != nil {
				return err
			}
		}
		for _, p := range parents {
			err := mustBelong(ctx, tx, "tasks", p, in.WorkspaceID, "parent_task_ids")
			var se *Error
			if errors.As(err, &se) {
				return invalid("prasyarat %s tidak ditemukan", p)
			} else if err != nil {
				return err
			}
		}
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO tasks (workspace_id, title, description, priority, assignee_agent_id, requires_approval, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			in.WorkspaceID, title, desc, priority, in.AssigneeAgentID, in.RequiresApproval, a.UserID).Scan(&id); err != nil {
			return err
		}
		for _, p := range parents {
			if _, err := tx.Exec(ctx, `INSERT INTO task_dependencies (workspace_id, task_id, parent_task_id) VALUES ($1, $2, $3)`,
				in.WorkspaceID, id, p); err != nil {
				return err
			}
		}
		if in.AssigneeAgentID != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO task_assignments (workspace_id, task_id, agent_id, assigned_by) VALUES ($1, $2, $3, $4)`,
				in.WorkspaceID, id, *in.AssigneeAgentID, a.UserID); err != nil {
				return err
			}
		}
		var err error
		if out, err = getTask(ctx, tx, id); err != nil {
			return err
		}
		if _, err = emit(ctx, tx, in.WorkspaceID, "task.created", map[string]any{"task": out}); err != nil {
			return err
		}
		if in.AssigneeAgentID != nil {
			_, err = emit(ctx, tx, in.WorkspaceID, "task.assigned", map[string]any{"task_id": id, "agent_id": *in.AssigneeAgentID, "by": a.UserID})
		}
		return err
	})
	return out, err
}

func (s *Service) GetTask(ctx context.Context, a Actor, id string) (TaskDetail, error) {
	ws, err := workspaceOf(ctx, s.pool, "tasks", id, "task_not_found", "tugas")
	if err != nil {
		return TaskDetail{}, err
	}
	if _, err := authorize(ctx, s.pool, a, ws, RoleViewer, "task_not_found", "tugas"); err != nil {
		return TaskDetail{}, err
	}
	return taskDetail(ctx, s.pool, id)
}

// GetTaskInternal untuk AI Engine: tanpa actor, dilindungi token layanan.
func (s *Service) GetTaskInternal(ctx context.Context, id string) (TaskDetail, error) {
	if _, err := workspaceOf(ctx, s.pool, "tasks", id, "task_not_found", "tugas"); err != nil {
		return TaskDetail{}, err
	}
	return taskDetail(ctx, s.pool, id)
}

func taskDetail(ctx context.Context, q querier, id string) (TaskDetail, error) {
	t, err := getTask(ctx, q, id)
	if err != nil {
		return TaskDetail{}, err
	}
	rows, err := q.Query(ctx, runSelect+` WHERE task_id = $1 ORDER BY started_at, id`, id)
	runs, err := collect(rows, err, scanRun)
	if err != nil {
		return TaskDetail{}, err
	}
	d := TaskDetail{Task: t, Runs: runs}
	return d, taskExtras(ctx, q, &d)
}

// ------------------------------------------------------------- aksi manusia --

// ExecuteTask: PENDING → QUEUED, atau → AWAITING_APPROVAL bila task butuh persetujuan.
func (s *Service) ExecuteTask(ctx context.Context, a Actor, id string) (Task, error) {
	return s.userTransition(ctx, a, id, RoleMember, func(tx pgx.Tx, t lockedTask) (string, string, error) {
		if t.Status != contract.TaskPending {
			return "", "", conflict("hanya tugas PENDING yang bisa dijalankan (sekarang %s)", t.Status)
		}
		if t.RequiresApproval {
			return contract.TaskAwaitingApproval, "", nil
		}
		return contract.TaskQueued, "", nil
	})
}

// ApproveTask: AWAITING_APPROVAL → QUEUED, dicatat di tabel approvals.
func (s *Service) ApproveTask(ctx context.Context, a Actor, id string) (Task, error) {
	return s.userTransition(ctx, a, id, RoleAdmin, func(tx pgx.Tx, t lockedTask) (string, string, error) {
		if t.Status != contract.TaskAwaitingApproval {
			return "", "", conflict("tugas tidak sedang menunggu persetujuan (sekarang %s)", t.Status)
		}
		_, err := tx.Exec(ctx, `INSERT INTO approvals (workspace_id, task_id, decided_by, decision) VALUES ($1, $2, $3, 'approved')`,
			t.WorkspaceID, id, a.UserID)
		return contract.TaskQueued, "disetujui", err
	})
}

// CancelTask: status non-terminal mana pun → CANCELLED.
func (s *Service) CancelTask(ctx context.Context, a Actor, id, reason string) (Task, error) {
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return Task{}, invalid("reason maksimal 500 karakter")
	}
	return s.userTransition(ctx, a, id, RoleMember, func(pgx.Tx, lockedTask) (string, string, error) {
		return contract.TaskCancelled, reason, nil
	})
}

func conflict(format string, args ...any) *Error {
	return newErr(http.StatusConflict, "invalid_transition", format, args...)
}

type lockedTask struct {
	WorkspaceID      string
	Status           string
	RequiresApproval bool
	AssigneeAgentID  *string
}

func lockTask(ctx context.Context, tx pgx.Tx, id string) (lockedTask, error) {
	var t lockedTask
	err := tx.QueryRow(ctx, `SELECT workspace_id, status, requires_approval, assignee_agent_id FROM tasks WHERE id = $1 FOR UPDATE`, id).
		Scan(&t.WorkspaceID, &t.Status, &t.RequiresApproval, &t.AssigneeAgentID)
	return t, err
}

func (s *Service) userTransition(ctx context.Context, a Actor, id string, min Role, decide func(pgx.Tx, lockedTask) (to, reason string, err error)) (Task, error) {
	var out Task
	var queued *QueuedTask
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		if _, err := authorize(ctx, tx, a, ws, min, "task_not_found", "tugas"); err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		to, reason, err := decide(tx, t)
		if err != nil {
			return err
		}
		seq, err := transition(ctx, tx, id, t, to, TransitionInput{Reason: reason})
		if err != nil {
			return err
		}
		if to == contract.TaskQueued {
			queued = &QueuedTask{TaskID: id, WorkspaceID: ws, Sequence: seq}
		}
		out, err = getTask(ctx, tx, id)
		return err
	})
	if err == nil && queued != nil {
		s.publishQueued(ctx, *queued)
	}
	return out, err
}

// ---------------------------------------------------------- aksi AI Engine --

// TransitionInput: alasan untuk event, ringkasan/error untuk run.
type TransitionInput struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Summary string `json:"summary"`
	Error   string `json:"error"`
	// AssigneeAgentID (internal): penanggung jawab untuk tugas yang BELUM punya, saat masuk
	// RUNNING. AI Engine memakainya bila supervisor yang mengambil tugas tanpa penanggung
	// jawab. Diabaikan bila tugas sudah punya penanggung jawab.
	AssigneeAgentID *string `json:"assignee_agent_id"`
	// Result (internal): keluaran akhir, hanya untuk transisi ke COMPLETED.
	Result string `json:"result"`
	// RunID (internal): run AI Engine yang melaporkan transisi ini. Harus run milik tugas
	// ini; dicatat di event supaya hasil bisa dilacak ke run-nya.
	RunID *string `json:"run_id"`
}

// TransitionTask (internal) memindahkan task ke status apa pun yang sah menurut ADR-004.
func (s *Service) TransitionTask(ctx context.Context, id string, in TransitionInput) (Task, error) {
	if !contract.IsTaskStatus(in.Status) {
		return Task{}, invalid("status tidak dikenal")
	}
	for field, v := range map[string]string{"reason": in.Reason, "summary": in.Summary, "error": in.Error} {
		if len([]rune(v)) > 5000 {
			return Task{}, invalid("%s maksimal 5000 karakter", field)
		}
	}
	if len([]rune(in.Result)) > 20000 {
		return Task{}, invalid("result maksimal 20000 karakter")
	}
	if in.Result != "" && in.Status != contract.TaskCompleted {
		return Task{}, invalid("result hanya untuk transisi ke COMPLETED")
	}
	if in.RunID != nil && !isUUID(*in.RunID) {
		return Task{}, invalid("run_id tidak valid")
	}
	var out Task
	var queued *QueuedTask
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "tasks", id, "task_not_found", "tugas")
		if err != nil {
			return err
		}
		t, err := lockTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if in.Status == contract.TaskRunning {
			if err := assignIfMissing(ctx, tx, ws, id, &t, in.AssigneeAgentID); err != nil {
				return err
			}
		}
		if in.RunID != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE id = $1 AND task_id = $2)`, *in.RunID, id).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return invalid("run_id bukan run milik tugas ini")
			}
		}
		seq, err := transition(ctx, tx, id, t, in.Status, in)
		if err != nil {
			return err
		}
		if in.Status == contract.TaskQueued {
			queued = &QueuedTask{TaskID: id, WorkspaceID: ws, Sequence: seq}
		}
		out, err = getTask(ctx, tx, id)
		return err
	})
	if err == nil && queued != nil {
		s.publishQueued(ctx, *queued)
	}
	return out, err
}

// transition adalah SATU-SATUNYA jalan mengubah tasks.status. Ia menegakkan ADR-004,
// mengelola agent_runs, dan mencatat event task.status_changed.
//
// Aturan run:
//   - masuk RUNNING: buka run baru untuk assignee bila belum ada yang berjalan (BLOCKED →
//     RUNNING melanjutkan run yang sama). Task tanpa assignee tidak bisa RUNNING.
//   - masuk IN_REVIEW: run berjalan selesai SUCCEEDED (hasil diserahkan ke review).
//   - masuk status terminal: run berjalan ditutup SUCCEEDED / FAILED / CANCELLED.
func transition(ctx context.Context, tx pgx.Tx, id string, t lockedTask, to string, in TransitionInput) (int64, error) {
	if !contract.CanTransitionTask(t.Status, to) {
		return 0, conflict("transisi %s → %s tidak diizinkan", t.Status, to)
	}
	if to == contract.TaskRunning && t.AssigneeAgentID == nil {
		return 0, conflict("tugas tanpa penanggung jawab tidak bisa dijalankan")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tasks SET status = $2, updated_at = now(),
		       completed_at = CASE WHEN $2 = 'COMPLETED' THEN now() ELSE NULL END,
		       result = CASE WHEN $2 = 'COMPLETED' THEN NULLIF($3, '') ELSE result END,
		       progress_percent = CASE WHEN $2 = 'COMPLETED' THEN 100 ELSE progress_percent END,
		       -- Worker melepas tugas yang selesai atau menunggu persetujuan.
		       lease_owner      = CASE WHEN $4 THEN NULL ELSE lease_owner END,
		       lease_expires_at = CASE WHEN $4 THEN NULL ELSE lease_expires_at END
		WHERE id = $1`, id, to, in.Result, contract.IsTerminalTaskStatus(to) || to == contract.TaskBlocked); err != nil {
		return 0, err
	}

	closeRun := func(status, summary, errText string) error {
		_, err := tx.Exec(ctx, `
			UPDATE agent_runs SET status = $2, finished_at = now(),
			       summary = COALESCE(NULLIF($3, ''), summary), error = NULLIF($4, '')
			WHERE task_id = $1 AND status = 'RUNNING'`, id, status, summary, errText)
		return err
	}
	var err error
	switch to {
	case contract.TaskRunning:
		_, err = tx.Exec(ctx, `
			INSERT INTO agent_runs (workspace_id, task_id, agent_id, status, summary)
			SELECT $1, $2, $3, 'RUNNING', NULLIF($4, '')
			WHERE NOT EXISTS (SELECT 1 FROM agent_runs WHERE task_id = $2 AND status = 'RUNNING')`,
			t.WorkspaceID, id, *t.AssigneeAgentID, in.Summary)
	case contract.TaskInReview, contract.TaskCompleted:
		err = closeRun("SUCCEEDED", in.Summary, "")
	case contract.TaskFailed:
		err = closeRun("FAILED", in.Summary, in.Error)
	case contract.TaskCancelled:
		err = closeRun("CANCELLED", in.Summary, "")
	}
	if err != nil {
		return 0, err
	}
	var reason any
	if in.Reason != "" {
		reason = in.Reason
	}
	seq, err := emit(ctx, tx, t.WorkspaceID, "task.status_changed", map[string]any{
		"task_id":           id,
		"status":            to,
		"previous_status":   t.Status,
		"assignee_agent_id": t.AssigneeAgentID,
		"reason":            reason,
		"run_id":            in.RunID,
	})
	if err != nil {
		return 0, err
	}
	// Event turunan untuk konsumen yang hanya peduli satu kejadian (kontrak Phase 4).
	derived := map[string]string{
		contract.TaskInReview:  "task.review_requested",
		contract.TaskCompleted: "task.completed",
		contract.TaskFailed:    "task.failed",
	}[to]
	if derived == "" {
		return seq, nil
	}
	payload := map[string]any{"task_id": id, "run_id": in.RunID}
	switch to {
	case contract.TaskInReview:
		payload["summary"] = in.Summary
	case contract.TaskCompleted:
		payload["result_chars"] = len([]rune(in.Result))
	case contract.TaskFailed:
		payload["error"] = in.Error
	}
	return emit(ctx, tx, t.WorkspaceID, derived, payload)
}

// assignIfMissing menunjuk penanggung jawab untuk tugas yang belum punya (dipakai AI Engine
// saat mulai mengerjakan) dan mencatat task.assigned.
func assignIfMissing(ctx context.Context, tx pgx.Tx, ws, id string, t *lockedTask, agentID *string) error {
	if t.AssigneeAgentID != nil || agentID == nil {
		return nil
	}
	if err := mustBelong(ctx, tx, "agents", *agentID, ws, "assignee_agent_id"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tasks SET assignee_agent_id = $2 WHERE id = $1`, id, *agentID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO task_assignments (workspace_id, task_id, agent_id) VALUES ($1, $2, $3)`, ws, id, *agentID); err != nil {
		return err
	}
	t.AssigneeAgentID = agentID
	_, err := emit(ctx, tx, ws, "task.assigned", map[string]any{"task_id": id, "agent_id": *agentID, "by": "ai-engine"})
	return err
}
