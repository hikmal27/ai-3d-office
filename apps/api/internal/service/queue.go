package service

import "context"

// QueuedTask adalah pesan antrean saat task masuk QUEUED. AI Engine (Phase 3) membacanya,
// lalu membaca detail task dari GET /internal/v1/tasks/:id.
type QueuedTask struct {
	TaskID      string
	WorkspaceID string
	Sequence    int64
	// Kind: "queued" (masuk antrean), "resume" (persetujuan langkah diputuskan),
	// "reconcile" (dikirim ulang reconciler). AI Engine memperlakukan semuanya sama: klaim
	// tugas, lalu Go yang memutuskan apakah ada yang perlu dikerjakan.
	Kind string
}

// Queue adalah producer antrean (Redis Streams). Database tetap sumber kebenaran: bila
// publish gagal, task tetap QUEUED dan konsumen bisa menyusulnya dari database.
type Queue interface {
	Enabled() bool
	Ping(ctx context.Context) error
	PublishQueued(ctx context.Context, t QueuedTask) error
}

// NopQueue dipakai saat REDIS_URL kosong.
type NopQueue struct{}

func (NopQueue) Enabled() bool                                   { return false }
func (NopQueue) Ping(context.Context) error                      { return nil }
func (NopQueue) PublishQueued(context.Context, QueuedTask) error { return nil }

// publishQueued dipanggil SETELAH commit: pesan antrean tidak boleh menunjuk task yang
// transaksinya batal.
func (s *Service) publishQueued(ctx context.Context, t QueuedTask) {
	if !s.queue.Enabled() {
		return
	}
	if t.Kind == "" {
		t.Kind = "queued"
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.queue.PublishQueued(ctx, t); err != nil {
		s.log.Warn("publish antrean gagal; reconciler akan mengirim ulang", "task_id", t.TaskID, "err", err)
		return
	}
	if _, err := s.pool.Exec(ctx, `UPDATE tasks SET dispatched_at = now() WHERE id = $1`, t.TaskID); err != nil {
		s.log.Warn("dispatched_at gagal dicatat", "task_id", t.TaskID, "err", err)
	}
}
