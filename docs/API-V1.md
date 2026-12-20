# API v1 — Kontrak Frontend ↔ Backend

Kontrak antara frontend (Next.js) dan backend AI 3D Office. Phase 1 dilayani oleh
mock API (`apps/web/scripts/mock-api.ts`); mulai Phase 2 oleh Go API, **dengan kontrak yang
sama**. Tipe TypeScript sumber kebenarannya ada di `apps/web/src/types/contracts.ts`.

Keputusan terkait: ADR-002 (frontend hanya bicara ke Go), ADR-003 (`AgentStatus`),
ADR-004 (`TaskStatus`), ADR-006 (dummy avatar / `office_locations`), ADR-008
(polling → WebSocket).

> `docs/API-SPEC.md` adalah dokumentasi route `/api/hermes/*` warisan upstream dan
> **tidak** berlaku untuk kontrak ini.

---

## 1. Konvensi

| Hal | Aturan |
|---|---|
| Base path | `/api/v1` |
| Format | JSON, `Content-Type: application/json`, snake_case |
| Waktu | ISO-8601 UTC (`2026-12-19T10:00:00Z`) |
| Id | String opak. Mock memakai prefiks (`ws_`, `agt_`, `tsk_`, `run_`); Go memakai UUID. Klien tidak boleh mengurai id. |
| Workspace | Endpoint yang tidak membawa id workspace di path memakai query `workspace_id` |
| Auth | Go API: sesi dari `POST /auth/login` (cookie httpOnly `aio_session`); semua rute kecuali `/health` dan `/auth/login` mewajibkan sesi. Mock API tidak punya sesi (lihat §4 Auth) |
| CSRF | `POST`/`PUT`/`DELETE` wajib `Content-Type: application/json`, selain itu 415 |
| Cache | Balasan baca `Cache-Control: no-store` |

### Cara frontend memanggil

Browser selalu memanggil **same-origin** `/api/v1/*`. Next.js meneruskannya ke backend
lewat rewrite di `apps/web/next.config.mjs`:

```
browser ──► http://<app>/api/v1/...  ──(rewrite)──►  ${API_URL}/api/v1/...
```

`API_URL` default `http://127.0.0.1:8080`. Variabel ini dibaca saat `next dev` /
`next build` dimulai; ubah lalu jalankan ulang. Tidak ada CORS karena browser tidak
pernah memanggil backend langsung.

### Error

Semua balasan gagal berbentuk:

```json
{ "error": { "code": "invalid_transition", "message": "transisi CANCELLED → CANCELLED tidak diizinkan" } }
```

`message` aman ditampilkan ke pengguna. `code` stabil dan boleh dipakai klien untuk
bercabang.

| HTTP | `code` | Kapan |
|---|---|---|
| 400 | `invalid_json` | Body bukan objek JSON |
| 400 | `validation_failed` | Field wajib kosong, terlalu panjang, nilai enum tidak dikenal, relasi ke workspace lain |
| 400 | `workspace_required` | `workspace_id` tidak diisi |
| 401 | `unauthenticated` | Tanpa sesi, sesi kedaluwarsa, atau token layanan salah. Frontend menampilkan login |
| 401 | `invalid_credentials` | Email atau kata sandi salah (tidak dibedakan) |
| 403 | `forbidden` | Anggota workspace, tetapi perannya kurang (lihat §4 Peran) |
| 404 | `workspace_not_found`, `task_not_found`, `agent_not_found`, `department_not_found`, `approval_not_found`, `artifact_not_found`, `not_found` | Resource tidak ada **atau milik workspace yang bukan milik Anda** (tidak dibedakan) |
| 405 | `method_not_allowed` | Route ada, metode tidak |
| 409 | `invalid_transition` | Perpindahan status task di luar ADR-004, atau RUNNING tanpa penanggung jawab |
| 409 | `agent_exists` | Nama agent sudah dipakai di workspace |
| 409 | `already_decided` | Langkah yang menunggu persetujuan sudah diputuskan |
| 413 | `payload_too_large` | Body > 1 MB |
| 415 | `unsupported_media_type` | Permintaan pengubah data tanpa `Content-Type: application/json` |
| 429 | `too_many_requests` | Login: lebih dari 10 percobaan per IP per 10 menit; header `Retry-After` |
| 5xx | — | Backend gagal. Saat backend mati, proxy Next membalas 500 teks biasa; klien menampilkannya sebagai "backend tidak merespons" |

