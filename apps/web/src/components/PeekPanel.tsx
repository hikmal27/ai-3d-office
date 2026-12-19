'use client'

import { useEffect, useState } from 'react'
import { useOffice } from '@/lib/store'
import Collapsible from './Collapsible'
import { TASK_STATUS_LABEL } from './KanbanColumns'
import { backend } from '@/lib/backend/client'
import { toOfficeRuns } from '@/lib/backend/adapt'
import { canTransitionTask, roleAtLeast } from '@/types/contracts'
import type { OfficeAgent, OfficeRun, OfficeTask } from '@/types/office'

/**
 * "Intip layar": siapa yang duduk di meja ini, apa yang sedang ia kerjakan, run
 * terakhirnya, dan tombol hentikan. Mengarahkan worker (steer) belum ada di kontrak
 * v1; datang bersama AI Engine (Phase 3–4).
 */
export default function PeekPanel() {
  const desk = useOffice((s) => s.peekDesk)
  const setPeek = useOffice((s) => s.setPeek)
  const agents = useOffice((s) => s.agents)
  const tasks = useOffice((s) => s.tasks)
  const load = useOffice((s) => s.load)
  const canWrite = roleAtLeast(useOffice((s) => s.workspaceRole), 'member')

  const [runs, setRuns] = useState<OfficeRun[]>([])
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<string | null>(null)

  const agent: OfficeAgent | undefined = agents.find((a) => a.deskIndex === desk)
  const task: OfficeTask | undefined = tasks.find((t) => t.id === agent?.currentTaskId)

  useEffect(() => {
    setNote(null)
    if (!task) {
      setRuns([])
      return
    }
    let alive = true
    const pull = async () => {
      // Polls every 5 s: a dropped packet must leave the last known runs on screen
      // rather than clearing them or flashing an error.
      const res = await backend.getTask(task.id)
      if (!alive || !res.ok || !res.data) return
      setRuns(toOfficeRuns(res.data.runs, useOffice.getState().agents))
    }
    void pull()
    const id = setInterval(pull, 5000)
    return () => {
      alive = false
      clearInterval(id)
    }
  }, [task?.id])

  if (desk == null) return null

  async function cancel() {
    if (!task) return
    setBusy(true)
    setNote(null)
    const res = await backend.cancelTask(task.id, 'dihentikan dari meja')
    setNote(res.ok ? 'Tugas dibatalkan.' : `Gagal: ${res.error || 'ditolak backend'}`)
    if (res.ok) void load()
    setBusy(false)
  }

  return (
    <aside className="vp-panel right-0">
      <header className="vp-panel-head">
        <h2>Meja {desk + 1} · {agent?.displayName || 'kosong'}</h2>
        <button className="vp-x" onClick={() => setPeek(null)} aria-label="Tutup">×</button>
      </header>

      {!agent && <div className="vp-pad vp-muted">Tidak ada agent di meja ini.</div>}

      {agent && (
        <div className="vp-pad flex flex-col gap-3">
          <div className="vp-kv">
            <span>status</span><b>{agent.status}</b>
          </div>
          {agent.peer && (
            <div className="vp-kv">
              <span>bicara dengan</span><b>{agent.peer}</b>
            </div>
          )}
          <div className="vp-kv">
            <span>model</span><b>{agent.model ? `${agent.model}${agent.runtime ? ` · ${agent.runtime}` : ''}` : '—'}</b>
          </div>
          <div className="vp-kv">
            <span>tugas</span><b>{task?.title || '— tidak ada tugas aktif —'}</b>
          </div>
          {task && (
            <div className="vp-kv">
              <span>status tugas</span><b>{TASK_STATUS_LABEL[task.status]}</b>
            </div>
          )}
          {task && <code className="vp-code-block">{task.id}</code>}

          {task && (
            <>
              <Collapsible label="Riwayat run" count={runs.length} defaultOpen empty="belum ada run">
                <div className="flex flex-col gap-1">
                  {runs.slice(-4).reverse().map((r) => (
                    <div key={r.id} className="vp-run">
                      <b>{r.status}</b>
                      {r.summary ? <div className="vp-muted">{r.summary}</div> : null}
                      {r.error ? <div className="vp-err">{r.error}</div> : null}
                    </div>
                  ))}
                </div>
              </Collapsible>

              {canWrite && canTransitionTask(task.status, 'CANCELLED') && (
                <>
                  <div className="vp-sub">HENTIKAN</div>
                  <div className="flex gap-2">
                    <button className="vp-btn vp-btn-warn" disabled={busy} onClick={() => void cancel()}>
                      {busy ? '…' : 'Batalkan tugas'}
                    </button>
                  </div>
                </>
              )}
              {note && <div className="vp-note">{note}</div>}
            </>
          )}
        </div>
      )}
    </aside>
  )
}
