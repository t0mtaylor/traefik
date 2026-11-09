package aibots

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
)

// ---- fakes ----

type fakeStore struct {
	flushIncr map[string]int64
	flushSet  map[string]int64
	flushErr  error

	healthKey string
	healthVal []byte
	healthErr error
	closed    bool
}

func (f *fakeStore) FlushStats(_ context.Context, incr map[string]int64, set map[string]int64) error {
	if f.flushErr != nil {
		return f.flushErr
	}
	if f.flushIncr == nil {
		f.flushIncr = map[string]int64{}
	}
	for k, v := range incr {
		f.flushIncr[k] += v
	}
	f.flushSet = set
	return nil
}

func (f *fakeStore) SetHealth(_ context.Context, key string, val []byte, _ time.Duration) error {
	if f.healthErr != nil {
		return f.healthErr
	}
	f.healthKey = key
	f.healthVal = val
	return nil
}

func (f *fakeStore) Close() error { f.closed = true; return nil }

// ---- helpers ----

func okHandler() (http.Handler, *bool) {
	called := new(bool)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*called = true
		w.WriteHeader(http.StatusOK)
	}), called
}

// testAI builds a middleware with an explicit token set and mode, without going through New()
// (so no network / goroutines). The matcher is built from the given records.
func testAI(t *testing.T, monitor bool, block int, recs []botRecord) (*aiBots, *bool) {
	t.Helper()
	nop := zerolog.Nop()
	next, called := okHandler()
	if block == 0 {
		block = 403
	}
	a := &aiBots{
		next:        next,
		name:        "test",
		monitor:     monitor,
		blockStatus: block,
		scopeSkip:   compileRegexes(DefaultScopeSkip, &nop),
		resolver:    NewRealIPResolver(nil, nil),
		matcher:     newSwappableMatcher(),
		metrics:     NewMetrics(),
	}
	a.matcher.swap(buildMatcher(recs))
	return a, called
}

func doReq(a *aiBots, path, ua string, headers map[string]string) *httptest.ResponseRecorder {
	req, _ := http.NewRequest(http.MethodGet, "http://example.com"+path, nil)
	req.RemoteAddr = "203.0.113.5:1234"
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	a.ServeHTTP(rr, req)
	return rr
}

var sampleRecs = []botRecord{
	{Token: "GPTBot", Category: "ai-training", Respect: "yes"},
	{Token: "Applebot", Category: "ai-search", Respect: "yes"},
	{Token: "Applebot-Extended", Category: "ai-training", Respect: "yes"},
	{Token: "Googlebot", Category: "search", Respect: "yes"},
	{Token: "Google-Extended", Category: "ai-training", Respect: "yes"},
	{Token: "Bytespider", Category: "ai-training", Respect: "no", HighPriority: true},
	{Token: "Operator", Category: "ai-assistant", Respect: "yes"},
	{Token: "Code", Category: "ai-assistant", Respect: "yes"},
}

// ---- tests ----

func TestMonitor_NeverBlocks(t *testing.T) {
	a, called := testAI(t, true, 403, sampleRecs)
	rr := doReq(a, "/some/page", "Mozilla/5.0 (compatible; GPTBot/1.1; +https://openai.com/gptbot)", nil)
	if rr.Code != http.StatusOK || !*called {
		t.Fatalf("monitor must never block: code=%d called=%v", rr.Code, *called)
	}
}

func TestBlock_ReturnsBlockStatus(t *testing.T) {
	a, called := testAI(t, false, 403, sampleRecs)
	rr := doReq(a, "/some/page", "GPTBot/1.1", nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("block mode should return 403 for a matched bot, got %d", rr.Code)
	}
	if *called {
		t.Fatal("next must NOT be called for a blocked bot")
	}
}

func TestBlock_CustomStatus(t *testing.T) {
	a, called := testAI(t, false, 429, sampleRecs)
	rr := doReq(a, "/", "GPTBot/1.1", nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("custom block status 429 expected, got %d", rr.Code)
	}
	if *called {
		t.Fatal("next must not be called")
	}
}

