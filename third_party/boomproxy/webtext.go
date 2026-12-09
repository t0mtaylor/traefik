package boomproxy

// WebText: the web-text (CSS / JS / HTML / XML) flag 0x28 path for the Go family, the Go
// counterpart of nginx's routed tournament (ngx_http_boom_tournament_core) and Apache's encode
// lanes.
//
//	cache hit (same body + server-side identity)      -> the stored frame
//	body <= SyncMax  -> the ROUTED tournament, interactive profile (boomrouting.Route): 0x28
//	                    interactive (encode mode 2, on an encode lane, decode-verified) against
//	                    Text LZ 0x01 / streaming LZ 0x81; the smallest verified frame below the
//	                    body wins and is stored in the cache
//	body >  SyncMax  -> the counted fallback NOW (`over-sync`), and the same tournament in the
//	                    background into the cache (at most AsyncMaxInflight fills per process)
//	no lane within BusyWait -> the counted fallback (`busy`)
//	0x28 busy / declined / off  -> PPMd Text 0x1B first (lead decision 2026-11-17), for a body in
//	                    [StreamingThreshold, PpmdMax], under libboom_lz's per-process PPMd gate and
//	                    the abort-early ceiling (the fallback's size); only then the 0x01 / 0x81
//	                    fallback. A 0x1B that also declines is counted (WebTextResult.PPMd).
//
// "Fallback" is the existing strategy (Config.Encode: 0x01 < 10 KB <= 0x81). Every response that
// did not get 0x28 says WHY in WebTextResult.Fallback, so the operator can count them. The
// collection ceiling is the transport's job (Collector): a body over it never reaches Encode.
//
// The background fill also applies the routing table's cacheFill rule (engine ppt28-batch): it
// stores the batch frame (mode 0) instead of the request frame only if it is smaller AND its
// measured decode fits the table's budget on THIS host.

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	boom "github.com/t0mtaylor/boom-format-go"
	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

// Web-text fallback reasons (WebTextResult.Fallback). ReasonBusy and ReasonOverCap are in
// lanes.go and collector.go.
const (
	FallbackOverSync   = "over-sync"     // above SyncMax: fallback now, 0x28 filled in the background
	FallbackLost       = "0x28-lost"     // 0x28 ran and verified, but another frame was smaller
	FallbackDeclined   = "0x28-declined" // no 0x28 frame below the body (store guard)
	FallbackNotRouted  = "not-routed"    // the routing table names no 0x28 candidate at this size
	FallbackVerify     = "0x28-verify-failed"
	FallbackEncodeFail = "0x28-error"
	FallbackOff        = "0x28-off"
	FallbackCached     = "cached" // a cache hit on a non-0x28 frame (0x1B or the fallback stored earlier)
)

// Cache states (WebTextResult.Cache).
const (
	CacheHit  = "hit"
	CacheMiss = "miss"
	CacheOff  = "off"
)

// WebTextResult is one web-text decision. Result is what the transport sends (and what
// Config.ResponseHeaders reads); the rest is for logs and the debug headers.
type WebTextResult struct {
	Result
	Engine   string // the winning engine, e.g. "ppt28-interactive", "text-lz", "streaming-lz"
	Fallback string // why this is not a 0x28 frame ("" when it is)
	Cache    string // CacheHit / CacheMiss / CacheOff
	Fill     string // "queued" / "busy" / "" for the background fill
	PPMd     string // the 0x1B attempt: PPMdWon / PPMdDeclined / PPMdBusy / "" (not tried)
	EncodeUs int64
	// Path is how the 0x28 frame was obtained, for the X-Boom-Encode-Path debug header (the same
	// vocabulary as nginx): "cache" (a hit), "inline" (0x28 ran in the lanes' small-body
	// priority class, body <= InlineMax), "thread" (0x28 ran as a pooled large-body encode), or
	// "" (0x28 did not run). CoreUs is the time the 0x28 encode + verify spent ON the lane.
	Path   string
	CoreUs int64
}

// 0x1B outcomes (WebTextResult.PPMd), counted in WebTextStats.PPMdByOutcome.
const (
	PPMdWon      = "0x1b-won"
	PPMdDeclined = "0x1b-declined" // no 0x1B frame below the fallback (store guard / abort early)
	PPMdBusy     = "0x1b-busy"     // the per-process PPMd gate was full
	PPMdError    = "0x1b-error"
)

// WebTextInput is one RESPONSE body and its server-side identity, never request data: Scope is
// OPERATOR config (e.g. one virtual server); ETag / LastModified are the response's validators.
type WebTextInput struct {
	ContentType, Scope, ETag, LastModified string
	Body                                   []byte
}

