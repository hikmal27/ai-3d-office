'use client'

import { useState } from 'react'
import { useOffice } from '@/lib/store'
import type { TaskStatus } from '@/types/contracts'
import type { OfficeTask } from '@/types/office'

/**
 * SATU-SATUNYA perender kolom kanban: view "Kanban" dan papan dinding 3D (KanbanModal)
 * memakai ini. Dulu tiap tempat punya salinan sendiri, dan salinan modal diam-diam
 * kehilangan kolom TERHAMBAT — task yang diblokir tidak terlihat di sana. Yang boleh
 * beda antar tempat hanya bingkainya (lewat props), bukan isi kolom/kartunya.
 *
 * Kolom mengikuti status kontrak (ADR-004). TERHAMBAT dan BUTUH PERSETUJUAN sengaja
 * berdiri sendiri: keduanya menunggu tindakan manusia dan tidak boleh tenggelam di
 * kolom lain. Task yang diarsipkan (`archivedAt`) tidak ditampilkan.
 */
export const KANBAN_COLUMNS: { label: string; statuses: TaskStatus[] }[] = [
  { label: 'ANTREAN', statuses: ['PENDING', 'QUEUED'] },
  { label: 'BUTUH PERSETUJUAN', statuses: ['AWAITING_APPROVAL'] },
  { label: 'DIKERJAKAN', statuses: ['RUNNING'] },
  { label: 'REVIEW', statuses: ['IN_REVIEW'] },
  { label: 'TERHAMBAT', statuses: ['BLOCKED'] },
  { label: 'SELESAI', statuses: ['COMPLETED'] },
  { label: 'GAGAL / BATAL', statuses: ['FAILED', 'CANCELLED'] },
]
const KNOWN: readonly string[] = KANBAN_COLUMNS.flatMap((column) => column.statuses)

/** Label status untuk kartu dan panel detail. */
export const TASK_STATUS_LABEL: Record<TaskStatus, string> = {
  PENDING: 'Belum dijalankan',
  AWAITING_APPROVAL: 'Menunggu persetujuan',
  QUEUED: 'Dalam antrean',
  RUNNING: 'Sedang dikerjakan',
  IN_REVIEW: 'Diperiksa QA',
  BLOCKED: 'Terhambat',
  COMPLETED: 'Selesai',
  FAILED: 'Gagal',
  CANCELLED: 'Dibatalkan',
}

export default function KanbanColumns({
  search = false,
  closeAfterOpen,
}: {
  /** Kotak cari judul/assignee di atas kolom. */
  search?: boolean
  /**
   * Dipanggil setelah `openTask`. Wadah yang menutupi panel detail (modal, panel layar
   * penuh) harus menutup diri, kalau tidak klik kartu terlihat seperti tidak terjadi apa-apa.
   */
  closeAfterOpen?: () => void
}) {
  const tasks = useOffice((s) => s.tasks)
  const openTask = useOffice((s) => s.openTask)
  const [q, setQ] = useState('')

  const active = tasks.filter((t) => !t.archivedAt)
  const needle = search ? q.trim().toLowerCase() : ''
  const shown = needle
    ? active.filter((t) => t.title.toLowerCase().includes(needle) || (t.assignee ?? '').toLowerCase().includes(needle))
    : active
  const columns: { label: string; statuses: readonly string[]; items: OfficeTask[] }[] = [
    ...KANBAN_COLUMNS.map((column) => ({ ...column, items: shown.filter((task) => column.statuses.includes(task.status)) })),
    // Jaring pengaman: status di luar kontrak tidak boleh hilang diam-diam.
    { label: 'STATUS LAIN', statuses: [], items: shown.filter((task) => !KNOWN.includes(task.status)) },
  ].filter((column) => column.label !== 'STATUS LAIN' || column.items.length > 0)

  return (
    <>
      {search && <KanbanToolbar q={q} setQ={setQ} />}
      <div className="vp-k2d-grid grid min-w-[1050px] grid-cols-7 gap-3">
        {columns.map((column) => (
          <section key={column.label} className="vp-col">
            <header className="vp-col-head">
              <span>{column.label}</span>
              <span className="vp-count">{column.items.length}</span>
            </header>
            <div className="flex flex-col gap-2">
              {column.items.map((task) => (
                <article
                  key={task.id}
                  className="vp-card"
                  data-status={task.status}
                  onClick={() => {
                    openTask(task.id)
                    closeAfterOpen?.()
                  }}
                >
                  <div className="vp-card-title">{task.title}</div>
                  <div className="vp-card-meta">
                    <span className="vp-chip">{task.assignee || 'belum ditugaskan'}</span>
                    {column.statuses.length > 1 || column.label === 'STATUS LAIN' ? (
                      <span className="vp-chip">{TASK_STATUS_LABEL[task.status as TaskStatus] ?? task.status}</span>
                    ) : null}
                    {task.requiresApproval && task.status === 'PENDING' && (
                      <span className="vp-chip vp-chip-warn">perlu persetujuan</span>
                    )}
                  </div>
                </article>
              ))}
              {!column.items.length && <div className="vp-empty">kosong</div>}
            </div>
          </section>
        ))}
      </div>
    </>
  )
}

function KanbanToolbar({ q, setQ }: { q: string; setQ: (q: string) => void }) {
  return (
    // sticky-left: di HP grid digeser ke samping, kotak cari tetap di layar.
    <div className="vp-kanban-tools">
      <input
        className="vp-kanban-search"
        value={q}
        onChange={(e) => setQ(e.target.value)}
        placeholder="cari judul / penanggung jawab…"
      />
    </div>
  )
}
