/**
 * Kontrak domain AI 3D Office — status agent dan status task.
 *
 * Sumber keputusan:
 *   - ADR-003 Kontrak AgentStatus
 *   - ADR-004 Kontrak TaskStatus
 *
 * Ini adalah bahasa bersama antara Go API, AI Engine (LangGraph), dan frontend.
 * Nilainya UPPER_SNAKE_CASE dan identik di ketiga service; jangan ubah satu nilai
 * tanpa ADR baru.
 *
 * Sementara berada di `src/types/` dan akan dipindah ke `packages/contracts` saat
 * restrukturisasi monorepo di akhir Phase 1 (ADR-009). Modul ini murni: tanpa
 * impor runtime, aman dipakai di browser maupun server.
 *
 * Tipe lama di `src/types/hermes.ts` (status lowercase versi Hermes CLI) tetap ada
 * selama transisi. Fungsi `fromHermes*` di bawah adalah satu-satunya jembatan
 * keduanya, dan ikut dihapus bersama lapisan Hermes (ADR-002).
 */

import type {
  AgentStatus as HermesAgentStatus,
  TaskStatus as HermesTaskStatus,
} from './hermes'

/* ------------------------------------------------------- organisasi kantor -- */

/**
 * Divisi = ruang di gedung (ADR-005). Slug tetap; label boleh diganti per workspace.
 * `layout.ts` memetakan setiap divisi ke meja dan ruang rapatnya.
 */
export const AGENT_DIVISIONS = ['exec', 'tech', 'growth', 'content'] as const
export type AgentDivision = (typeof AGENT_DIVISIONS)[number]

export const DIVISION_LABEL: Record<AgentDivision, string> = {
  exec: 'Eksekutif',
  tech: 'Developer & Infrastructure',
  growth: 'Marketing & SEO',
  content: 'Content Creator & Affiliator',
}

/**
 * Role adalah LABEL (warna avatar, siapa boleh ke ruang CEO), bukan izin: kemampuan
 * agent ditentukan `agent_tools` dan RBAC di Go (ADR-005).
 */
export const AGENT_ROLES = [
  'ceo',
  'orchestrator',
  'manager',
  'backend',
  'frontend',
  'qa',
  'researcher',
  'devops',
  'marketing',
  'seo',
  'content',
  'affiliator',
  /** Ditambahkan ADR-005 untuk Finance Agent. */
  'finance',
] as const
export type AgentRole = (typeof AGENT_ROLES)[number]

/* ------------------------------------------------------------------ agent -- */

/**
 * Status agent yang dikirim backend (ADR-003).
 *
 * `WALKING` sengaja TIDAK ada: berjalan adalah turunan klien dari perubahan status
 * dan posisi tujuan (`src/lib/office/nav.ts`), bukan sesuatu yang diketahui backend.
 */
export const AGENT_STATUSES = [
  /** Tidak punya pekerjaan aktif. Avatar wander. */
  'IDLE',
  /** LLM sedang merencanakan / menalar. */
  'THINKING',
  /** Menjalankan subtask atau tool. */
  'WORKING',
  /** Bertukar pesan dengan agent lain; payload wajib membawa `peer_agent_id`. */
  'COMMUNICATING',
  /** QA sedang memeriksa hasil. */
  'REVIEWING',
  /** Peserta meeting yang sedang berlangsung. */
  'MEETING',
  /** Menunggu dependency, approval, atau revisi. */
  'BLOCKED',
  /** Baru menyelesaikan task; sementara, lalu kembali ke IDLE. */
  'COMPLETED',
  /** Run gagal. */
  'ERROR',
] as const

export type AgentStatus = (typeof AGENT_STATUSES)[number]

export function isAgentStatus(value: unknown): value is AgentStatus {
  return typeof value === 'string' && (AGENT_STATUSES as readonly string[]).includes(value)
}

/** Status yang mewajibkan `peer_agent_id` di payload `agent.status_changed`. */
export const AGENT_STATUSES_WITH_PEER: readonly AgentStatus[] = ['COMMUNICATING']

/* ------------------------------------------------------------------- task -- */

/** Status task (ADR-004). Arsip bukan status, melainkan kolom `archived_at`. */
export const TASK_STATUSES = [
  /** Dibuat, belum direncanakan/didelegasikan. */
  'PENDING',
  /** Butuh persetujuan user sebelum dijalankan. */
  'AWAITING_APPROVAL',
  /** Sudah masuk Redis Stream, menunggu worker. */
  'QUEUED',
  /** Sedang dikerjakan agent. */
  'RUNNING',
  /** Diperiksa QA agent. */
  'IN_REVIEW',
  /** Menunggu dependency atau revisi. */
  'BLOCKED',
  /** Selesai dan lolos review. Terminal. */
  'COMPLETED',
  /** Gagal setelah retry habis. Terminal. */
  'FAILED',
  /** Dibatalkan user. Terminal. */
  'CANCELLED',
] as const

