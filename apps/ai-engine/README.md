# apps/ai-engine — Python + LangGraph

Supervisor dan specialist agents yang mengerjakan tugas dari Go API. Status tugas dan status
avatar dilaporkan ke Go lewat `/internal/v1`, jadi pekerjaan agent terlihat di kantor 3D.

**Status:** Phase 3. Antrean minimum (Redis Streams) sudah ada; retry, dead-letter, dan
streaming event menyusul di Phase 4.

## Alur

```
Go: tugas QUEUED ──Redis──► worker ──► run_task
                                         │
  supervisor menyusun rencana (JSON) ────┤  task RUNNING, supervisor THINKING
  langkah berisiko? → BLOCKED, tunggu ───┤  interrupt + checkpoint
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
make run TASK=<uuid>       # atau satu tugas QUEUED dari CLI
.venv/bin/python -m aio_engine run <uuid> --approve s2   # lanjutkan yang menunggu persetujuan
make test                  # tanpa API key: model palsu + Go tiruan
```

Tes checkpoint PostgreSQL berjalan bila `TEST_DATABASE_URL` diisi (schema sementara, dihapus
setelahnya).

## Struktur

| Modul | Isi |
|---|---|
| `graph.py` | Workflow LangGraph: plan → gate → schedule/work → qa → finalize |
| `agents.py` | Peran, prompt, pemetaan specialist → agent Go |
| `plan.py` | Parser dan validasi rencana supervisor dan review QA |
| `providers.py` | Provider factory (OpenAI, Ollama, cadangan) |
| `llm.py` | Panggilan model dengan timeout + token budget; model palsu untuk tes |
| `runner.py` | Satu tugas Go: mulai / lanjut dari checkpoint / hasil akhir |
| `go_client.py` | Klien `/internal/v1` dan reporter status ke Go |
| `checkpoint.py` | Checkpointer PostgreSQL atau memori |
| `worker.py` | Konsumen Redis Stream `aio:tasks:queued` |
| `cli.py` | `aio-engine check / run / worker` |
