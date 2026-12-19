'use client'

import { create } from 'zustand'
import type { ArchivedMeeting, Meeting } from '@/types/hermes'
import type { ConnectionState, OfficeAgent, OfficeTask } from '@/types/office'
import type { ApiUser, WorkspaceRole } from '@/types/contracts'
import type { AvatarState } from './office/types'
import type { Health } from './office/health'
import type { WorkSignals } from './office/duty'
import { backend } from './backend/client'
import { fromSnapshot, toAvatarPositions } from './backend/adapt'

/**
 * State kantor di browser.
 *
 * Sumber data satu-satunya adalah Go API `/api/v1` (ADR-002), dibaca lewat
 * `GET /api/v1/office/snapshot` secara berkala (ADR-008: polling sampai Phase 5,
 * lalu WebSocket + snapshot). Komponen membaca model tampilan (`OfficeAgent`,
 * `OfficeTask`), tidak pernah bentuk kabel; penerjemahnya `backend/adapt.ts`.
 */

const POLL_MS = Number(process.env.NEXT_PUBLIC_POLL_MS || 4000)
/** Saat terputus, coba lagi lebih jarang agar tidak membanjiri backend yang sedang pulih. */
const OFFLINE_POLL_MS = Math.max(POLL_MS, 8000)

const NO_WORK: WorkSignals = { chatLive: [], cron: null, a2a: [] }

type State = {
  workspaceId: string | null
  workspaceName: string | null
  /** Peran pengguna di workspace ini; null = backend tidak mengirimnya (mock). */
  workspaceRole: WorkspaceRole | null
  /** Pengguna yang masuk; null sebelum terbaca atau saat belum masuk. */
  user: ApiUser | null
  tasks: OfficeTask[]
  agents: OfficeAgent[]
  /** `last_sequence` snapshot terakhir; dasar dedup event di Phase 5. */
  lastSequence: number
  connection: ConnectionState
  /** Snapshot pertama belum selesai (berhasil atau gagal). */
  loading: boolean
  /**
   * Pesan error untuk banner. Null saat online. Diisi saat offline, baik pada
   * percobaan pertama (error) maupun setelah pernah online (disconnected).
   */
  error: string | null

  /**
   * Meeting belum punya endpoint v1 (P1, Phase 5). Field dipertahankan karena scene
   * dan panel rapat membacanya; selama Phase 1 selalu kosong.
   */
  meeting: Meeting | null
  meetingConfigured: boolean
  meetingHistory: ArchivedMeeting[]
  meetingArchive: { id: string; body: string } | null

  view: '3d' | '2d' | 'sprite'
  peekDesk: number | null
  selectedAgent: string | null
  /** Task opened from the 3D board or the 2D board. */
  openTaskId: string | null
  newTaskOpen: boolean

  officeName: string
  avatars: AvatarState[]

  /**
   * Kesehatan sistem. Online: dari backend. Offline: MERAH dengan alasannya, karena
   * lampu lobby yang tetap hijau saat backend mati adalah kebohongan.
   */
  health: Health

  /**
   * Sinyal kerja di luar status agent (chat, cron, A2A versi Hermes). Di kontrak v1
   * semuanya terwakili oleh status agent (COMMUNICATING membawa `peer`), jadi selalu
   * kosong. Dipertahankan karena scene masih menerimanya.
   */
  work: WorkSignals

  /** Baca snapshot workspace aktif (memilih workspace pertama bila belum ada). */
  load: () => Promise<void>
  /** Alias `load()`, untuk komponen lama yang memuat ulang kantor. */
  loadOffice: () => Promise<void>
  setOfficeName: (name: string) => Promise<void>
  /** Batch position flush from the 3D scene — the DB write behind idle wander. */
  saveAvatars: (list: AvatarState[]) => Promise<void>
  /** Tidak melakukan apa-apa sampai meeting punya endpoint v1 (Phase 5). */
  refreshMeeting: () => Promise<void>
  setView: (v: '3d' | '2d' | 'sprite') => void
  setPeek: (desk: number | null) => void
  openTask: (taskId: string | null) => void
  select: (name: string | null) => void
  setNewTaskOpen: (v: boolean) => void
  /** Masuk; mengembalikan pesan error, atau null bila berhasil. */
  login: (email: string, password: string) => Promise<string | null>
  logout: () => Promise<void>
}

