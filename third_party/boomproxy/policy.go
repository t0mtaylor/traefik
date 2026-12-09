package boomproxy

// Web-text (flag 0x28 -> 0x1B -> counted 0x01 / 0x81 fallback) SERVER POLICY for the Go family.
//
// Every number here comes from the routing table (src/routing/routing-table.json `serverPolicy`,
// generated into boomrouting.Policy()); the C modules read the same block from routing_c.h
// (BOOM_SERVER_POLICY_*). NOTHING IS HAND-KEPT: TestPolicyHasNoHandKeptNumbers fails the build if a
// policy literal reappears in this package.
//
// OPERATOR CONFIG ONLY. A WebTextConfig is built once, by the transport, from the server's own
// flags / config file (what the operator controls). Nothing request-, route- or tenant-supplied
// (headers, per-site user files) may set it. Each value is clamped into the table's [min, max]: a
// setting cannot lift a cap, only move it within the bounds.

import (
	"time"

	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

// WebTextConfig is the resolved web-text policy of one server process.
type WebTextConfig struct {
	// Enabled turns the 0x28 / 0x1B path on (default on, as in nginx / Apache).
	Enabled bool
	// InlineMax: the largest body encoded without queueing for a pooled encode slot (it still
	// runs on an encode lane). A larger body, up to SyncMax, waits up to BusyWait for a slot.
	InlineMax int64
	// SyncMax: the largest body encoded for THIS response. Above it the response is the counted
	// fallback now and 0x28 is filled in the background into the encode-once cache.
	SyncMax int64
	// CollectMax: the HARD collection ceiling, enforced while the body arrives (Collector).
	CollectMax int64
	// EncodeSlots: encode lanes per process; each warmed lane holds ~734 MiB of model memory.
	EncodeSlots int
	// BusyWait: how long a request waits for a free lane before the counted `busy` fallback.
	BusyWait time.Duration
	// CacheEnabled / CacheSize: the encode-once cache and its byte cap per process.
	CacheEnabled bool
	CacheSize    int64
	// ReleaseSize: a lane releases its 0x28 arena after an encode of a body at least this large.
	ReleaseSize int64
	// AsyncMaxInflight: background cache fills in flight per process (fixed by the table).
	AsyncMaxInflight int
	// PpmdMax: the largest body offered to PPMd Text (0x1B) when 0x28 is busy, declined or off;
	// 0 = no 0x1B.
	PpmdMax int64
	// DebugHeaders: emit X-Boom-Cache / -Encode-Us / -Fallback / -Fill (default off).
	DebugHeaders bool
}

// DefaultWebTextConfig is the table's defaults: what nginx and Apache ship with.
func DefaultWebTextConfig() WebTextConfig {
	p := boomrouting.Policy()
	return WebTextConfig{
		Enabled:          true,
		InlineMax:        p.InlineMaxBytes.Default,
		SyncMax:          p.SyncMaxBytes.Default,
		CollectMax:       p.CollectMaxBytes.Default,
		EncodeSlots:      int(p.EncodeSlots.Default),
		BusyWait:         time.Duration(p.BusyWaitMs.Default) * time.Millisecond,
		CacheEnabled:     true,
		CacheSize:        p.CacheSizeBytes.Default,
		ReleaseSize:      p.ReleaseSizeBytes.Default,
		AsyncMaxInflight: int(p.AsyncMaxInflight.Default),
		PpmdMax:          p.PpmdMaxBytes.Default,
	}
}

// policyValue: 0 means the default wherever the table's min is above 0 ("0 is never unlimited");
// anything else is clamped into [min, max].
func policyValue(v boomrouting.PolicyValue, x int64) int64 {
	if x == 0 && v.Min > 0 {
		return v.Default
	}
	return v.Clamp(x)
}

// Resolve clamps every value into the table's bounds and orders the size caps
// (inline <= sync <= collect), exactly as the C modules do at config merge. A transport calls
// it once at startup on the config built from its server-level flags.
func (c WebTextConfig) Resolve() WebTextConfig {
	p := boomrouting.Policy()
	r := c
	r.CollectMax = policyValue(p.CollectMaxBytes, c.CollectMax)
	r.SyncMax = policyValue(p.SyncMaxBytes, c.SyncMax)
	if r.SyncMax > r.CollectMax { // a body above the collection ceiling is never held whole
		r.SyncMax = r.CollectMax
	}
	r.InlineMax = policyValue(p.InlineMaxBytes, c.InlineMax)
	if r.InlineMax > r.SyncMax {
		r.InlineMax = r.SyncMax
	}
	r.EncodeSlots = int(policyValue(p.EncodeSlots, int64(c.EncodeSlots)))
	r.BusyWait = time.Duration(policyValue(p.BusyWaitMs, int64(c.BusyWait/time.Millisecond))) * time.Millisecond
	r.CacheSize = policyValue(p.CacheSizeBytes, c.CacheSize)
	r.ReleaseSize = policyValue(p.ReleaseSizeBytes, c.ReleaseSize)
	r.AsyncMaxInflight = int(p.AsyncMaxInflight.Clamp(int64(c.AsyncMaxInflight)))
	r.PpmdMax = policyValue(p.PpmdMaxBytes, c.PpmdMax)
	return r
}
