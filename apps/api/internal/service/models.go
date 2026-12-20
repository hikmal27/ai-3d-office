package service

import "github.com/jackc/pgx/v5"

// Bentuk JSON di file ini adalah kontrak /api/v1 (docs/API-V1.md,
// apps/web/src/types/contracts.ts). Field nullable memakai pointer dan TIDAK memakai
// omitempty: frontend membedakan null dari "tidak ada".

type Workspace struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	CreatedAt Time   `json:"created_at"`
	// Role pengguna yang meminta, supaya UI bisa menyembunyikan aksi yang akan ditolak.
	Role Role `json:"role"`
}

type Department struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Division    string `json:"division"`
	Name        string `json:"name"`
}

type Agent struct {
	ID            string  `json:"id"`
	WorkspaceID   string  `json:"workspace_id"`
	Name          string  `json:"name"`
	DisplayName   string  `json:"display_name"`
	Role          string  `json:"role"`
	Division      string  `json:"division"`
	DeskIndex     *int    `json:"desk_index"`
	Status        string  `json:"status"`
	CurrentTaskID *string `json:"current_task_id"`
	PeerAgentID   *string `json:"peer_agent_id"`
	Model         *string `json:"model"`
	Provider      *string `json:"provider"`
	Runtime       *string `json:"runtime"`
	CreatedAt     Time    `json:"created_at"`
	UpdatedAt     Time    `json:"updated_at"`
}

type Task struct {
	ID               string   `json:"id"`
	WorkspaceID      string   `json:"workspace_id"`
	Title            string   `json:"title"`
	Description      *string  `json:"description"`
	Status           string   `json:"status"`
	Priority         int      `json:"priority"`
	AssigneeAgentID  *string  `json:"assignee_agent_id"`
	ParentTaskIDs    []string `json:"parent_task_ids"`
	RequiresApproval bool     `json:"requires_approval"`
	CreatedAt        Time     `json:"created_at"`
	UpdatedAt        Time     `json:"updated_at"`
	CompletedAt      *Time    `json:"completed_at"`
	ArchivedAt       *Time    `json:"archived_at"`
	// Result: keluaran akhir dari AI Engine, diisi saat COMPLETED.
	Result          *string `json:"result"`
	ProgressPercent *int16  `json:"progress_percent"`
	ProgressMessage *string `json:"progress_message"`
	Attempts        int     `json:"attempts"`
	RetryOfTaskID   *string `json:"retry_of_task_id"`
}

type AgentRun struct {
	ID         string  `json:"id"`
	TaskID     string  `json:"task_id"`
	AgentID    string  `json:"agent_id"`
	Status     string  `json:"status"`
	Summary    *string `json:"summary"`
	Error      *string `json:"error"`
	StartedAt  Time    `json:"started_at"`
	FinishedAt *Time   `json:"finished_at"`
	Attempt    int     `json:"attempt"`
	WorkerID   *string `json:"worker_id"`
}

type TaskDetail struct {
	Task             Task              `json:"task"`
	Runs             []AgentRun        `json:"runs"`
	ApprovalRequests []ApprovalRequest `json:"approval_requests"`
	Artifacts        []Artifact        `json:"artifacts"`
	Messages         []Message         `json:"messages"`
}

type Office struct {
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
}

type Avatar struct {
	SlotID      string  `json:"slot_id"`
	Kind        string  `json:"kind"`
	AgentID     *string `json:"agent_id"`
	DisplayName string  `json:"display_name"`
	Division    string  `json:"division"`
	X           float64 `json:"x"`
	Z           float64 `json:"z"`
	Level       int     `json:"level"`
	Facing      float64 `json:"facing"`
	Activity    string  `json:"activity"`
	Anchored    bool    `json:"anchored"`
	UpdatedAt   Time    `json:"updated_at"`
}

type Health struct {
	Level   string   `json:"level"`
	Reasons []string `json:"reasons"`
}

type Snapshot struct {
	Workspace    Workspace `json:"workspace"`
	Office       Office    `json:"office"`
	Agents       []Agent   `json:"agents"`
	Tasks        []Task    `json:"tasks"`
	Avatars      []Avatar  `json:"avatars"`
	Health       Health    `json:"health"`
	LastSequence int64     `json:"last_sequence"`
	GeneratedAt  Time      `json:"generated_at"`
}

// ------------------------------------------------------------------ query --

const agentSelect = `
	SELECT a.id, a.workspace_id, a.name, a.display_name, a.role, d.division, a.desk_index,
	       a.status, a.current_task_id, a.peer_agent_id, a.model, a.provider, a.runtime,
	       a.created_at, a.updated_at
	FROM agents a JOIN departments d ON d.id = a.department_id`

func scanAgent(r pgx.Row) (Agent, error) {
	var a Agent
	err := r.Scan(&a.ID, &a.WorkspaceID, &a.Name, &a.DisplayName, &a.Role, &a.Division, &a.DeskIndex,
		&a.Status, &a.CurrentTaskID, &a.PeerAgentID, &a.Model, &a.Provider, &a.Runtime,
		&a.CreatedAt, &a.UpdatedAt)
	return a, err
}

const taskSelect = `
	SELECT t.id, t.workspace_id, t.title, t.description, t.status, t.priority, t.assignee_agent_id,
	       COALESCE((SELECT array_agg(td.parent_task_id::text ORDER BY td.parent_task_id)
	                 FROM task_dependencies td WHERE td.task_id = t.id), '{}'::text[]),
	       t.requires_approval, t.created_at, t.updated_at, t.completed_at, t.archived_at,
	       t.result, t.progress_percent, t.progress_message, t.attempts, t.retry_of_task_id
	FROM tasks t`

func scanTask(r pgx.Row) (Task, error) {
	var t Task
	err := r.Scan(&t.ID, &t.WorkspaceID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.AssigneeAgentID,
		&t.ParentTaskIDs, &t.RequiresApproval, &t.CreatedAt, &t.UpdatedAt, &t.CompletedAt, &t.ArchivedAt,
		&t.Result, &t.ProgressPercent, &t.ProgressMessage, &t.Attempts, &t.RetryOfTaskID)
	if t.ParentTaskIDs == nil {
		t.ParentTaskIDs = []string{}
	}
	return t, err
}

const runSelect = `
	SELECT id, task_id, agent_id, status, summary, error, started_at, finished_at, attempt, worker_id FROM agent_runs`

func scanRun(r pgx.Row) (AgentRun, error) {
	var x AgentRun
	err := r.Scan(&x.ID, &x.TaskID, &x.AgentID, &x.Status, &x.Summary, &x.Error, &x.StartedAt, &x.FinishedAt, &x.Attempt, &x.WorkerID)
	return x, err
}

const avatarSelect = `
	SELECT slot_id, kind, agent_id, display_name, division, x, z, level, facing, activity, anchored, updated_at
	FROM office_locations`

func scanAvatar(r pgx.Row) (Avatar, error) {
	var v Avatar
	err := r.Scan(&v.SlotID, &v.Kind, &v.AgentID, &v.DisplayName, &v.Division, &v.X, &v.Z, &v.Level,
		&v.Facing, &v.Activity, &v.Anchored, &v.UpdatedAt)
	return v, err
}

// collect menjalankan query dan memindai setiap baris; hasil kosong = slice kosong, bukan nil,
// supaya JSON-nya [] dan bukan null.
func collect[T any](rows pgx.Rows, err error, scan func(pgx.Row) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (T, error) { return scan(r) })
	if out == nil {
		out = []T{}
	}
	return out, err
}
