/**
 * Mock API AI 3D Office — pengganti sementara Go backend selama Phase 1.
 *
 * Mengikuti kontrak `/api/v1` (docs/API-V1.md, src/types/contracts.ts) supaya frontend
 * bisa dikembangkan sebelum Go ada. Di Phase 2 Go menggantikan server ini di alamat
 * yang sama (`API_URL`), tanpa perubahan di frontend.
 *
 * Ini BUKAN backend: data di memori, hilang saat proses berhenti, tanpa auth. Aturan
 * transisi task tetap ditegakkan lewat `canTransitionTask` yang sama dengan frontend,
 * jadi penolakan 409 di sini sama dengan yang akan dikirim Go.
 *
 * Pemakaian:
 *   npm run mock:api                       # data contoh, statis
 *   npm run mock:api -- --simulate         # task bergerak sendiri tiap beberapa detik
 *   npm run mock:api -- --empty            # workspace tanpa agent (uji empty state)
 *   npm run mock:api -- --port 8081
 *
 * `--simulate` adalah SIMULASI yang menggantikan AI Engine (Phase 3): ia memajukan task
 * QUEUED → RUNNING → IN_REVIEW → COMPLETED dan mengubah status agent mengikutinya.
 * PENDING dan AWAITING_APPROVAL tidak pernah dimajukan: keduanya menunggu manusia.
 */
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http'
import { randomUUID } from 'node:crypto'
import {
  AGENT_DIVISIONS,
  AGENT_ROLES,
  canTransitionTask,
  isTerminalTaskStatus,
  type AgentDivision,
  type AgentRole,
  type AgentStatus,
  type ApiAgent,
  type ApiAgentRun,
  type ApiAvatar,
  type ApiHealth,
  type ApiOffice,
  type ApiTask,
  type ApiWorkspace,
  type ModelRuntime,
  type OfficeSnapshot,
  type TaskStatus,
} from '../src/types/contracts'
import { DESKS, assignDesks, deskSeatWorld } from '../src/lib/office/layout'
import { dummyRoster } from '../src/lib/office/dummy-roster'

const MOCK_USER = { id: 'usr_mock', email: 'mock@localhost', display_name: 'Pengguna Mock' }

/* --------------------------------------------------------------- options -- */

const args = process.argv.slice(2)
const flag = (name: string) => args.includes(`--${name}`)
const opt = (name: string) => {
  const i = args.indexOf(`--${name}`)
  return i >= 0 ? args[i + 1] : undefined
}
const PORT = Number(opt('port') || process.env.MOCK_API_PORT || 8080)
const HOST = process.env.MOCK_API_HOST || '127.0.0.1'
const SIMULATE = flag('simulate') || process.env.MOCK_SIMULATE === '1'
const EMPTY = flag('empty')
const TICK_MS = Number(opt('tick') || process.env.MOCK_TICK_MS || 5000)

/* ----------------------------------------------------------------- state -- */

const now = () => new Date().toISOString()

class HttpError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message)
  }
}

type Db = {
  workspaces: ApiWorkspace[]
  offices: Map<string, ApiOffice>
  agents: ApiAgent[]
  tasks: ApiTask[]
  runs: ApiAgentRun[]
  avatars: Map<string, ApiAvatar[]>
  sequence: Map<string, number>
  /** Status sementara (COMPLETED, COMMUNICATING) yang menimpa status turunan sampai `until`. */
  transient: Map<string, { status: AgentStatus; peer: string | null; until: number }>
}

const db: Db = {
  workspaces: [],
  offices: new Map(),
  agents: [],
  tasks: [],
  runs: [],
  avatars: new Map(),
  sequence: new Map(),
  transient: new Map(),
}

function bump(workspaceId: string) {
  db.sequence.set(workspaceId, (db.sequence.get(workspaceId) ?? 0) + 1)
}

/* ------------------------------------------------------------------ seed -- */

