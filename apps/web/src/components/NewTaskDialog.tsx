'use client'

import { useState } from 'react'
import { useOffice } from '@/lib/store'
import { backend } from '@/lib/backend/client'

/**
 * Buat task baru di workspace aktif (`POST /api/v1/tasks`).
 *
 * Task dibuat berstatus PENDING; menjalankannya adalah langkah terpisah di panel
 * detail. Penugasan ke agent bersifat opsional: di Phase 3 Supervisor yang
 * mendelegasikan.
 */
export default function NewTaskDialog() {
  const open = useOffice((s) => s.newTaskOpen)
  const setOpen = useOffice((s) => s.setNewTaskOpen)
  const agents = useOffice((s) => s.agents)
  const workspaceId = useOffice((s) => s.workspaceId)
  const online = useOffice((s) => s.connection.state === 'online')
  const load = useOffice((s) => s.load)
  const openTask = useOffice((s) => s.openTask)

  const [title, setTitle] = useState('')
  const [assignee, setAssignee] = useState('')
  const [body, setBody] = useState('')
  const [priority, setPriority] = useState(0)
  const [requiresApproval, setRequiresApproval] = useState(false)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<string | null>(null)

  if (!open) return null

  async function submit() {
    if (!workspaceId) return
    setBusy(true)
    setNote(null)
    const res = await backend.createTask({
      workspace_id: workspaceId,
      title: title.trim(),
      description: body.trim() || null,
      priority,
      assignee_agent_id: agents.find((a) => a.name === assignee)?.id ?? null,
      requires_approval: requiresApproval,
    })
    setBusy(false)
    if (!res.ok || !res.data) {
      setNote(`Gagal: ${res.error || 'gagal membuat tugas'}`)
      return
    }
    const created = res.data.task
    setTitle('')
    setBody('')
    setRequiresApproval(false)
    await load()
    setOpen(false)
    openTask(created.id)
  }

  return (
    <div className="vp-modal-backdrop" onClick={() => setOpen(false)}>
      <div className="vp-modal" onClick={(e) => e.stopPropagation()}>
        <header className="vp-panel-head">
          <h2>Tugas baru</h2>
          <button className="vp-x" onClick={() => setOpen(false)} aria-label="Tutup">×</button>
        </header>
        <div className="vp-pad flex flex-col gap-3">
          {!online && <div className="vp-err">Backend tidak terhubung — tugas belum bisa dibuat.</div>}

          <label className="vp-sub">JUDUL</label>
          <input
            className="vp-input"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder="Riset kompetitor untuk peluncuran Q1"
            maxLength={200}
          />

          <label className="vp-sub">PENANGGUNG JAWAB</label>
          <select className="vp-input" value={assignee} onChange={(e) => setAssignee(e.target.value)}>
            <option value="">— belum ditugaskan —</option>
            {agents.map((a) => (
              <option key={a.id} value={a.name}>{a.displayName}</option>
            ))}
          </select>

          <label className="vp-sub">DETAIL (OPSIONAL)</label>
          <textarea
            className="vp-input"
            rows={4}
            value={body}
            onChange={(e) => setBody(e.target.value)}
            placeholder="Konteks, kriteria penerimaan"
          />

          <label className="vp-sub">PRIORITAS</label>
          <input
            className="vp-input"
            type="number"
            value={priority}
            onChange={(e) => setPriority(Number(e.target.value) || 0)}
          />

          <label className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={requiresApproval}
              onChange={(e) => setRequiresApproval(e.target.checked)}
            />
            <span>Butuh persetujuan sebelum dijalankan</span>
          </label>

          <button className="vp-btn" disabled={busy || !online || !title.trim()} onClick={submit}>
            {busy ? 'Mengirim…' : 'Buat tugas'}
          </button>
          {note && <div className="vp-note">{note}</div>}
        </div>
      </div>
    </div>
  )
}
