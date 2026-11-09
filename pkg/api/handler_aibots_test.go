package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/config/runtime"
	"github.com/traefik/traefik/v3/pkg/config/static"
)

// aibotsTestPassword must never appear in the /api/aibots payload.
const aibotsTestPassword = "test-aibots-pw-DO-NOT-LEAK"

type mockAIBotsReader struct {
	nodes     map[string]*aibotsNode
	nodesErr  error
	health    map[string][]byte
	healthErr error
	closed    bool
}

func (m *mockAIBotsReader) StatsByNode(_ context.Context, _ string) (map[string]*aibotsNode, error) {
	return m.nodes, m.nodesErr
}
func (m *mockAIBotsReader) Health(_ context.Context, _ string) (map[string][]byte, error) {
	return m.health, m.healthErr
}
func (m *mockAIBotsReader) Close() error { m.closed = true; return nil }

func aibotsTestHandler(t *testing.T, reader aibotsReader, valkeyAddr string, withMW bool) *Handler {
	t.Helper()
	t.Setenv("AIBOTS_VALKEY_ADDR", "")
	t.Setenv("AIBOTS_VALKEY_SENTINELS", "")
	rtConf := &runtime.Configuration{Middlewares: map[string]*runtime.MiddlewareInfo{}}
	if withMW {
		mode := "monitor"
		rtConf.Middlewares["aibots@file"] = &runtime.MiddlewareInfo{
			Middleware: &dynamic.Middleware{
				AIBots: &dynamic.AIBots{
					ValkeyAddr:     valkeyAddr,
					ValkeyPassword: aibotsTestPassword,
					StatsPrefix:    "aibots:stats:",
					Mode:           &mode,
				},
			},
		}
	}
	h := New(static.Configuration{API: &static.API{}, Global: &static.Global{}}, rtConf)
	h.aibotsStore = reader
	return h
}

func TestGetAIBots_ReturnsLiveState(t *testing.T) {
	reader := &mockAIBotsReader{
		nodes: map[string]*aibotsNode{
			"mx01": {
				Monitored: 100, Matched: 100, Blocked: 0, Scoped: 40, ListSize: 203, LastRefresh: 1730000000000,
				Cat:      map[string]int64{"ai-training": 70, "ai-search": 30},
				BlockCat: map[string]int64{},
				HP:       map[string]int64{"ai-training": 5},
				Referral: map[string]int64{"openai.com": 12},
			},
			"mx02": {
				Monitored: 50, Matched: 50, Scoped: 10, ListSize: 203,
				Cat:      map[string]int64{"ai-training": 50},
				BlockCat: map[string]int64{},
				HP:       map[string]int64{},
				Referral: map[string]int64{"openai.com": 3, "claude.ai": 1},
			},
		},
	}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	raw, _ := io.ReadAll(resp.Body)
	var out AIBotsResponse
	require.NoError(t, json.Unmarshal(raw, &out))

	assert.True(t, out.Enabled)
	assert.False(t, out.Degraded)
	assert.Equal(t, "monitor", out.Mode)
	assert.Equal(t, "aibots@file", out.Middleware)
	assert.Equal(t, int64(150), out.Totals.Matched)
	assert.Equal(t, int64(150), out.Totals.Monitored)
	assert.Equal(t, int64(50), out.Totals.Scoped)
	assert.Equal(t, int64(203), out.List.Size)

	// byCategory aggregated swarm-wide; ai-training is the biggest and is flagged high-priority.
	var training *aibotsCategory
	for i := range out.ByCategory {
		if out.ByCategory[i].Category == "ai-training" {
			training = &out.ByCategory[i]
		}
	}
	require.NotNil(t, training)
	assert.Equal(t, int64(120), training.Matched)
	assert.True(t, training.HighPriority)

	// referrals aggregated + sorted by count.
	require.NotEmpty(t, out.Referrals)
	assert.Equal(t, "openai.com", out.Referrals[0].Host)
	assert.Equal(t, int64(15), out.Referrals[0].Count)

	assert.NotContains(t, string(raw), aibotsTestPassword)
}

func TestGetAIBots_EnabledGate(t *testing.T) {
	// No AIBots middleware in the runtime config ⇒ enabled:false (the nav tab stays hidden).
	reader := &mockAIBotsReader{nodes: map[string]*aibotsNode{}}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", false)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	assert.False(t, out.Enabled)
}

func TestGetAIBots_FailSoftWhenValkeyDown(t *testing.T) {
	reader := &mockAIBotsReader{nodesErr: errors.New("dial tcp: connection refused")}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()

	// Never 500 the dashboard.
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	assert.True(t, out.Degraded)
	assert.NotEmpty(t, out.Reason)
	// Mode + config are still reported from the runtime config.
	assert.Equal(t, "monitor", out.Mode)
	assert.Equal(t, "ttdf-valkey-master:6379", out.Config.Endpoint)
	assert.True(t, out.Config.AuthConfigured)
	assert.Equal(t, "down", out.ConnectionAgg.State)
}