export type TaskStatus = (typeof TASK_STATUSES)[number]

export function isTaskStatus(value: unknown): value is TaskStatus {
  return typeof value === 'string' && (TASK_STATUSES as readonly string[]).includes(value)
}

export const TERMINAL_TASK_STATUSES: readonly TaskStatus[] = ['COMPLETED', 'FAILED', 'CANCELLED']

export function isTerminalTaskStatus(status: TaskStatus): boolean {
  return TERMINAL_TASK_STATUSES.includes(status)
}

/**
 * Transisi yang diizinkan (ADR-004). Go (`internal/task`) adalah penegak aturan
 * ini; frontend memakainya hanya untuk menampilkan/menyembunyikan aksi.
 *
 * - Status non-terminal mana pun boleh menjadi CANCELLED.
 * - RUNNING dan IN_REVIEW boleh menjadi FAILED.
 * - IN_REVIEW → RUNNING adalah revisi yang diminta QA.
 * - Status terminal tidak punya transisi keluar; retry membuat run/task baru.
 */
export const TASK_TRANSITIONS: Readonly<Record<TaskStatus, readonly TaskStatus[]>> = {
  PENDING: ['AWAITING_APPROVAL', 'QUEUED', 'CANCELLED'],
  AWAITING_APPROVAL: ['QUEUED', 'CANCELLED'],
  QUEUED: ['RUNNING', 'CANCELLED'],
  RUNNING: ['IN_REVIEW', 'BLOCKED', 'FAILED', 'CANCELLED'],
  BLOCKED: ['RUNNING', 'CANCELLED'],
  IN_REVIEW: ['COMPLETED', 'RUNNING', 'FAILED', 'CANCELLED'],
  COMPLETED: [],
  FAILED: [],
  CANCELLED: [],
}

export function canTransitionTask(from: TaskStatus, to: TaskStatus): boolean {
  return TASK_TRANSITIONS[from].includes(to)
}

/* -------------------------------------------------------------- API /v1 -- */

/**
 * Bentuk data di kabel antara frontend dan Go API (`/api/v1`). snake_case, sama
 * dengan JSON yang dikirim Go. Frontend tidak memakai bentuk ini langsung di
 * komponen; `src/lib/backend/adapt.ts` menerjemahkannya ke model tampilan.
 */

/** Semua waktu ISO-8601 UTC. Semua id string opak (UUID di Go). */
export type ApiWorkspace = {
  id: string
  name: string
  slug: string
  created_at: string
  /** Peran pengguna yang meminta di workspace ini (RBAC Go, Phase 2). */
  role?: WorkspaceRole
}

/**
 * Peran RBAC per workspace. Bukan role agent: peran ini milik MANUSIA dan menentukan izin
 * (viewer membaca; member membuat/menjalankan/membatalkan tugas; admin juga menyetujui,
 * mengelola agent, dan pengaturan kantor; owner mengelola workspace).
 */
export type WorkspaceRole = 'owner' | 'admin' | 'member' | 'viewer'

export const WORKSPACE_ROLE_RANK: Record<WorkspaceRole, number> = { viewer: 1, member: 2, admin: 3, owner: 4 }

/** true bila `role` setidaknya `min`. Peran tak dikenal (mis. mock lama) dianggap owner. */
export function roleAtLeast(role: WorkspaceRole | null | undefined, min: WorkspaceRole): boolean {
  if (!role) return true
  return (WORKSPACE_ROLE_RANK[role] ?? 0) >= WORKSPACE_ROLE_RANK[min]
}

export type ApiUser = {
  id: string
  email: string
  display_name: string
}

export type LoginInput = {
  email: string
  password: string
}

/** Lokasi model yang dipakai agent (roadmap: hybrid local + cloud). */
export type ModelRuntime = 'local' | 'cloud'

export type ApiAgent = {
  id: string
  workspace_id: string
  /** Slug unik per workspace; juga kunci avatar di scene. */
  name: string
  display_name: string
  role: AgentRole
  division: AgentDivision
  /** Meja di `layout.ts` (`Desk.index`), null bila tidak kebagian meja. */
  desk_index: number | null
  status: AgentStatus
  current_task_id: string | null
  /** Terisi hanya saat status COMMUNICATING (ADR-003). */
  peer_agent_id: string | null
  model: string | null
  provider: string | null
  runtime: ModelRuntime | null
  created_at: string
  updated_at: string
}

