'use client'

import { useEffect, useState } from 'react'
import { useOffice } from '@/lib/store'
import Collapsible from './Collapsible'
import { TASK_STATUS_LABEL } from './KanbanColumns'
import { backend } from '@/lib/backend/client'
import { toOfficeRuns, toOfficeTasks } from '@/lib/backend/adapt'
import { canTransitionTask, isTerminalTaskStatus, roleAtLeast } from '@/types/contracts'
import type { OfficeRun, OfficeTask } from '@/types/office'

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
  /** Task seperti yang dilaporkan `GET /tasks/{id}`; lebih segar dari snapshot. */
  const [detail, setDetail] = useState<OfficeTask | null>(null)
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<string | null>(null)

  const listed = tasks.find((t) => t.id === taskId)
  const task: OfficeTask | undefined = detail?.id === taskId ? detail : listed
  const agent = agents.find((a) => a.name === task?.assignee)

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
  }

  useEffect(() => {
    if (!taskId) return
    let alive = true
    setDetail(null)
    setRuns([])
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
            <code className="vp-code-block">{task.id}</code>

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
            {note && <div className="vp-note">{note}</div>}

            {task.result && <Collapsible label="Hasil" text={task.result} defaultOpen />}
            {task.body && <Collapsible label="Uraian" text={task.body} />}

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