---

## 2. Status

### `AgentStatus` (ADR-003)

`IDLE` · `THINKING` · `WORKING` · `COMMUNICATING` · `REVIEWING` · `MEETING` · `BLOCKED` · `COMPLETED` · `ERROR`

- `WALKING` **tidak ada**: berjalan dihitung klien dari perubahan status.
- `COMMUNICATING` wajib membawa `peer_agent_id`; status lain mengirim `null`.
- `COMPLETED` bersifat sementara; backend mengembalikan agent ke `IDLE`.

### `TaskStatus` (ADR-004)

`PENDING` · `AWAITING_APPROVAL` · `QUEUED` · `RUNNING` · `IN_REVIEW` · `BLOCKED` · `COMPLETED` · `FAILED` · `CANCELLED`

Terminal: `COMPLETED`, `FAILED`, `CANCELLED`. Arsip = kolom `archived_at`, bukan status.

```
PENDING ──► AWAITING_APPROVAL ──► QUEUED ──► RUNNING ──► IN_REVIEW ──► COMPLETED
   └──────────────────────────────► QUEUED       │ ▲          └──► RUNNING (revisi QA)
                                                 ▼ │
                                               BLOCKED
non-terminal ──► CANCELLED          RUNNING / IN_REVIEW ──► FAILED
```

Tabel lengkapnya `TASK_TRANSITIONS` di `apps/web/src/types/contracts.ts`, diuji oleh
`contract-task-1` di selftest. Backend menolak transisi lain dengan 409.

---

## 3. Objek

### `Workspace`

```json
{ "id": "…", "name": "Demo Workspace", "slug": "demo", "created_at": "…", "role": "owner" }
```

`role` adalah peran **pengguna yang meminta** di workspace ini (`owner | admin | member |
viewer`), supaya UI bisa menyembunyikan aksi yang akan ditolak. Peran ini milik manusia dan
berbeda dari `Agent.role`.

### `Department`

```json
{ "id": "…", "workspace_id": "…", "division": "tech", "name": "Developer & Infrastructure" }
```

Setiap workspace punya tepat empat divisi (ADR-005); hanya `name` yang bisa diubah.

### `Agent`

```json
{
  "id": "agt_research",
  "workspace_id": "ws_demo",
  "name": "research",
  "display_name": "Research",
  "role": "researcher",
  "division": "tech",
  "desk_index": 2,
  "status": "WORKING",
  "current_task_id": "tsk_research",
  "peer_agent_id": null,
  "model": "claude-haiku-5-5",
  "provider": "anthropic",
  "runtime": "cloud",
  "created_at": "…",
  "updated_at": "…"
}
```

| Field | Catatan |
|---|---|
| `name` | Slug unik per workspace (`^[a-z0-9][a-z0-9-]*$`, ≤ 40). Kunci avatar di scene |
| `role` | `ceo, orchestrator, manager, backend, frontend, qa, researcher, devops, marketing, seo, content, affiliator, finance`. Label, bukan izin (ADR-005) |
| `division` | `exec, tech, growth, content` (ADR-005) |
| `desk_index` | `Desk.index` di `apps/web/src/lib/office/layout.ts`; `null` bila tidak kebagian meja. Dibagi dengan `assignDesks()` |
| `runtime` | `local` (Ollama) / `cloud` / `null` |

### `Task`

```json
{
  "id": "tsk_payment",
  "workspace_id": "ws_demo",
  "title": "Integrasi gateway pembayaran",
  "description": "Menunggu hasil riset untuk memilih penyedia.",
  "status": "BLOCKED",
  "priority": 2,
  "assignee_agent_id": "agt_developer",
  "parent_task_ids": ["tsk_research"],
  "requires_approval": false,
  "created_at": "…",
  "updated_at": "…",
  "completed_at": null,
  "archived_at": null,
  "result": null
}
```