// WebTextStats counts fallbacks by reason and the background fills.
type WebTextStats struct {
	PPT28, Fallbacks, FillsQueued, FillsBusy, FillsStored, FillsBatch int64
	// BusySmall: `busy` fallbacks of bodies <= InlineMax, i.e. a small body that waited behind the
	// lanes. InlineMax is a lane PRIORITY in Go, not a separate inline path, so this is the number
	// that says whether dedicated inline lanes are needed (lead, 2026-11-17).
	BusySmall     int64
	ByReason      map[string]int64
	PPMdByOutcome map[string]int64
}

// WebText is the per-process web-text encoder. Safe for concurrent use.
type WebText struct {
	cfg      WebTextConfig
	strategy Config
	lanes    *LanePool
	cache    *EncodeCache
	registry string
	ffi      int
	fills    chan struct{}
	// inFlight: the keys a background fill is encoding right now. A second request for the
	// same body while its fill runs reports `in-flight` and starts NO second encode.
	inFlightMu sync.Mutex
	inFlight   map[CacheKey]struct{}
	ppt        bool // dictionaries registered: 0x28 is available

	ppt28, fallbacks, fillsQueued, fillsBusy, fillsStored, fillsBatch, busySmall atomic.Int64
	reasons                                                                      [len(fallbackReasons)]atomic.Int64
	ppmd                                                                         [len(ppmdOutcomes)]atomic.Int64
}

var ppmdOutcomes = [...]string{PPMdWon, PPMdDeclined, PPMdBusy, PPMdError}

var fallbackReasons = [...]string{FallbackOverSync, FallbackLost, FallbackDeclined, FallbackNotRouted,
	FallbackVerify, FallbackEncodeFail, ReasonBusy, FallbackOff, FallbackCached}

// NewWebText resolves cfg, registers the 0x28 dictionaries, primes + prefaults them and starts
// the warmed encode lanes. strategy is the fallback (the proxy's existing Config). When 0x28 is
// disabled or unavailable (no native library / dictionaries), the returned WebText serves the
// fallback for every body and err says why 0x28 is off.
func NewWebText(cfg WebTextConfig, strategy Config) (*WebText, error) {
	cfg = cfg.Resolve()
	w := &WebText{cfg: cfg, strategy: strategy, ffi: boom.NativeVersion(), fills: make(chan struct{}, cfg.AsyncMaxInflight),
		inFlight: map[CacheKey]struct{}{}}
	if cfg.CacheEnabled {
		w.cache = NewEncodeCache(cfg.CacheSize)
	}
	if !cfg.Enabled {
		return w, nil
	}
	if err := boom.PrimedTextRegisterForEncode(boom.PrimedTextAllTypes); err != nil {
		return w, err
	}
	reg, err := boom.PrimedTextRegistrySHA256()
	if err != nil {
		return w, err
	}
	if _, err := boom.PrimedTextPrime(boom.PrimedTextAllTypes); err != nil {
		return w, err
	}
	_, _ = boom.PrimedTextPrefault(boom.PrimedTextAllTypes) // an older library only loses the prefault
	w.registry = reg
	w.lanes = NewLanePool(cfg, NativeLaneHooks())
	w.ppt = true
	return w, nil
}

// Close stops the encode lanes (each releases its arena).
func (w *WebText) Close() {
	if w.lanes != nil {
		w.lanes.Close()
	}
}

// Available reports whether 0x28 is on and its dictionaries registered.
func (w *WebText) Available() bool { return w.ppt }

// Config is the resolved policy this WebText runs with.
func (w *WebText) Config() WebTextConfig { return w.cfg }

// Cache exposes the encode-once cache (nil when off), for stats.
func (w *WebText) Cache() *EncodeCache { return w.cache }

// PrimedTextTypeFor maps a Content-Type to its 0x28 type, or 0 when it is not web text.
func PrimedTextTypeFor(contentType string) boom.PrimedTextType {
	ct := boomrouting.BareContentType(contentType)
	switch {
	case ct == "text/css":
		return boom.PrimedTextCSS
	case strings.Contains(ct, "javascript") || ct == "text/ecmascript" || ct == "application/ecmascript":
		return boom.PrimedTextJS
	case ct == "text/html" || ct == "application/xhtml+xml":
		return boom.PrimedTextHTML
	case ct == "text/xml" || ct == "application/xml" || ct == "application/rss+xml" || ct == "application/atom+xml":
		return boom.PrimedTextXML
	}
	return 0
}