export type ApiTask = {
  id: string
  workspace_id: string
  title: string
  description: string | null
  status: TaskStatus
  priority: number
  assignee_agent_id: string | null
  /** Task yang harus COMPLETED sebelum task ini boleh jalan. */
  parent_task_ids: string[]
  /** Execute membawa task ke AWAITING_APPROVAL, bukan langsung QUEUED. */
  requires_approval: boolean
  created_at: string
  updated_at: string
  completed_at: string | null
  /** Arsip adalah atribut, bukan status (ADR-004). */
  archived_at: string | null
  /** Keluaran akhir dari AI Engine, diisi saat COMPLETED (Phase 3). Mock lama tidak mengirimnya. */
  result?: string | null
  /** Kemajuan terakhir yang dilaporkan AI Engine (Phase 4). 0–100, null bila belum ada. */
  progress_percent?: number | null
  progress_message?: string | null
  /** Berapa kali tugas diklaim worker (percobaan). */
  attempts?: number
  /** Tugas FAILED yang diulang lewat tugas ini (ADR-004: terminal tidak dihidupkan lagi). */
  retry_of_task_id?: string | null
}

export type AgentRunStatus = 'RUNNING' | 'SUCCEEDED' | 'FAILED' | 'CANCELLED'

/** Satu percobaan eksekusi task oleh satu agent (tabel `agent_runs`). */
export type ApiAgentRun = {
  id: string
  task_id: string
  agent_id: string
  status: AgentRunStatus
  summary: string | null
  error: string | null
  started_at: string
  finished_at: string | null
  /** Percobaan ke berapa (klaim worker) dan worker yang terakhir memegangnya (Phase 4). */
  attempt?: number
  worker_id?: string | null
}

export type ApprovalRequestStatus = 'PENDING' | 'APPROVED' | 'REJECTED'

/** Langkah dalam rencana AI Engine yang butuh persetujuan manusia (Phase 4). */
export type ApiApprovalRequest = {
  id: string
  task_id: string
  /** Id langkah di rencana supervisor (mis. "s2"). */
  step_key: string
  title: string
  agent_id: string | null
  status: ApprovalRequestStatus
  note: string | null
  decided_by: string | null
  created_at: string
  decided_at: string | null
}

/** Metadata hasil kerja (tabel `artifacts`). Isi diambil terpisah lewat GET /artifacts/:id. */
export type ApiArtifact = {
  id: string
  task_id: string | null
  agent_run_id: string | null
  kind: string
  name: string
  mime_type: string | null
  size_bytes: number | null
  created_at: string
  /** Hanya di GET /artifacts/:id. */
  content?: string | null
}

/** Pesan dalam percakapan tugas: antar-agent (AI Engine) atau dari pengguna (nanti). */
export type ApiMessage = {
  id: string
  sender_kind: 'user' | 'agent' | 'system'
  sender_agent_id: string | null
  content: string
  created_at: string
}

export type ApiTaskDetail = {
  task: ApiTask
  runs: ApiAgentRun[]
  /** Phase 4; mock lama tidak mengirimnya. */
  approval_requests?: ApiApprovalRequest[]
  artifacts?: ApiArtifact[]
  messages?: ApiMessage[]
}

/**
 * Tipe event `agent_events` (Phase 4). Setiap event punya `id` (uuid) dan `sequence` yang naik
 * per workspace. Go hanya boleh mencatat tipe dari daftar ini (diuji). Tipe bertanda
 * "dicadangkan" sudah masuk kontrak tetapi baru dipancarkan di Phase 5.
 */
export const EVENT_TYPES = [
  'workspace.seeded',
  'office.updated',
  'department.updated',
  'agent.created',
  'agent.updated',
  'agent.status_changed',
  'agent.message',
  'agent.moved', // dicadangkan (Phase 5)
  'task.created',
  'task.assigned',
  'task.status_changed',
  'task.progress',
  'task.review_requested',
  'task.completed',
  'task.failed',
  'task.retried',
  'approval.requested',
  'approval.decided',
  'artifact.created',
  'meeting.started', // dicadangkan (Phase 5)
  'meeting.ended', // dicadangkan (Phase 5)
] as const
export type EventType = (typeof EVENT_TYPES)[number]

/** Satu baris `GET /workspaces/:id/events`; bentuknya `EventEnvelope` di bawah. */
export type ApiEvent = EventEnvelope

export type ApiOffice = {
  workspace_id: string
  name: string
}

/**
 * Satu baris `office_locations` (ADR-006): slot meja/lobby yang diisi dummy atau
 * agent nyata, beserta posisi terakhir avatarnya.
 */
