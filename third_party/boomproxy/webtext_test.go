//go:build cgo && boom_native

// The web-text 0x28 path through libboom_lz, on REAL web text (nginx real-world-content). Needs the
// native library and the verified 0x28 dictionaries (plugins/native/build/web-ppmd-dicts, or
// BOOM_PRIMED_TEXT_DICT_DIR): their absence FAILS, it never skips.
package boomproxy

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	boom "github.com/t0mtaylor/boom-format-go"
)

// TestMain points the 0x28 loader at the repo's registry and verified dictionaries when the
// environment does not (the images set both; plugins/go's relative defaults do not reach here).
func TestMain(m *testing.M) {
	for env, rel := range map[string]string{
		"BOOM_PRIMED_TEXT_DICT_REGISTRY": "../../../src/primed-ppmd-text-dict-registry.json",
		"BOOM_PRIMED_TEXT_DICT_DIR":      "../../../plugins/native/build/web-ppmd-dicts",
	} {
		if os.Getenv(env) == "" {
			abs, _ := filepath.Abs(rel)
			os.Setenv(env, abs)
		}
	}
	os.Exit(m.Run())
}

func newWebText(t *testing.T, mutate func(*WebTextConfig)) *WebText {
	t.Helper()
	if v := boom.NativeVersion(); v < boom.PrimedTextRequestModeMinFFIVersion {
		t.Fatalf("needs libboom_lz ffi >= %d, have %d", boom.PrimedTextRequestModeMinFFIVersion, v)
	}
	cfg := DefaultWebTextConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	w, err := NewWebText(cfg, Config{})
	if err != nil {
		t.Fatalf("NewWebText: %v", err)
	}
	t.Cleanup(w.Close)
	return w
}

func decodeAll(t *testing.T, frame []byte) []byte {
	t.Helper()
	d, err := boom.DecodeBody(frame)
	if err != nil || d.IsValue {
		t.Fatalf("decode %s: %v", boom.SniffFormat(frame), err)
	}
	return d.Bytes
}

var webCases = []struct{ file, ct string }{
	{"css_0_google_com.css", "text/css"},
	{"js_102_stackoverflow_com.js", "application/javascript"},
	{"html_0_google_com.html", "text/html; charset=utf-8"},
}

func TestWebTextPPT28WinsAndRoundTrips(t *testing.T) {
	w := newWebText(t, nil)
	if !w.Available() || w.lanes.Stats().WarmErrors != 0 {
		t.Fatalf("0x28 must be available with every lane warmed: %+v", w.lanes.Stats())
	}
	for _, c := range webCases {
		body := realBody(t, c.file)
		r := w.Encode(WebTextInput{ContentType: c.ct, Scope: "s", Body: body})
		if r.Fallback != "" || r.Engine != "ppt28-interactive" || r.Format != boom.FormatPrimedText {
			t.Fatalf("%s: engine %q format %s fallback %q", c.file, r.Engine, r.Format, r.Fallback)
		}
		if !bytes.Equal(decodeAll(t, r.Encoded), body) {
			t.Fatalf("%s: not byte-exact", c.file)
		}
		fb := w.strategy.Encode(c.ct, body)
		if fb.OK() && len(r.Encoded) >= len(fb.Encoded) {
			t.Fatalf("%s: 0x28 %d B did not beat the fallback %d B", c.file, len(r.Encoded), len(fb.Encoded))
		}
		t.Logf("%s %d B -> 0x28 %d B (fallback %d B), %d us", c.file, len(body), len(r.Encoded), len(fb.Encoded), r.EncodeUs)
	}
	if s := w.lanes.Stats(); s.ReleasedBytes <= 0 {
		// a 0x28 encode >= ReleaseSize released its arena ON THE LANE THAT ENCODED IT: > 0 bytes is
		// only possible if warm, encode and release ran on one OS thread
		t.Fatalf("no arena released after %d jobs: %+v", s.Jobs, s)
	}
}