/** Tujuh agent MVP, dipetakan ke divisi menurut ADR-005. */
const SEED_AGENTS: { key: string; display: string; role: AgentRole; division: AgentDivision; model: string; runtime: ModelRuntime }[] = [
  { key: 'supervisor', display: 'Supervisor', role: 'orchestrator', division: 'exec', model: 'gpt-6-luna', runtime: 'cloud' },
  { key: 'pm', display: 'Project Manager', role: 'manager', division: 'exec', model: 'gpt-6-luna', runtime: 'cloud' },
  { key: 'finance', display: 'Finance', role: 'finance', division: 'exec', model: 'llama3.1:8b', runtime: 'local' },
  { key: 'developer', display: 'Developer', role: 'backend', division: 'tech', model: 'gpt-6-luna', runtime: 'cloud' },
  { key: 'qa', display: 'QA', role: 'qa', division: 'tech', model: 'qwen2.5:14b', runtime: 'local' },
  { key: 'research', display: 'Research', role: 'researcher', division: 'tech', model: 'gpt-6-luna', runtime: 'cloud' },
  { key: 'marketing', display: 'Marketing', role: 'marketing', division: 'growth', model: 'llama3.1:8b', runtime: 'local' },
]

function seed() {
  const ws: ApiWorkspace = { id: 'ws_demo', name: 'Demo Workspace', slug: 'demo', created_at: now(), role: 'owner' }
  db.workspaces.push(ws)
  db.offices.set(ws.id, { workspace_id: ws.id, name: 'AI 3D Office' })
  db.sequence.set(ws.id, 0)

  if (!EMPTY) {
    for (const s of SEED_AGENTS) {
      db.agents.push({
        id: `agt_${s.key}`,
        workspace_id: ws.id,
        name: s.key,
        display_name: s.display,
        role: s.role,
        division: s.division,
        desk_index: null,
        status: 'IDLE',
        current_task_id: null,
        peer_agent_id: null,
        model: s.model,
        provider: s.runtime === 'local' ? 'ollama' : 'openai',
        runtime: s.runtime,
        created_at: now(),
        updated_at: now(),
      })
    }
    assignWorkspaceDesks(ws.id)

    const t = (
      key: string,
      title: string,
      status: TaskStatus,
      assignee: string | null,
      extra: Partial<ApiTask> = {},
    ): ApiTask => ({
      id: `tsk_${key}`,
      workspace_id: ws.id,
      title,
      description: null,
      status,
      priority: 0,
      assignee_agent_id: assignee ? `agt_${assignee}` : null,
      parent_task_ids: [],
      requires_approval: false,
      created_at: now(),
      updated_at: now(),
      completed_at: status === 'COMPLETED' ? now() : null,
      archived_at: null,
      result: status === 'COMPLETED' ? 'Hasil contoh dari mock API.' : null,
      ...extra,
    })
    db.tasks.push(
      t('sprint', 'Susun rencana sprint minggu ini', 'COMPLETED', 'pm', { description: 'Prioritas, estimasi, dan pembagian kerja.' }),
      t('research', 'Riset kompetitor untuk peluncuran Q1', 'RUNNING', 'research', { priority: 2 }),
      t('landing', 'Tulis copy landing page', 'IN_REVIEW', 'marketing', { priority: 1 }),
      t('payment', 'Integrasi gateway pembayaran', 'BLOCKED', 'developer', {
        priority: 2,
        parent_task_ids: ['tsk_research'],
        description: 'Menunggu hasil riset untuk memilih penyedia.',
      }),
      t('budget', 'Laporan anggaran Q1', 'AWAITING_APPROVAL', 'finance', { requires_approval: true }),
      t('audit', 'Audit keamanan dependency', 'PENDING', 'developer'),
      t('onboarding', 'Panduan onboarding agent', 'QUEUED', 'pm'),
      t('legacy', 'Migrasi data sistem lama', 'CANCELLED', null),
    )
    db.runs.push(
      run('tsk_sprint', 'agt_pm', 'SUCCEEDED', 'Rencana sprint 5 item disetujui.'),
      run('tsk_research', 'agt_research', 'RUNNING', null),
      run('tsk_landing', 'agt_marketing', 'SUCCEEDED', 'Draf copy v1 siap diperiksa.'),
    )
  }
  seedAvatars(ws.id)
  recomputeAgents(ws.id)
}