export type ApiAvatar = {
  slot_id: string
  kind: 'dummy' | 'agent'
  /** Null untuk dummy. */
  agent_id: string | null
  display_name: string
  division: AgentDivision
  x: number
  z: number
  level: number
  facing: number
  activity: string
  /** Avatar yang tidak pernah berpindah (mis. resepsionis). */
  anchored: boolean
  updated_at: string
}

export type ApiHealth = {
  level: 'ok' | 'warn' | 'bad'
  reasons: string[]
}

/**
 * `GET /api/v1/office/snapshot`: seluruh keadaan kantor satu workspace dalam satu
 * balasan. Di Phase 5 menjadi titik awal sebelum berlangganan event mulai
 * `last_sequence` (ADR-008).
 */
export type OfficeSnapshot = {
  workspace: ApiWorkspace
  office: ApiOffice
  agents: ApiAgent[]
  tasks: ApiTask[]
  avatars: ApiAvatar[]
  health: ApiHealth
  last_sequence: number
  generated_at: string
}

/** Semua balasan gagal berbentuk ini (dibaca `readJson` di `src/lib/api.ts`). */
export type ApiErrorBody = {
  error: { code: string; message: string }
}

export type CreateTaskInput = {
  workspace_id: string
  title: string
  description?: string | null
  priority?: number
  assignee_agent_id?: string | null
  requires_approval?: boolean
  parent_task_ids?: string[]
}

export type UpdateOfficeInput = {
  name: string
}

/** Posisi avatar yang dikirim balik oleh scene (debounced, ADR-006). */
export type AvatarPositionInput = Pick<ApiAvatar, 'slot_id' | 'x' | 'z' | 'level' | 'facing' | 'activity'>

/* ------------------------------------------------------------------ event -- */

/**
 * Envelope semua event realtime (roadmap Phase 1, ADR-008).
 *
 * `sequence` bertambah monoton per workspace dan dibuat oleh Go. Klien mengabaikan
 * event dengan `sequence` <= sequence terakhir yang sudah diterapkan.
 */
export type EventEnvelope<TType extends string = EventType, TPayload = Record<string, unknown>> = {
  /** uuid baris agent_events. */
  id: string
  type: TType
  workspace_id: string
  sequence: number
  /** ISO-8601 UTC. */
  created_at: string
  payload: TPayload
}

export type AgentStatusChangedPayload = {
  agent_id: string
  status: AgentStatus
  previous_status: AgentStatus | null
  /** Task yang sedang dikerjakan, bila ada. */
  task_id: string | null
  /** Wajib bila `status` = COMMUNICATING, selain itu null. */
  peer_agent_id: string | null
}

export type TaskStatusChangedPayload = {
  task_id: string
  status: TaskStatus
  previous_status: TaskStatus | null
  assignee_agent_id: string | null
  /** Alasan singkat untuk BLOCKED / FAILED / CANCELLED. */
  reason: string | null
  /** Run AI Engine yang melapor (Phase 3). */
  run_id?: string | null
}

export type AgentStatusChangedEvent = EventEnvelope<'agent.status_changed', AgentStatusChangedPayload>
export type TaskStatusChangedEvent = EventEnvelope<'task.status_changed', TaskStatusChangedPayload>

/* ---------------------------------------------- jembatan Hermes (transisi) -- */

/**
 * Status agent Hermes → kontrak baru. THINKING, COMMUNICATING, dan ERROR tidak
 * punya padanan di Hermes, jadi tidak pernah dihasilkan dari sini.
 */
export const AGENT_STATUS_FROM_HERMES: Readonly<Record<HermesAgentStatus, AgentStatus>> = {
  idle: 'IDLE',
  working: 'WORKING',
  review: 'REVIEWING',
  blocked: 'BLOCKED',
  meeting: 'MEETING',
  done: 'COMPLETED',
}

/**
 * Status task Hermes → kontrak baru (tabel ADR-004). `archived` bukan status di
 * kontrak baru: hasilnya null, dan pemanggil mengisi `archived_at`.
 */
export const TASK_STATUS_FROM_HERMES: Readonly<Record<HermesTaskStatus, TaskStatus | null>> = {
  triage: 'PENDING',
  todo: 'PENDING',
  ready: 'QUEUED',
  scheduled: 'QUEUED',
  running: 'RUNNING',
  review: 'IN_REVIEW',
  blocked: 'BLOCKED',
  done: 'COMPLETED',
  archived: null,
}

export function fromHermesAgentStatus(status: HermesAgentStatus): AgentStatus {
  return AGENT_STATUS_FROM_HERMES[status]
}

export function fromHermesTaskStatus(status: HermesTaskStatus): TaskStatus | null {
  return TASK_STATUS_FROM_HERMES[status]
}
