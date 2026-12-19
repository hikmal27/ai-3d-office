'use client'

import { useEffect, useRef, useState } from 'react'
import dynamic from 'next/dynamic'
import Kanban2D from './Kanban2D'
import SpriteOffice from './SpriteOffice'
import PeekPanel from './PeekPanel'
import TaskPanel from './TaskPanel'
import NewTaskDialog from './NewTaskDialog'
import KanbanModal from './KanbanModal'
import OfficeNameDialog from './OfficeNameDialog'
import LoginCard from './LoginCard'
import { TASK_STATUS_LABEL } from './KanbanColumns'
import { retryNow, startPolling, useOffice } from '@/lib/store'
import type { OfficeScene } from '@/lib/office/scene'
import { DIVISION_LABEL, roleAtLeast, type AgentDivision, type TaskStatus } from '@/types/contracts'

/**
 * The 3D scene is the only consumer of three.js, which is the bulk of this app's
 * JavaScript. Loading it lazily means a visitor who stays on Kanban or Sprite
 * never downloads it — measured on the route: 278 kB before, 175 kB after the
 * scene moved out of the initial bundle.
 */
const Scene3D = dynamic(() => import('./Scene3D'), {
  ssr: false,
  loading: () => <div className="absolute inset-0 grid place-items-center vp-muted">memuat ruangan…</div>,
})

/**
 * Panel Hermes (rapat, spawn agent, cron, sistem, papan, chat) tidak dirender sejak
 * Phase 1: endpoint penggantinya di Go belum ada (ADR-002) dan sebagian ditunda
 * (ADR-007). Kodenya tetap di repo sampai fitur penggantinya selesai.
 */

/** Status task yang menunggu manusia: diberi notifikasi browser saat task masuk ke sana. */
const NOTIFY: readonly TaskStatus[] = ['AWAITING_APPROVAL', 'IN_REVIEW', 'BLOCKED', 'FAILED']

function ago(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  if (s < 60) return `${s} dtk`
  if (s < 3600) return `${Math.floor(s / 60)} mnt`
  return `${Math.floor(s / 3600)} jam`
}