function run(taskId: string, agentId: string, status: ApiAgentRun['status'], summary: string | null): ApiAgentRun {
  return {
    id: `run_${randomUUID().slice(0, 8)}`,
    task_id: taskId,
    agent_id: agentId,
    status,
    summary,
    error: null,
    started_at: now(),
    finished_at: status === 'RUNNING' ? null : now(),
  }
}

/** Meja dibagi dengan kebijakan yang sama dengan scene (`assignDesks`), bukan ditebak. */
function assignWorkspaceDesks(workspaceId: string) {
  const members = db.agents.filter((a) => a.workspace_id === workspaceId)
  const desks = assignDesks(members.map((a) => ({ name: a.name, division: a.division, role: a.role, busy: false })))
  for (const a of members) a.desk_index = desks.get(a.name) ?? null
}

/** Slot `office_locations` (ADR-006): dummy di slot kosong, agent di mejanya. */
function seedAvatars(workspaceId: string) {
  const agents = db.agents.filter((a) => a.workspace_id === workspaceId)
  const rows: ApiAvatar[] = dummyRoster().map((d) => ({
    slot_id: d.avatarId,
    kind: 'dummy',
    agent_id: null,
    display_name: d.name,
    division: d.division,
    x: d.x,
    z: d.z,
    level: d.level,
    facing: d.facing,
    activity: d.activity,
    anchored: !!d.anchored,
    updated_at: now(),
  }))
  for (const a of agents) {
    if (a.desk_index == null) continue
    const desk = DESKS.find((d) => d.index === a.desk_index)!
    const slotId = `dummy:${desk.division}:${desk.index}`
    const seat = deskSeatWorld(desk)
    const row: ApiAvatar = {
      slot_id: slotId,
      kind: 'agent',
      agent_id: a.id,
      display_name: a.display_name,
      division: desk.division,
      x: seat.x,
      z: seat.z,
      level: desk.level,
      facing: seat.facing,
      activity: 'typing',
      anchored: false,
      updated_at: now(),
    }
    const i = rows.findIndex((r) => r.slot_id === slotId)
    if (i >= 0) rows[i] = row
    else rows.push(row)
  }
  db.avatars.set(workspaceId, rows)
}

/* ------------------------------------------------- task & agent rules -- */

/** Satu-satunya jalan mengubah status task; menolak transisi di luar ADR-004. */
function transition(task: ApiTask, to: TaskStatus) {
  if (!canTransitionTask(task.status, to)) {
    throw new HttpError(409, 'invalid_transition', `transisi ${task.status} → ${to} tidak diizinkan`)
  }
  task.status = to
  task.updated_at = now()
  if (to === 'COMPLETED') task.completed_at = task.updated_at
  if (isTerminalTaskStatus(to)) {
    for (const r of db.runs) {
      if (r.task_id === task.id && r.status === 'RUNNING') {
        r.status = to === 'COMPLETED' ? 'SUCCEEDED' : to === 'FAILED' ? 'FAILED' : 'CANCELLED'
        r.finished_at = task.updated_at
      }
    }
  }
  bump(task.workspace_id)
}

/**
 * Status agent diturunkan dari task, karena belum ada AI Engine yang melaporkannya
 * (Phase 3–4). Urutan: transient > REVIEWING (QA) > WORKING > BLOCKED > THINKING
 * (Supervisor saat ada antrean) > IDLE.
 */
function recomputeAgents(workspaceId: string) {
  const agents = db.agents.filter((a) => a.workspace_id === workspaceId)
  const tasks = db.tasks.filter((t) => t.workspace_id === workspaceId && !t.archived_at)
  const t0 = Date.now()
  let changed = false
  for (const a of agents) {
    const mine = tasks.filter((t) => t.assignee_agent_id === a.id)
    const running = mine.find((t) => t.status === 'RUNNING')
    const blocked = mine.find((t) => t.status === 'BLOCKED')
    const reviewing = a.role === 'qa' ? tasks.find((t) => t.status === 'IN_REVIEW') : undefined
    const queue = tasks.some((t) => t.status === 'PENDING' || t.status === 'QUEUED')
    let status: AgentStatus = 'IDLE'
    let task: string | null = null
    if (reviewing) [status, task] = ['REVIEWING', reviewing.id]
    else if (running) [status, task] = ['WORKING', running.id]
    else if (blocked) [status, task] = ['BLOCKED', blocked.id]
    else if (a.role === 'orchestrator' && queue) status = 'THINKING'
    let peer: string | null = null
    const tr = db.transient.get(a.id)
    if (tr && tr.until > t0) [status, peer] = [tr.status, tr.peer]
    else if (tr) db.transient.delete(a.id)
    if (a.status !== status || a.current_task_id !== task || a.peer_agent_id !== peer) {
      a.status = status
      a.current_task_id = task
      a.peer_agent_id = peer
      a.updated_at = now()
      changed = true
    }
  }
  if (changed) bump(workspaceId)
}

