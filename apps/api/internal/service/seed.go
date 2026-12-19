package service

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/office"
)

// Kunci advisory seed: dua seed bersamaan tidak boleh sama-sama mengira workspace kosong.
const seedLockKey = 0x41494f53 // "AIOS"

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// EnsureWorkspace membuat workspace (bila slug belum ada) beserta empat divisi dan slot dummy
// kantornya. Aman diulang: yang sudah ada tidak diubah.
func EnsureWorkspace(ctx context.Context, tx pgx.Tx, slug, name string) (id string, created bool, err error) {
	if !slugRe.MatchString(slug) {
		return "", false, invalid("slug harus huruf kecil, angka, dan -, maksimal 40 karakter")
	}
	err = tx.QueryRow(ctx, `INSERT INTO workspaces (name, slug) VALUES ($1, $2) ON CONFLICT (slug) DO NOTHING RETURNING id`, name, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug = $1`, slug).Scan(&id)
	} else if err == nil {
		created = true
	}
	if err != nil {
		return "", false, err
	}
	for _, div := range contract.Divisions() {
		if _, err := tx.Exec(ctx, `INSERT INTO departments (workspace_id, division, name) VALUES ($1, $2, $3) ON CONFLICT (workspace_id, division) DO NOTHING`,
			id, div, contract.DivisionLabel(div)); err != nil {
			return "", false, err
		}
	}
	for _, d := range contract.Dummies() {
		if _, err := tx.Exec(ctx, `
			INSERT INTO office_locations (workspace_id, slot_id, kind, display_name, division, x, z, level, facing, activity, anchored)
			VALUES ($1, $2, 'dummy', $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (workspace_id, slot_id) DO NOTHING`,
			id, d.SlotID, d.DisplayName, d.Division, d.X, d.Z, d.Level, d.Facing, d.Activity, d.Anchored); err != nil {
			return "", false, err
		}
	}
	return id, created, nil
}

// AddMember memberi user peran di workspace; peran yang sudah ada diganti.
func AddMember(ctx context.Context, q querier, workspaceID, userID string, role Role) error {
	if !role.Valid() {
		return invalid("peran harus owner, admin, member, atau viewer")
	}
	_, err := q.Exec(ctx, `
		INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = EXCLUDED.role`, workspaceID, userID, role)
	return err
}

// UserInput untuk CreateUser (CLI dan tes; tidak ada pendaftaran lewat HTTP).
type UserInput struct {
	Email, Name, Password string
	// WorkspaceSlug + Role: bila diisi, user langsung dijadikan anggota.
	WorkspaceSlug string
	Role          Role
}

func (s *Service) CreateUser(ctx context.Context, in UserInput) (User, error) {
	var u User
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		if u, err = createUser(ctx, tx, in.Email, in.Name, in.Password); err != nil {
			return err
		}
		if in.WorkspaceSlug == "" {
			return nil
		}
		var ws string
		if err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug = $1`, in.WorkspaceSlug).Scan(&ws); errors.Is(err, pgx.ErrNoRows) {
			return newErr(http.StatusNotFound, "workspace_not_found", "workspace %s tidak ditemukan", in.WorkspaceSlug)
		} else if err != nil {
			return err
		}
		return AddMember(ctx, tx, ws, u.ID, in.Role)
	})
	return u, err
}

// CreateWorkspace membuat workspace baru dengan owner (CLI dan tes).
func (s *Service) CreateWorkspace(ctx context.Context, slug, name, ownerUserID string) (string, error) {
	var id string
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var created bool
		var err error
		if id, created, err = EnsureWorkspace(ctx, tx, slug, strings.TrimSpace(name)); err != nil {
			return err
		}
		if !created {
			return newErr(http.StatusConflict, "workspace_exists", "workspace %s sudah ada", slug)
		}
		return AddMember(ctx, tx, id, ownerUserID, RoleOwner)
	})
	return id, err
}

// ------------------------------------------------------------------- seed --

