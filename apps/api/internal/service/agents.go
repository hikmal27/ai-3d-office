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

var agentNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func listAgents(ctx context.Context, q querier, workspaceID string) ([]Agent, error) {
	rows, err := q.Query(ctx, agentSelect+` WHERE a.workspace_id = $1 ORDER BY a.created_at, a.name`, workspaceID)
	return collect(rows, err, scanAgent)
}

func getAgent(ctx context.Context, q querier, id string) (Agent, error) {
	return scanAgent(q.QueryRow(ctx, agentSelect+` WHERE a.id = $1`, id))
}

func (s *Service) ListAgents(ctx context.Context, a Actor, workspaceID string) ([]Agent, error) {
	if _, err := s.authorizeWorkspace(ctx, s.pool, a, workspaceID, RoleViewer); err != nil {
		return nil, err
	}
	return listAgents(ctx, s.pool, workspaceID)
}

// ListAgentsInternal untuk AI Engine: agent satu workspace tanpa actor (token layanan).
func (s *Service) ListAgentsInternal(ctx context.Context, workspaceID string) ([]Agent, error) {
	if !isUUID(workspaceID) {
		return nil, newErr(http.StatusNotFound, "workspace_not_found", "workspace tidak ditemukan")
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE id = $1)`, workspaceID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, newErr(http.StatusNotFound, "workspace_not_found", "workspace tidak ditemukan")
	}
	return listAgents(ctx, s.pool, workspaceID)
}

type CreateAgentInput struct {
	WorkspaceID string  `json:"workspace_id"`
	Name        string  `json:"name"`
	DisplayName *string `json:"display_name"`
	Role        string  `json:"role"`
	Division    string  `json:"division"`
	Model       *string `json:"model"`
	Provider    *string `json:"provider"`
	Runtime     *string `json:"runtime"`
}

// optText merapikan teks opsional: kosong/spasi = null.
func optText(v *string, field string, max int) (*string, error) {
	if v == nil {
		return nil, nil
	}
	t := strings.TrimSpace(*v)
	if t == "" {
		return nil, nil
	}
	if len([]rune(t)) > max {
		return nil, invalid("%s maksimal %d karakter", field, max)
	}
	return &t, nil
}

func checkRuntime(v *string) (*string, error) {
	if v == nil || *v == "" {
		return nil, nil
	}
	if *v != "local" && *v != "cloud" {
		return nil, invalid("runtime harus local atau cloud")
	}
	return v, nil
}

// CreateAgent menambah agent dan memberinya meja kosong TANPA memindahkan agent lain
// (office.AssignOne). Agent tanpa meja tetap dibuat; avatarnya dibuat frontend.
func (s *Service) CreateAgent(ctx context.Context, a Actor, in CreateAgentInput) (Agent, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 40 || !agentNameRe.MatchString(name) {
		return Agent{}, invalid("name wajib diisi: huruf kecil, angka, dan -, maksimal 40 karakter")
	}
	if !contract.IsRole(in.Role) {
		return Agent{}, invalid("role tidak dikenal")
	}
	if !contract.IsDivision(in.Division) {
		return Agent{}, invalid("division tidak dikenal")
	}
	display, err := optText(in.DisplayName, "display_name", 60)
	if err != nil {
		return Agent{}, err
	}
	if display == nil {
		display = &name
	}
	model, err := optText(in.Model, "model", 100)
	if err != nil {
		return Agent{}, err
	}
	provider, err := optText(in.Provider, "provider", 60)
	if err != nil {
		return Agent{}, err
	}
	runtime, err := checkRuntime(in.Runtime)
	if err != nil {
		return Agent{}, err
	}

	var out Agent
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := s.authorizeWorkspace(ctx, tx, a, in.WorkspaceID, RoleAdmin); err != nil {
			return err
		}
		// Kunci baris workspace: dua agent yang dibuat bersamaan tidak boleh memilih meja yang sama.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, in.WorkspaceID); err != nil {
			return err
		}
		id, err := insertAgent(ctx, tx, in.WorkspaceID, contract.Member{Name: name, Division: in.Division, Role: in.Role}, *display, model, provider, runtime, deskChoice{Auto: true})
		if err != nil {
			return err
		}
		if out, err = getAgent(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, in.WorkspaceID, "agent.created", map[string]any{"agent": out})
		return err
	})
	return out, err
}

// deskChoice: meja yang sudah diputuskan pemanggil (Fixed, boleh nil = tanpa meja), atau
// Auto = pilih meja kosong dengan office.AssignOne.
type deskChoice struct {
	Auto  bool
	Fixed *int
}

// insertAgent menyisipkan agent. Slot avatar di mejanya diambil alih dari dummy (atau dibuat
// bila meja itu tidak punya dummy, mis. meja CEO).
func insertAgent(ctx context.Context, tx pgx.Tx, workspaceID string, m contract.Member, display string, model, provider, runtime *string, choice deskChoice) (string, error) {
	desk := choice.Fixed
	var deptID string
	if err := tx.QueryRow(ctx, `SELECT id FROM departments WHERE workspace_id = $1 AND division = $2`, workspaceID, m.Division).Scan(&deptID); err != nil {
		return "", err
	}
	if choice.Auto {
		taken := map[int]bool{}
		rows, err := tx.Query(ctx, `SELECT desk_index FROM agents WHERE workspace_id = $1 AND desk_index IS NOT NULL`, workspaceID)
		if err != nil {
			return "", err
		}
		idx, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return "", err
		}
		for _, i := range idx {
			taken[i] = true
		}
		desk = office.AssignOne(taken, m)
	}
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO agents (workspace_id, department_id, name, display_name, role, desk_index, model, provider, runtime)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		workspaceID, deptID, m.Name, display, m.Role, desk, model, provider, runtime).Scan(&id)
	if code, constraint := pgError(err); code == pgUniqueViolation && constraint == "agents_workspace_id_name_key" {
		return "", newErr(http.StatusConflict, "agent_exists", "agent %s sudah ada", m.Name)
	}
	if err != nil {
		return "", err
	}
	if desk != nil {
		d, _ := contract.DeskByIndex(*desk)
		if _, err := tx.Exec(ctx, `
			INSERT INTO office_locations (workspace_id, slot_id, kind, agent_id, display_name, division, x, z, level, facing, activity, anchored)
			VALUES ($1, $2, 'agent', $3, $4, $5, $6, $7, $8, $9, 'typing', false)
			ON CONFLICT (workspace_id, slot_id) DO UPDATE SET
			    kind = 'agent', agent_id = EXCLUDED.agent_id, display_name = EXCLUDED.display_name,
			    division = EXCLUDED.division, x = EXCLUDED.x, z = EXCLUDED.z, level = EXCLUDED.level,
			    facing = EXCLUDED.facing, activity = 'typing', anchored = false, updated_at = now()`,
			workspaceID, contract.DeskSlotID(d), id, display, d.Division, d.SeatX, d.SeatZ, d.Level, d.SeatFacing); err != nil {
			return "", err
		}
	}
	return id, nil
}

type UpdateAgentInput struct {
	DisplayName Opt[string] `json:"display_name"`
	Model       Opt[string] `json:"model"`
	Provider    Opt[string] `json:"provider"`
	Runtime     Opt[string] `json:"runtime"`
}

// UpdateAgent mengubah sebagian field. Field yang tidak dikirim tidak berubah; null
// mengosongkan (kecuali display_name yang wajib).
func (s *Service) UpdateAgent(ctx context.Context, a Actor, id string, in UpdateAgentInput) (Agent, error) {
	var out Agent
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "agents", id, "agent_not_found", "agent")
		if err != nil {
			return err
		}
		if _, err := authorize(ctx, tx, a, ws, RoleAdmin, "agent_not_found", "agent"); err != nil {
			return err
		}
		if out, err = getAgent(ctx, tx, id); err != nil {
			return err
		}
		if in.DisplayName.Set {
			v, err := optText(in.DisplayName.Val, "display_name", 60)
			if err != nil {
				return err
			}
			if v == nil {
				return invalid("display_name wajib diisi")
			}
			out.DisplayName = *v
		}
		if in.Model.Set {
			if out.Model, err = optText(in.Model.Val, "model", 100); err != nil {
				return err
			}
		}
		if in.Provider.Set {
			if out.Provider, err = optText(in.Provider.Val, "provider", 60); err != nil {
				return err
			}
		}
		if in.Runtime.Set {
			if out.Runtime, err = checkRuntime(in.Runtime.Val); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agents SET display_name = $2, model = $3, provider = $4, runtime = $5, updated_at = now() WHERE id = $1`,
			id, out.DisplayName, out.Model, out.Provider, out.Runtime); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE office_locations SET display_name = $2 WHERE agent_id = $1`, id, out.DisplayName); err != nil {
			return err
		}
		if out, err = getAgent(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, ws, "agent.updated", map[string]any{"agent": out})
		return err
	})
	return out, err
}

// AgentStatusInput dilaporkan AI Engine lewat /internal/v1 (Phase 3–4).
type AgentStatusInput struct {
	Status        string  `json:"status"`
	CurrentTaskID *string `json:"current_task_id"`
	PeerAgentID   *string `json:"peer_agent_id"`
}

// SetAgentStatus (internal). COMMUNICATING wajib membawa peer di workspace yang sama, status
// lain tidak boleh (ADR-003). Event hanya dicatat bila ada yang berubah.
func (s *Service) SetAgentStatus(ctx context.Context, id string, in AgentStatusInput) (Agent, error) {
	if !contract.IsAgentStatus(in.Status) {
		return Agent{}, invalid("status tidak dikenal")
	}
	needsPeer := contract.AgentStatusNeedsPeer(in.Status)
	if needsPeer && (in.PeerAgentID == nil || *in.PeerAgentID == "") {
		return Agent{}, invalid("status %s wajib membawa peer_agent_id", in.Status)
	}
	if !needsPeer && in.PeerAgentID != nil {
		return Agent{}, invalid("peer_agent_id hanya untuk status COMMUNICATING")
	}
	var out Agent
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		ws, err := workspaceOf(ctx, tx, "agents", id, "agent_not_found", "agent")
		if err != nil {
			return err
		}
		var prev Agent
		if prev, err = getAgent(ctx, tx, id); err != nil {
			return err
		}
		if in.PeerAgentID != nil {
			if *in.PeerAgentID == id {
				return invalid("agent tidak bisa berkomunikasi dengan dirinya sendiri")
			}
			if err := mustBelong(ctx, tx, "agents", *in.PeerAgentID, ws, "peer_agent_id"); err != nil {
				return err
			}
		}
		if in.CurrentTaskID != nil {
			if err := mustBelong(ctx, tx, "tasks", *in.CurrentTaskID, ws, "current_task_id"); err != nil {
				return err
			}
		}
		if prev.Status == in.Status && eqPtr(prev.CurrentTaskID, in.CurrentTaskID) && eqPtr(prev.PeerAgentID, in.PeerAgentID) {
			out = prev
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agents SET status = $2, current_task_id = $3, peer_agent_id = $4, updated_at = now() WHERE id = $1`,
			id, in.Status, in.CurrentTaskID, in.PeerAgentID); err != nil {
			return err
		}
		if out, err = getAgent(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, ws, "agent.status_changed", map[string]any{
			"agent_id":        id,
			"status":          in.Status,
			"previous_status": prev.Status,
			"task_id":         in.CurrentTaskID,
			"peer_agent_id":   in.PeerAgentID,
		})
		return err
	})
	return out, err
}

// mustBelong memastikan id adalah baris `table` di workspace ws; bila tidak, 400 pada field.
func mustBelong(ctx context.Context, q querier, table, id, ws, field string) error {
	other, err := workspaceOf(ctx, q, table, id, "x", "x")
	var se *Error
	if errors.As(err, &se) || (err == nil && other != ws) {
		return invalid("%s bukan bagian dari workspace ini", field)
	}
	return err
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