function health(workspaceId: string): ApiHealth {
  const tasks = db.tasks.filter((t) => t.workspace_id === workspaceId && !t.archived_at)
  const reasons: string[] = []
  const blocked = tasks.filter((t) => t.status === 'BLOCKED').length
  const failed = tasks.filter((t) => t.status === 'FAILED').length
  const waiting = tasks.filter((t) => t.status === 'AWAITING_APPROVAL').length
  if (failed) reasons.push(`${failed} tugas gagal`)
  if (blocked) reasons.push(`${blocked} tugas terhambat`)
  if (waiting) reasons.push(`${waiting} tugas menunggu persetujuan`)
  reasons.push('sumber data: mock API (bukan backend sungguhan)')
  return { level: failed ? 'bad' : blocked || waiting ? 'warn' : 'ok', reasons }
}

/* ------------------------------------------------------------- simulate -- */

const QUEUE_IDEAS = [
  'Ringkas umpan balik pengguna minggu ini',
  'Perbarui dokumentasi API internal',
  'Analisis biaya cloud bulan lalu',
  'Siapkan materi demo untuk klien',
  'Uji regresi alur checkout',
]

function simulateTick() {
  for (const ws of db.workspaces) {
    const tasks = db.tasks.filter((t) => t.workspace_id === ws.id && !t.archived_at)
    const qa = db.agents.find((a) => a.workspace_id === ws.id && a.role === 'qa')
    const pick =
      tasks.find((t) => t.status === 'IN_REVIEW') ??
      tasks.find((t) => t.status === 'RUNNING') ??
      tasks.find((t) => t.status === 'QUEUED') ??
      tasks.find((t) => t.status === 'BLOCKED' && t.parent_task_ids.every((p) => db.tasks.find((x) => x.id === p)?.status === 'COMPLETED'))
    if (!pick) {
      // Tidak ada yang bisa dimajukan tanpa manusia: masukkan satu pekerjaan baru ke antrean.
      const agents = db.agents.filter((a) => a.workspace_id === ws.id && a.role !== 'qa' && a.role !== 'orchestrator')
      if (!agents.length) continue
      const who = agents[Math.floor(Math.random() * agents.length)]
      const created = newTask(ws.id, QUEUE_IDEAS[Math.floor(Math.random() * QUEUE_IDEAS.length)], who.id)
      transition(created, 'QUEUED')
      log(`sim  + ${created.id} QUEUED → ${who.name}`)
      continue
    }
    const from = pick.status
    if (pick.status === 'QUEUED' || pick.status === 'BLOCKED') {
      transition(pick, 'RUNNING')
      db.runs.push(run(pick.id, pick.assignee_agent_id ?? 'agt_unknown', 'RUNNING', null))
    } else if (pick.status === 'RUNNING') {
      transition(pick, 'IN_REVIEW')
      const r = db.runs.find((x) => x.task_id === pick.id && x.status === 'RUNNING')
      if (r) Object.assign(r, { status: 'SUCCEEDED', summary: 'Hasil diserahkan ke QA.', finished_at: now() })
      // Serah terima ke QA: assignee berbicara dengan QA sebentar (COMMUNICATING, ADR-003).
      if (pick.assignee_agent_id && qa) {
        db.transient.set(pick.assignee_agent_id, { status: 'COMMUNICATING', peer: qa.id, until: Date.now() + TICK_MS * 1.5 })
      }
    } else if (pick.status === 'IN_REVIEW') {
      // QA kadang meminta revisi (IN_REVIEW → RUNNING), seperti alur roadmap.
      if (Math.random() < 0.25) {
        transition(pick, 'RUNNING')
        db.runs.push(run(pick.id, pick.assignee_agent_id ?? 'agt_unknown', 'RUNNING', 'Revisi diminta QA.'))
      } else {
        transition(pick, 'COMPLETED')
        if (pick.assignee_agent_id) {
          db.transient.set(pick.assignee_agent_id, { status: 'COMPLETED', peer: null, until: Date.now() + TICK_MS })
        }
      }
    }
    log(`sim  ${pick.id} ${from} → ${pick.status}`)
    recomputeAgents(ws.id)
  }
}

