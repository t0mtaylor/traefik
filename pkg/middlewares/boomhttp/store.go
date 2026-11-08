package boomhttp

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// Fail-fast valkey client timeouts. Every valkey op here runs OFF the request hot path (the
// background savings publisher only), but these tiny timeouts plus zero command retries
// guarantee a down or churning valkey can never make the publisher block for seconds. This
// mirrors pkg/middlewares/wafqueue/store.go.
const (
	valkeyDialTimeout  = 50 * time.Millisecond
	valkeyReadTimeout  = 50 * time.Millisecond
	valkeyWriteTimeout = 50 * time.Millisecond
	valkeyPoolTimeout  = 100 * time.Millisecond
)

// store is the minimal valkey surface the background savings publisher needs. An interface so a
// nil store degrades to pure no-op and tests can substitute a fake.
type store interface {
	// SetSavings publishes this node's savings JSON under key with a short TTL, so a departing
	// node's entry expires out of the /api/boom aggregate. Fail-soft.
	SetSavings(ctx context.Context, key, val string, ttl time.Duration) error
	// Close releases the client.
	Close() error
}

// valkeyStore is a go-redis-backed store (single node or sentinel-managed master).
type valkeyStore struct {
	c redis.UniversalClient
}

// newValkeyStore builds a valkeyStore. With sentinels it uses a failover client keyed on master;
// otherwise a plain client on addr.
func newValkeyStore(addr string, sentinels []string, master, password string, db int) *valkeyStore {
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
	return &valkeyStore{c: redis.NewUniversalClient(opts)}
}

func (s *valkeyStore) SetSavings(ctx context.Context, key, val string, ttl time.Duration) error {
	return s.c.Set(ctx, key, val, ttl).Err()
}

func (s *valkeyStore) Close() error { return s.c.Close() }
