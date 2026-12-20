/**
 * API client untuk Go backend (`/api/v1`), ADR-002.
 *
 * Browser selalu memanggil path same-origin `/api/v1/*`; Next.js meneruskannya ke
 * backend lewat rewrite di `next.config.mjs` (`API_URL`, default mock API di
 * 127.0.0.1:8080). Jadi tidak ada CORS, dan mengganti mock dengan Go di Phase 2
 * tidak mengubah kode ini.
 *
 * Semua fungsi mengembalikan `ApiResult` dan tidak pernah melempar (lihat
 * `src/lib/api.ts`): kegagalan jaringan, balasan non-JSON, dan error backend
 * semuanya menjadi `{ ok: false, status, error }` yang bisa ditampilkan.
 */
import { fetchJson, type ApiResult } from '@/lib/api'
import type {
  ApiAgent,
  ApiApprovalRequest,
  ApiArtifact,
  ApiEvent,
  ApiOffice,
  ApiTask,
  ApiTaskDetail,
  ApiUser,
  ApiWorkspace,
  LoginInput,
  AvatarPositionInput,
  CreateTaskInput,
  OfficeSnapshot,
  UpdateOfficeInput,
} from '@/types/contracts'

export const API_BASE = '/api/v1'

const JSON_HEADERS = { 'Content-Type': 'application/json' }

/**
 * Backend yang mati tidak membalas sendiri: proxy Next membalas `500 Internal Server
 * Error` berupa teks. `readJson` akan menyebutnya "bukan JSON", yang benar tapi tidak
 * menunjuk penyebabnya. Balasan 5xx tanpa body JSON dari backend kita = backend tidak
 * merespons.
 */
export function explainFailure<T>(res: ApiResult<T>): ApiResult<T> {
  if (res.ok || res.data !== null) return res
  if (res.status === 0 || res.status >= 500) {
    return {
      ...res,
      error: `backend tidak merespons (HTTP ${res.status || 'tanpa balasan'}) — pastikan API berjalan (npm run mock:api, atau Go API di API_URL)`,
    }
  }
  return res
}

async function get<T>(path: string): Promise<ApiResult<T>> {
  return explainFailure(await fetchJson<T>(`${API_BASE}${path}`, { cache: 'no-store', credentials: 'same-origin' }))
}

async function send<T>(method: 'POST' | 'PUT', path: string, body?: unknown): Promise<ApiResult<T>> {
  return explainFailure(
    await fetchJson<T>(`${API_BASE}${path}`, {
      method,
      headers: JSON_HEADERS,
      credentials: 'same-origin',
      body: body === undefined ? undefined : JSON.stringify(body),
    }),
  )
}

const q = (workspaceId: string) => `workspace_id=${encodeURIComponent(workspaceId)}`
const id = (value: string) => encodeURIComponent(value)

export const backend = {
  /** Membuat sesi; Go menyetel cookie httpOnly `aio_session` lewat rewrite Next. */
  login: (input: LoginInput) => send<{ user: ApiUser }>('POST', '/auth/login', input),
  logout: () => send<{ ok: boolean }>('POST', '/auth/logout', {}),
  me: () => get<{ user: ApiUser }>('/auth/me'),

  listWorkspaces: () => get<{ workspaces: ApiWorkspace[] }>('/workspaces'),

  getSnapshot: (workspaceId: string) => get<OfficeSnapshot>(`/office/snapshot?${q(workspaceId)}`),

  listAgents: (workspaceId: string) => get<{ agents: ApiAgent[] }>(`/workspaces/${id(workspaceId)}/agents`),

  getOffice: (workspaceId: string) => get<ApiOffice>(`/office?${q(workspaceId)}`),
  updateOffice: (workspaceId: string, input: UpdateOfficeInput) =>
    send<ApiOffice>('PUT', `/office?${q(workspaceId)}`, input),
  saveAvatarPositions: (workspaceId: string, list: AvatarPositionInput[]) =>
    send<{ saved: number }>('PUT', `/office/avatars?${q(workspaceId)}`, { avatars: list }),

  createTask: (input: CreateTaskInput) => send<{ task: ApiTask }>('POST', '/tasks', input),
  getTask: (taskId: string) => get<ApiTaskDetail>(`/tasks/${id(taskId)}`),
  /** PENDING → QUEUED, atau → AWAITING_APPROVAL bila task membutuhkan persetujuan. */
  executeTask: (taskId: string) => send<{ task: ApiTask }>('POST', `/tasks/${id(taskId)}/execute`),
  /** AWAITING_APPROVAL → QUEUED. */
  approveTask: (taskId: string) => send<{ task: ApiTask }>('POST', `/tasks/${id(taskId)}/approve`),
  /** Status non-terminal mana pun → CANCELLED. */
  cancelTask: (taskId: string, reason?: string) =>
    send<{ task: ApiTask }>('POST', `/tasks/${id(taskId)}/cancel`, reason ? { reason } : undefined),
  /** Tugas FAILED → tugas BARU (retry_of_task_id) yang langsung dijalankan; ADR-004. */
  retryTask: (taskId: string) => send<{ task: ApiTask }>('POST', `/tasks/${id(taskId)}/retry`, {}),
  /** Keputusan langkah yang menunggu persetujuan (admin). */
  decideApproval: (requestId: string, decision: 'approved' | 'rejected', note?: string) =>
    send<{ approval_request: ApiApprovalRequest }>('POST', `/approval-requests/${id(requestId)}/decide`, { decision, note }),
  /** Isi lengkap satu artifact (daftar di detail tugas hanya metadata). */
  getArtifact: (artifactId: string) => get<{ artifact: ApiArtifact }>(`/artifacts/${id(artifactId)}`),
  listEvents: (workspaceId: string, after = 0, taskId?: string) =>
    get<{ events: ApiEvent[]; last_sequence: number }>(
      `/workspaces/${id(workspaceId)}/events?after=${after}${taskId ? `&task_id=${encodeURIComponent(taskId)}` : ''}`,
    ),
}