func TestNonBot_PassesInBothModes(t *testing.T) {
	for _, monitor := range []bool{true, false} {
		a, called := testAI(t, monitor, 403, sampleRecs)
		rr := doReq(a, "/", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15) Safari/605", nil)
		if rr.Code != http.StatusOK || !*called {
			t.Fatalf("a normal browser UA must pass (monitor=%v): code=%d", monitor, rr.Code)
		}
	}
}

func TestScopeSkip_NotInspected(t *testing.T) {
	a, called := testAI(t, false, 403, sampleRecs)
	// A static asset from a bot UA must still pass (scope precedes inspection).
	rr := doReq(a, "/app.js", "GPTBot/1.1", nil)
	if rr.Code != http.StatusOK || !*called {
		t.Fatalf("scoped path must pass even for a bot UA: code=%d", rr.Code)
	}
}

func TestLongestMatch_AppleExtendedBeatsApplebot(t *testing.T) {
	m := buildMatcher(sampleRecs)
	ua := "Mozilla/5.0 (compatible; Applebot-Extended/1.0; +http://www.apple.com/go/applebot)"
	rec, ok := m.match(ua)
	if !ok {
		t.Fatal("Applebot-Extended UA should match")
	}
	if rec.Token != "Applebot-Extended" {
		t.Fatalf("longest match must be Applebot-Extended, got %q", rec.Token)
	}
}

