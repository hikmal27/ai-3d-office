package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ListWorkspaces: workspace tempat actor menjadi anggota, beserta perannya.
func (s *Service) ListWorkspaces(ctx context.Context, a Actor) ([]Workspace, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.name, w.slug, w.created_at, m.role
		FROM workspaces w JOIN workspace_members m ON m.workspace_id = w.id
		WHERE m.user_id = $1
		ORDER BY w.created_at, w.id`, a.UserID)
	return collect(rows, err, func(r pgx.Row) (Workspace, error) {
		var w Workspace
		err := r.Scan(&w.ID, &w.Name, &w.Slug, &w.CreatedAt, &w.Role)
		return w, err
	})
}

func (s *Service) ListDepartments(ctx context.Context, a Actor, workspaceID string) ([]Department, error) {
	if _, err := s.authorizeWorkspace(ctx, s.pool, a, workspaceID, RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, division, name FROM departments WHERE workspace_id = $1
		ORDER BY array_position(ARRAY['exec','tech','growth','content'], division)`, workspaceID)
	return collect(rows, err, func(r pgx.Row) (Department, error) {
		var d Department
		err := r.Scan(&d.ID, &d.WorkspaceID, &d.Division, &d.Name)
		return d, err
	})
}

// UpdateDepartment mengganti nama tampilan divisi. Divisinya sendiri tetap (ADR-005).
func (s *Service) UpdateDepartment(ctx context.Context, a Actor, id, name string) (Department, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return Department{}, invalid("name wajib diisi, maksimal 80 karakter")
	}
	var d Department
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "departments", id, "department_not_found", "divisi")
		if err != nil {
			return err
		}
		if _, err := authorize(ctx, tx, a, ws, RoleAdmin, "department_not_found", "divisi"); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			UPDATE departments SET name = $2, updated_at = now() WHERE id = $1
			RETURNING id, workspace_id, division, name`, id, name).
			Scan(&d.ID, &d.WorkspaceID, &d.Division, &d.Name); err != nil {
			return err
		}
		_, err = emit(ctx, tx, ws, "department.updated", map[string]any{"department": d})
		return err
	})
	return d, err
}

// workspaceOf mencari workspace pemilik sebuah baris. Baris yang tidak ada dibalas 404 yang
// sama dengan baris milik workspace lain (authorize), jadi keduanya tak bisa dibedakan.
func workspaceOf(ctx context.Context, q querier, table, id, notFoundCode, what string) (string, error) {
	if !isUUID(id) {
		return "", newErr(http.StatusNotFound, notFoundCode, "%s tidak ditemukan", what)
	}
	var ws string
	// `table` selalu literal dari kode ini, tidak pernah dari masukan pengguna.
	err := q.QueryRow(ctx, fmt.Sprintf(`SELECT workspace_id FROM %s WHERE id = $1`, table), id).Scan(&ws)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", newErr(http.StatusNotFound, notFoundCode, "%s tidak ditemukan", what)
	}
	return ws, err
}

// ------------------------------------------------------------------ kantor --

func (s *Service) GetOffice(ctx context.Context, a Actor, workspaceID string) (Office, error) {
	if _, err := s.authorizeWorkspace(ctx, s.pool, a, workspaceID, RoleViewer); err != nil {
		return Office{}, err
	}
	o := Office{WorkspaceID: workspaceID}
	err := s.pool.QueryRow(ctx, `SELECT office_name FROM workspaces WHERE id = $1`, workspaceID).Scan(&o.Name)
	return o, err
}

func (s *Service) UpdateOffice(ctx context.Context, a Actor, workspaceID, name string) (Office, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 {
		return Office{}, invalid("name wajib diisi, maksimal 60 karakter")
	}
	o := Office{WorkspaceID: workspaceID, Name: name}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := s.authorizeWorkspace(ctx, tx, a, workspaceID, RoleAdmin); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET office_name = $2 WHERE id = $1`, workspaceID, name); err != nil {
			return err
		}
		_, err := emit(ctx, tx, workspaceID, "office.updated", map[string]any{"office": o})
		return err
	})
	return o, err
}

// AvatarPosition adalah satu posisi dari PUT /office/avatars.
type AvatarPosition struct {
	SlotID   string  `json:"slot_id"`
	X        float64 `json:"x"`
	Z        float64 `json:"z"`
	Level    int     `json:"level"`
	Facing   float64 `json:"facing"`
	Activity string  `json:"activity"`
}

