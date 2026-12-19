# apps/api — Go + Gin

Backend utama AI 3D Office: autentikasi, workspace, RBAC, divisi, agent, task, kantor,
dan producer antrean. Pemilik data dan aturan bisnis (ADR-002). Kontrak HTTP-nya:
[`docs/API-V1.md`](../../docs/API-V1.md) — sama dengan mock API di
`apps/web/scripts/mock-api.ts`, ditambah login.

**Status:** Phase 2.

## Menjalankan

Butuh Go 1.26 (toolchain diunduh otomatis oleh `go`), PostgreSQL 13+, dan Redis (opsional).

```bash
cd apps/api
cp .env.example .env        # isi DATABASE_URL, REDIS_URL
make migrate                # buat/upgrade skema (aman diulang)
make seed                   # admin + workspace demo + 7 agent + tugas contoh (aman diulang)
make run                    # http://127.0.0.1:8080/api/v1
```

Lalu di terminal lain jalankan frontend seperti biasa (`cd apps/web && npm run dev`). Next
meneruskan `/api/v1/*` ke `API_URL` (default `127.0.0.1:8080`), jadi Go langsung
menggantikan mock API. Frontend menampilkan layar masuk; pakai email dan kata sandi admin
dari `make seed`.

Pengguna lain (untuk mencoba RBAC):

```bash
AIO_USER_PASSWORD='kata-sandi-panjang' go run ./cmd/api user add \
  -email viewer@example.com -name Viewer -workspace demo -role viewer
```

## Tes

```bash
make test               # unit test: kontrak, kebijakan meja, CHECK SQL, middleware
make test-integration   # + seluruh API terhadap PostgreSQL (TEST_DATABASE_URL)
```

Integration test membuat schema `aio_test_*` sendiri dan menghapusnya, jadi aman di
database bersama. `TEST_KEEP_SCHEMA=1` mempertahankan schema untuk diperiksa.

## Struktur

```text
cmd/api/              entrypoint: serve, migrate, seed, user add
internal/config/      environment + .env
internal/contract/    contract.json (DIBANGKITKAN dari TypeScript, npm run contract:export)
internal/office/      kebijakan meja (port assignDesks, diuji terhadap keluaran TS)
internal/db/          pool pgx + migration tertanam (migrations/NNNN_*.sql)
internal/service/     aturan bisnis + SQL; setiap operasi tenant memeriksa keanggotaan
internal/api/         Gin: rute, middleware (sesi, CSRF, token internal), error
internal/queue/       producer Redis Streams (aio:tasks:queued)
```

## Keputusan penting

- **Kontrak dari TypeScript.** Status, transisi task, role, divisi, dan meja dibaca dari
  `internal/contract/contract.json` yang dibangkitkan dari `apps/web` dan diperiksa CI.
  Jangan menyalin daftar itu ke kode Go.
- **Isolasi workspace dua lapis.** Service memeriksa keanggotaan sebelum membaca, dan
  database memakai foreign key komposit `(id, workspace_id)` sehingga relasi lintas
  workspace ditolak walau kodenya salah. Orang luar mendapat 404, bukan 403.
- **Sesi.** Cookie httpOnly `aio_session` (SameSite=Lax), token disimpan sebagai hash
  SHA-256. Permintaan yang mengubah data wajib `Content-Type: application/json` (CSRF).
- **Migration** tidak boleh diedit setelah diterapkan (checksum diperiksa); buat file
  `NNNN_*.sql` baru.
- **Antrean** hanya pemberitahuan: database sumber kebenaran, publish setelah commit.