func TestLongestMatch_GoogleExtendedNotGooglebot(t *testing.T) {
	m := buildMatcher(sampleRecs)
	rec, ok := m.match("Mozilla/5.0 (compatible; Google-Extended)")
	if !ok || rec.Token != "Google-Extended" {
		t.Fatalf("Google-Extended UA must attribute Google-Extended, got %q ok=%v", rec.Token, ok)
	}
	// And a plain Googlebot UA still attributes Googlebot.
	rec2, ok2 := m.match("Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
	if !ok2 || rec2.Token != "Googlebot" {
		t.Fatalf("Googlebot UA must attribute Googlebot, got %q ok=%v", rec2.Token, ok2)
	}
}

func TestShortToken_WordBoundary(t *testing.T) {
	m := buildMatcher(sampleRecs)
	// "Operator" must NOT match inside "Cooperator".
	if _, ok := m.match("Mozilla/5.0 Cooperator/1.0"); ok {
		t.Fatal("Operator must not match inside Cooperator")
	}
	// But a standalone Operator token must match.
	if rec, ok := m.match("ChatGPT-Operator/1.0"); !ok || rec.Token != "Operator" {
		t.Fatalf("standalone Operator must match, got %q ok=%v", rec.Token, ok)
	}
	// "Code" must not match inside "Barcode".
	if _, ok := m.match("Barcode-Reader/3.2"); ok {
		t.Fatal("Code must not match inside Barcode")
	}
	if rec, ok := m.match("Some Code/1.0"); !ok || rec.Token != "Code" {
		t.Fatalf("standalone Code must match, got %q ok=%v", rec.Token, ok)
	}
}

func TestHighPriority_RespectNo(t *testing.T) {
	m := buildMatcher(sampleRecs)
	rec, ok := m.match("Mozilla/5.0 (compatible; Bytespider; ...)")
	if !ok || !rec.HighPriority {
		t.Fatalf("Bytespider (respect:no) must be high priority, got %+v ok=%v", rec, ok)
	}
}

func TestAllowList_Suppression(t *testing.T) {
	bl := &botList{records: sampleRecs}
	sel := newSelection(nil, nil, []string{"GPTBot"})
	recs := sel.apply(bl)
	m := buildMatcher(recs)
	if _, ok := m.match("GPTBot/1.1"); ok {
		t.Fatal("GPTBot is allow-listed: it must not match")
	}
	// A non-allow-listed bot still matches.
	if _, ok := m.match("Applebot-Extended/1.0"); !ok {
		t.Fatal("non-allow-listed bot must still match")
	}
}

func TestSelection_CategoryFilter(t *testing.T) {
	bl := &botList{records: sampleRecs}
	sel := newSelection([]string{"ai-training"}, nil, nil)
	recs := sel.apply(bl)
	m := buildMatcher(recs)
	// GPTBot is ai-training ⇒ matches.
	if _, ok := m.match("GPTBot/1.1"); !ok {
		t.Fatal("ai-training GPTBot must match under an ai-training category filter")
	}
	// Googlebot is category "search" ⇒ filtered out.
	if _, ok := m.match("Googlebot/2.1"); ok {
		t.Fatal("search-category Googlebot must be filtered out")
	}
}

func TestFailedRefresh_KeepsLastSet(t *testing.T) {
	a, _ := testAI(t, true, 403, sampleRecs)
	before := a.matcher.len()
	if before == 0 {
		t.Fatal("precondition: matcher must be populated")
	}
	// Point at an address that cannot connect; refreshOnce must keep the previous matcher.
	a.listURL = "http://127.0.0.1:1/robots.json"
	a.refreshOnce(context.Background())
	if a.matcher.len() != before {
		t.Fatalf("failed refresh must keep the last matcher: before=%d after=%d", before, a.matcher.len())
	}
	a.refreshMu.Lock()
	gotErr := a.lastRefreshErr
	a.refreshMu.Unlock()
	if gotErr == "" {
		t.Fatal("a failed refresh must record an error for the dashboard")
	}
}

func TestStatsFlush(t *testing.T) {
	fs := &fakeStore{}
	s := newStatsCollector(fs, "aibots:stats:", "mxtest")
	s.incr(statMatched)
	s.incr(statMatched)
	s.incr(statBlocked)
	s.incr(catField("ai-training"))
	s.setGauge(statListSize, 42)
	s.flush(context.Background())

	if got := fs.flushIncr["aibots:stats:mxtest:matched"]; got != 2 {
		t.Fatalf("matched flush = %d, want 2", got)
	}
	if got := fs.flushIncr["aibots:stats:mxtest:blocked"]; got != 1 {
		t.Fatalf("blocked flush = %d, want 1", got)
	}
	if got := fs.flushIncr["aibots:stats:mxtest:cat:ai-training"]; got != 1 {
		t.Fatalf("cat:ai-training flush = %d, want 1", got)
	}
	if got := fs.flushSet["aibots:stats:mxtest:listsize"]; got != 42 {
		t.Fatalf("listsize gauge = %d, want 42", got)
	}
}

func TestStatsFlush_RetriesOnError(t *testing.T) {
	fs := &fakeStore{flushErr: context.DeadlineExceeded}
	s := newStatsCollector(fs, "aibots:stats:", "mxtest")
	s.incr(statMatched)
	s.flush(context.Background()) // fails; delta must be put back
	fs.flushErr = nil
	s.flush(context.Background()) // retries
	if got := fs.flushIncr["aibots:stats:mxtest:matched"]; got != 1 {
		t.Fatalf("delta must survive a failed flush and retry: got %d, want 1", got)
	}
}

func TestConfig_ModeDefaults(t *testing.T) {
	// Decoder-independent default: nil Mode ⇒ monitor (safe). Mirrors the WAF shadow default.
	if !(&dynamic.AIBots{Mode: nil}).IsMonitor() {
		t.Error("nil Mode must read as monitor (safe default)")
	}
	block := "block"
	if (&dynamic.AIBots{Mode: &block}).IsMonitor() {
		t.Error("mode: block must NOT be monitor")
	}
	other := "observe"
	if !(&dynamic.AIBots{Mode: &other}).IsMonitor() {
		t.Error("any mode other than block must read as monitor")
	}
}

func TestNew_MonitorByDefault_AndReferral(t *testing.T) {
	// Exercise the real constructor with the embedded list, monitor mode, referral matching on.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	block := "monitor"
	cfg := dynamic.AIBots{Mode: &block, MatchReferer: true, MatchOrigin: true}
	h, err := New(ctx, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), cfg, "aibots@test")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a := h.(*aiBots)
	if a.matcher.len() == 0 {
		t.Fatal("New must populate the matcher from the embedded list")
	}
	// A known bot UA passes in monitor mode.
	rr := doReq(a, "/", "GPTBot/1.1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("monitor must pass, got %d", rr.Code)
	}
	// A referral from an AI host is accounted (never blocks).
	rr2 := doReq(a, "/", "Mozilla/5.0", map[string]string{"Referer": "https://chat.openai.com/"})
	if rr2.Code != http.StatusOK {
		t.Fatalf("referral request must pass, got %d", rr2.Code)
	}
}

