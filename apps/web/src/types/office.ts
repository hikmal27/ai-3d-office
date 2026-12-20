/**
 * Model tampilan kantor: bentuk data yang dibaca komponen dan scene 3D.
 *
 * Berbeda dari kontrak kabel (`ApiAgent`, `ApiTask` di `contracts.ts`):
 *   - camelCase, sesuai kode UI yang sudah ada;
 *   - relasi sudah diselesaikan menjadi NAMA agent (scene mengenali avatar dari nama),
 *     bukan id.
 *
 * Statusnya memakai kontrak (ADR-003, ADR-004) apa adanya. Satu-satunya tempat yang
 * membuat model ini dari data API adalah `src/lib/backend/adapt.ts`, sehingga komponen
 * visual tidak pernah tahu dari mana datanya datang.
 */
import type { AgentDivision, AgentRole, AgentStatus, ModelRuntime, TaskStatus } from './contracts'

export type OfficeAgent = {
  id: string
  /** Slug unik; kunci avatar di scene dan nilai `assignee` di task. */
  name: string
  displayName: string
  role: AgentRole
  /** Null hanya untuk data lama tanpa divisi; scene menempatkannya di `exec`. */
  division: AgentDivision | null
  deskIndex: number | null
  status: AgentStatus
  currentTaskId: string | null
  /** Nama agent lawan bicara saat COMMUNICATING, selain itu null. */
  peer: string | null
  model: string | null
  provider: string | null
  runtime: ModelRuntime | null
}

export type OfficeTask = {
  id: string
  title: string
  status: TaskStatus
  /** Nama agent penanggung jawab, null bila belum ditugaskan. */
  assignee: string | null
  priority: number
  body?: string
  /** Id task prasyarat. */
  parents: string[]
  requiresApproval: boolean
  createdAt: string
  updatedAt: string
  completedAt: string | null
  archivedAt: string | null
  /** Hasil akhir dari AI Engine. */
  result?: string
  /** Kemajuan terakhir dari AI Engine (Phase 4). */
  progressPercent?: number
  progressMessage?: string
  attempts?: number
  /** Tugas gagal yang diulang lewat tugas ini. */
  retryOf?: string
}

/** Satu run eksekusi, untuk panel detail. */
export type OfficeRun = {
  id: string
  /** Nama agent yang menjalankan; id mentah bila agent tidak dikenal. */
  agent: string
  status: 'RUNNING' | 'SUCCEEDED' | 'FAILED' | 'CANCELLED'
  summary: string | null
  error: string | null
  startedAt: string
  finishedAt: string | null
  /** Percobaan ke berapa (Phase 4). */
  attempt?: number
}

/**
 * Keadaan koneksi ke backend, untuk tampilan loading / disconnected / error.
 *
 * - `connecting`: belum pernah mendapat snapshot.
 * - `online`: snapshot terakhir berhasil.
 * - `offline`: snapshot terakhir gagal. Bila `lastOkAt` terisi, data di layar adalah
 *   data terakhir yang berhasil dibaca (basi), bukan data sekarang.
 */
export type ConnectionState = {
  /** `unauthenticated`: backend membalas 401 — tampilkan login, jangan tampilkan data lama. */
  state: 'connecting' | 'online' | 'offline' | 'unauthenticated'
  /** Epoch ms snapshot terakhir yang berhasil; null bila belum pernah. */
  lastOkAt: number | null
  /** Pesan kegagalan terakhir, aman ditampilkan ke pengguna. */
  error: string | null
  /** HTTP status kegagalan terakhir; 0 = tidak ada balasan sama sekali. */
  status: number | null
}
