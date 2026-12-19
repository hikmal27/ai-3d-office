-- Hasil akhir tugas dari AI Engine (Phase 3). Ringkasan per run tetap di agent_runs.summary;
-- kolom ini menyimpan keluaran final yang ditampilkan ke pengguna.
ALTER TABLE tasks ADD COLUMN result text CHECK (length(result) <= 20000);
