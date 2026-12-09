package boomproxy

// Server: what a transport (an HAProxy SPOE agent, a Squid ICAP server, an Envoy Go filter, and
// Caddy / Traefik after they move onto this package) calls for one response. Web text goes to the
// 0x28 path (WebText) under the collection cap; everything else keeps the existing strategy.
//
// The operator settings are COMMAND-LINE FLAGS of the transport's own process (server-level,
// operator-controlled), registered here once so every Go module spells them the same way and
// clamps them to the routing table's bounds. Nothing request-, route- or tenant-supplied sets
// them. MEMORY BUDGET: each warmed encode lane holds ~734 MiB, so a process needs about
// -boom-encode-slots x 734 MiB for 0x28, and running N processes (agents / instances) multiplies it.

import (
	"flag"
	"strconv"
	"time"

	boom "github.com/t0mtaylor/boom-format-go"
	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

// WebTextFlags holds the registered flag values; Config() builds the resolved policy from them.
type WebTextFlags struct {
	enabled, cache, debug                                                   *bool
	inlineMax, syncMax, collectMax, cacheSize, releaseSize, ppmdMax, busyMs *int64
	slots                                                                   *int
	scope                                                                   *string
}

// RegisterWebTextFlags registers the web-text operator settings on fs (flag.CommandLine when nil).
// Defaults are the routing table's; 0 means the default wherever the table's minimum is above 0.
func RegisterWebTextFlags(fs *flag.FlagSet) *WebTextFlags {
	if fs == nil {
		fs = flag.CommandLine
	}
	p := boomrouting.Policy()
	d := DefaultWebTextConfig()
	return &WebTextFlags{
		enabled: fs.Bool("boom-primed-text", d.Enabled, "flag 0x28 for web text (CSS / JS / HTML / XML)"),
		cache:   fs.Bool("boom-cache", d.CacheEnabled, "the encode-once cache"),
		debug:   fs.Bool("boom-debug-headers", d.DebugHeaders, "emit X-Boom-Cache / -Encode-Us / -Fallback / -Fill / -PPMd"),
		inlineMax: fs.Int64("boom-inline-max", d.InlineMax,
			bounds("largest body that takes the lane priority, bytes", p.InlineMaxBytes)),
		syncMax: fs.Int64("boom-sync-max", d.SyncMax,
			bounds("largest body encoded 0x28 for its own response; above it, fallback + background fill", p.SyncMaxBytes)),
		collectMax: fs.Int64("boom-collect-max", d.CollectMax,
			bounds("HARD collection ceiling; over it the body passes through unencoded", p.CollectMaxBytes)),
		slots: fs.Int("boom-encode-slots", d.EncodeSlots,
			bounds("encode lanes in this process (each ~734 MiB warmed)", p.EncodeSlots)),
		busyMs: fs.Int64("boom-busy-wait-ms", int64(d.BusyWait/time.Millisecond),
			bounds("ms a request waits for a free lane before the counted busy fallback", p.BusyWaitMs)),
		cacheSize:   fs.Int64("boom-cache-size", d.CacheSize, bounds("encode-once cache cap per process, bytes (0 = no cache)", p.CacheSizeBytes)),
		releaseSize: fs.Int64("boom-release-size", d.ReleaseSize, bounds("release a lane's arena after a body this large (0 = never)", p.ReleaseSizeBytes)),
		ppmdMax:     fs.Int64("boom-ppmd-max", d.PpmdMax, bounds("largest body offered to 0x1B when 0x28 does not win (0 = no 0x1B)", p.PpmdMaxBytes)),
		scope:       fs.String("boom-cache-scope", "", "operator-chosen cache scope of this process (never derived from a request)"),
	}
}

func bounds(what string, v boomrouting.PolicyValue) string {
	return what + " [" + i64s(v.Min) + ", " + i64s(v.Max) + "], clamped"
}

func i64s(n int64) string { return strconv.FormatInt(n, 10) }

// Config returns the resolved (clamped) policy and the operator's cache scope.
func (f *WebTextFlags) Config() (WebTextConfig, string) {
	c := DefaultWebTextConfig()
	c.Enabled, c.CacheEnabled, c.DebugHeaders = *f.enabled, *f.cache, *f.debug
	c.InlineMax, c.SyncMax, c.CollectMax = *f.inlineMax, *f.syncMax, *f.collectMax
	c.EncodeSlots, c.BusyWait = *f.slots, time.Duration(*f.busyMs)*time.Millisecond
	c.CacheSize, c.ReleaseSize, c.PpmdMax = *f.cacheSize, *f.releaseSize, *f.ppmdMax
	return c.Resolve(), *f.scope
}

// ResponseMeta is what a transport knows about one RESPONSE (never the request).
type ResponseMeta struct {
	ContentType, ETag, LastModified string
	// Truncated: the transport could not hand over the whole body (its own buffer limit). Such a
	// body is never encoded: an encoding of a prefix would be a corrupt response.
	Truncated bool
}

// Server is one process's encoder. Safe for concurrent use.
type Server struct {
	Strategy Config
	Web      *WebText // nil = no web-text path (web text then takes the strategy)
	Scope    string
	// Debug: emit the X-Boom-* diagnostics. PER SERVER, not taken from Web: a transport that
	// shares one WebText across several configs (Envoy: one per process) must not leak one
	// config's debug setting onto another (found by envoy's test, 2026-11-17).
	Debug bool
}

// NewServer builds the process encoder. A 0x28 setup error (no native library or dictionaries) is
// returned for the log, and the server still works: web text then takes 0x1B / the fallback,
// counted 0x28-off.
func NewServer(strategy Config, cfg WebTextConfig, scope string) (*Server, error) {
	w, err := NewWebText(cfg, strategy)
	return &Server{Strategy: strategy, Web: w, Scope: scope, Debug: cfg.DebugHeaders}, err
}

// Encode decides one response body.
func (s *Server) Encode(meta ResponseMeta, body []byte) WebTextResult {
	if meta.Truncated {
		return WebTextResult{Result: Result{Format: boom.FormatPlain, Reason: ReasonTruncated, OriginalSize: len(body)}, Fallback: ReasonTruncated}
	}
	if s.Web == nil || !s.Web.Handles(meta.ContentType) || HasBOOMMagic(body) {
		r := WebTextResult{Result: s.Strategy.Encode(meta.ContentType, body)}
		r.Engine = engineOf(r.Result)
		return r
	}
	if int64(len(body)) > s.Web.cfg.CollectMax {
		// The transport held more than the ceiling (it has no streaming collector): never encode it.
		return WebTextResult{Result: Result{Format: boom.FormatPlain, Reason: ReasonOverCap, OriginalSize: len(body)}, Fallback: ReasonOverCap}
	}
	return s.Web.Encode(WebTextInput{ContentType: meta.ContentType, Scope: s.Scope, ETag: meta.ETag,
		LastModified: meta.LastModified, Body: body})
}

// ReasonTruncated: the transport delivered only part of the body; it passes through.
const ReasonTruncated = "truncated"

// DebugHeaders are the X-Boom-* diagnostics, ONLY when the operator turned them on.
func (s *Server) DebugHeaders(r WebTextResult) map[string]string {
	if !s.Debug {
		return nil
	}
	h := map[string]string{"X-Boom-Encode-Us": i64s(r.EncodeUs)}
	if r.Path != "" {
		h["X-Boom-Encode-Path"] = r.Path + ";core-us=" + i64s(r.CoreUs)
	}
	if s.Web != nil {
		h["X-Boom-Limits"] = s.Web.cfg.LimitsHeader()
	}
	for k, v := range map[string]string{"X-Boom-Cache": r.Cache, "X-Boom-Fallback": r.FallbackHeader(),
		"X-Boom-Fill": r.Fill, "X-Boom-PPMd": r.PPMd, "X-Boom-Engine": r.Engine} {
		if v != "" {
			h[k] = v
		}
	}
	return h
}