type SeedOptions struct {
	AdminEmail    string
	AdminName     string
	AdminPassword string // kosong = dibangkitkan (hanya bila admin belum ada)
	DemoTasks     bool
}

type SeedResult struct {
	WorkspaceID       string
	WorkspaceCreated  bool
	AdminCreated      bool
	GeneratedPassword string // diisi hanya bila kata sandi dibangkitkan
	AgentsCreated     int
	TasksCreated      int
}

type seedAgent struct {
	name, display, role, division, model, runtime string
}

// Tujuh agent MVP (ADR-005), sama dengan mock API.
var seedAgents = []seedAgent{
	{"supervisor", "Supervisor", "orchestrator", "exec", "claude-sonnet-5-5", "cloud"},
	{"pm", "Project Manager", "manager", "exec", "claude-haiku-5-5", "cloud"},
	{"finance", "Finance", "finance", "exec", "llama3.1:8b", "local"},
	{"developer", "Developer", "backend", "tech", "claude-sonnet-5-5", "cloud"},
	{"qa", "QA", "qa", "tech", "qwen2.5:14b", "local"},
	{"research", "Research", "researcher", "tech", "claude-haiku-5-5", "cloud"},
	{"marketing", "Marketing", "marketing", "growth", "llama3.1:8b", "local"},
}

