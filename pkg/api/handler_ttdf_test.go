package api

import (
	"context"
	"encoding/json"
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

// ttdfTestAPIKey / ttdfTestPassword are sentinel secrets in the test config; they must NEVER
// appear in the /api/ttdf payload (the handler exposes only "configured" booleans).
const (
	ttdfTestAPIKey   = "ttdf-api-key-DO-NOT-LEAK"
	ttdfTestPassword = "ttdf-valkey-pw-DO-NOT-LEAK"
)

// mockTTDFReader is a pure read-only fake. The ttdfReader interface exposes no mutating method,
// so read-only is guaranteed at the type level.
type mockTTDFReader struct {
	nodes    map[string]*ttdfNode
	nodesErr error
	recent   []ttdfRecent
	dedupe   int64
	health   map[string]string
	killOn   bool
	closed   bool
}

func (m *mockTTDFReader) StatsByNode(_ context.Context, _ string) (map[string]*ttdfNode, error) {
	return m.nodes, m.nodesErr
}
func (m *mockTTDFReader) Recent(_ context.Context, _ string, limit int) ([]ttdfRecent, error) {
	if len(m.recent) > limit {
		return m.recent[:limit], nil
	}
	return m.recent, nil
}
func (m *mockTTDFReader) DedupeWindow(_ context.Context, _ string) (int64, error) {
	return m.dedupe, nil
}
func (m *mockTTDFReader) Health(_ context.Context, _ string) (map[string]string, error) {
	return m.health, nil
}
func (m *mockTTDFReader) KillSwitch(_ context.Context, _ string) (bool, error) {
	return m.killOn, nil
}
func (m *mockTTDFReader) Close() error { m.closed = true; return nil }

func ttdfTestHandler(t *testing.T, reader ttdfReader, valkeyAddr string, withMW bool) *Handler {
	t.Helper()
	t.Setenv("TTDF_VALKEY_ADDR", "")
	t.Setenv("TTDF_VALKEY_SENTINELS", "")
	rtConf := &runtime.Configuration{Middlewares: map[string]*runtime.MiddlewareInfo{}}
	if withMW {
		rtConf.Middlewares["ttdf@file"] = &runtime.MiddlewareInfo{
			Middleware: &dynamic.Middleware{
				TTDFBlock: &dynamic.TTDFBlock{
					ValkeyAddr:     valkeyAddr,
					ValkeyPassword: ttdfTestPassword,
					APIKey:         ttdfTestAPIKey,
					APIEndpoint:    "https://ttdf.thetomtaylor.co.uk/api/webhook.php",
					StatsPrefix:    "ttdf:stats:",
					Jail:           "traefik",
					Monitor:        bptr(true),
				},
			},
		}
	}
	h := New(static.Configuration{API: &static.API{}, Global: &static.Global{}}, rtConf)
	h.ttdfStore = reader
	return h
}

func doGetTTDF(t *testing.T, h *Handler) TTDFResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://tfmx/api/ttdf", nil)
	rr := httptest.NewRecorder()
	h.getTTDF(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	var resp TTDFResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	return resp
}

func TestGetTTDF_ReturnsLiveState(t *testing.T) {
	// A BOOM-encoded heartbeat (proving the boomcodec round-trip the handler relies on).
	healthBlob, err := boomcodec.Marshal(map[string]any{
		"node":             "mx01",
		"ts":               time.Now().UnixMilli(),
		"endpoint":         "ttdf-valkey:6379",
		"apiEndpoint":      "https://ttdf.thetomtaylor.co.uk/api/webhook.php",
		"mode":             "monitor",
		"breakerState":     "closed",
		"breakerOpenCount": int64(0),
		"lastSubmitOkMs":   time.Now().UnixMilli(),
	})
	require.NoError(t, err)

	reader := &mockTTDFReader{
		nodes: map[string]*ttdfNode{
			"mx01": {ttdfSubmits: ttdfSubmits{Total: 10, Monitor: 7, Deduped: 2, SuppressedWhitelist: 1}, WhitelistSize: 240, LastRefresh: time.Now().UnixMilli()},
		},
		recent: []ttdfRecent{{IP: "198.51.100.5", Mode: "monitor", Source: "traefik-ttdfblock", Node: "mx01", TS: time.Now().UnixMilli()}},
		dedupe: 3,
		health: map[string]string{"ttdf:health:mx01": string(healthBlob)},
	}
	h := ttdfTestHandler(t, reader, "ttdf-valkey:6379", true)
	resp := doGetTTDF(t, h)

	assert.True(t, resp.Enabled, "a TTDFBlock middleware is configured ⇒ enabled")
	assert.False(t, resp.Degraded)
	assert.Equal(t, "monitor", resp.Mode)
	assert.Equal(t, int64(10), resp.Submits.Total)
	assert.Equal(t, int64(7), resp.Submits.Monitor)
	assert.Equal(t, int64(3), resp.Dedupe.ActiveWindowKeys)
	require.Len(t, resp.Recent, 1)
	assert.Equal(t, "198.51.100.5", resp.Recent[0].IP)

	// Connection decoded from the BOOM heartbeat, state connected (fresh, breaker closed).
	require.Contains(t, resp.Connection, "mx01")
	assert.Equal(t, "connected", resp.Connection["mx01"].State)
	assert.Equal(t, "connected", resp.ConnectionAgg.State)

	// No secret ever leaks.
	assert.True(t, resp.Config.APIKeyConfigured)
	assert.True(t, resp.Config.AuthConfigured)
	raw, _ := json.Marshal(resp)
	assert.NotContains(t, string(raw), ttdfTestAPIKey)
	assert.NotContains(t, string(raw), ttdfTestPassword)
}

// Fail-soft: a canary (stats) read error returns a 200 with degraded:true, never a 500.
func TestGetTTDF_FailSoftOnValkeyError(t *testing.T) {
	reader := &mockTTDFReader{nodesErr: assertErr("valkey unreachable")}
	h := ttdfTestHandler(t, reader, "ttdf-valkey:6379", true)
	resp := doGetTTDF(t, h)
	assert.True(t, resp.Enabled)
	assert.True(t, resp.Degraded)
	assert.NotEmpty(t, resp.Reason)
}

// With no TTDFBlock middleware configured, the endpoint still 200s and reports enabled:false so
// the dashboard hides the tab.
func TestGetTTDF_NotEnabledWhenNoMiddleware(t *testing.T) {
	h := ttdfTestHandler(t, nil, "", false)
	resp := doGetTTDF(t, h)
	assert.False(t, resp.Enabled)
	assert.True(t, resp.Degraded)
	assert.Equal(t, "unknown", resp.Mode)
}

type assertErr string

func (e assertErr) Error() string { return string(e) }
