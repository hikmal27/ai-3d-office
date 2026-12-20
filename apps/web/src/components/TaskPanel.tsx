'use client'

import { useEffect, useState } from 'react'
import { useOffice } from '@/lib/store'
import Collapsible from './Collapsible'
import { TASK_STATUS_LABEL } from './KanbanColumns'
import { backend } from '@/lib/backend/client'
import { toOfficeRuns, toOfficeTasks } from '@/lib/backend/adapt'
import { canTransitionTask, isTerminalTaskStatus, roleAtLeast } from '@/types/contracts'
import type { ApiApprovalRequest, ApiArtifact, ApiMessage } from '@/types/contracts'
import type { OfficeRun, OfficeTask } from '@/types/office'

const APPROVAL_LABEL: Record<ApiApprovalRequest['status'], string> = {
  PENDING: 'menunggu',
  APPROVED: 'disetujui',
  REJECTED: 'ditolak',
}

const RUN_LABEL: Record<OfficeRun['status'], string> = {
  RUNNING: 'berjalan',
  SUCCEEDED: 'berhasil',
  FAILED: 'gagal',
  CANCELLED: 'dibatalkan',
}

type Action = 'execute' | 'approve' | 'cancel'

/**
 * Task detail panel. Opened from a card on the 3D wall board or from the 2D board.
 *
 * Aksi hanya ditawarkan bila transisinya sah menurut kontrak (ADR-004); Go tetap
 * penegak aturannya, dan penolakan dari backend ditampilkan apa adanya.
 */