// Seed menyiapkan admin, workspace "demo", tujuh agent, dan (opsional) tugas contoh.
//
// Aman diulang: admin yang sudah ada tidak diubah (kata sandinya juga tidak), agent dan tugas
// hanya dibuat bila workspace belum punya sama sekali.
func (s *Service) Seed(ctx context.Context, opt SeedOptions) (SeedResult, error) {
	var res SeedResult
	if opt.AdminName == "" {
		opt.AdminName = "Admin"
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, seedLockKey); err != nil {
			return err
		}
		var adminID string
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, normalizeEmail(opt.AdminEmail)).Scan(&adminID)
		if errors.Is(err, pgx.ErrNoRows) {
			pw := opt.AdminPassword
			if pw == "" {
				pw = GeneratePassword()
				res.GeneratedPassword = pw
			}
			u, err := createUser(ctx, tx, opt.AdminEmail, opt.AdminName, pw)
			if err != nil {
				return err
			}
			adminID, res.AdminCreated = u.ID, true
		} else if err != nil {
			return err
		}

		ws, created, err := EnsureWorkspace(ctx, tx, "demo", "Demo Workspace")
		if err != nil {
			return err
		}
		res.WorkspaceID, res.WorkspaceCreated = ws, created
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`, ws, adminID); err != nil {
			return err
		}

		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agents WHERE workspace_id = $1`, ws).Scan(&n); err != nil {
			return err
		}
		agentID := map[string]string{}
		if n == 0 {
			members := make([]contract.Member, len(seedAgents))
			for i, a := range seedAgents {
				members[i] = contract.Member{Name: a.name, Division: a.division, Role: a.role}
			}
			// Workspace kosong: bagi meja sekaligus dengan kebijakan yang sama dengan scene.
			desks := office.AssignAll(members)
			for i, a := range seedAgents {
				provider := "anthropic"
				if a.runtime == "local" {
					provider = "ollama"
				}
				model, runtime := a.model, a.runtime
				id, err := insertAgent(ctx, tx, ws, members[i], a.display, &model, &provider, &runtime, deskChoice{Fixed: desks[a.name]})
				if err != nil {
					return err
				}
				agentID[a.name] = id
				res.AgentsCreated++
			}
		}

		if opt.DemoTasks && len(agentID) > 0 {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE workspace_id = $1`, ws).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				c, err := seedDemoTasks(ctx, tx, ws, adminID, agentID)
				if err != nil {
					return err
				}
				res.TasksCreated = c
			}
		}
		if res.AgentsCreated > 0 || res.TasksCreated > 0 {
			_, err = emit(ctx, tx, ws, "workspace.seeded", map[string]any{"agents": res.AgentsCreated, "tasks": res.TasksCreated})
		}
		return err
	})
	return res, err
}

// seedDemoTasks menulis tugas contoh LANGSUNG dengan statusnya (melewati transition()):
// ini data awal, bukan perpindahan status, jadi tidak ada event per tugas.
func seedDemoTasks(ctx context.Context, tx pgx.Tx, ws, adminID string, agent map[string]string) (int, error) {
	type demo struct {
		key, title, status, assignee, description string
		priority                                  int
		approval                                  bool
		parent                                    string
		run                                       string // status run, "" = tanpa run
		summary                                   string
	}
	demos := []demo{
		{key: "sprint", title: "Susun rencana sprint minggu ini", status: "COMPLETED", assignee: "pm", description: "Prioritas, estimasi, dan pembagian kerja.", run: "SUCCEEDED", summary: "Rencana sprint 5 item disetujui."},
		{key: "research", title: "Riset kompetitor untuk peluncuran Q1", status: "RUNNING", assignee: "research", priority: 2, run: "RUNNING"},
		{key: "landing", title: "Tulis copy landing page", status: "IN_REVIEW", assignee: "marketing", priority: 1, run: "SUCCEEDED", summary: "Draf copy v1 siap diperiksa."},
		{key: "payment", title: "Integrasi gateway pembayaran", status: "BLOCKED", assignee: "developer", priority: 2, parent: "research", description: "Menunggu hasil riset untuk memilih penyedia."},
		{key: "budget", title: "Laporan anggaran Q1", status: "AWAITING_APPROVAL", assignee: "finance", approval: true},
		{key: "audit", title: "Audit keamanan dependency", status: "PENDING", assignee: "developer"},
		{key: "onboarding", title: "Panduan onboarding agent", status: "QUEUED", assignee: "pm"},
		{key: "legacy", title: "Migrasi data sistem lama", status: "CANCELLED"},
	}
	ids := map[string]string{}
	for _, d := range demos {
		var assignee, desc *string
		if d.assignee != "" {
			v := agent[d.assignee]
			assignee = &v
		}
		if d.description != "" {
			desc = &d.description
		}
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO tasks (workspace_id, title, description, status, priority, assignee_agent_id, requires_approval, created_by, completed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CASE WHEN $4 = 'COMPLETED' THEN now() END) RETURNING id`,
			ws, d.title, desc, d.status, d.priority, assignee, d.approval, adminID).Scan(&id); err != nil {
			return 0, err
		}
		ids[d.key] = id
		if d.parent != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO task_dependencies (workspace_id, task_id, parent_task_id) VALUES ($1, $2, $3)`, ws, id, ids[d.parent]); err != nil {
				return 0, err
			}
		}
		if assignee != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO task_assignments (workspace_id, task_id, agent_id, assigned_by) VALUES ($1, $2, $3, $4)`, ws, id, *assignee, adminID); err != nil {
				return 0, err
			}
		}
		if d.run != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_runs (workspace_id, task_id, agent_id, status, summary, finished_at)
				VALUES ($1, $2, $3, $4, NULLIF($5, ''), CASE WHEN $4 = 'RUNNING' THEN NULL ELSE now() END)`,
				ws, id, *assignee, d.run, d.summary); err != nil {
				return 0, err
			}
		}
	}
	// Status agent awal yang sesuai dengan tugasnya, supaya kantor tidak kosong sebelum AI
	// Engine (Phase 3) mulai melaporkan status.
	for name, st := range map[string]struct{ status, task string }{
		"research":   {"WORKING", "research"},
		"qa":         {"REVIEWING", "landing"},
		"developer":  {"BLOCKED", "payment"},
		"supervisor": {"THINKING", ""},
	} {
		var task *string
		if st.task != "" {
			v := ids[st.task]
			task = &v
		}
		if _, err := tx.Exec(ctx, `UPDATE agents SET status = $2, current_task_id = $3 WHERE id = $1`, agent[name], st.status, task); err != nil {
			return 0, err
		}
	}
	return len(demos), nil
}
