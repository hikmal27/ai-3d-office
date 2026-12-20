-- Phase 4: antrean yang aman diulang, kemajuan, persetujuan langkah, artifact, retry.

-- Lease: hanya satu worker yang mengerjakan tugas pada satu waktu. Klaim ulang hanya bila
-- lease kosong atau kedaluwarsa (worker mati) — inilah idempotensi saat pesan antrean ganda.
ALTER TABLE tasks
    ADD COLUMN lease_owner      text CHECK (length(lease_owner) <= 200),
    ADD COLUMN lease_expires_at timestamptz,
    ADD COLUMN attempts         integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ADD COLUMN progress_percent smallint CHECK (progress_percent BETWEEN 0 AND 100),
    ADD COLUMN progress_message text CHECK (length(progress_message) <= 500),
    ADD COLUMN retry_of_task_id uuid,
    -- Kapan tugas terakhir dikirim ke antrean; reconciler tidak mengirim ulang terlalu sering.
    ADD COLUMN dispatched_at    timestamptz,
    ADD CONSTRAINT tasks_lease_pair CHECK ((lease_owner IS NULL) = (lease_expires_at IS NULL)),
    ADD CONSTRAINT tasks_retry_of_fk FOREIGN KEY (retry_of_task_id, workspace_id)
        REFERENCES tasks (id, workspace_id);

CREATE INDEX tasks_reconcile_idx ON tasks (status, updated_at)
    WHERE status IN ('QUEUED', 'RUNNING', 'IN_REVIEW', 'BLOCKED');

ALTER TABLE agent_runs
    ADD COLUMN attempt   integer NOT NULL DEFAULT 1 CHECK (attempt >= 1),
    ADD COLUMN worker_id text CHECK (length(worker_id) <= 200);

-- Langkah rencana AI Engine yang menunggu keputusan manusia. Berbeda dari tabel approvals
-- (persetujuan seluruh tugas sebelum dijalankan).
CREATE TABLE approval_requests (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    task_id      uuid NOT NULL,
    step_key     text NOT NULL CHECK (length(step_key) BETWEEN 1 AND 40),
    title        text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    agent_id     uuid,
    status       text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED')),
    note         text CHECK (length(note) <= 2000),
    decided_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    decided_at   timestamptz,
    UNIQUE (task_id, step_key),
    FOREIGN KEY (task_id, workspace_id) REFERENCES tasks (id, workspace_id) ON DELETE CASCADE,
    FOREIGN KEY (agent_id, workspace_id) REFERENCES agents (id, workspace_id) ON DELETE CASCADE,
    CHECK ((status = 'PENDING') = (decided_at IS NULL))
);

-- Artifact per tugas diidentifikasi namanya: laporan ulang dari retry memperbarui, bukan
-- menggandakan.
CREATE UNIQUE INDEX artifacts_task_name_idx ON artifacts (task_id, name) WHERE task_id IS NOT NULL;

-- Satu percakapan per tugas untuk pesan antar-agent (agent.message).
CREATE UNIQUE INDEX conversations_task_idx ON conversations (task_id) WHERE task_id IS NOT NULL;

CREATE INDEX agent_events_type_idx ON agent_events (workspace_id, event_type, sequence);