const maxAvatarBatch = 200

// SaveAvatarPositions menyimpan posisi wander. Slot tidak dikenal dan slot anchored diabaikan
// (bukan dibuat), dan ini bukan perubahan domain: last_sequence tidak naik.
func (s *Service) SaveAvatarPositions(ctx context.Context, a Actor, workspaceID string, list []AvatarPosition) (int, error) {
	if len(list) > maxAvatarBatch {
		return 0, invalid("maksimal %d avatar per permintaan", maxAvatarBatch)
	}
	saved := 0
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := s.authorizeWorkspace(ctx, tx, a, workspaceID, RoleMember); err != nil {
			return err
		}
		for _, p := range list {
			if p.SlotID == "" || len(p.SlotID) > 80 || (p.Level != 0 && p.Level != 1) {
				continue
			}
			if !finite(p.X, p.Z, p.Facing) || math.Abs(p.X) > 500 || math.Abs(p.Z) > 500 {
				continue
			}
			activity := truncate(p.Activity, 40)
			tag, err := tx.Exec(ctx, `
				UPDATE office_locations
				SET x = $3, z = $4, level = $5, facing = $6,
				    activity = CASE WHEN $7 = '' THEN activity ELSE $7 END, updated_at = now()
				WHERE workspace_id = $1 AND slot_id = $2 AND NOT anchored`,
				workspaceID, p.SlotID, p.X, p.Z, p.Level, p.Facing, activity)
			if err != nil {
				return err
			}
			saved += int(tag.RowsAffected())
		}
		return nil
	})
	return saved, err
}

func finite(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- snapshot --

// Snapshot: seluruh keadaan kantor dalam satu bacaan yang konsisten (REPEATABLE READ),
// jadi agents, tasks, dan last_sequence berasal dari titik waktu yang sama (ADR-008).
func (s *Service) Snapshot(ctx context.Context, a Actor, workspaceID string) (Snapshot, error) {
	var snap Snapshot
	queueStatus := s.QueueStatus(ctx)
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		role, err := s.authorizeWorkspace(ctx, tx, a, workspaceID, RoleViewer)
		if err != nil {
			return err
		}
		w := &snap.Workspace
		w.Role = role
		if err := tx.QueryRow(ctx, `
			SELECT id, name, slug, created_at, office_name, last_sequence FROM workspaces WHERE id = $1`, workspaceID).
			Scan(&w.ID, &w.Name, &w.Slug, &w.CreatedAt, &snap.Office.Name, &snap.LastSequence); err != nil {
			return err
		}
		snap.Office.WorkspaceID = w.ID
		if snap.Agents, err = listAgents(ctx, tx, workspaceID); err != nil {
			return err
		}
		if snap.Tasks, err = listTasks(ctx, tx, workspaceID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, avatarSelect+` WHERE workspace_id = $1 ORDER BY slot_id`, workspaceID)
		if snap.Avatars, err = collect(rows, err, scanAvatar); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, err
	}
	snap.Health = health(snap.Tasks, queueStatus)
	snap.GeneratedAt = Time{time.Now().UTC()}
	return snap, nil
}

// health menyalakan lampu lobby: merah bila ada yang gagal, kuning bila ada yang menunggu
// manusia atau antrean tidak terhubung.
func health(tasks []Task, queueStatus string) Health {
	var failed, blocked, waiting int
	for _, t := range tasks {
		if t.ArchivedAt != nil {
			continue
		}
		switch t.Status {
		case "FAILED":
			failed++
		case "BLOCKED":
			blocked++
		case "AWAITING_APPROVAL":
			waiting++
		}
	}
	h := Health{Level: "ok", Reasons: []string{}}
	if failed > 0 {
		h.Reasons = append(h.Reasons, fmt.Sprintf("%d tugas gagal", failed))
	}
	if blocked > 0 {
		h.Reasons = append(h.Reasons, fmt.Sprintf("%d tugas terhambat", blocked))
	}
	if waiting > 0 {
		h.Reasons = append(h.Reasons, fmt.Sprintf("%d tugas menunggu persetujuan", waiting))
	}
	if queueStatus == "error" {
		h.Reasons = append(h.Reasons, "antrean (Redis) tidak terhubung: tugas baru tidak akan dikerjakan")
	}
	switch {
	case failed > 0:
		h.Level = "bad"
	case blocked > 0 || waiting > 0 || queueStatus == "error":
		h.Level = "warn"
	}
	return h
}