`result` berisi keluaran akhir AI Engine, diisi saat tugas `COMPLETED` (maks. 20.000
karakter). Ringkasan per run tetap di `AgentRun.summary`.

### `AgentRun`

```json
{
  "id": "run_1a2b3c4d",
  "task_id": "tsk_research",
  "agent_id": "agt_research",
  "status": "RUNNING",
  "summary": null,
  "error": null,
  "started_at": "…",
  "finished_at": null
}
```

`status`: `RUNNING | SUCCEEDED | FAILED | CANCELLED`. Run yang masih `RUNNING` ditutup
otomatis saat task mencapai status terminal.

### `Avatar` (baris `office_locations`, ADR-006)

```json
{
  "slot_id": "dummy:tech:0",
  "kind": "agent",
  "agent_id": "agt_developer",
  "display_name": "Developer",
  "division": "tech",
  "x": -20.1, "z": -4.6, "level": 0, "facing": 3.14,
  "activity": "typing",
  "anchored": false,
  "updated_at": "…"
}
```

`kind: "dummy"` = pengisi ruangan; `agent_id` null dan tidak pernah bekerja. Slot yang
menunjuk agent yang tidak ada diperlakukan klien sebagai dummy.

### `Health`

```json
{ "level": "warn", "reasons": ["1 tugas terhambat", "1 tugas menunggu persetujuan"] }
```

`level`: `ok | warn | bad`. Menyalakan lampu lobby di scene.

---

## 4. Endpoint

### Auth

| Method | Path | Body | Balasan |
|---|---|---|---|
| POST | `/auth/login` | `{ email, password }` | `{ user: { id, email, display_name } }` + `Set-Cookie: aio_session` |
| POST | `/auth/logout` | `{}` | `{ ok: true }`; sesi dicabut di server, cookie dihapus |
| GET | `/auth/me` | — | `{ user }` |

Cookie: `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` di production, berlaku `SESSION_TTL`
(default 7 hari). Skrip boleh memakai `Authorization: Bearer <token>` dengan nilai cookie
yang sama. Tidak ada pendaftaran lewat HTTP: pengguna dibuat dengan `api seed` / `api user
add`.

Mock API tidak punya sesi: `/auth/me` dan `/auth/login` selalu membalas pengguna mock, jadi
layar login tidak pernah muncul saat memakai mock.

### Peran (RBAC)

| Peran | Boleh |
|---|---|
| `viewer` | Semua `GET` di workspace-nya |
| `member` | + membuat, menjalankan, dan membatalkan tugas; menyimpan posisi avatar |
| `admin` | + menyetujui tugas, membuat/mengubah agent, mengganti nama kantor dan divisi |
| `owner` | + mengelola workspace (belum ada endpoint di Phase 2) |

Bukan anggota = 404 (resource tidak terlihat), anggota dengan peran kurang = 403.

### Workspace & kantor

| Method | Path | Body | Balasan |
|---|---|---|---|
| GET | `/workspaces` | — | `{ workspaces: Workspace[] }` |
| GET | `/office/snapshot?workspace_id=` | — | `OfficeSnapshot` (lihat bawah) |
| GET | `/office?workspace_id=` | — | `{ workspace_id, name }` |
| PUT | `/office?workspace_id=` | `{ name }` (1–60) | `{ workspace_id, name }` |
| PUT | `/office/avatars?workspace_id=` | `{ avatars: [{ slot_id, x, z, level, facing, activity }] }` | `{ saved }` |
| GET | `/workspaces/:id/departments` | — | `{ departments: Department[] }` |
| PUT | `/departments/:id` | `{ name }` (1–80) | `{ department }` |
| GET | `/health` | — | `{ status: "ok" \| "degraded" \| "down", database, queue }`; tanpa sesi. 503 bila database mati. `queue`: `ok \| disabled \| error` |

