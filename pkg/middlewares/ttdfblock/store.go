package ttdfblock

import (
	"context"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// statsTTL bounds how long per-node stat keys survive without a flush, so a node that leaves the
// swarm eventually drops out of the dashboard aggregate.
const statsTTL = time.Hour

// Store is the minimal valkey surface the submit loop and refresher need. It is an interface so
// tests can substitute a fake and so a nil Store degrades to pure fail-open (no submission).
type Store interface {
	// SubmitOnce is the cluster-wide single-flight guard: SET key <ts> NX EX ttl. It returns
	// true ONLY for the winning task; a concurrent/repeat attempt within the window returns
	// false. This is what makes only one of the 3 swarm tasks actually submit an offending IP.
	SubmitOnce(ctx context.Context, key string, ttl time.Duration) (bool, error)
	// ReleaseSubmit deletes a dedupe key so a FAILED submission can be retried by a later hit
	// (bounded by the global rate cap + breaker). Best-effort.
	ReleaseSubmit(ctx context.Context, key string) error
	// RateAllow enforces the global (swarm-wide) submission rate: INCR key, EXPIRE on first use,
	// allow while the count is <= limit. A valkey error returns allow=true (fail-open).
	RateAllow(ctx context.Context, key string, limit int, window time.Duration) (bool, error)
	// PushRecent LPUSHes a recent-submission JSON/BOOM blob and LTRIMs the list to cap entries.
	PushRecent(ctx context.Context, key, blob string, cap int64) error
	// KillSwitch reads the out-of-band valkey kill key; true ⇒ submission globally disabled.
	KillSwitch(ctx context.Context, key string) (bool, error)
	// Members returns the union of all set members across keys (SMEMBERS). Missing keys are
	// treated as empty, not an error.
	Members(ctx context.Context, keys []string) ([]string, error)
	// FlushStats mirrors the counters to valkey (INCRBY deltas + SET gauges, all with a sliding
	// TTL). Off the request path, fail-open.
	FlushStats(ctx context.Context, incr map[string]int64, set map[string]int64) error
	// SetHealth publishes the connection-health heartbeat under key with a short TTL.
	SetHealth(ctx context.Context, key, val string, ttl time.Duration) error
	// Close releases the client.
	Close() error
}

// Fail-fast valkey client timeouts. Every op runs OFF the request hot path, but these tiny
// timeouts plus zero command retries guarantee a down/churning valkey can never make a
// background worker block for seconds and pile up behind the bounded submit channel.
const (
	valkeyDialTimeout  = 50 * time.Millisecond
	valkeyReadTimeout  = 50 * time.Millisecond
	valkeyWriteTimeout = 50 * time.Millisecond
	valkeyPoolTimeout  = 100 * time.Millisecond
)

// ValkeyStore is a go-redis-backed Store.
type ValkeyStore struct {
	c redis.UniversalClient
}

// NewValkeyStore builds a ValkeyStore. When sentinels are provided it uses a failover client
// keyed on master; otherwise a plain client on addr.
func NewValkeyStore(addr string, sentinels []string, master, password string, db int) *ValkeyStore {
	opts := &redis.UniversalOptions{
		Password:              password,
		DB:                    db,
		DialTimeout:           valkeyDialTimeout,
		ReadTimeout:           valkeyReadTimeout,
		WriteTimeout:          valkeyWriteTimeout,
		PoolTimeout:           valkeyPoolTimeout,
		MaxRetries:            -1,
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

// SubmitOnce implements Store.
func (s *ValkeyStore) SubmitOnce(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		ttl = time.Hour
	}
	return s.c.SetNX(ctx, key, time.Now().UnixMilli(), ttl).Result()
}

// ReleaseSubmit implements Store.
func (s *ValkeyStore) ReleaseSubmit(ctx context.Context, key string) error {
	return s.c.Del(ctx, key).Err()
}

// RateAllow implements Store. INCR then EXPIRE on first use (count==1). Fail-open on error.
func (s *ValkeyStore) RateAllow(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	if limit <= 0 {
		return true, nil
	}
	if window <= 0 {
		window = time.Minute
	}
	n, err := s.c.Incr(ctx, key).Result()
	if err != nil {
		return true, err // fail-open: never block a submit on a rate-key error
	}
	if n == 1 {
		_ = s.c.Expire(ctx, key, window).Err()
	}
	return n <= int64(limit), nil
}

// PushRecent implements Store.
func (s *ValkeyStore) PushRecent(ctx context.Context, key, blob string, capN int64) error {
	pipe := s.c.Pipeline()
	pipe.LPush(ctx, key, blob)
	if capN > 0 {
		pipe.LTrim(ctx, key, 0, capN-1)
	}
	pipe.Expire(ctx, key, statsTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// KillSwitch implements Store.
func (s *ValkeyStore) KillSwitch(ctx context.Context, key string) (bool, error) {
	v, err := s.c.Get(ctx, key).Result()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "1" || v == "true" || v == "on" || v == "yes", nil
}

// Members implements Store.
func (s *ValkeyStore) Members(ctx context.Context, keys []string) ([]string, error) {
	var out []string
	for _, k := range keys {
		vals, err := s.c.SMembers(ctx, k).Result()
		if err != nil {
			if err == redis.Nil {
				continue
			}
			return out, err
		}
		out = append(out, vals...)
	}
	return out, nil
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
func (s *ValkeyStore) SetHealth(ctx context.Context, key, val string, ttl time.Duration) error {
	return s.c.Set(ctx, key, val, ttl).Err()
}

// Close implements Store.
func (s *ValkeyStore) Close() error { return s.c.Close() }
