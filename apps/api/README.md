# apps/api — Go + Gin

Backend utama AI 3D Office: autentikasi, workspace, RBAC, agent, task, office, queue
producer, dan WebSocket gateway. Pemilik data dan aturan bisnis (ADR-002).

**Status:** belum dimulai — Phase 2 (minggu 3–4).

Kontrak yang harus dipenuhi: [`docs/API-V1.md`](../../docs/API-V1.md). Selama Phase 1,
kontrak ini dilayani mock API di `apps/web/scripts/mock-api.ts`; Go menggantikannya di
alamat yang sama (`API_URL`) tanpa perubahan di frontend.