`PUT /office/avatars` dipanggil scene secara berkala (debounced). Slot yang tidak
dikenal dan slot `anchored` diabaikan, bukan dibuat. Posisi wander **tidak** menaikkan
`last_sequence`.

#### `OfficeSnapshot`

```json
{
  "workspace": { … },
  "office": { "workspace_id": "ws_demo", "name": "AI 3D Office" },
  "agents": [ … ],
  "tasks": [ … ],
  "avatars": [ … ],
  "health": { "level": "ok", "reasons": [] },
  "last_sequence": 42,
  "generated_at": "…"
}
```

Satu balasan berisi seluruh keadaan kantor. Frontend membacanya tiap
`NEXT_PUBLIC_POLL_MS` (default 4000 ms; 8000 ms saat terputus). Di Phase 5 snapshot
menjadi titik awal sebelum berlangganan WebSocket mulai `last_sequence` (ADR-008).

### Agent

| Method | Path | Body | Balasan |
|---|---|---|---|
| GET | `/workspaces/:id/agents` | — | `{ agents: Agent[] }` |
| POST | `/agents` | `{ workspace_id, name, role, division, display_name?, model?, provider?, runtime? }` | `201 { agent }` |
| PUT | `/agents/:id` | `{ display_name?, model?, provider?, runtime? }` | `{ agent }` |

Agent baru mendapat meja kosong divisinya (lalu meja cadangan menurut `overflow_order`)
**tanpa memindahkan agent lain**, dan mengambil alih slot avatar dummy di meja itu.
`desk_index: null` bila semua meja yang boleh dipakai penuh. Pada `PUT`, field yang tidak
dikirim tidak berubah; `null` mengosongkan (kecuali `display_name`).

### Task

| Method | Path | Body | Balasan |
|---|---|---|---|
| GET | `/workspaces/:id/tasks` | — | `{ tasks: Task[] }` |
| POST | `/tasks` | `{ workspace_id, title, description?, priority?, assignee_agent_id?, requires_approval?, parent_task_ids? }` | `201 { task }` berstatus `PENDING` |
| GET | `/tasks/:id` | — | `{ task, runs, approval_requests, artifacts, messages }` (artifact tanpa isi) |
| POST | `/tasks/:id/execute` | — | `{ task }`: `PENDING → QUEUED`, atau `→ AWAITING_APPROVAL` bila `requires_approval` |
| POST | `/tasks/:id/approve` | — | `{ task }`: `AWAITING_APPROVAL → QUEUED` |
| POST | `/tasks/:id/cancel` | `{ reason? }` | `{ task }`: non-terminal `→ CANCELLED` |
| POST | `/tasks/:id/retry` | `{}` | `201 { task }`: tugas **baru** dari tugas `FAILED` (`retry_of_task_id`), langsung `QUEUED`/`AWAITING_APPROVAL`; member |
| POST | `/approval-requests/:id/decide` | `{ decision: "approved"\|"rejected", note? }` | `{ approval_request }`; admin. Setelah langkah terakhir diputuskan, Go mengirim pesan `resume` |
| GET | `/artifacts/:id` | — | `{ artifact }` dengan `content` |
| GET | `/workspaces/:id/events` | query `after`, `limit` (1–500), `task_id`, `type` | `{ events: Event[], last_sequence }`, urut `sequence` |

Field `Task` Phase 4: `progress_percent` (0–100), `progress_message`, `attempts` (berapa kali
diklaim worker), `retry_of_task_id`. `AgentRun`: `attempt`, `worker_id`.

`ApprovalRequest`: `{ id, task_id, step_key, title, agent_id, status: PENDING|APPROVED|REJECTED,
note, decided_by, created_at, decided_at }`. `Artifact`: `{ id, task_id, agent_run_id, kind,
name, mime_type, size_bytes, created_at, content? }`. `Message`: `{ id, sender_kind,
sender_agent_id, content, created_at }`.

#### Antrean