func TestWebTextCacheEncodesOnce(t *testing.T) {
	w := newWebText(t, nil)
	body := realBody(t, "css_0_google_com.css")
	req := WebTextInput{ContentType: "text/css", Scope: "vhost", ETag: `"1"`, Body: body}
	first := w.Encode(req)
	if first.Cache != CacheMiss {
		t.Fatalf("first: cache %q", first.Cache)
	}
	jobs := w.lanes.Stats().Jobs
	second := w.Encode(req)
	if first.Path != "inline" || first.CoreUs <= 0 || second.Path != "cache" {
		t.Fatalf("encode path: first %q (%d us), second %q; want inline (14 KB <= InlineMax), then cache", first.Path, first.CoreUs, second.Path)
	}
	if second.Cache != CacheHit || !bytes.Equal(second.Encoded, first.Encoded) || w.lanes.Stats().Jobs != jobs {
		t.Fatalf("second: cache %q, same frame %v, lane jobs %d -> %d (a hit must not encode)",
			second.Cache, bytes.Equal(second.Encoded, first.Encoded), jobs, w.lanes.Stats().Jobs)
	}
	req.Scope = "other-vhost"
	if r := w.Encode(req); r.Cache != CacheMiss {
		t.Fatal("another scope must not share the entry")
	}
}

func TestWebTextOverSyncFallsBackThenFills(t *testing.T) {
	body := realBody(t, "html_0_google_com.html") // 50,470 B
	w := newWebText(t, func(c *WebTextConfig) { c.SyncMax = 16384 })
	in := WebTextInput{ContentType: "text/html", Scope: "s", Body: body}
	r := w.Encode(in)
	if r.Fallback != FallbackOverSync || r.Format == boom.FormatPrimedText || r.Fill != "queued" {
		t.Fatalf("over SyncMax: fallback %q format %s fill %q", r.Fallback, r.Format, r.Fill)
	}
	if r.OK() && !bytes.Equal(decodeAll(t, r.Encoded), body) {
		t.Fatal("the fallback must be byte-exact")
	}
	if h := r.FallbackHeader(); h != "over-cap; async=queued" {
		t.Fatalf("X-Boom-Fallback %q, want the fleet's \"over-cap; async=queued\"", h)
	}
	// While that fill runs, the same body starts NO second encode.
	if r2 := w.Encode(in); r2.Cache != CacheHit && (r2.Fill != FillInFlight || r2.FallbackHeader() != "over-cap; async=in-flight") {
		t.Fatalf("a repeat during the fill: fill %q header %q, want in-flight", r2.Fill, r2.FallbackHeader())
	}
	deadline := time.Now().Add(5 * time.Minute)
	for w.Stats().FillsStored == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	h := w.Encode(in)
	if h.Cache != CacheHit || h.Format != boom.FormatPrimedText || !bytes.Equal(decodeAll(t, h.Encoded), body) {
		t.Fatalf("after the fill: cache %q format %s (stats %+v)", h.Cache, h.Format, w.Stats())
	}
	t.Logf("filled by %s: %d B (batch chosen %d)", h.Engine, len(h.Encoded), w.Stats().FillsBatch)
}

func TestWebTextBusyIsACountedFallback(t *testing.T) {
	w := newWebText(t, func(c *WebTextConfig) { c.EncodeSlots = 1; c.BusyWait = 0; c.CacheEnabled = false })
	hold, held := make(chan struct{}), make(chan struct{})
	go func() { _ = w.lanes.Run(1, func() { close(held); <-hold }) }()
	<-held
	body := realBody(t, "css_0_google_com.css")
	r := w.Encode(WebTextInput{ContentType: "text/css", Body: body})
	close(hold)
	if r.Fallback != ReasonBusy || r.Format == boom.FormatPrimedText || r.Cache != CacheOff {
		t.Fatalf("all lanes busy: fallback %q format %s cache %q", r.Fallback, r.Format, r.Cache)
	}
	if !bytes.Equal(decodeAll(t, r.Encoded), body) || w.Stats().ByReason[ReasonBusy] != 1 || w.Stats().BusySmall != 1 {
		t.Fatalf("busy fallback must be byte-exact and counted: %+v", w.Stats())
	}
	// 14,465 B is inside [StreamingThreshold, PpmdMax]: 0x1B is tried before the 0x01 / 0x81 fallback
	fb := w.strategy.Encode("text/css", body)
	switch r.PPMd {
	case PPMdWon:
		if r.Format != boom.FormatPpmdText || len(r.Encoded) >= len(fb.Encoded) {
			t.Fatalf("0x1B won with %s %d B vs fallback %d B", r.Format, len(r.Encoded), len(fb.Encoded))
		}
	case PPMdDeclined, PPMdBusy:
	default:
		t.Fatalf("busy: 0x1B must have been tried, got %q", r.PPMd)
	}
	if w.Stats().PPMdByOutcome[r.PPMd] != 1 {
		t.Fatalf("the 0x1B outcome must be counted: %+v", w.Stats())
	}
	t.Logf("busy -> 0x1B %s: %d B (0x01/0x81 fallback %d B)", r.PPMd, len(r.Encoded), len(fb.Encoded))
}

