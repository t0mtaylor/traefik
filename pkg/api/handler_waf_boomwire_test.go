package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	boomfmt "github.com/t0mtaylor/boom-format/plugins/go/boom"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
)

// TestGetWAF_ReadsBothJSONAndBOOMHeartbeats proves the /api/waf read path reads-both: during the
// staggered two-phase roll one node can still be writing JSON (BOOM_WIRE off) while another is
// already writing BOOM (BOOM_WIRE on), and the dashboard decodes BOTH heartbeats into connection
// health. It also confirms a BOOM-wire write increments the boomcodec savings counters so WAF's
// savings show on /api/boom.
func TestGetWAF_ReadsBothJSONAndBOOMHeartbeats(t *testing.T) {
	now := time.Now().UnixMilli()

	// mx01: heartbeat written with BOOM_WIRE OFF ⇒ JSON (the pre-flip / phase-1 writer).
	t.Setenv("BOOM_WIRE", "")
	jsonHB := mustMarshalWire(t, nodeHealthWire{
		Node:         "mx01",
		TS:           now,
		Endpoint:     "ttdf-valkey-master:6379",
		BreakerState: "closed",
	})
	require.False(t, boomfmt.IsValidBoom([]byte(jsonHB)), "BOOM_WIRE off must write JSON")

	// mx02: heartbeat written with BOOM_WIRE ON ⇒ BOOM (the phase-2 writer), and savings recorded.
	jb0, bb0, pp0 := boomcodec.Savings()
	t.Setenv("BOOM_WIRE", "1")
	boomHB := mustMarshalWire(t, nodeHealthWire{
		Node:             "mx02",
		TS:               now,
		Endpoint:         "ttdf-valkey-master:6379",
		BreakerState:     "open",
		BreakerOpenCount: 4,
	})
	require.True(t, boomfmt.IsValidBoom([]byte(boomHB)), "BOOM_WIRE on must write BOOM")
	jb1, bb1, pp1 := boomcodec.Savings()
	assert.Equal(t, pp0+1, pp1, "a BOOM-wire write must record one payload on /api/boom savings")
	assert.Greater(t, jb1, jb0, "counterfactual JSON bytes must be recorded")
	assert.Greater(t, bb1, bb0, "BOOM bytes must be recorded")

	reader := &mockWAFReader{
		depth: 1,
		nodes: map[string]*wafNode{"mx01": {Pass: 1}, "mx02": {Pass: 1}},
		health: map[string]string{
			"waf:health:mx01": jsonHB, // JSON-encoded heartbeat
			"waf:health:mx02": boomHB, // BOOM-encoded heartbeat
		},
	}
	h := wafTestHandler(t, reader, "ttdf-valkey-master:6379")
	server := httptest.NewServer(h.createRouter())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/waf")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	raw, _ := io.ReadAll(resp.Body)
	var out WAFResponse
	require.NoError(t, json.Unmarshal(raw, &out))

	// read-both: the JSON node decodes...
	require.Contains(t, out.Connection, "mx01")
	assert.Equal(t, "closed", out.Connection["mx01"].BreakerState)
	// ...and the BOOM node decodes too, with its fields intact.
	require.Contains(t, out.Connection, "mx02")
	assert.Equal(t, "open", out.Connection["mx02"].BreakerState)
	assert.Equal(t, int64(4), out.Connection["mx02"].BreakerOpenCount)
}

func mustMarshalWire(t *testing.T, v any) string {
	t.Helper()
	b, err := boomcodec.MarshalWire(v)
	require.NoError(t, err)
	return string(b)
}