export default function OfficeApp() {
  const view = useOffice((s) => s.view)
  const setView = useOffice((s) => s.setView)
  const setNewTaskOpen = useOffice((s) => s.setNewTaskOpen)
  const tasks = useOffice((s) => s.tasks)
  const agents = useOffice((s) => s.agents)
  const avatars = useOffice((s) => s.avatars)
  const connection = useOffice((s) => s.connection)
  const loading = useOffice((s) => s.loading)
  const officeName = useOffice((s) => s.officeName)
  const workspaceName = useOffice((s) => s.workspaceName)
  const workspaceRole = useOffice((s) => s.workspaceRole)
  const user = useOffice((s) => s.user)
  const logout = useOffice((s) => s.logout)
  const select = useOffice((s) => s.select)
  const selected = useOffice((s) => s.selectedAgent)

  const sceneRef = useRef<OfficeScene | null>(null)
  const rootRef = useRef<HTMLDivElement>(null)
  const barRef = useRef<HTMLElement>(null)
  const [boardOpen, setBoardOpen] = useState(false)
  const [nameOpen, setNameOpen] = useState(false)
  /** Slot of a dummy avatar that was clicked, if any. */
  const [emptySlot, setEmptySlot] = useState<{ avatarId: string; division: AgentDivision } | null>(null)
  /** Jam untuk umur data saat terputus; berdetak hanya ketika ada yang perlu dihitung. */
  const [now, setNow] = useState(() => Date.now())
  const [retrying, setRetrying] = useState(false)

  useEffect(() => startPolling(), [])

  useEffect(() => {
    if (connection.state !== 'offline') return
    const id = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [connection.state])

  // Tinggi top bar TIDAK tetap: di layar sempit tombolnya pindah ke baris kedua, dan
  // angka status berubah panjang. Diukur langsung lalu diberikan ke CSS, supaya
  // kanvas dan panel samping mulai tepat di bawahnya alih-alih menebak 58px.
  useEffect(() => {
    const bar = barRef.current
    const root = rootRef.current
    if (!bar || !root) return
    const ro = new ResizeObserver(() => root.style.setProperty('--vp-topbar-h', `${bar.offsetHeight}px`))
    ro.observe(bar)
    return () => ro.disconnect()
  }, [])

  // request browser notification permission once, then alert when a task starts waiting on a human
  const seen = useRef<Map<string, string>>(new Map())
  useEffect(() => {
    if (typeof Notification !== 'undefined' && Notification.permission === 'default') {
      void Notification.requestPermission()
    }
  }, [])
  useEffect(() => {
    if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return
    for (const t of tasks) {
      const prev = seen.current.get(t.id)
      if (prev && prev !== t.status && NOTIFY.includes(t.status)) {
        new Notification(`Tugas · ${TASK_STATUS_LABEL[t.status]}`, { body: t.title })
      }
      seen.current.set(t.id, t.status)
    }
  }, [tasks])

  // keyboard shortcuts
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const tag = (e.target as HTMLElement)?.tagName?.toLowerCase()
      if (tag === 'input' || tag === 'textarea' || tag === 'select') return
      if (e.key === 'n' || e.key === 'N') setNewTaskOpen(true)
      if (e.key === '3') setView('3d')
      if (e.key === '2') setView('2d')
      if (e.key === '1') setView('sprite')
    }
    addEventListener('keydown', onKey)
    return () => removeEventListener('keydown', onKey)
  }, [setView, setNewTaskOpen])

  async function retry() {
    setRetrying(true)
    await retryNow()
    setRetrying(false)
  }

  const online = connection.state === 'online'
  const signedOut = connection.state === 'unauthenticated'
  const everOnline = connection.lastOkAt != null
  const canWrite = roleAtLeast(workspaceRole, 'member')
  const canAdmin = roleAtLeast(workspaceRole, 'admin')
  // Arsip bukan kemajuan; menghitungnya akan mengecilkan angka rilis.
  const live = tasks.filter((t) => !t.archivedAt)
  const running = live.filter((t) => t.status === 'RUNNING').length
  const waiting = live.filter((t) => t.status === 'AWAITING_APPROVAL').length
  const done = live.filter((t) => t.status === 'COMPLETED').length
  const pct = live.length ? Math.round((done / live.length) * 100) : 0

  const statusText =
    signedOut
      ? 'belum masuk'
      : connection.state === 'connecting'
      ? 'menghubungkan ke backend…'
      : !online && !everOnline
        ? 'backend tidak terhubung'
        : !online
          ? `terputus · data ${ago(now - (connection.lastOkAt ?? now))} lalu`
          : `${agents.length} agent · ${running} jalan${waiting ? ` · ${waiting} menunggu persetujuan` : ''} · ${pct}% selesai`
  const dot = online ? 'ok' : connection.state === 'connecting' || signedOut ? 'warn' : 'bad'

  return (
    <div ref={rootRef} className="relative h-dvh w-full overflow-hidden bg-[#0f1418]">
      <main className="vp-stage">
        {view === '3d' ? (
          <Scene3D
            onScene={(s) => (sceneRef.current = s)}
            onDummy={(avatarId, division) => {
              select(null)
              setEmptySlot({ avatarId, division })
            }}
            onBoard={() => setBoardOpen(true)}
            onName={() => canAdmin && online && setNameOpen(true)}
          />
        ) : view === 'sprite' ? (
          <SpriteOffice onSelect={select} />
        ) : (
          <Kanban2D />
        )}
      </main>

      {/* ------------------------------------------------------- top bar */}
      <header ref={barRef} className="vp-topbar">
        <div className="vp-topbar-brand flex items-center gap-3">
          <span className="vp-logo" title={workspaceName ? `workspace: ${workspaceName}` : undefined}>
            {officeName}
          </span>
          <span className={`vp-dot ${dot}`} />
          <span className="vp-muted vp-topbar-status" role="status">{statusText}</span>
        </div>

        <nav className="vp-topbar-nav flex items-center gap-2" aria-label="Panel">
          <button
            className="vp-btn vp-btn-ghost"
            disabled={!online || !canWrite}
            title={canWrite ? undefined : `peran ${workspaceRole} hanya bisa melihat`}
            onClick={() => setNewTaskOpen(true)}
          >
            + Tugas
          </button>
          <button className="vp-btn vp-btn-ghost" disabled={signedOut} onClick={() => setBoardOpen(true)}>
            Papan ({live.length})
          </button>
          {user && (
            <span className="vp-user" title={`${user.email}${workspaceRole ? ` · ${workspaceRole}` : ''}`}>
              {user.display_name}
              <button className="vp-btn vp-btn-ghost" onClick={() => void logout()}>
                Keluar
              </button>
            </span>
          )}
        </nav>
        {/* Saklar tampilan sengaja di luar <nav>: di HP baris tombol bisa digeser ke
            samping, dan pilihan 3D/Kanban/Sprite tidak boleh ikut hilang dari layar. */}
        <div className={`vp-seg vp-topbar-view ${view === 'sprite' ? 'vp-sprite-toggle' : ''}`}>
          <button className={view === '3d' ? 'on' : ''} onClick={() => setView('3d')}>3D</button>
          <button className={view === '2d' ? 'on' : ''} onClick={() => setView('2d')}>Kanban</button>
          <button className={view === 'sprite' ? 'on' : ''} onClick={() => setView('sprite')}>Sprite</button>
        </div>
      </header>

      {/* ------------------------------------------------------- agent card */}
      {selected && (() => {
        const a = agents.find((x) => x.name === selected)
        const t = tasks.find((x) => x.id === a?.currentTaskId)
        if (!a) return null
        return (
          <aside className="vp-card-float">
            <div className="flex items-center justify-between">
              <b>{a.displayName}</b>
              <button className="vp-x" onClick={() => select(null)} aria-label="Tutup">×</button>
            </div>
            <div className="vp-kv"><span>peran</span><b>{a.role}</b></div>
            <div className="vp-kv"><span>divisi</span><b>{a.division ? DIVISION_LABEL[a.division] : '—'}</b></div>
            <div className="vp-kv"><span>status</span><b>{a.status}</b></div>
            {a.peer && <div className="vp-kv"><span>bicara dengan</span><b>{a.peer}</b></div>}
            <div className="vp-kv"><span>tugas</span><b>{t?.title || '—'}</b></div>
            <div className="vp-kv">
              <span>model</span>
              <b>{a.model ? `${a.model}${a.runtime ? ` · ${a.runtime}` : ''}` : '—'}</b>
            </div>
          </aside>
        )
      })()}

      {/* Slot kosong (dummy): jujur bahwa ini bukan agent, dan kapan bisa diisi. */}
      {emptySlot && !selected && (
        <aside className="vp-card-float">
          <div className="flex items-center justify-between">
            <b>Slot kosong</b>
            <button className="vp-x" onClick={() => setEmptySlot(null)} aria-label="Tutup">×</button>
          </div>
          <div className="vp-kv"><span>divisi</span><b>{DIVISION_LABEL[emptySlot.division]}</b></div>
          <div className="vp-muted">
            Avatar ini hanya pengisi ruangan, bukan agent, dan tidak pernah bekerja. Agent baru
            mendapat meja kosong otomatis saat dibuat lewat API (POST /api/v1/agents).
          </div>
        </aside>
      )}

      {/* Empty state: tersambung, tapi workspace belum punya agent. */}
      {online && !agents.length && (
        <aside className="vp-empty-state" role="note">
          <b>Belum ada agent di workspace ini.</b>
          <span className="vp-muted">
            {avatars.length ? 'Avatar yang terlihat adalah pengisi ruangan (slot kosong). ' : ''}
            Agent akan muncul di sini setelah dibuat lewat API.
          </span>
        </aside>
      )}

      <TaskPanel />
      <PeekPanel />
      <NewTaskDialog />
      {boardOpen && <KanbanModal onClose={() => setBoardOpen(false)} />}
      {nameOpen && <OfficeNameDialog onClose={() => setNameOpen(false)} />}

      {/* Error: belum pernah tersambung. Tidak ada data sama sekali; tawarkan coba lagi. */}
      {signedOut && <LoginCard />}

      {!loading && !online && !signedOut && !everOnline && (
        <div className="vp-banner vp-banner-action" role="alert">
          <b>Backend tidak bisa dihubungi.</b> {connection.error}
          <button className="vp-btn" disabled={retrying} onClick={() => void retry()}>
            {retrying ? 'Mencoba…' : 'Coba lagi'}
          </button>
        </div>
      )}

      {/* Disconnected: pernah tersambung. Data di layar dipertahankan, tapi diberi umur. */}
      {!online && everOnline && (
        <div className="vp-banner vp-banner-stale vp-banner-action" role="alert">
          <b>Koneksi ke backend terputus.</b> Yang tampil adalah data {ago(now - (connection.lastOkAt ?? now))} lalu,
          bukan keadaan sekarang. Mencoba menyambung ulang…
          <button className="vp-btn" disabled={retrying} onClick={() => void retry()}>
            {retrying ? 'Mencoba…' : 'Sambung sekarang'}
          </button>
        </div>
      )}
    </div>
  )
}