// Handles reports whether Encode applies to this content type (web text, 0x28 path on).
func (w *WebText) Handles(contentType string) bool {
	return w.cfg.Enabled && PrimedTextTypeFor(contentType) != 0
}

func (w *WebText) key(in WebTextInput) CacheKey {
	return NewCacheKey(in.Body, boomrouting.BareContentType(in.ContentType), in.Scope, in.ETag, in.LastModified, w.registry, w.ffi)
}

// Encode decides one web-text body. It never returns an error: every failure is the counted
// fallback, and a fallback that cannot compress is a pass-through (Result.Reason).
func (w *WebText) Encode(in WebTextInput) WebTextResult {
	t0 := time.Now()
	res := w.encode(in)
	res.EncodeUs = time.Since(t0).Microseconds()
	if res.Fallback == "" && res.OK() {
		w.ppt28.Add(1)
	} else if res.Fallback != "" {
		w.fallbacks.Add(1)
		if res.Fallback == ReasonBusy && int64(len(in.Body)) <= w.cfg.InlineMax {
			w.busySmall.Add(1)
		}
		for i, r := range fallbackReasons {
			if r == res.Fallback {
				w.reasons[i].Add(1)
			}
		}
	}
	for i, o := range ppmdOutcomes {
		if o == res.PPMd {
			w.ppmd[i].Add(1)
		}
	}
	return res
}

func (w *WebText) encode(in WebTextInput) WebTextResult {
	ct := PrimedTextTypeFor(in.ContentType)
	if !w.ppt || ct == 0 {
		r := WebTextResult{Result: w.strategy.Encode(in.ContentType, in.Body), Cache: CacheOff, Fallback: FallbackOff}
		r.Engine = engineOf(r.Result)
		if ct != 0 {
			w.tryPPMd(in.Body, &r)
		}
		return r
	}
	var key CacheKey
	cacheState := CacheOff
	if w.cache != nil {
		key = w.key(in)
		if v, ok := w.cache.Get(key); ok {
			return WebTextResult{
				Result: Result{Encoded: v.Frame, Format: boom.SniffFormat(v.Frame), Mode: modeOf(v.Frame), OriginalSize: len(in.Body)},
				Engine: v.Engine, Cache: CacheHit, Fallback: fallbackOfEngine(v.Engine), Path: "cache",
			}
		}
		cacheState = CacheMiss
	}
	if int64(len(in.Body)) > w.cfg.SyncMax {
		r := WebTextResult{Result: w.strategy.Encode(in.ContentType, in.Body), Cache: cacheState, Fallback: FallbackOverSync}
		r.Engine = engineOf(r.Result)
		if w.cache != nil {
			r.Fill = w.queueFill(in, ct, key)
		}
		return r
	}
	r := w.tournament(in, ct)
	switch r.Fallback {
	case ReasonBusy, FallbackDeclined, FallbackVerify, FallbackEncodeFail:
		w.tryPPMd(in.Body, &r)
	}
	r.Cache = cacheState
	if w.cache != nil && r.OK() && r.Fallback != ReasonBusy {
		w.cache.Put(key, CachedFrame{Frame: r.Encoded, Engine: r.Engine})
	}
	return r
}

// tournament: the routed interactive tournament (smallest verified frame below the body wins).
func (w *WebText) tournament(in WebTextInput, ct boom.PrimedTextType) WebTextResult {
	body := in.Body
	f := boomrouting.Probe(body, in.ContentType, boomrouting.ByteExact)
	avail := map[boomrouting.Engine]bool{boomrouting.Ppt28_interactive: true, boomrouting.Text_lz: true, boomrouting.Streaming_lz: true}
	dec := boomrouting.Route(f, avail, boomrouting.ProfileInteractive)
	routed := false
	for _, c := range dec.Candidates {
		if c.Engine == boomrouting.Ppt28_interactive {
			routed = true
		}
	}
	fb := WebTextResult{Result: w.strategy.Encode(in.ContentType, body)}
	fb.Engine = engineOf(fb.Result)
	if !routed {
		fb.Fallback = FallbackNotRouted
		return fb
	}
	path := "thread"
	if int64(len(body)) <= w.cfg.InlineMax {
		path = "inline"
	}
	frame, why, coreUs := w.encode28t(body, ct, boom.PrimedTextModeRequest)
	if why != ReasonBusy {
		fb.Path, fb.CoreUs = path, coreUs
	}
	if frame == nil {
		fb.Fallback = why
		return fb
	}
	if fb.OK() && len(fb.Encoded) <= len(frame) {
		fb.Fallback = FallbackLost
		return fb
	}
	return WebTextResult{
		Result: Result{Encoded: frame, Format: boom.FormatPrimedText, Mode: ModeBuffered, OriginalSize: len(body)},
		Engine: string(boomrouting.Ppt28_interactive), Path: path, CoreUs: coreUs,
	}
}

