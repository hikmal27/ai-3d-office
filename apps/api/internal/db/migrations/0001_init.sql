-- AI 3D Office — skema awal (Phase 2).
--
-- Prinsip:
-- * Setiap baris data tenant membawa workspace_id. Relasi antar-baris tenant memakai
--   foreign key KOMPOSIT (id, workspace_id), jadi database sendiri menolak task yang
--   menunjuk agent workspace lain, walau kode aplikasi salah.
-- * Daftar CHECK untuk role/divisi/status SAMA dengan contract.json (diuji di
--   internal/db/migrate_test.go). Menambah nilai = migration baru + contract:export.
-- * Jangan edit file ini setelah diterapkan di mana pun: buat 0002_xxx.sql.

-- ------------------------------------------------------------------ identitas --

CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL CHECK (email = lower(email) AND position('@' in email) > 1 AND length(email) <= 254),
    display_name  text NOT NULL CHECK (length(display_name) BETWEEN 1 AND 80),
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (email);

-- Hanya hash token yang disimpan: bocornya tabel ini tidak membuka sesi siapa pun.
CREATE TABLE sessions (
    token_hash  bytea PRIMARY KEY,
    user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    user_agent  text,
    ip          text
);
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_expires_idx ON sessions (expires_at);

-- ------------------------------------------------------------------ workspace --

CREATE TABLE workspaces (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    slug          text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,39}$'),
    office_name   text NOT NULL DEFAULT 'AI 3D Office' CHECK (length(office_name) BETWEEN 1 AND 60),
    -- Nomor urut perubahan domain (ADR-008). Dinaikkan di transaksi yang sama dengan
    -- perubahannya; agent_events.sequence mengambil nilainya.
    last_sequence bigint NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX workspaces_slug_key ON workspaces (slug);

CREATE TABLE workspace_members (
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role         text NOT NULL CHECK (role IN ('owner', 'admin', 'member', 'viewer')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id)
);
CREATE INDEX workspace_members_user_idx ON workspace_members (user_id);

-- Divisi tetap empat (ADR-005); nama tampilannya bisa diubah per workspace.
CREATE TABLE departments (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    division     text NOT NULL CHECK (division IN ('exec', 'tech', 'growth', 'content')),
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, division),
    UNIQUE (id, workspace_id)
);

-- ---------------------------------------------------------------------- agent --

CREATE TABLE agents (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    department_id   uuid NOT NULL,
    name            text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]*$' AND length(name) <= 40),
    display_name    text NOT NULL CHECK (length(display_name) BETWEEN 1 AND 60),
    role            text NOT NULL CHECK (role IN ('ceo', 'orchestrator', 'manager', 'backend', 'frontend', 'qa', 'researcher', 'devops', 'marketing', 'seo', 'content', 'affiliator', 'finance')),
    desk_index      integer CHECK (desk_index >= 0),
    status          text NOT NULL DEFAULT 'IDLE' CHECK (status IN ('IDLE', 'THINKING', 'WORKING', 'COMMUNICATING', 'REVIEWING', 'MEETING', 'BLOCKED', 'COMPLETED', 'ERROR')),
    current_task_id uuid,
    peer_agent_id   uuid,
    model           text CHECK (length(model) <= 100),
    provider        text CHECK (length(provider) <= 60),
    runtime         text CHECK (runtime IN ('local', 'cloud')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, name),
    UNIQUE (id, workspace_id),
    FOREIGN KEY (department_id, workspace_id) REFERENCES departments (id, workspace_id),
    FOREIGN KEY (peer_agent_id, workspace_id) REFERENCES agents (id, workspace_id),
    -- ADR-003: COMMUNICATING wajib membawa peer; status lain tidak.
    CHECK ((status = 'COMMUNICATING') = (peer_agent_id IS NOT NULL)),
    CHECK (peer_agent_id IS DISTINCT FROM id)
);
-- Satu meja satu agent.
CREATE UNIQUE INDEX agents_desk_key ON agents (workspace_id, desk_index) WHERE desk_index IS NOT NULL;

CREATE TABLE agent_tools (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id   uuid NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
    tool       text NOT NULL CHECK (length(tool) BETWEEN 1 AND 80),
    config     jsonb NOT NULL DEFAULT '{}'::jsonb,
    enabled    boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent_id, tool)
);

-- ----------------------------------------------------------------------- task --

CREATE TABLE tasks (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id      uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    title             text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    description       text CHECK (length(description) <= 5000),
    status            text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'AWAITING_APPROVAL', 'QUEUED', 'RUNNING', 'IN_REVIEW', 'BLOCKED', 'COMPLETED', 'FAILED', 'CANCELLED')),
    priority          integer NOT NULL DEFAULT 0 CHECK (priority BETWEEN -100 AND 100),
    assignee_agent_id uuid,
    requires_approval boolean NOT NULL DEFAULT false,
    created_by        uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    completed_at      timestamptz,
    archived_at       timestamptz,
    UNIQUE (id, workspace_id),
    FOREIGN KEY (assignee_agent_id, workspace_id) REFERENCES agents (id, workspace_id),
    CHECK ((status = 'COMPLETED') = (completed_at IS NOT NULL))
);
CREATE INDEX tasks_workspace_idx ON tasks (workspace_id, created_at);
CREATE INDEX tasks_assignee_idx ON tasks (assignee_agent_id) WHERE assignee_agent_id IS NOT NULL;