/* -------------------------------------------------------------- handlers -- */

function newTask(workspaceId: string, title: string, assignee: string | null, extra: Partial<ApiTask> = {}): ApiTask {
  const task: ApiTask = {
    id: `tsk_${randomUUID().slice(0, 8)}`,
    workspace_id: workspaceId,
    title,
    description: null,
    status: 'PENDING',
    priority: 0,
    assignee_agent_id: assignee,
    parent_task_ids: [],
    requires_approval: false,
    created_at: now(),
    updated_at: now(),
    completed_at: null,
    archived_at: null,
    result: null,
    ...extra,
  }
  db.tasks.push(task)
  bump(workspaceId)
  return task
}

function workspaceOr404(id: string | null | undefined): ApiWorkspace {
  if (!id) throw new HttpError(400, 'workspace_required', 'workspace_id wajib diisi')
  const ws = db.workspaces.find((w) => w.id === id)
  if (!ws) throw new HttpError(404, 'workspace_not_found', `workspace ${id} tidak ditemukan`)
  return ws
}

function taskOr404(id: string): ApiTask {
  const task = db.tasks.find((t) => t.id === id)
  if (!task) throw new HttpError(404, 'task_not_found', `tugas ${id} tidak ditemukan`)
  return task
}

function str(v: unknown, field: string, { max = 200, required = true } = {}): string | null {
  if (v == null || v === '') {
    if (required) throw new HttpError(400, 'validation_failed', `${field} wajib diisi`)
    return null
  }
  if (typeof v !== 'string') throw new HttpError(400, 'validation_failed', `${field} harus string`)
  const s = v.trim()
  if (required && !s) throw new HttpError(400, 'validation_failed', `${field} wajib diisi`)
  if (s.length > max) throw new HttpError(400, 'validation_failed', `${field} maksimal ${max} karakter`)
  return s
}

function snapshot(ws: ApiWorkspace): OfficeSnapshot {
  recomputeAgents(ws.id)
  return {
    workspace: ws,
    office: db.offices.get(ws.id)!,
    agents: db.agents.filter((a) => a.workspace_id === ws.id),
    tasks: db.tasks.filter((t) => t.workspace_id === ws.id),
    avatars: db.avatars.get(ws.id) ?? [],
    health: health(ws.id),
    last_sequence: db.sequence.get(ws.id) ?? 0,
    generated_at: now(),
  }
}

type Route = {
  method: string
  pattern: RegExp
  handle: (m: RegExpMatchArray, url: URL, body: Record<string, unknown>) => [number, unknown]
}