export const useOffice = create<State>((set, get) => {
  /**
   * Sesi tidak ada atau kedaluwarsa. Data workspace DIBUANG, berbeda dengan terputus:
   * data milik sesi sebelumnya tidak boleh tetap terlihat di layar login.
   */
  function unauthenticated() {
    set({
      loading: false,
      error: null,
      user: null,
      workspaceId: null,
      workspaceName: null,
      workspaceRole: null,
      agents: [],
      tasks: [],
      avatars: [],
      lastSequence: 0,
      selectedAgent: null,
      openTaskId: null,
      peekDesk: null,
      newTaskOpen: false,
      connection: { state: 'unauthenticated', lastOkAt: null, error: null, status: 401 },
      health: { level: 'warn', reasons: ['belum masuk'] },
    })
  }

  /** Tandai gagal tanpa membuang data terakhir: disconnected ≠ kosong. */
  function fail(error: string, status: number) {
    if (status === 401) return unauthenticated()
    const { connection } = get()
    set({
      loading: false,
      error,
      connection: { ...connection, state: 'offline', error, status },
      health: {
        level: 'bad',
        reasons: [connection.lastOkAt ? `koneksi ke backend terputus: ${error}` : `backend tidak bisa dihubungi: ${error}`],
      },
    })
  }

  async function resolveWorkspace(): Promise<string | null> {
    const current = get().workspaceId
    if (current) return current
    const res = await backend.listWorkspaces()
    if (!res.ok || !res.data) {
      fail(res.error || 'gagal membaca daftar workspace', res.status)
      return null
    }
    const first = res.data.workspaces[0]
    if (!first) {
      fail('belum ada workspace — buat workspace terlebih dahulu', res.status)
      return null
    }
    set({ workspaceId: first.id, workspaceName: first.name })
    return first.id
  }

  return {
    workspaceId: null,
    workspaceName: null,
    workspaceRole: null,
    user: null,
    tasks: [],
    agents: [],
    lastSequence: 0,
    connection: { state: 'connecting', lastOkAt: null, error: null, status: null },
    loading: true,
    error: null,

    meeting: null,
    meetingConfigured: false,
    meetingHistory: [],
    meetingArchive: null,

    view: '3d',
    peekDesk: null,
    selectedAgent: null,
    openTaskId: null,
    newTaskOpen: false,

    officeName: 'AI 3D Office',
    avatars: [],

    // Mulai dari TIDAK TAHU, bukan dari hijau. Sistem yang belum selesai membaca keadaannya
    // tidak boleh tampil sehat — itu kebohongan yang paling gampang terjadi.
    health: { level: 'warn', reasons: ['belum membaca keadaan sistem'] },

    work: NO_WORK,

    async load() {
      // Belum masuk: polling berhenti meminta data sampai login() memulai ulang.
      if (get().connection.state === 'unauthenticated') return
      const workspaceId = await resolveWorkspace()
      if (!workspaceId) return
      const res = await backend.getSnapshot(workspaceId)
      if (!res.ok || !res.data) {
        // Workspace yang hilang (dihapus, atau backend di-reset) dipilih ulang di putaran berikutnya.
        if (res.status === 404) set({ workspaceId: null })
        fail(res.error || 'gagal memuat snapshot kantor', res.status)
        return
      }
      // Snapshot selalu diterapkan utuh: polling berjalan berurutan (satu permintaan pada
      // satu waktu), jadi tidak ada balasan lama yang bisa menyalip. Dedup berdasarkan
      // `sequence` baru dibutuhkan untuk event WebSocket di Phase 5 (ADR-008). Membuang
      // snapshot bersequence lebih kecil justru salah: backend yang di-restart mulai dari 0.
      const s = fromSnapshot(res.data)
      set({
        ...s,
        loading: false,
        error: null,
        connection: { state: 'online', lastOkAt: Date.now(), error: null, status: res.status },
      })
      if (!get().user) {
        const me = await backend.me()
        if (me.ok && me.data) set({ user: me.data.user })
      }
    },

    async login(email: string, password: string) {
      const res = await backend.login({ email, password })
      if (!res.ok || !res.data) {
        return res.status === 401 ? 'Email atau kata sandi salah.' : res.error || 'Gagal masuk.'
      }
      set({
        user: res.data.user,
        loading: true,
        connection: { state: 'connecting', lastOkAt: null, error: null, status: null },
      })
      await get().load()
      return null
    },

    async logout() {
      await backend.logout()
      unauthenticated()
    },

    loadOffice() {
      return get().load()
    },

    async setOfficeName(name: string) {
      const workspaceId = get().workspaceId
      if (!workspaceId) return
      const res = await backend.updateOffice(workspaceId, { name })
      if (res.ok && res.data?.name) set({ officeName: res.data.name })
    },

    /**
     * Position flush from the 3D scene. Fire-and-forget on purpose: the scene calls
     * this every few seconds and a failed write must never stall the render loop.
     * The next flush retries whatever moved.
     */
    async saveAvatars(list: AvatarState[]) {
      const workspaceId = get().workspaceId
      if (!list.length || !workspaceId || get().connection.state !== 'online') return
      await backend.saveAvatarPositions(workspaceId, toAvatarPositions(list))
    },

    async refreshMeeting() {},

    setView: (view) => set({ view }),
    setPeek: (peekDesk) => set({ peekDesk }),
    openTask: (openTaskId) => set({ openTaskId }),
    select: (selectedAgent) => set({ selectedAgent }),
    setNewTaskOpen: (newTaskOpen) => set({ newTaskOpen }),
  }
})

/** Poll the office snapshot; returns a stop function. */
export function startPolling() {
  let stopped = false
  let running = false
  let timer: ReturnType<typeof setTimeout> | undefined
  const tick = async () => {
    if (stopped || running) return
    if (document.hidden) return schedule()
    running = true
    try {
      await useOffice.getState().load()
    } finally {
      running = false
      schedule()
    }
  }
  const schedule = () => {
    if (stopped) return
    const offline = useOffice.getState().connection.state === 'offline'
    timer = setTimeout(tick, offline ? OFFLINE_POLL_MS : POLL_MS)
  }
  const onVisibility = () => {
    if (!document.hidden) {
      clearTimeout(timer)
      void tick()
    }
  }
  document.addEventListener('visibilitychange', onVisibility)
  void tick()
  return () => {
    stopped = true
    clearTimeout(timer)
    document.removeEventListener('visibilitychange', onVisibility)
  }
}

/** Paksa baca ulang sekarang (tombol "Coba lagi"). */
export function retryNow() {
  return useOffice.getState().load()
}