func TestWebTextOffAndNotRouted(t *testing.T) {
	off := newWebText(t, func(c *WebTextConfig) { c.Enabled = false })
	body := realBody(t, "css_0_google_com.css")
	r := off.Encode(WebTextInput{ContentType: "text/css", Body: body})
	if r.Fallback != FallbackOff || r.Format == boom.FormatPrimedText || r.PPMd == "" {
		t.Fatalf("0x28 off: fallback %q format %s ppmd %q (0x1B must be tried)", r.Fallback, r.Format, r.PPMd)
	}
	if r.PPMd == PPMdWon && !bytes.Equal(decodeAll(t, r.Encoded), body) {
		t.Fatal("the 0x1B frame must be byte-exact")
	}
	none := newWebText(t, func(c *WebTextConfig) { c.Enabled = false; c.PpmdMax = 0 })
	if r := none.Encode(WebTextInput{ContentType: "text/css", Body: body}); r.PPMd != "" || r.Format == boom.FormatPpmdText {
		t.Fatalf("PpmdMax 0 = no 0x1B: %q %s", r.PPMd, r.Format)
	}
	small := newWebText(t, func(c *WebTextConfig) { c.Enabled = false; c.PpmdMax = 12000 })
	if r := small.Encode(WebTextInput{ContentType: "text/css", Body: body}); r.PPMd != "" {
		t.Fatalf("a body above PpmdMax is not offered to 0x1B: %q", r.PPMd)
	}
	w := newWebText(t, nil)
	tiny := body[:200] // below the routing table's 256 B text floor: no row names 0x28
	if r := w.Encode(WebTextInput{ContentType: "text/css", Body: tiny}); r.Fallback != FallbackNotRouted {
		t.Fatalf("below the text floor: %q", r.Fallback)
	}
	if w.Handles("application/json") || !w.Handles("text/css; charset=utf-8") {
		t.Fatal("Handles: web text only")
	}
}

func TestServerRoutesWebTextToTheFastPath(t *testing.T) {
	s, err := NewServer(Config{}, DefaultWebTextConfig(), "srv")
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(s.Web.Close)
	css := realBody(t, "css_0_google_com.css")
	if r := s.Encode(ResponseMeta{ContentType: "text/css", ETag: `"x"`}, css); r.Format != boom.FormatPrimedText || r.Cache != CacheMiss {
		t.Fatalf("web text: %s cache %q fallback %q", r.Format, r.Cache, r.Fallback)
	}
	if r := s.Encode(ResponseMeta{ContentType: "text/css", ETag: `"x"`}, css); r.Cache != CacheHit {
		t.Fatal("the same response is a cache hit")
	}
	json, err := os.ReadFile("../../../pact/fixtures/medium.json")
	if err != nil {
		t.Fatal(err)
	}
	if r := s.Encode(ResponseMeta{ContentType: "application/json"}, json); r.Cache != "" || r.Format == boom.FormatPrimedText {
		t.Fatalf("JSON keeps the existing strategy: %s cache %q", r.Format, r.Cache)
	}
}