const routes: Route[] = [
  { method: 'GET', pattern: /^\/api\/v1\/health$/, handle: () => [200, { status: 'ok', mock: true }] },
  // Mock tidak punya sesi: semua permintaan dianggap dari satu pengguna mock (owner). Go API
  // yang sesungguhnya membalas 401 tanpa sesi, dan frontend lalu menampilkan login.
  { method: 'GET', pattern: /^\/api\/v1\/auth\/me$/, handle: () => [200, { user: MOCK_USER }] },
  { method: 'POST', pattern: /^\/api\/v1\/auth\/login$/, handle: () => [200, { user: MOCK_USER }] },
  { method: 'POST', pattern: /^\/api\/v1\/auth\/logout$/, handle: () => [200, { ok: true }] },
  { method: 'GET', pattern: /^\/api\/v1\/workspaces$/, handle: () => [200, { workspaces: db.workspaces }] },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/workspaces\/([^/]+)\/agents$/,
    handle: (m) => {
      const ws = workspaceOr404(decodeURIComponent(m[1]))
      recomputeAgents(ws.id)
      return [200, { agents: db.agents.filter((a) => a.workspace_id === ws.id) }]
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/workspaces\/([^/]+)\/tasks$/,
    handle: (m) => {
      const ws = workspaceOr404(decodeURIComponent(m[1]))
      return [200, { tasks: db.tasks.filter((t) => t.workspace_id === ws.id) }]
    },
  },
  {
    method: 'POST',
    pattern: /^\/api\/v1\/agents$/,
    handle: (_m, _u, b) => {
      const ws = workspaceOr404(b.workspace_id as string)
      const name = str(b.name, 'name', { max: 40 })!
      if (!/^[a-z0-9][a-z0-9-]*$/.test(name)) throw new HttpError(400, 'validation_failed', 'name hanya huruf kecil, angka, dan -')
      if (db.agents.some((a) => a.workspace_id === ws.id && a.name === name)) {
        throw new HttpError(409, 'agent_exists', `agent ${name} sudah ada`)
      }
      const role = b.role as AgentRole
      const division = b.division as AgentDivision
      if (!AGENT_ROLES.includes(role)) throw new HttpError(400, 'validation_failed', 'role tidak dikenal')
      if (!AGENT_DIVISIONS.includes(division)) throw new HttpError(400, 'validation_failed', 'division tidak dikenal')
      const agent: ApiAgent = {
        id: `agt_${randomUUID().slice(0, 8)}`,
        workspace_id: ws.id,
        name,
        display_name: str(b.display_name, 'display_name', { max: 60, required: false }) ?? name,
        role,
        division,
        desk_index: null,
        status: 'IDLE',
        current_task_id: null,
        peer_agent_id: null,
        model: str(b.model, 'model', { max: 100, required: false }),
        provider: str(b.provider, 'provider', { max: 60, required: false }),
        runtime: b.runtime === 'local' || b.runtime === 'cloud' ? b.runtime : null,
        created_at: now(),
        updated_at: now(),
      }
      db.agents.push(agent)
      assignWorkspaceDesks(ws.id)
      seedAvatarsKeepingPositions(ws.id)
      bump(ws.id)
      return [201, { agent }]
    },
  },
  {
    method: 'PUT',
    pattern: /^\/api\/v1\/agents\/([^/]+)$/,
    handle: (m, _u, b) => {
      const agent = db.agents.find((a) => a.id === decodeURIComponent(m[1]))
      if (!agent) throw new HttpError(404, 'agent_not_found', 'agent tidak ditemukan')
      if ('display_name' in b) agent.display_name = str(b.display_name, 'display_name', { max: 60 })!
      if ('model' in b) agent.model = str(b.model, 'model', { max: 100, required: false })
      if ('provider' in b) agent.provider = str(b.provider, 'provider', { max: 60, required: false })
      if ('runtime' in b) agent.runtime = b.runtime === 'local' || b.runtime === 'cloud' ? b.runtime : null
      agent.updated_at = now()
      bump(agent.workspace_id)
      return [200, { agent }]
    },
  },
  {
    method: 'POST',
    pattern: /^\/api\/v1\/tasks$/,
    handle: (_m, _u, b) => {
      const ws = workspaceOr404(b.workspace_id as string)
      const title = str(b.title, 'title')!
      const assignee = (b.assignee_agent_id as string | null | undefined) ?? null
      if (assignee && !db.agents.some((a) => a.id === assignee && a.workspace_id === ws.id)) {
        throw new HttpError(400, 'validation_failed', 'assignee_agent_id bukan agent di workspace ini')
      }
      const parents = Array.isArray(b.parent_task_ids) ? (b.parent_task_ids as string[]) : []
      for (const p of parents) if (!db.tasks.some((t) => t.id === p && t.workspace_id === ws.id)) {
        throw new HttpError(400, 'validation_failed', `prasyarat ${p} tidak ditemukan`)
      }
      const task = newTask(ws.id, title, assignee, {
        description: str(b.description, 'description', { max: 5000, required: false }),
        priority: Number.isFinite(b.priority) ? Number(b.priority) : 0,
        requires_approval: b.requires_approval === true,
        parent_task_ids: parents,
      })
      recomputeAgents(ws.id)
      return [201, { task }]
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/tasks\/([^/]+)$/,
    handle: (m) => {
      const task = taskOr404(decodeURIComponent(m[1]))
      return [200, { task, runs: db.runs.filter((r) => r.task_id === task.id), approval_requests: [], artifacts: [], messages: [] }]
    },
  },
  {
    method: 'POST',
    pattern: /^\/api\/v1\/tasks\/([^/]+)\/retry$/,
    handle: (m) => {
      const old = taskOr404(decodeURIComponent(m[1]))
      if (old.status !== 'FAILED') {
        throw new HttpError(409, 'invalid_transition', `hanya tugas FAILED yang bisa diulang (sekarang ${old.status})`)
      }
      const task = newTask(old.workspace_id, old.title, old.assignee_agent_id, {
        description: old.description,
        priority: old.priority,
        requires_approval: old.requires_approval,
        parent_task_ids: [...old.parent_task_ids],
        retry_of_task_id: old.id,
      })
      transition(task, task.requires_approval ? 'AWAITING_APPROVAL' : 'QUEUED')
      recomputeAgents(task.workspace_id)
      return [201, { task }]
    },
  },
  {
    // Mock tidak punya AI Engine: tidak ada persetujuan langkah maupun artifact.
    method: 'POST',
    pattern: /^\/api\/v1\/approval-requests\/([^/]+)\/decide$/,
    handle: () => {
      throw new HttpError(404, 'approval_not_found', 'mock API tidak punya persetujuan langkah')
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/artifacts\/([^/]+)$/,
    handle: () => {
      throw new HttpError(404, 'artifact_not_found', 'mock API tidak punya artifact')
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/workspaces\/([^/]+)\/events$/,
    handle: (m) => {
      workspaceOr404(decodeURIComponent(m[1]))
      return [200, { events: [], last_sequence: 0 }]
    },
  },
  {
    method: 'POST',
    pattern: /^\/api\/v1\/tasks\/([^/]+)\/(execute|approve|cancel)$/,
    handle: (m) => {
      const task = taskOr404(decodeURIComponent(m[1]))
      const action = m[2]
      if (action === 'execute') {
        if (task.status !== 'PENDING') {
          throw new HttpError(409, 'invalid_transition', `hanya tugas PENDING yang bisa dijalankan (sekarang ${task.status})`)
        }
        transition(task, task.requires_approval ? 'AWAITING_APPROVAL' : 'QUEUED')
      } else if (action === 'approve') {
        if (task.status !== 'AWAITING_APPROVAL') {
          throw new HttpError(409, 'invalid_transition', `tugas tidak sedang menunggu persetujuan (sekarang ${task.status})`)
        }
        transition(task, 'QUEUED')
      } else {
        transition(task, 'CANCELLED')
      }
      recomputeAgents(task.workspace_id)
      return [200, { task }]
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/office$/,
    handle: (_m, url) => [200, db.offices.get(workspaceOr404(url.searchParams.get('workspace_id')).id)],
  },
  {
    method: 'PUT',
    pattern: /^\/api\/v1\/office$/,
    handle: (_m, url, b) => {
      const ws = workspaceOr404(url.searchParams.get('workspace_id'))
      const office = db.offices.get(ws.id)!
      office.name = str(b.name, 'name', { max: 60 })!
      bump(ws.id)
      return [200, office]
    },
  },
  {
    method: 'PUT',
    pattern: /^\/api\/v1\/office\/avatars$/,
    handle: (_m, url, b) => {
      const ws = workspaceOr404(url.searchParams.get('workspace_id'))
      const rows = db.avatars.get(ws.id) ?? []
      const list = Array.isArray(b.avatars) ? (b.avatars as Record<string, unknown>[]) : []
      let saved = 0
      for (const p of list) {
        // Slot yang tidak dikenal (avatar sintetis `agent:<nama>`) diabaikan, bukan dibuat.
        const row = rows.find((r) => r.slot_id === p.slot_id)
        if (!row || row.anchored) continue
        if (![p.x, p.z, p.level, p.facing].every((n) => typeof n === 'number' && Number.isFinite(n))) continue
        Object.assign(row, {
          x: p.x,
          z: p.z,
          level: p.level,
          facing: p.facing,
          activity: typeof p.activity === 'string' ? p.activity.slice(0, 40) : row.activity,
          updated_at: now(),
        })
        saved++
      }
      // Posisi wander bukan perubahan domain: tidak menaikkan sequence.
      return [200, { saved }]
    },
  },
  {
    method: 'GET',
    pattern: /^\/api\/v1\/office\/snapshot$/,
    handle: (_m, url) => [200, snapshot(workspaceOr404(url.searchParams.get('workspace_id')))],
  },
]

/** Agent baru mendapat slot; posisi avatar lain yang sudah tersimpan dipertahankan. */
function seedAvatarsKeepingPositions(workspaceId: string) {
  const old = new Map((db.avatars.get(workspaceId) ?? []).map((r) => [r.slot_id, r]))
  seedAvatars(workspaceId)
  for (const row of db.avatars.get(workspaceId) ?? []) {
    const prev = old.get(row.slot_id)
    if (prev && prev.kind === row.kind && prev.agent_id === row.agent_id) Object.assign(row, prev)
  }
}

/* ---------------------------------------------------------------- server -- */

function log(line: string) {
  console.log(`${new Date().toISOString().slice(11, 19)}  ${line}`)
}

async function readBody(req: IncomingMessage): Promise<Record<string, unknown>> {
  const chunks: Buffer[] = []
  let size = 0
  for await (const c of req) {
    size += (c as Buffer).length
    if (size > 1_000_000) throw new HttpError(413, 'payload_too_large', 'body maksimal 1 MB')
    chunks.push(c as Buffer)
  }
  const text = Buffer.concat(chunks).toString('utf8').trim()
  if (!text) return {}
  try {
    const parsed = JSON.parse(text)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error()
    return parsed as Record<string, unknown>
  } catch {
    throw new HttpError(400, 'invalid_json', 'body harus objek JSON')
  }
}

function send(res: ServerResponse, status: number, body: unknown) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
  res.end(JSON.stringify(body))
}

const server = createServer(async (req, res) => {
  const url = new URL(req.url || '/', `http://${req.headers.host || 'localhost'}`)
  const method = req.method || 'GET'
  let status = 500
  try {
    const route = routes.find((r) => r.method === method && r.pattern.test(url.pathname))
    if (!route) {
      const known = routes.some((r) => r.pattern.test(url.pathname))
      throw known
        ? new HttpError(405, 'method_not_allowed', `${method} tidak didukung di ${url.pathname}`)
        : new HttpError(404, 'not_found', `${url.pathname} tidak ada`)
    }
    const body = method === 'GET' ? {} : await readBody(req)
    const [code, payload] = route.handle(url.pathname.match(route.pattern)!, url, body)
    status = code
    send(res, code, payload)
  } catch (e) {
    const err = e instanceof HttpError ? e : new HttpError(500, 'internal', (e as Error).message)
    status = err.status
    send(res, err.status, { error: { code: err.code, message: err.message } })
  } finally {
    if (!(method === 'GET' && url.pathname.endsWith('/snapshot'))) log(`${method} ${url.pathname}${url.search} → ${status}`)
  }
})

seed()
server.listen(PORT, HOST, () => {
  log(`mock API di http://${HOST}:${PORT}/api/v1  (${EMPTY ? 'workspace kosong' : `${db.agents.length} agent, ${db.tasks.length} tugas`}${SIMULATE ? `, simulasi tiap ${TICK_MS} ms` : ''})`)
  log('BUKAN backend sungguhan: data di memori, tanpa auth. Go menggantikannya di Phase 2.')
})
if (SIMULATE) {
  setInterval(() => {
    // Satu tick yang gagal tidak boleh mematikan server: catat lalu lanjut di tick berikutnya.
    try {
      simulateTick()
    } catch (e) {
      log(`sim  GAGAL: ${(e as Error).message}`)
    }
  }, TICK_MS).unref()
}

for (const sig of ['SIGINT', 'SIGTERM'] as const) {
  process.on(sig, () => {
    server.close()
    process.exit(0)
  })
}
