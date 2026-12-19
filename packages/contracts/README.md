# packages/contracts — kontrak lintas service

Status agent/task, bentuk data `/api/v1`, dan event envelope yang dipakai bersama
oleh web, Go API, dan AI Engine.

**Status:** sumber kebenaran sementara masih di
[`apps/web/src/types/contracts.ts`](../../apps/web/src/types/contracts.ts) dan
[`docs/API-V1.md`](../../docs/API-V1.md).

Dipindah ke sini saat Go mulai membutuhkannya (awal Phase 2), dalam bentuk yang bisa
dibaca ketiga bahasa (JSON Schema / OpenAPI), dengan tipe TypeScript dan Go
dibangkitkan darinya. Memindahkan file `.ts` saja tidak cukup: Go dan Python tidak
bisa membacanya, dan Next.js memerlukan npm workspaces untuk mengimpor kode di luar
`apps/web`.