// tryPPMd offers the body to PPMd Text (0x1B) after 0x28 did not produce the frame: inside
// [StreamingThreshold, PpmdMax] (nginx / Apache offer it only in the streamed band), with the
// abort-early ceiling at the fallback's size, so a 0x1B frame wins only if it is smaller. The
// 0x1B frame is decode-verified before it may win. 0x1B has no per-thread state; its concurrency
// bound is libboom_lz's own per-process PPMd gate (ErrPpmdTextBusy).
func (w *WebText) tryPPMd(body []byte, r *WebTextResult) {
	n := int64(len(body))
	if w.cfg.PpmdMax <= 0 || n < StreamingThreshold || n > w.cfg.PpmdMax {
		return
	}
	ceiling := len(body)
	if r.OK() {
		ceiling = len(r.Encoded)
	}
	frame, err := boom.PpmdTextEncodeBoundedNative(body, ceiling)
	switch {
	case errors.Is(err, boom.ErrPpmdTextBusy):
		r.PPMd = PPMdBusy
		return
	case errors.Is(err, boom.ErrPpmdTextDeclined):
		r.PPMd = PPMdDeclined
		return
	case err != nil:
		r.PPMd = PPMdError
		return
	}
	if back, err := boom.PpmdTextDecodeNative(frame); err != nil || !bytes.Equal(back, body) || len(frame) >= ceiling {
		r.PPMd = PPMdError
		return
	}
	r.Result = Result{Encoded: frame, Format: boom.FormatPpmdText, Mode: ModeBuffered, OriginalSize: len(body)}
	r.Engine = string(boomrouting.Ppmd_text)
	r.PPMd = PPMdWon
}

// encode28 runs one 0x28 encode AND its verifying decode on an encode lane. It returns the frame,
// or nil and the fallback reason.
func (w *WebText) encode28(body []byte, ct boom.PrimedTextType, mode boom.PrimedTextMode) ([]byte, string) {
	f, why, _ := w.encode28t(body, ct, mode)
	return f, why
}

// encode28t is encode28 that also reports the time spent ON the lane (encode + verify), in µs.
func (w *WebText) encode28t(body []byte, ct boom.PrimedTextType, mode boom.PrimedTextMode) ([]byte, string, int64) {
	var frame []byte
	why := ""
	var coreUs int64
	err := w.lanes.Run(int64(len(body)), func() {
		t0 := time.Now()
		defer func() { coreUs = time.Since(t0).Microseconds() }()
		f, err := boom.PrimedTextEncodeNative(body, ct, mode)
		switch {
		case errors.Is(err, boom.ErrPrimedTextDeclined):
			why = FallbackDeclined
			return
		case err != nil:
			why = FallbackEncodeFail
			return
		}
		back, err := boom.PrimedTextDecodeNative(f)
		if err != nil || !bytes.Equal(back, body) {
			why = FallbackVerify
			return
		}
		frame = f
	})
	if err != nil {
		return nil, ReasonBusy, 0
	}
	return frame, why, coreUs
}

// queueFill starts a background fill unless AsyncMaxInflight fills are already running.
func (w *WebText) queueFill(in WebTextInput, ct boom.PrimedTextType, key CacheKey) string {
	w.inFlightMu.Lock()
	if _, running := w.inFlight[key]; running {
		w.inFlightMu.Unlock()
		return FillInFlight
	}
	select {
	case w.fills <- struct{}{}:
	default:
		w.inFlightMu.Unlock()
		w.fillsBusy.Add(1)
		return FillBusy
	}
	w.inFlight[key] = struct{}{}
	w.inFlightMu.Unlock()
	w.fillsQueued.Add(1)
	body := append([]byte(nil), in.Body...) // the transport reuses its buffer
	go func() {
		defer func() {
			w.inFlightMu.Lock()
			delete(w.inFlight, key)
			w.inFlightMu.Unlock()
			<-w.fills
		}()
		w.fill(body, ct, key)
	}()
	return FillQueued
}

// Background-fill states (WebTextResult.Fill), in the fleet's vocabulary (nginx `async=`).
const (
	FillQueued   = "queued"    // a fill for this body started now
	FillInFlight = "in-flight" // a fill for this body was already running: no second encode
	FillBusy     = "busy"      // AsyncMaxInflight fills already running: none started
)

