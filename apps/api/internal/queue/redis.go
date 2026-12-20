// Package queue adalah producer antrean task di Redis Streams.
package queue

import (
	"context"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

// StreamQueued: satu pesan per task yang masuk QUEUED. Konsumen (AI Engine, Phase 3) memakai
// consumer group; pesan hanya berisi id, detailnya dibaca dari API.
const StreamQueued = "aio:tasks:queued"

// Panjang maksimal stream (perkiraan, MAXLEN ~): pesan lama dibuang, database tetap
// sumber kebenaran.
const maxLen = 10000

type Redis struct {
	c *redis.Client
}

// NewRedis membuka klien dari URL redis://… . Koneksi dicoba saat Ping, bukan di sini: API
// tetap hidup walau Redis mati (task tetap QUEUED di database).
func NewRedis(url string) (*Redis, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("REDIS_URL tidak valid: %w", err)
	}
	return &Redis{c: redis.NewClient(opt)}, nil
}

func (r *Redis) Enabled() bool                  { return true }
func (r *Redis) Ping(ctx context.Context) error { return r.c.Ping(ctx).Err() }
func (r *Redis) Close() error                   { return r.c.Close() }

func (r *Redis) PublishQueued(ctx context.Context, t service.QueuedTask) error {
	return r.c.XAdd(ctx, &redis.XAddArgs{
		Stream: StreamQueued,
		MaxLen: maxLen,
		Approx: true,
		Values: map[string]any{
			"task_id":      t.TaskID,
			"workspace_id": t.WorkspaceID,
			"sequence":     strconv.FormatInt(t.Sequence, 10),
			"kind":         t.Kind,
		},
	}).Err()
}

var _ service.Queue = (*Redis)(nil)