func TestEmbeddedList_NonEmpty(t *testing.T) {
	bl := embeddedList()
	if len(bl.records) < 50 {
		t.Fatalf("embedded robots.json should parse to many bots, got %d", len(bl.records))
	}
	// Every record has a token and one of the four categories.
	valid := map[string]bool{"ai-training": true, "ai-search": true, "ai-assistant": true, "search": true}
	for _, r := range bl.records {
		if r.Token == "" || !valid[r.Category] {
			t.Fatalf("bad record: %+v", r)
		}
	}
}


// TestPublishHealth_WritesDecodableHeartbeat is a regression test for the heartbeat that showed
// the dashboard valkey link as DOWN even while stats flushed fine: publishHealth used
// boomcodec.Marshal on a Go struct, which boom.Encode rejects ("unsupported type"), so no
// heartbeat was ever written. It must publish a decodable heartbeat under the PER-MIDDLEWARE key
// aibots:health:<node>:<middleware> (the monitor + block middlewares share a node but must NOT
// clobber one health key) carrying the middleware name + provenance.
func TestPublishHealth_WritesDecodableHeartbeat(t *testing.T) {
	fs := &fakeStore{}
	a, _ := testAI(t, true, 403, sampleRecs)
	a.store = fs
	a.stats = newStatsCollector(fs, "aibots:stats:", "testnode")
	a.valkeyEndpoint = "ttdf-valkey-proxy:6382"

	a.publishHealth(context.Background())

	if fs.healthKey == "" || len(fs.healthVal) == 0 {
		t.Fatalf("publishHealth wrote no heartbeat (struct-encode regression): key=%q len=%d", fs.healthKey, len(fs.healthVal))
	}
	wantKey := "aibots:health:testnode:" + a.name
	if fs.healthKey != wantKey {
		t.Fatalf("health key = %q, want %q (per-middleware key so monitor+block don't clobber)", fs.healthKey, wantKey)
	}
	v, err := boomcodec.Unmarshal(fs.healthVal)
	if err != nil {
		t.Fatalf("heartbeat not decodable: %v", err)
	}
	m, ok := v.(map[string]interface{})
	if !ok {
		t.Fatalf("heartbeat decoded to %T, want map", v)
	}
	if m["node"] != "testnode" {
		t.Fatalf("heartbeat node = %v, want testnode", m["node"])
	}
	if m["mode"] != "monitor" {
		t.Fatalf("heartbeat mode = %v, want monitor", m["mode"])
	}
	// The heartbeat must carry the middleware name so the reader can list monitor AND block
	// separately, plus the version provenance (version.Version = "dev" in tests).
	if m["middleware"] != a.name {
		t.Fatalf("heartbeat middleware = %v, want %q", m["middleware"], a.name)
	}
	if m["version"] == nil || m["version"] == "" {
		t.Fatalf("heartbeat version missing, want provenance")
	}
}

// TestPerBotAndDailyCounters: a blocked match increments the per-bot matched+blocked fields
// (bot:<name>:<category>:<hp>:metric, lazily created) and the per-UTC-day blocked bucket.
func TestPerBotAndDailyCounters(t *testing.T) {
	fs := &fakeStore{}
	a, _ := testAI(t, false, 403, sampleRecs) // block mode
	a.store = fs
	a.stats = newStatsCollector(fs, "aibots:stats:", "mxtest")

	// Bytespider is ai-training + respect:no (HighPriority) in sampleRecs.
	rr := doReq(a, "/", "Bytespider", nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for blocked bot, got %d", rr.Code)
	}
	a.stats.flush(context.Background())

	today := time.Now().UTC().Format("20060102")
	want := map[string]int64{
		"aibots:stats:mxtest:matched":                              1,
		"aibots:stats:mxtest:blocked":                              1,
		"aibots:stats:mxtest:bot:Bytespider:ai-training:1:matched": 1,
		"aibots:stats:mxtest:bot:Bytespider:ai-training:1:blocked": 1,
		"aibots:stats:mxtest:blocked:day:" + today:                 1,
	}
	for k, w := range want {
		if got := fs.flushIncr[k]; got != w {
			t.Fatalf("flushIncr[%q] = %d, want %d (all=%v)", k, got, w, fs.flushIncr)
		}
	}
}
