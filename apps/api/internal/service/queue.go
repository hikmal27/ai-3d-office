package service

import "context"

// QueuedTask adalah pesan antrean saat task masuk QUEUED. AI Engine (Phase 3) membacanya,
// lalu membaca detail task dari GET /internal/v1/tasks/:id.
type QueuedTask struct {
	TaskID      string
	WorkspaceID string
	Sequence    int64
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
	if err := s.queue.PublishQueued(context.WithoutCancel(ctx), t); err != nil {
		s.log.Warn("publish antrean gagal; task tetap QUEUED di database", "task_id", t.TaskID, "err", err)
	}
}
