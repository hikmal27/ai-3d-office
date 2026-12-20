# apps/ai-engine — Python + LangGraph

Supervisor dan specialist agents yang mengerjakan tugas dari Go API. Status tugas dan status
avatar dilaporkan ke Go lewat `/internal/v1`, jadi pekerjaan agent terlihat di kantor 3D.

**Status:** Phase 4: antrean yang aman diulang (klaim + lease di Go, retry dari checkpoint,
dead-letter), kemajuan, persetujuan langkah dari UI, artifact, dan pesan antar-agent.

## Alur

```
Go: tugas QUEUED ──Redis──► worker ──► run_task
                                         │
  supervisor menyusun rencana (JSON) ────┤  task RUNNING, supervisor THINKING
  langkah berisiko? → BLOCKED, tunggu ───┤  interrupt + checkpoint; admin memutuskan di UI
  specialist paralel per gelombang ──────┤  avatar WORKING / COMMUNICATING
  QA memeriksa (bisa minta revisi) ──────┤  task IN_REVIEW, QA REVIEWING
  supervisor menyusun hasil akhir ───────┘  task COMPLETED + result + run_id
```

| Specialist | Agent Go (role) | Dipilih untuk |
|---|---|---|
| supervisor | `orchestrator`, `ceo` | rencana dan hasil akhir |
| research | `researcher` | riset, perbandingan |
| developer | `backend`, `frontend`, `devops` | rancangan teknis, kode |
| marketing | `marketing`, `seo`, `content`, `affiliator` | positioning, kampanye |
| finance | `finance` | anggaran, proyeksi |
| pm | `manager` | rencana kerja, risiko |
| qa | `qa` | review hasil |

Specialist tanpa agent di workspace dikerjakan agent supervisor.

## Provider

Model setiap specialist diambil dari **data agent di Go** (`provider`, `model`, `runtime`),
bukan dari kode. Mengganti model = mengubah agent atau `.env`.

- `runtime: local` / `provider: ollama` → Ollama bila `OLLAMA_ENABLED=true`; bila mati,
  dikerjakan provider cloud (`FALLBACK_TO_CLOUD`) dan dicatat sebagai `(cadangan: …)`.
- `provider: openai` → OpenAI (`OPENAI_API_KEY`, `OPENAI_BASE_URL` untuk server kompatibel).
- provider lain yang belum didukung → provider cloud default, dicatat.

## Antrean dan pemulihan

Antrean Redis bersifat *at-least-once*: pesan bisa ganda. Idempotensi ditegakkan Go, bukan
antrean: worker harus **mengklaim** tugas (`/internal/v1/tasks/:id/claim`) dan mendapat
**lease**. Selama lease hidup tidak ada yang bisa mengklaim lagi, termasuk worker yang sama.

| Kejadian | Yang terjadi |
|---|---|
| Pesan ganda / dua worker | Satu klaim berhasil; sisanya ditolak dan di-ACK |
| Worker mati di tengah tugas | Lease kedaluwarsa → reconciler Go mengirim ulang → worker lain mengklaim (`recover`) dan melanjutkan dari checkpoint |
| Worker mati sebelum klaim | Pesan pending diambil alih (`XAUTOCLAIM`); setelah `MAX_DELIVERIES` → dead-letter |
| Galat sementara (rate limit, timeout, 5xx) | Lease dilepas, jeda, pesan `retry`; lanjut dari checkpoint. Setelah `MAX_ATTEMPTS` → `FAILED` + dead-letter `aio:tasks:dead` |
| Galat permanen (budget, kunci ditolak) | Langsung `FAILED` |
| Pengguna membatalkan | Heartbeat membawa sinyal batal; workflow berhenti sebelum panggilan model berikutnya |
| Redis mati saat Go mempublish | Tugas tetap di database; reconciler mengirim ulang |
| Persetujuan langkah | Tugas `BLOCKED`; admin memutuskan di panel tugas; Go mengirim pesan `resume` |

Tugas `FAILED` diulang dari panel tugas (**Ulangi**): tugas baru dengan `retry_of_task_id`
(ADR-004: status terminal tidak dihidupkan lagi).

## Batas

Semua dari `.env`: timeout per panggilan model, batas waktu per tugas, token budget per tugas
(dihitung dari `usage_metadata` provider, dipakai bersama semua agent), jumlah subtask,
paralelisme, dan jumlah revisi QA. Budget habis atau batas waktu lewat → tugas `FAILED`
dengan alasannya.

## Checkpoint

State workflow disimpan per tugas (`thread_id = task:<id>`) di PostgreSQL, schema
`langgraph`. Proses yang mati di tengah jalan dilanjutkan dari gelombang terakhir yang
selesai; persetujuan bisa diberikan dari proses lain.

## Menjalankan

```bash
make setup                 # venv + dependensi
cp .env.example .env       # isi INTERNAL_SERVICE_TOKEN, OPENAI_API_KEY, DATABASE_URL
make check                 # konfigurasi, provider, Go API, checkpoint
make worker                # kerjakan tugas yang di-"Jalankan" dari kantor 3D
make run TASK=<uuid>       # atau satu tugas dari CLI (klaim seperti worker)
make test                  # tanpa API key: model palsu + Go tiruan
```

Tes checkpoint PostgreSQL berjalan bila `TEST_DATABASE_URL` diisi (schema sementara, dihapus
setelahnya); tes worker bila `TEST_REDIS_URL` diisi (mis. `redis://127.0.0.1:6379/15`, stream
unik per tes).

## Struktur

| Modul | Isi |
|---|---|
| `graph.py` | Workflow LangGraph: plan → gate → schedule/work → qa → finalize |
| `agents.py` | Peran, prompt, pemetaan specialist → agent Go |
| `plan.py` | Parser dan validasi rencana supervisor dan review QA |
| `providers.py` | Provider factory (OpenAI, Ollama, cadangan) |
| `llm.py` | Panggilan model dengan timeout + token budget; model palsu untuk tes |
| `runner.py` | Satu tugas Go: mulai / lanjut dari checkpoint / hasil akhir |
| `go_client.py` | Klien `/internal/v1`, reporter ke Go, heartbeat lease |
| `errors.py` | Galat sementara (diulang) vs permanen |
| `checkpoint.py` | Checkpointer PostgreSQL atau memori |
| `worker.py` | Consumer group Redis: klaim, ACK, pengambilalihan, retry, dead-letter |
| `cli.py` | `aio-engine check / run / worker` |
