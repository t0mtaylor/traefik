package aibots

import (
	"context"
	"time"

	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
)

// healthKeyPrefix + healthTTL control the connection-health heartbeat the background plane
// publishes so /api/aibots can report link state without dialing valkey. The TTL is a few health
// intervals so a node whose valkey link is dead (can't publish) goes stale/absent and the
// dashboard shows it DOWN.
const (
	healthKeyPrefix = "aibots:health:"
	healthTTL       = 30 * time.Second
	healthInterval  = 5 * time.Second
)

// nodeHealth is the heartbeat written to aibots:health:<node>. It is encoded with
// boomcodec.Marshal (BOOM wire) and read back + decoded with boomcodec.Unmarshal by /api/aibots.
// No secret is ever included.
type nodeHealth struct {
	Node          string `json:"node"`
	// Middleware is this heartbeat's middleware name (e.g. ai-bots vs ai-bots-block). The health
	// key is aibots:health:<node>:<middleware> so the monitor and block middlewares in the SAME
	// process no longer clobber each other's heartbeat (they used to share aibots:health:<node>).
	Middleware    string `json:"middleware"`
	// NodeName/Container/Version identify WHICH container on WHICH node published this heartbeat.
	NodeName      string `json:"nodeName"`
	Container     string `json:"container"`
	Version       string `json:"version"`
	TS            int64  `json:"ts"` // heartbeat publish time (ms); staleness is measured from this
	Endpoint      string `json:"endpoint"`
	Mode          string `json:"mode"` // monitor | block
	ListSize      int64  `json:"listSize"`
	LastRefreshMs int64  `json:"lastRefreshMs"`
	RefreshSource string `json:"refreshSource"` // embedded | remote
	LastError     string `json:"lastError"`
	LastErrorMs   int64  `json:"lastErrorMs"`
	AuthConfigured bool  `json:"authConfigured"`
	DB            int    `json:"db"`
}

// healthLoop publishes the heartbeat every interval (off the request path). A departing node is
// not given a final heartbeat — it SHOULD go stale.
func (a *aiBots) healthLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = healthInterval
	}
	a.publishHealth(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.publishHealth(ctx)
		}
	}
}

// publishHealth writes one heartbeat, encoded with boomcodec.Marshal. Best-effort: on a down
// valkey the SET fails (bounded by a tiny timeout) and the key goes stale ⇒ DOWN on the dashboard.
func (a *aiBots) publishHealth(ctx context.Context) {
	if a.store == nil || a.stats == nil {
		return
	}
	mode := "block"
	if a.monitor {
		mode = "monitor"
	}
	a.refreshMu.Lock()
	lastErr := a.lastRefreshErr
	lastErrMs := a.lastRefreshErrMs
	src := a.refreshSource
	lastRefresh := a.lastRefreshMs
	a.refreshMu.Unlock()

	id := instanceinfo.Get()
	h := nodeHealth{
		Node:           a.stats.node,
		Middleware:     a.name,
		NodeName:       id.NodeName,
		Container:      id.Container,
		Version:        id.Version,
		TS:             time.Now().UnixMilli(),
		Endpoint:       a.valkeyEndpoint,
		Mode:           mode,
		ListSize:       int64(a.matcher.len()),
		LastRefreshMs:  lastRefresh,
		RefreshSource:  src,
		LastError:      lastErr,
		LastErrorMs:    lastErrMs,
		AuthConfigured: a.authConfigured,
		DB:             a.valkeyDB,
	}
	b, err := boomcodec.MarshalWire(h)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyDialTimeout+valkeyWriteTimeout)
	defer cancel()
	_ = a.store.SetHealth(cctx, healthKeyPrefix+a.stats.node+":"+a.name, b, healthTTL)
}