Saat tugas masuk `QUEUED`, Go menambahkan pesan ke Redis Stream `aio:tasks:queued`
(`task_id`, `workspace_id`, `sequence`, `kind`) **setelah** commit. `kind`: `queued`,
`resume` (persetujuan diputuskan), `reconcile`, `retry` (dari AI Engine). Database tetap sumber
kebenaran; pesan hanya pemicu dan boleh ganda — AI Engine harus **mengklaim** tugas dulu.

Reconciler Go (setiap 30 dtk) mengirim ulang tugas yang tidak bergerak ≥ 1 menit dan belum
dikirim ≥ 5 menit: `QUEUED`, `RUNNING`/`IN_REVIEW` dengan lease kosong/kedaluwarsa, dan
`BLOCKED` yang semua langkahnya sudah diputuskan. Ini menutup Redis yang sempat mati, pesan
resume yang hilang, dan worker yang mati setelah meng-ACK.

### Internal (AI Engine)

Base path `/internal/v1`, header `Authorization: Bearer <INTERNAL_SERVICE_TOKEN>`. Tanpa
token terkonfigurasi rutenya tidak ada (404). Tidak pernah diteruskan oleh rewrite Next.

| Method | Path | Body | Balasan |
|---|---|---|---|
| GET | `/workspaces/:id/agents` | — | `{ agents }`; dipakai AI Engine memetakan specialist ke agent dan modelnya |
| GET | `/tasks/:id` | — | `{ task, runs }` |
| POST | `/tasks/:id/transition` | `{ status, reason?, summary?, error?, result?, run_id?, assignee_agent_id? }` | `{ task }`; transisi apa pun yang sah menurut ADR-004 |
| PUT | `/agents/:id/status` | `{ status, current_task_id?, peer_agent_id? }` | `{ agent }`; `peer_agent_id` wajib untuk `COMMUNICATING` dan dilarang untuk status lain |
| POST | `/tasks/:id/claim` | `{ worker_id, lease_seconds (10–3600), assignee_agent_id? }` | `{ claimed, reason?, mode: start\|recover\|resume, task, run_id, attempt, decisions? }` |
| POST | `/tasks/:id/heartbeat` | `{ worker_id, lease_seconds }` | `{ status, lease_ok, cancel }`; `cancel` = berhenti (dibatalkan/berakhir), `lease_ok=false` = diambil worker lain |
| POST | `/tasks/:id/release` | `{ worker_id }` | `{ released }`; melepas lease sendiri untuk retry |
| POST | `/tasks/:id/progress` | `{ percent?, message, agent_id? }` | `{ task }`; event `task.progress` |
| POST | `/tasks/:id/approval-requests` | `{ steps: [{ key, title, agent_id? }], reason, run_id? }` | `{ approval_requests }`; `RUNNING → BLOCKED`, diulang tidak menggandakan |
| POST | `/tasks/:id/artifacts` | `{ kind, name, mime_type?, content (≤200.000), run_id? }` | `{ artifact }`; (tugas, nama) sama = diperbarui |
| POST | `/agents/:id/messages` | `{ task_id, to_agent_id?, content (≤4000) }` | `201 { message }`; event `agent.message` |

**Klaim dan lease** (idempotensi): klaim hanya berhasil bila tugas perlu dikerjakan dan tidak
ada lease yang masih hidup — **termasuk milik worker yang sama**. `start`: `QUEUED → RUNNING`.
`recover`: `RUNNING`/`IN_REVIEW` dengan lease kosong/kedaluwarsa (lanjut dari checkpoint).
`resume`: `BLOCKED` yang semua langkahnya diputuskan (`decisions` per `step_key`). Ditolak
→ `claimed: false` dengan alasan (200, bukan error). Setiap klaim menaikkan `attempts`. Lease
dilepas otomatis saat tugas masuk `BLOCKED` atau status terminal.

Aturan `agent_runs` pada transisi: masuk `RUNNING` membuka run untuk penanggung jawab (bila
belum ada; `BLOCKED → RUNNING` melanjutkan run yang sama), `IN_REVIEW`/`COMPLETED` menutupnya
`SUCCEEDED` dengan `summary`, `FAILED` menutupnya `FAILED` dengan `error`, `CANCELLED`
menutupnya `CANCELLED`.