func TestGetAIBots_BoomcodecHeartbeatRoundTrip(t *testing.T) {
	now := time.Now().UnixMilli()
	// BOOM-encoded heartbeat (what the middleware actually publishes).
	boomHB, err := boomcodec.Marshal(map[string]any{
		"node": "mx01", "ts": now, "endpoint": "ttdf-valkey-master:6379", "mode": "monitor",
		"listSize": int64(203), "lastRefreshMs": now, "refreshSource": "embedded",
	})
	require.NoError(t, err)
	// JSON heartbeat (Unmarshal must transparently fall back) with a recent refresh error.
	jsonHB, _ := json.Marshal(map[string]any{
		"node": "mx02", "ts": now, "endpoint": "ttdf-valkey-master:6379", "mode": "monitor",
		"lastError": "remote list fetch: unexpected status 503", "lastErrorMs": now,
	})

	reader := &mockAIBotsReader{
		nodes: map[string]*aibotsNode{
			"mx01": {Matched: 10, Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{}},
			"mx02": {Matched: 8, Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{}},
		},
		health: map[string][]byte{
			"aibots:health:mx01": boomHB,
			"aibots:health:mx02": jsonHB,
		},
	}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))

	require.Contains(t, out.Connection, "mx01")
	assert.Equal(t, "connected", out.Connection["mx01"].State)
	assert.Equal(t, "embedded", out.Connection["mx01"].RefreshSource)
	// List size was recovered from the BOOM heartbeat.
	assert.Equal(t, int64(203), out.List.Size)

	require.Contains(t, out.Connection, "mx02")
	// mx02 has a recent refresh error ⇒ degraded.
	assert.Equal(t, "degraded", out.Connection["mx02"].State)
	// Aggregate: worst state wins.
	assert.Equal(t, "degraded", out.ConnectionAgg.State)
}

// TestGetAIBots_PerMiddlewareModesAndServedBy proves the "stuck on monitor" fix: the monitor and
// block middlewares run in the SAME process but publish to DISTINCT per-middleware health keys
// (aibots:health:<node>:<middleware>), so /api/aibots lists BOTH with their own mode. It also
// asserts the additive servedBy provenance envelope is present.
func TestGetAIBots_PerMiddlewareModesAndServedBy(t *testing.T) {
	now := time.Now().UnixMilli()
	mon, err := boomcodec.Marshal(map[string]any{
		"node": "mx01", "middleware": "ai-bots", "mode": "monitor", "ts": now,
		"nodeName": "mx01", "container": "abc123def456", "version": "v3.7.17",
		"endpoint": "ttdf-valkey-master:6379",
	})
	require.NoError(t, err)
	blk, err := boomcodec.Marshal(map[string]any{
		"node": "mx01", "middleware": "ai-bots-block", "mode": "block", "ts": now,
		"nodeName": "mx01", "container": "abc123def456", "version": "v3.7.17",
		"endpoint": "ttdf-valkey-master:6379",
	})
	require.NoError(t, err)

	reader := &mockAIBotsReader{
		nodes: map[string]*aibotsNode{
			"mx01": {Matched: 5, Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{}},
		},
		health: map[string][]byte{
			"aibots:health:mx01:ai-bots":       mon,
			"aibots:health:mx01:ai-bots-block": blk,
		},
	}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))

	// BOTH middlewares appear, each with its own mode (not a single collapsed mode).
	modes := map[string]string{}
	for _, mw := range out.Middlewares {
		modes[mw.Middleware] = mw.Mode
		assert.Equal(t, "mx01", mw.NodeName)
		assert.Equal(t, "abc123def456", mw.Container)
		assert.Equal(t, "v3.7.17", mw.Version)
	}
	assert.Equal(t, "monitor", modes["ai-bots"], "monitor middleware must report monitor")
	assert.Equal(t, "block", modes["ai-bots-block"], "block middleware must report block (regression: was stuck on monitor)")

	// Per-node connection carries the node provenance.
	require.Contains(t, out.Connection, "mx01")
	assert.Equal(t, "mx01", out.Connection["mx01"].NodeName)
	assert.Equal(t, "abc123def456", out.Connection["mx01"].Container)
	assert.Equal(t, "v3.7.17", out.Connection["mx01"].Version)

	// servedBy identifies the container that answered THIS request (additive envelope).
	assert.NotEmpty(t, out.ServedBy.Container)
	assert.NotEmpty(t, out.ServedBy.NodeName)
}