ALTER TABLE agents
    ADD FOREIGN KEY (current_task_id, workspace_id) REFERENCES tasks (id, workspace_id);

-- Prasyarat task (parent_task_ids di API).
CREATE TABLE task_dependencies (
    workspace_id   uuid NOT NULL,
    task_id        uuid NOT NULL,
    parent_task_id uuid NOT NULL,
    PRIMARY KEY (task_id, parent_task_id),
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (parent_task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    CHECK (task_id <> parent_task_id)
);
CREATE INDEX task_dependencies_parent_idx ON task_dependencies (parent_task_id);

-- Riwayat penugasan. tasks.assignee_agent_id adalah penanggung jawab SAAT INI.
CREATE TABLE task_assignments (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id  uuid NOT NULL,
    task_id       uuid NOT NULL,
    agent_id      uuid NOT NULL,
    assigned_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    assigned_at   timestamptz NOT NULL DEFAULT now(),
    unassigned_at timestamptz,
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE
);
CREATE INDEX task_assignments_task_idx ON task_assignments (task_id);

CREATE TABLE agent_runs (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    task_id      uuid NOT NULL,
    agent_id     uuid NOT NULL,
    status       text NOT NULL CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED', 'CANCELLED')),
    summary      text CHECK (length(summary) <= 5000),
    error        text CHECK (length(error) <= 5000),
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE,
    CHECK ((status = 'RUNNING') = (finished_at IS NULL))
);
CREATE INDEX agent_runs_task_idx ON agent_runs (task_id, started_at);
-- Satu run berjalan per task.
CREATE UNIQUE INDEX agent_runs_one_running_key ON agent_runs (task_id) WHERE status = 'RUNNING';

CREATE TABLE approvals (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    task_id      uuid NOT NULL,
    decided_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    decision     text NOT NULL CHECK (decision IN ('approved', 'rejected')),
    note         text CHECK (length(note) <= 2000),
    created_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE
);
CREATE INDEX approvals_task_idx ON approvals (task_id);

-- --------------------------------------------------------------------- event --

-- Log perubahan domain per workspace, bentuknya EventEnvelope (ADR-008). Dipakai WebSocket
-- (Phase 5) untuk mengirim ulang event setelah snapshot.last_sequence.
CREATE TABLE agent_events (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    sequence     bigint NOT NULL,
    event_type   text NOT NULL,
    payload      jsonb NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, sequence)
);

-- ----------------------------------------------------- percakapan & memori --
-- Dipakai mulai Phase 3–4. Kolom embedding (pgvector) ditambahkan di migration Phase 4
-- setelah model embedding dan dimensinya dipilih.

CREATE TABLE conversations (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    task_id      uuid,
    title        text CHECK (length(title) <= 200),
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, workspace_id),
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE
);

CREATE TABLE messages (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    uuid NOT NULL,
    conversation_id uuid NOT NULL,
    sender_kind     text NOT NULL CHECK (sender_kind IN ('user', 'agent', 'system')),
    sender_user_id  uuid REFERENCES users (id) ON DELETE SET NULL,
    sender_agent_id uuid,
    content         text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (conversation_id, workspace_id) REFERENCES conversations (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (sender_agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE
);
CREATE INDEX messages_conversation_idx ON messages (conversation_id, created_at);

CREATE TABLE agent_memories (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    agent_id     uuid,
    kind         text NOT NULL CHECK (length(kind) BETWEEN 1 AND 40),
    content      text NOT NULL,
    metadata     jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE
);
CREATE INDEX agent_memories_agent_idx ON agent_memories (workspace_id, agent_id);

CREATE TABLE artifacts (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    task_id      uuid,
    agent_run_id uuid REFERENCES agent_runs (id) ON DELETE SET NULL,
    kind         text NOT NULL CHECK (length(kind) BETWEEN 1 AND 40),
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    mime_type    text,
    content      text,
    uri          text,
    size_bytes   bigint CHECK (size_bytes >= 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    CHECK (content IS NOT NULL OR uri IS NOT NULL)
);
CREATE INDEX artifacts_task_idx ON artifacts (task_id);

-- --------------------------------------------------------------------- kantor --

-- Slot avatar (ADR-006): dummy pengisi ruangan, atau agent di mejanya.
CREATE TABLE office_locations (
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    slot_id      text NOT NULL CHECK (length(slot_id) BETWEEN 1 AND 80),
    kind         text NOT NULL CHECK (kind IN ('dummy', 'agent')),
    agent_id     uuid,
    display_name text NOT NULL CHECK (length(display_name) BETWEEN 1 AND 80),
    division     text NOT NULL CHECK (division IN ('exec', 'tech', 'growth', 'content')),
    x            double precision NOT NULL,
    z            double precision NOT NULL,
    level        integer NOT NULL CHECK (level IN (0, 1)),
    facing       double precision NOT NULL,
    activity     text NOT NULL CHECK (length(activity) <= 40),
    anchored     boolean NOT NULL DEFAULT false,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, slot_id),
    FOREIGN KEY (agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE,
    CHECK ((kind = 'agent') = (agent_id IS NOT NULL))
);
CREATE UNIQUE INDEX office_locations_agent_key ON office_locations (workspace_id, agent_id) WHERE agent_id IS NOT NULL;
