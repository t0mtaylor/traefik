package aibots

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// statsTTL bounds how long per-node stat keys survive without a flush, so a node that leaves the
// swarm eventually drops out of the dashboard aggregate.
const statsTTL = time.Hour

// Fail-fast valkey client timeouts, mirroring pkg/middlewares/wafqueue/store.go. Every valkey op
// runs OFF the request hot path (background stats flush + health heartbeat), but these tiny
// timeouts plus zero command retries guarantee a down/churning valkey can never stall a
// background worker.
const (
	valkeyDialTimeout  = 50 * time.Millisecond
	valkeyReadTimeout  = 50 * time.Millisecond
	valkeyWriteTimeout = 50 * time.Millisecond
	valkeyPoolTimeout  = 100 * time.Millisecond
)

// Store is the minimal valkey surface the background plane needs. It is an interface so tests can
// substitute a fake and so a nil Store degrades to pure fail-open (counters stay local-only).
type Store interface {
	// FlushStats mirrors the hot-path counters: each incr entry is applied as INCRBY (cumulative),
	// each set entry as SET (absolute gauge), all with a sliding TTL so dead nodes expire.
	FlushStats(ctx context.Context, incr map[string]int64, set map[string]int64) error
	// SetHealth publishes the connection-health heartbeat (a small encoded blob) under key with a
	// short TTL, so /api/aibots can report link state from this cached value.
	SetHealth(ctx context.Context, key string, val []byte, ttl time.Duration) error
	// Close releases the client.
	Close() error
}

// ValkeyStore is a go-redis-backed Store (single node or sentinel-managed master).
type ValkeyStore struct {
	c redis.UniversalClient
}

// NewValkeyStore builds a ValkeyStore. Sentinels ⇒ failover client; otherwise a plain client.
func NewValkeyStore(addr string, sentinels []string, master, password string, db int) *ValkeyStore {
	opts := &redis.UniversalOptions{
		Password:              password,
		DB:                    db,
		DialTimeout:           valkeyDialTimeout,
		ReadTimeout:           valkeyReadTimeout,
		WriteTimeout:          valkeyWriteTimeout,
		PoolTimeout:           valkeyPoolTimeout,
		MaxRetries:            -1, // go-redis: -1 disables retries entirely
		ContextTimeoutEnabled: true,
	}
	if len(sentinels) > 0 {
		opts.Addrs = sentinels
		opts.MasterName = master
	} else {
		opts.Addrs = []string{addr}
	}
	return &ValkeyStore{c: redis.NewUniversalClient(opts)}
}

// FlushStats implements Store.
func (s *ValkeyStore) FlushStats(ctx context.Context, incr map[string]int64, set map[string]int64) error {
	if len(incr) == 0 && len(set) == 0 {
		return nil
	}
	pipe := s.c.Pipeline()
	for k, d := range incr {
		pipe.IncrBy(ctx, k, d)
		pipe.Expire(ctx, k, statsTTL)
	}
	for k, v := range set {
		pipe.Set(ctx, k, v, statsTTL)
	}
	_, err := pipe.Exec(ctx)
	return err
}

// SetHealth implements Store.
func (s *ValkeyStore) SetHealth(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	return s.c.Set(ctx, key, val, ttl).Err()
}

// Close implements Store.
func (s *ValkeyStore) Close() error { return s.c.Close() }
