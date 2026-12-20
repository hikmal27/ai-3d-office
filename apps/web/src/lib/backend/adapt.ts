/**
 * Kontrak kabel (`/api/v1`, snake_case, relasi berupa id) → model tampilan kantor.
 *
 * Satu-satunya jembatan antara sumber data dan komponen visual (roadmap Phase 1:
 * "pisahkan komponen visual dari sumber data"). Murni dan tanpa I/O, supaya bisa
 * diuji di selftest tanpa server.
 */
import type {
  ApiAgent,
  ApiAgentRun,
  ApiAvatar,
  ApiTask,
  AvatarPositionInput,
  OfficeSnapshot,
} from '@/types/contracts'
import type { OfficeAgent, OfficeRun, OfficeTask } from '@/types/office'
import type { AvatarState } from '@/lib/office/types'

/** Cukup id dan nama untuk menyelesaikan relasi; `ApiAgent` dan `OfficeAgent` sama-sama memenuhinya. */
type AgentRef = { id: string; name: string }

export function toOfficeAgents(agents: ApiAgent[]): OfficeAgent[] {
  const nameById = new Map(agents.map((a) => [a.id, a.name]))
  return agents.map((a) => ({
    id: a.id,
    name: a.name,
    displayName: a.display_name,
    role: a.role,
    division: a.division,
    deskIndex: a.desk_index,
    status: a.status,
    currentTaskId: a.current_task_id,
    // Peer hanya bermakna saat COMMUNICATING; status lain mengabaikan sisa data lama.
    peer: a.status === 'COMMUNICATING' && a.peer_agent_id ? nameById.get(a.peer_agent_id) ?? null : null,
    model: a.model,
    provider: a.provider,
    runtime: a.runtime,
  }))
}

export function toOfficeTasks(tasks: ApiTask[], agents: AgentRef[]): OfficeTask[] {
  const nameById = new Map(agents.map((a) => [a.id, a.name]))
  return tasks.map((t) => ({
    id: t.id,
    title: t.title,
    status: t.status,
    // Agent yang tidak (lagi) ada di workspace ditampilkan sebagai tanpa penanggung jawab,
    // bukan sebagai id mentah yang tidak cocok dengan avatar mana pun.
    assignee: t.assignee_agent_id ? nameById.get(t.assignee_agent_id) ?? null : null,
    priority: t.priority,
    body: t.description ?? undefined,
    parents: t.parent_task_ids,
    requiresApproval: t.requires_approval,
    createdAt: t.created_at,
    updatedAt: t.updated_at,
    completedAt: t.completed_at,
    archivedAt: t.archived_at,
    result: t.result ?? undefined,
    progressPercent: t.progress_percent ?? undefined,
    progressMessage: t.progress_message ?? undefined,
    attempts: t.attempts,
    retryOf: t.retry_of_task_id ?? undefined,
  }))
}

/**
 * Baris `office_locations` → `AvatarState` yang dipakai scene.
 *
 * Scene mencocokkan avatar dengan agent lewat NAMA, jadi slot berisi agent memakai
 * nama agent itu. Slot yang menunjuk agent yang tidak ada di daftar agent kembali
 * diperlakukan sebagai dummy, supaya tidak ada badan "agent" tanpa data.
 */
export function toAvatarStates(avatars: ApiAvatar[], agents: AgentRef[]): AvatarState[] {
  const nameById = new Map(agents.map((a) => [a.id, a.name]))
  return avatars.map((v) => {
    const agentName = v.kind === 'agent' && v.agent_id ? nameById.get(v.agent_id) : undefined
    const kind = agentName ? 'agent' : 'dummy'
    return {
      avatarId: v.slot_id,
      name: agentName ?? v.display_name,
      division: v.division,
      kind,
      x: v.x,
      z: v.z,
      level: v.level,
      activity: v.activity,
      facing: v.facing,
      spawned: kind === 'agent',
      anchored: v.anchored,
      updatedAt: v.updated_at,
    }
  })
}

/**
 * Posisi dari scene → body `PUT /api/v1/office/avatars`.
 *
 * Avatar yang disintesis scene untuk agent tanpa slot (`agent:<nama>`) tidak punya
 * baris di backend; backend mengabaikan slot yang tidak dikenalnya.
 */
export function toAvatarPositions(list: AvatarState[]): AvatarPositionInput[] {
  return list.map((a) => ({
    slot_id: a.avatarId,
    x: a.x,
    z: a.z,
    level: a.level,
    facing: a.facing,
    activity: a.activity,
  }))
}

export function toOfficeRuns(runs: ApiAgentRun[], agents: AgentRef[]): OfficeRun[] {
  const nameById = new Map(agents.map((a) => [a.id, a.name]))
  return runs.map((r) => ({
    id: r.id,
    agent: nameById.get(r.agent_id) ?? r.agent_id,
    status: r.status,
    summary: r.summary,
    error: r.error,
    startedAt: r.started_at,
    finishedAt: r.finished_at,
    attempt: r.attempt,
  }))
}

/** Seluruh snapshot → potongan state store. */
export function fromSnapshot(s: OfficeSnapshot) {
  return {
    workspaceId: s.workspace.id,
    workspaceName: s.workspace.name,
    workspaceRole: s.workspace.role ?? null,
    officeName: s.office.name,
    agents: toOfficeAgents(s.agents),
    tasks: toOfficeTasks(s.tasks, s.agents),
    avatars: toAvatarStates(s.avatars, s.agents),
    health: s.health,
    lastSequence: s.last_sequence,
  }
}