// TestGetAIBots_UsageMapping checks the additive usage map is served: a router referencing the
// aibots middleware shows up under it with the right protocol/tls/entryPoints.
func TestGetAIBots_UsageMapping(t *testing.T) {
	t.Setenv("AIBOTS_VALKEY_ADDR", "")
	t.Setenv("AIBOTS_VALKEY_SENTINELS", "")
	mode := "monitor"
	rtConf := &runtime.Configuration{
		Middlewares: map[string]*runtime.MiddlewareInfo{
			"ai-bots@file": {Middleware: &dynamic.Middleware{AIBots: &dynamic.AIBots{ValkeyAddr: "ttdf-valkey-master:6379", Mode: &mode}}},
		},
		Routers: map[string]*runtime.RouterInfo{
			"web-https@file": {
				Router: &dynamic.Router{
					EntryPoints: []string{"https"},
					Middlewares: []string{"ai-bots@file"},
					Service:     "web",
					Rule:        "Host(`a.example`)",
					TLS:         &dynamic.RouterTLSConfig{},
				},
				Status: runtime.StatusEnabled,
			},
		},
	}
	h := New(static.Configuration{API: &static.API{}, Global: &static.Global{}}, rtConf)
	h.aibotsStore = &mockAIBotsReader{nodes: map[string]*aibotsNode{}}
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))

	require.Contains(t, out.Usage, "ai-bots@file")
	require.Len(t, out.Usage["ai-bots@file"], 1)
	assert.Equal(t, "http", out.Usage["ai-bots@file"][0].Protocol)
	assert.True(t, out.Usage["ai-bots@file"][0].TLS)
	assert.Equal(t, []string{"https"}, out.Usage["ai-bots@file"][0].EntryPoints)
	assert.Equal(t, "web-https@file", out.Usage["ai-bots@file"][0].Router)
}

func TestGetAIBots_StaleHeartbeatIsDown(t *testing.T) {
	old := time.Now().UnixMilli() - 120000
	hb, _ := boomcodec.Marshal(map[string]any{"node": "mx01", "ts": old, "mode": "monitor"})
	reader := &mockAIBotsReader{
		nodes:  map[string]*aibotsNode{"mx01": {Matched: 1, Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{}}},
		health: map[string][]byte{"aibots:health:mx01": hb},
	}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.Contains(t, out.Connection, "mx01")
	assert.True(t, out.Connection["mx01"].Stale)
	assert.Equal(t, "down", out.Connection["mx01"].State)
}

func TestGetAIBots_DegradedWhenNoConnection(t *testing.T) {
	h := aibotsTestHandler(t, nil, "", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	assert.True(t, out.Degraded)
}

func TestGetAIBots_ReadOnlyRejectsMutatingMethods(t *testing.T) {
	h := aibotsTestHandler(t, &mockAIBotsReader{}, "127.0.0.1:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, err := http.NewRequest(method, server.URL+"/api/aibots", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, "%s /api/aibots must be rejected (read-only)", method)
	}
}

// TestGetAIBots_ByBotAggregation: per-bot counters are aggregated swarm-wide, sorted by blocked
// desc, with category/highPriority preserved; blockedToday sums the per-day buckets.
func TestGetAIBots_ByBotAggregation(t *testing.T) {
	today := time.Now().UTC().Format("20060102")
	reader := &mockAIBotsReader{
		nodes: map[string]*aibotsNode{
			"mx01": {
				Matched: 30, Blocked: 20,
				Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{},
				Bot: map[string]*aibotsBotCount{
					"GPTBot":     {Category: "ai-training", HighPriority: false, Matched: 10, Blocked: 5},
					"Bytespider": {Category: "ai-training", HighPriority: true, Matched: 20, Blocked: 15},
				},
				BlockedByDay: map[string]int64{today: 20},
			},
			"mx02": {
				Matched: 7, Blocked: 3,
				Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{},
				Bot:          map[string]*aibotsBotCount{"GPTBot": {Category: "ai-training", Matched: 7, Blocked: 3}},
				BlockedByDay: map[string]int64{today: 3},
			},
		},
	}
	h := aibotsTestHandler(t, reader, "ttdf-valkey-master:6379", true)
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/aibots")
	require.NoError(t, err)
	defer resp.Body.Close()
	var out AIBotsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))

	require.Len(t, out.ByBot, 2)
	// Sorted by blocked desc: Bytespider (15) before GPTBot (5+3=8).
	assert.Equal(t, "Bytespider", out.ByBot[0].Name)
	assert.Equal(t, int64(15), out.ByBot[0].Blocked)
	assert.Equal(t, int64(20), out.ByBot[0].Matched)
	assert.True(t, out.ByBot[0].HighPriority)
	assert.Equal(t, "ai-training", out.ByBot[0].Category)
	assert.Equal(t, "GPTBot", out.ByBot[1].Name)
	assert.Equal(t, int64(8), out.ByBot[1].Blocked)
	assert.Equal(t, int64(17), out.ByBot[1].Matched)
	assert.False(t, out.ByBot[1].HighPriority)
	// blocked today summed across nodes.
	assert.Equal(t, int64(23), out.BlockedToday)
}