Field tambahan transisi (Phase 3):

- `result`: keluaran akhir, **hanya** untuk transisi ke `COMPLETED` (selain itu 400).
- `run_id`: run AI Engine yang melapor; harus run milik tugas itu (400 bila bukan). Dicatat
  di payload event `task.status_changed` supaya hasil bisa dilacak ke run-nya.
- `assignee_agent_id`: untuk tugas tanpa penanggung jawab yang masuk `RUNNING`; AI Engine
  menunjuk supervisor. Diabaikan bila tugas sudah punya penanggung jawab.

---

## 5. Event

Setiap perubahan dicatat di `agent_events` dalam transaksi yang sama dengan perubahannya:
`id` (uuid), `sequence` (naik tanpa celah per workspace, = `workspaces.last_sequence`),
`type`, `payload`, `created_at`. Dibaca lewat `GET /workspaces/:id/events?after=<sequence>`;
WebSocket Phase 5 memakai bentuk yang sama (snapshot berisi `last_sequence`, lalu event
sesudahnya). Klien mengabaikan event dengan `sequence` ≤ yang sudah diterapkan.

Daftar tipe adalah kontrak (`EVENT_TYPES` di `apps/web/src/types/contracts.ts`, diekspor ke
`contract.json`); Go menolak mencatat tipe di luar daftar.

| `type` | Payload |
|---|---|
| `task.created` | `{ task }` |
| `task.assigned` | `{ task_id, agent_id, by }` |
| `task.status_changed` | `{ task_id, status, previous_status, assignee_agent_id, reason, run_id }` |
| `task.progress` | `{ task_id, percent, message, agent_id }` (juga saat worker lain mengambil alih) |
| `task.review_requested` | `{ task_id, run_id, summary }` |
| `task.completed` | `{ task_id, run_id, result_chars }` |
| `task.failed` | `{ task_id, run_id, error }` |
| `task.retried` | `{ task_id, new_task_id, by }` |
| `approval.requested` | `{ task_id, approval_request_id, step_key, title, agent_id }` |
| `approval.decided` | `{ task_id, approval_request_id, step_key, decision, by }` |
| `artifact.created` | `{ task_id, artifact }` (tanpa isi) |
| `agent.status_changed` | `{ agent_id, status, previous_status, task_id, peer_agent_id }` |
| `agent.message` | `{ task_id, message_id, agent_id, to_agent_id, content (≤500) }` |
| `agent.created`, `agent.updated` | `{ agent }` |
| `office.updated`, `department.updated`, `workspace.seeded` | objek yang berubah |
| `agent.moved`, `meeting.started`, `meeting.ended` | dicadangkan untuk Phase 5 (belum dipancarkan) |

---

## 6. Perbedaan mock API dan Go API

| Hal | Mock (`apps/web/scripts/mock-api.ts`) | Go (`apps/api`) |
|---|---|---|
| Data | Memori, hilang saat berhenti | PostgreSQL |
| Id | `ws_demo`, `agt_qa`, … | UUID |
| Auth | Tidak ada; selalu pengguna mock | Sesi + RBAC |
| Meja agent baru | `assignDesks()` ulang: agent lama bisa pindah | Meja kosong saja; agent lama tetap |
| Status agent | Diturunkan dari tugas (QA → REVIEWING, …), `--simulate` menggerakkannya | Disimpan; diubah AI Engine lewat `/internal/v1` saat mengerjakan tugas. Seed mengisi status awal yang sesuai tugas contoh |
| Antrean | Tidak ada | Redis Stream `aio:tasks:queued` |

**Divisi exec punya satu meja** (meja 9, lantai atas, hanya role `ceo`/`manager`). Agent exec
lainnya duduk di meja cadangan divisi lain (ralat ADR-005).

Daftar status, transisi, role, divisi, dan meja yang dipakai Go dibangkitkan dari
TypeScript ke `apps/api/internal/contract/contract.json` (`npm run contract:export`) dan
diperiksa CI (`npm run contract:check`).