// FallbackHeader is X-Boom-Fallback in the fleet's vocabulary (the nginx / Apache modules and the
// live harness): the synchronous cap is `over-cap; async=<fill state>`, the collection ceiling
// `over-cap; async=collect-max`; every other reason is its own name.
func (r WebTextResult) FallbackHeader() string {
	switch r.Fallback {
	case FallbackOverSync:
		return "over-cap; async=" + r.Fill
	case ReasonOverCap:
		return "over-cap; async=collect-max"
	}
	return r.Fallback
}

// LimitsHeader is X-Boom-Limits: the EFFECTIVE (resolved, clamped) policy of this process, in the
// keys the live harness compares with the generated routing_c.h defaults.
func (c WebTextConfig) LimitsHeader() string {
	return "inline=" + strconv.FormatInt(c.InlineMax, 10) + "; max=" + strconv.FormatInt(c.SyncMax, 10) +
		"; cache=" + strconv.FormatInt(c.CacheSize, 10) + "; collect=" + strconv.FormatInt(c.CollectMax, 10) +
		"; slots=" + strconv.Itoa(c.EncodeSlots) + "; busy-wait=" + strconv.FormatInt(int64(c.BusyWait/time.Millisecond), 10) +
		"; ppmd=" + strconv.FormatInt(c.PpmdMax, 10)
}

// fill encodes the request frame R (0x28 mode 2) and, when the table gives ppt28-batch a cacheFill
// rule, the batch frame B (mode 0); B is stored only if smaller and its measured decode fits.
func (w *WebText) fill(body []byte, ct boom.PrimedTextType, key CacheKey) {
	r, _ := w.encode28(body, ct, boom.PrimedTextModeRequest)
	best, engine := r, string(boomrouting.Ppt28_interactive)
	if spec, ok := boomrouting.EngineSpecFor(boomrouting.Ppt28_batch); ok && spec.CacheFill != nil {
		cf := *spec.CacheFill
		if b, _ := w.encode28(body, ct, boom.PrimedTextModeBatch); b != nil && (best == nil || len(b) < len(best)) {
			minMs := -1.0
			_ = w.lanes.Run(int64(len(body)), func() {
				for i := 0; i < cf.DecodeReps; i++ {
					t := time.Now()
					back, err := boom.PrimedTextDecodeNative(b)
					ms := float64(time.Since(t).Microseconds()) / 1000
					if err != nil || !bytes.Equal(back, body) {
						minMs = -1
						return
					}
					if minMs < 0 || ms < minMs {
						minMs = ms
					}
				}
			})
			reqSize := len(body)
			if best != nil {
				reqSize = len(best)
			}
			if minMs >= 0 && cf.PrefersBatch(int64(len(body)), len(b), reqSize, minMs) {
				best, engine = b, string(boomrouting.Ppt28_batch)
				w.fillsBatch.Add(1)
			}
		}
	}
	if best != nil && len(best) < len(body) && w.cache.Put(key, CachedFrame{Frame: best, Engine: engine}) {
		w.fillsStored.Add(1)
	}
}

// Stats reports the 0x28 / fallback counters.
func (w *WebText) Stats() WebTextStats {
	s := WebTextStats{
		PPT28: w.ppt28.Load(), Fallbacks: w.fallbacks.Load(), FillsQueued: w.fillsQueued.Load(),
		FillsBusy: w.fillsBusy.Load(), FillsStored: w.fillsStored.Load(), FillsBatch: w.fillsBatch.Load(),
		BusySmall: w.busySmall.Load(),
		ByReason:  map[string]int64{},
	}
	for i, r := range fallbackReasons {
		if n := w.reasons[i].Load(); n > 0 {
			s.ByReason[r] = n
		}
	}
	s.PPMdByOutcome = map[string]int64{}
	for i, o := range ppmdOutcomes {
		if n := w.ppmd[i].Load(); n > 0 {
			s.PPMdByOutcome[o] = n
		}
	}
	return s
}

func engineOf(r Result) string {
	switch r.Format {
	case boom.FormatStreamingLZ:
		return string(boomrouting.Streaming_lz)
	case boom.FormatPlain:
		return ""
	}
	if r.OK() {
		return string(boomrouting.Text_lz)
	}
	return ""
}

// modeOf names the X-Boom-Mode of a cached frame.
func modeOf(frame []byte) string {
	if boom.SniffFormat(frame) == boom.FormatStreamingLZ {
		return ModeStreaming
	}
	return ModeBuffered
}

func fallbackOfEngine(engine string) string {
	if strings.HasPrefix(engine, "ppt28-") {
		return ""
	}
	return FallbackCached
}