export default function TaskPanel() {
  const taskId = useOffice((s) => s.openTaskId)
  const openTask = useOffice((s) => s.openTask)
  const tasks = useOffice((s) => s.tasks)
  // Tombol yang akan ditolak backend (403) tidak ditawarkan; backend tetap penegaknya.
  const role = useOffice((s) => s.workspaceRole)
  const agents = useOffice((s) => s.agents)
  const load = useOffice((s) => s.load)

  const [runs, setRuns] = useState<OfficeRun[]>([])
  const [approvals, setApprovals] = useState<ApiApprovalRequest[]>([])
  const [artifacts, setArtifacts] = useState<ApiArtifact[]>([])
  const [messages, setMessages] = useState<ApiMessage[]>([])
  /** Isi artifact yang sudah dibuka, per id (dimuat saat diklik). */
  const [artifactText, setArtifactText] = useState<Record<string, string>>({})
  /** Task seperti yang dilaporkan `GET /tasks/{id}`; lebih segar dari snapshot. */
  const [detail, setDetail] = useState<OfficeTask | null>(null)
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<string | null>(null)

  const listed = tasks.find((t) => t.id === taskId)
  const task: OfficeTask | undefined = detail?.id === taskId ? detail : listed
  const agent = agents.find((a) => a.name === task?.assignee)
  const agentsById = new Map(agents.map((a) => [a.id, a]))

  async function readDetail(id: string) {
    const res = await backend.getTask(id)
    if (!res.ok || !res.data) {
      setErr(res.error || 'gagal memuat detail tugas')
      return
    }
    setErr(null)
    // Penanggung jawab ditampilkan dengan nama; id agent diselesaikan dari daftar agent di store.
    const [fresh] = toOfficeTasks([res.data.task], agents)
    setDetail(fresh ?? null)
    setRuns(toOfficeRuns(res.data.runs, agents))
    setApprovals(res.data.approval_requests ?? [])
    setArtifacts(res.data.artifacts ?? [])
    setMessages(res.data.messages ?? [])
  }

  const agentLabel = (agentId: string | null) => {
    const a = agentId ? agentsById.get(agentId) : undefined
    return a ? a.displayName : agentId ? 'agent lain' : 'sistem'
  }

  async function openArtifact(a: ApiArtifact) {
    if (artifactText[a.id] !== undefined) return
    const res = await backend.getArtifact(a.id)
    setArtifactText((m) => ({ ...m, [a.id]: res.ok && res.data ? res.data.artifact.content ?? '' : `Gagal memuat: ${res.error}` }))
  }

  async function decide(req: ApiApprovalRequest, decision: 'approved' | 'rejected') {
    if (!taskId) return
    setBusy(true)
    setNote(null)
    const res = await backend.decideApproval(req.id, decision)
    setNote(
      res.ok
        ? `Langkah ${req.step_key} ${decision === 'approved' ? 'disetujui' : 'ditolak'}.`
        : `Gagal: ${res.error || 'keputusan ditolak backend'}`,
    )
    await Promise.all([load(), readDetail(taskId)])
    setBusy(false)
  }

  async function retry() {
    if (!taskId) return
    setBusy(true)
    setNote(null)
    const res = await backend.retryTask(taskId)
    if (!res.ok || !res.data) {
      setNote(`Gagal: ${res.error || 'tidak bisa diulang'}`)
      setBusy(false)
      return
    }
    await load()
    setBusy(false)
    openTask(res.data.task.id)
  }

  useEffect(() => {
    if (!taskId) return
    let alive = true
    setDetail(null)
    setRuns([])
    setApprovals([])
    setArtifacts([])
    setMessages([])
    setArtifactText({})
    setNote(null)
    setLoading(true)
    readDetail(taskId).finally(() => alive && setLoading(false))
    return () => {
      alive = false
    }
    // readDetail membaca `agents` terbaru; memuat ulang hanya saat task berganti.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [taskId])

  // Snapshot berkala bisa memajukan status; detail yang kita pegang tidak boleh tertinggal.
  useEffect(() => {
    if (taskId && listed && detail && listed.updatedAt !== detail.updatedAt) void readDetail(taskId)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [listed?.updatedAt])

  if (!taskId) return null

  async function act(action: Action) {
    if (!taskId) return
    setBusy(true)
    setNote(null)
    const res =
      action === 'execute'
        ? await backend.executeTask(taskId)
        : action === 'approve'
          ? await backend.approveTask(taskId)
          : await backend.cancelTask(taskId)
    if (!res.ok) {
      setNote(`Gagal: ${res.error || 'aksi ditolak backend'}`)
    } else {
      const status = res.data?.task.status
      setNote(status ? `Status sekarang: ${TASK_STATUS_LABEL[status]}.` : 'Selesai.')
      await Promise.all([load(), readDetail(taskId)])
    }
    setBusy(false)
  }

  const canWrite = roleAtLeast(role, 'member')
  const canExecute = canWrite && !!task && task.status === 'PENDING'
  const canApprove =
    roleAtLeast(role, 'admin') && !!task && canTransitionTask(task.status, 'QUEUED') && task.status === 'AWAITING_APPROVAL'
  const canCancel = canWrite && !!task && canTransitionTask(task.status, 'CANCELLED')
  const canDecide = roleAtLeast(role, 'admin')
  const canRetry = canWrite && !!task && task.status === 'FAILED'
  const active = !!task && ['RUNNING', 'IN_REVIEW', 'BLOCKED'].includes(task.status)
  const pendingApprovals = approvals.filter((a) => a.status === 'PENDING')

  return (
    <aside className="vp-panel left-0">
      <header className="vp-panel-head">
        <h2>Detail tugas</h2>
        <button className="vp-x" onClick={() => openTask(null)} aria-label="Tutup">
          ×
        </button>
      </header>

      <div className="vp-pad flex flex-col gap-3">
        {loading && !task && <div className="vp-muted">memuat…</div>}
        {!loading && !task && <div className="vp-muted">Tugas {taskId} tidak ada di workspace ini.</div>}

        {task && (
          <>
            <div className="vp-kv">
              <span>judul</span>
              <b>{task.title}</b>
            </div>
            <div className="vp-kv">
              <span>status</span>
              <b>{TASK_STATUS_LABEL[task.status] ?? task.status}</b>
            </div>
            <div className="vp-kv">
              <span>penanggung</span>
              <b>{agent ? `${agent.displayName} (${agent.role})` : task.assignee || '—'}</b>
            </div>
            <div className="vp-kv">
              <span>prioritas</span>
              <b>{task.priority}</b>
            </div>
            {task.requiresApproval && (
              <div className="vp-kv">
                <span>persetujuan</span>
                <b>wajib sebelum dijalankan</b>
              </div>
            )}
            <div className="vp-kv">
              <span>diubah</span>
              <b>{new Date(task.updatedAt).toLocaleString('id-ID')}</b>
            </div>
            {task.retryOf && (
              <button className="vp-run text-left" onClick={() => openTask(task.retryOf!)} title="Buka tugas yang gagal">
                <span className="vp-muted">ulangan dari tugas yang gagal →</span>
              </button>
            )}
            {(task.attempts ?? 0) > 1 && (
              <div className="vp-kv">
                <span>percobaan</span>
                <b>{task.attempts}×</b>
              </div>
            )}
            <code className="vp-code-block">{task.id}</code>

            {active && (task.progressPercent !== undefined || task.progressMessage) && (
              <div className="flex flex-col gap-1" aria-label="Kemajuan">
                <div className="vp-progress" role="progressbar" aria-valuenow={task.progressPercent ?? 0} aria-valuemin={0} aria-valuemax={100}>
                  <div style={{ width: `${task.progressPercent ?? 0}%` }} />
                </div>
                <div className="vp-muted">
                  {task.progressPercent !== undefined ? `${task.progressPercent}% · ` : ''}
                  {task.progressMessage ?? ''}
                </div>
              </div>
            )}

            {!!approvals.length && (
              <>
                <div className="vp-sub">
                  PERSETUJUAN LANGKAH{pendingApprovals.length ? ` (${pendingApprovals.length} menunggu)` : ''}
                </div>
                <div className="flex flex-col gap-2">
                  {approvals.map((r) => (
                    <div key={r.id} className="vp-run">
                      <b className={r.status === 'PENDING' ? 'vp-warn' : ''}>{APPROVAL_LABEL[r.status]}</b>
                      <span className="vp-muted">
                        {' '}
                        · {r.step_key} · {agentLabel(r.agent_id)}
                      </span>
                      <div>{r.title}</div>
                      {r.note && <div className="vp-muted">catatan: {r.note}</div>}
                      {r.status === 'PENDING' && canDecide && (
                        <div className="mt-1 flex gap-2">
                          <button className="vp-btn" disabled={busy} onClick={() => decide(r, 'approved')}>
                            Setujui
                          </button>
                          <button className="vp-btn vp-btn-warn" disabled={busy} onClick={() => decide(r, 'rejected')}>
                            Tolak
                          </button>
                        </div>
                      )}
                    </div>
                  ))}
                </div>
                {!!pendingApprovals.length && !canDecide && (
                  <div className="vp-muted">Hanya admin workspace yang bisa memutuskan.</div>
                )}
                {!!pendingApprovals.length && (
                  <div className="vp-muted">Setelah semua langkah diputuskan, AI Engine melanjutkan tugas ini otomatis.</div>
                )}
              </>
            )}

            {!!task.parents.length && (
              <>
                <div className="vp-sub">PRASYARAT ({task.parents.length})</div>
                <div className="flex flex-col gap-1">
                  {task.parents.map((id) => {
                    const parent = tasks.find((t) => t.id === id)
                    const clear = parent?.status === 'COMPLETED'
                    return (
                      <button key={id} className="vp-run text-left" onClick={() => openTask(id)} title="Buka tugas ini">
                        <b className={clear ? '' : 'vp-warn'}>
                          {parent ? TASK_STATUS_LABEL[parent.status] : 'tidak ada di workspace'}
                        </b>
                        <span className="vp-muted"> · {parent?.title || id}</span>
                      </button>
                    )
                  })}
                </div>
                <div className="vp-muted">Tugas ini baru dijalankan worker setelah semua prasyarat selesai.</div>
              </>
            )}

            {!isTerminalTaskStatus(task.status) && (
              <>
                <div className="vp-sub">TINDAKAN</div>
                <div className="flex flex-wrap gap-2">
                  {canExecute && (
                    <button className="vp-btn" disabled={busy} onClick={() => act('execute')}>
                      {task.requiresApproval ? 'Ajukan untuk dijalankan' : 'Jalankan'}
                    </button>
                  )}
                  {canApprove && (
                    <button className="vp-btn" disabled={busy} onClick={() => act('approve')}>
                      Setujui
                    </button>
                  )}
                  {canCancel && (
                    <button className="vp-btn vp-btn-warn" disabled={busy} onClick={() => act('cancel')}>
                      Batalkan
                    </button>
                  )}
                </div>
                {busy && <div className="vp-muted">mengirim…</div>}
              </>
            )}
            {canRetry && (
              <>
                <div className="vp-sub">TINDAKAN</div>
                <div className="flex flex-wrap gap-2">
                  <button className="vp-btn" disabled={busy} onClick={retry}>
                    Ulangi
                  </button>
                </div>
                <div className="vp-muted">Membuat tugas baru dengan isi yang sama; tugas ini tetap tercatat gagal.</div>
              </>
            )}
            {note && <div className="vp-note">{note}</div>}

            {task.result && <Collapsible label="Hasil" text={task.result} defaultOpen />}
            {task.body && <Collapsible label="Uraian" text={task.body} />}

            {!!artifacts.length && (
              <>
                <div className="vp-sub">HASIL KERJA ({artifacts.length})</div>
                <div className="flex flex-col gap-1">
                  {artifacts.map((a) => (
                    <div key={a.id} onClickCapture={() => void openArtifact(a)}>
                      <Collapsible
                        label={`${a.name}${a.size_bytes ? ` · ${(a.size_bytes / 1024).toFixed(1)} KB` : ''}`}
                        text={artifactText[a.id] ?? 'memuat…'}
                      />
                    </div>
                  ))}
                </div>
              </>
            )}

            {!!messages.length && (
              <Collapsible label="Percakapan agent" count={messages.length}>
                <div className="flex flex-col gap-1">
                  {messages.map((m) => (
                    <div key={m.id} className="vp-msg">
                      <b>{m.sender_kind === 'agent' ? agentLabel(m.sender_agent_id) : m.sender_kind}</b>
                      <span className="vp-muted"> · {new Date(m.created_at).toLocaleTimeString('id-ID')}</span>
                      <div>{m.content}</div>
                    </div>
                  ))}
                </div>
              </Collapsible>
            )}

            <div className="vp-sub">RIWAYAT RUN ({runs.length})</div>
            {err && <div className="vp-err">{err}</div>}
            <div className="flex flex-col gap-2">
              {runs
                .slice()
                .reverse()
                .map((r) => (
                  <div key={r.id} className="vp-run">
                    <b>{RUN_LABEL[r.status]}</b>
                    <span className="vp-muted"> · {r.agent}</span>
                    {(r.attempt ?? 1) > 1 && <span className="vp-muted"> · percobaan {r.attempt}</span>}
                    <span className="vp-muted"> · {new Date(r.startedAt).toLocaleString('id-ID')}</span>
                    {r.summary && <div className="vp-muted">{r.summary}</div>}
                    {r.error && <div className="vp-err">{r.error}</div>}
                  </div>
                ))}
              {!loading && !runs.length && <div className="vp-muted">belum ada run</div>}
            </div>
          </>
        )}
      </div>
    </aside>
  )
}
