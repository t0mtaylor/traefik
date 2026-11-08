package ttdfblock

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// ---- fakes ----

// fakeStore implements Store with real SET-NX single-flight semantics so the dedupe test is
// meaningful, plus configurable rate/kill/error behaviour.
type fakeStore struct {
	mu sync.Mutex

	submitted map[string]bool // SubmitOnce NX state, keyed by dedupe key
	released  []string
	rateAllow bool
	rateErr   error
	killOn    bool
	killErr   error
	members   []string
	pushN     int
	pushErr   error
	flushErr  error
	setNXErr  error
	healthVal string
}

func newFakeStore() *fakeStore {
	return &fakeStore{submitted: map[string]bool{}, rateAllow: true}
}

func (f *fakeStore) SubmitOnce(_ context.Context, key string, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setNXErr != nil {
		return false, f.setNXErr
	}
	if f.submitted[key] {
		return false, nil
	}
	f.submitted[key] = true
	return true, nil
}

func (f *fakeStore) ReleaseSubmit(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.submitted, key)
	f.released = append(f.released, key)
	return nil
}

func (f *fakeStore) RateAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, error) {
	return f.rateAllow, f.rateErr
}

func (f *fakeStore) PushRecent(_ context.Context, _, _ string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushN++
	return f.pushErr
}

func (f *fakeStore) KillSwitch(_ context.Context, _ string) (bool, error) {
	return f.killOn, f.killErr
}

func (f *fakeStore) Members(_ context.Context, _ []string) ([]string, error) {
	return f.members, nil
}

func (f *fakeStore) FlushStats(_ context.Context, _ map[string]int64, _ map[string]int64) error {
	return f.flushErr
}

func (f *fakeStore) SetHealth(_ context.Context, _, val string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healthVal = val
	return nil
}

func (f *fakeStore) Close() error { return nil }

// fakeSubmitter records exactly which TTDF action was invoked, so a test can assert that a
// MONITOR middleware NEVER emits add_long_term_block.
type fakeSubmitter struct {
	mu         sync.Mutex
	monitorN   int
	enforceN   int
	lastIP     string
	lastReason string
	err        error
}

func (s *fakeSubmitter) SubmitMonitor(_ context.Context, ip string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.monitorN++
	s.lastIP = ip
	return s.err
}

func (s *fakeSubmitter) SubmitEnforce(_ context.Context, ip, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enforceN++
	s.lastIP = ip
	s.lastReason = reason
	return s.err
}

// ---- helpers ----

func okHandler() (http.Handler, *bool) {
	called := new(bool)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*called = true
		w.WriteHeader(http.StatusOK)
	}), called
}

type mwOpts struct {
	monitor   bool
	kill      bool
	trusted   []string
	whitelist []string
	store     Store
	client    submitter
	queueCap  int
}

func testMW(t *testing.T, o mwOpts) (*ttdfBlock, *bool) {
	t.Helper()
	next, called := okHandler()
	capN := o.queueCap
	if capN == 0 {
		capN = 100
	}
	var st Store = o.store
	m := &ttdfBlock{
		next:            next,
		name:            "test",
		monitor:         o.monitor,
		killSwitch:      o.kill,
		reason:          "test offender",
		sourceTag:       "traefik-ttdfblock",
		resolver:        NewRealIPResolver(nil, o.trusted),
		whitelist:       NewMatcher(),
		client:          o.client,
		store:           st,
		breaker:         newBreaker(3, 2*time.Second),
		dedupeKeyPrefix: "ttdf:submitted:",
		dedupeTTL:       time.Hour,
		rateLimitPerMin: 30,
		apiKey:          "SECRET_API_KEY",
		valkeyPassword:  "SECRET_VK_PW",
		jobs:            make(chan submitJob, capN),
	}
	m.stats = newStatsCollector(st, "ttdf:stats:", "n")
	if len(o.whitelist) > 0 {
		m.whitelist.Swap(BuildTrie(o.whitelist))
	}
	return m, called
}

func statCount(m *ttdfBlock, field string) int64 {
	return m.stats.counts[field].Load()
}

func doReq(m *ttdfBlock, remoteAddr, path string, headers map[string]string) *httptest.ResponseRecorder {
	req, _ := http.NewRequest(http.MethodGet, "http://example.com"+path, nil)
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	m.ServeHTTP(rr, req)
	return rr
}

// ---- hot-path tests ----

// The hot path must only buffer to the channel — NEVER submit synchronously — and always pass.
func TestHotPath_NonBlocking_PassesAndEnqueues(t *testing.T) {
	fs := newFakeStore()
	sub := &fakeSubmitter{}
	m, called := testMW(t, mwOpts{monitor: true, store: fs, client: sub})

	rr := doReq(m, "203.0.113.5:1111", "/trap", nil)

	if !*called || rr.Code != http.StatusOK {
		t.Fatalf("next must run synchronously and pass: called=%v code=%d", *called, rr.Code)
	}
	if sub.monitorN != 0 || sub.enforceN != 0 {
		t.Fatalf("hot path must NOT submit synchronously (monitor=%d enforce=%d)", sub.monitorN, sub.enforceN)
	}
	if len(m.jobs) != 1 {
		t.Fatalf("job should be buffered for the background worker, got %d", len(m.jobs))
	}
	if got := statCount(m, statTotal); got != 1 {
		t.Fatalf("total counter=%d want 1", got)
	}
}

// A down/unroutable valkey via the REAL client + background workers must add zero hot-path
// latency and never block the request.
func TestHotPath_ValkeyBlackhole_NoAddedLatency(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tru := true
	next, called := okHandler()
	h, err := New(ctx, next, dynamicTTDFBlackhole(&tru), "blackhole")
	if err != nil {
		t.Fatal(err)
	}
	m := h.(*ttdfBlock)

	const n = 2000
	var maxD time.Duration
	for i := 0; i < n; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://example.com/trap", nil)
		req.RemoteAddr = "203.0.113.5:1111"
		rr := httptest.NewRecorder()
		t0 := time.Now()
		m.ServeHTTP(rr, req)
		if d := time.Since(t0); d > maxD {
			maxD = d
		}
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d blocked with a dead valkey: %d (must always pass)", i, rr.Code)
		}
	}
	_ = called
	if maxD > 25*time.Millisecond {
		t.Fatalf("hot path slow with a blackholed valkey: max %v", maxD)
	}
}

// The bounded channel is the ONLY backpressure the hot path can feel: a full queue drops the
// submit (counted) and the request still passes.
func TestHotPath_DropOnFullQueue(t *testing.T) {
	fs := newFakeStore()
	m, called := testMW(t, mwOpts{monitor: true, store: fs, client: &fakeSubmitter{}, queueCap: 1})
	// Pre-fill the channel so the next enqueue is a drop.
	m.jobs <- submitJob{ip: "1.1.1.1"}

	rr := doReq(m, "203.0.113.5:1111", "/trap", nil)
	if !*called || rr.Code != http.StatusOK {
		t.Fatalf("request must still pass when the queue is full: code=%d", rr.Code)
	}
	if got := statCount(m, statDropped); got != 1 {
		t.Fatalf("dropped counter=%d want 1", got)
	}
}

// A whitelisted real IP is never submitted.
func TestHotPath_Whitelist_Suppresses(t *testing.T) {
	fs := newFakeStore()
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: &fakeSubmitter{}, whitelist: []string{"203.0.113.0/24"}})
	rr := doReq(m, "203.0.113.5:1111", "/trap", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("whitelisted request must pass: %d", rr.Code)
	}
	if len(m.jobs) != 0 {
		t.Fatalf("whitelisted IP must NOT be enqueued, got %d", len(m.jobs))
	}
	if got := statCount(m, statSuppressedWhitelist); got != 1 {
		t.Fatalf("suppressed_whitelist counter=%d want 1", got)
	}
}

// The Wikimedia ranges are seeded by New() and must suppress a Wikimedia client.
func TestHotPath_WikimediaNeverSubmitted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tru := true
	next, _ := okHandler()
	h, _ := New(ctx, next, dynamicTTDFBlackhole(&tru), "wm")
	m := h.(*ttdfBlock)
	// 208.80.152.0/22 is a Wikimedia range.
	rr := doReq(m, "208.80.153.100:4444", "/trap", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("wikimedia request must pass: %d", rr.Code)
	}
	if got := statCount(m, statSuppressedWhitelist); got != 1 {
		t.Fatalf("wikimedia must be whitelist-suppressed, counter=%d", got)
	}
}

// Kill-switch: no work at all, no enqueue, no counters.
func TestHotPath_KillSwitch_NoSubmission(t *testing.T) {
	fs := newFakeStore()
	m, called := testMW(t, mwOpts{monitor: true, kill: true, store: fs, client: &fakeSubmitter{}})
	rr := doReq(m, "203.0.113.5:1111", "/trap", nil)
	if !*called || rr.Code != http.StatusOK {
		t.Fatalf("kill-switch must still pass: code=%d", rr.Code)
	}
	if len(m.jobs) != 0 || statCount(m, statTotal) != 0 {
		t.Fatalf("kill-switch must enqueue nothing: jobs=%d total=%d", len(m.jobs), statCount(m, statTotal))
	}
}

// Resolver ambiguity (unparseable peer, no trusted header path) ⇒ drop the submit, pass.
func TestHotPath_UnresolvableIP_Dropped(t *testing.T) {
	fs := newFakeStore()
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: &fakeSubmitter{}})
	rr := doReq(m, "not-an-ip", "/trap", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("unresolvable IP must still pass: %d", rr.Code)
	}
	if got := statCount(m, statDropped); got != 1 {
		t.Fatalf("dropped counter=%d want 1", got)
	}
}

// ---- Escalator seam ----

func TestEscalate_RespectsWhitelistAndEnqueues(t *testing.T) {
	fs := newFakeStore()
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: &fakeSubmitter{}, whitelist: []string{"10.0.0.0/8"}})
	// Whitelisted escalation suppressed.
	m.Escalate(mustAddr("10.1.2.3"), "waf would-block")
	if len(m.jobs) != 0 || statCount(m, statSuppressedWhitelist) != 1 {
		t.Fatalf("whitelisted escalation must be suppressed")
	}
	// Non-whitelisted escalation enqueued.
	m.Escalate(mustAddr("198.51.100.9"), "waf would-block")
	if len(m.jobs) != 1 || statCount(m, statTotal) != 1 {
		t.Fatalf("escalation should enqueue one candidate")
	}
}

// ---- background submit-loop (submitOne) tests ----

// MONITOR mode must submit ONLY the non-destructive ban event and NEVER add_long_term_block.
func TestSubmitOne_Monitor_BanEventOnly(t *testing.T) {
	fs := newFakeStore()
	sub := &fakeSubmitter{}
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: sub})
	m.submitOne(context.Background(), submitJob{ip: "198.51.100.5", enforce: false, reason: "x"})
	if sub.monitorN != 1 {
		t.Fatalf("monitor submission count=%d want 1", sub.monitorN)
	}
	if sub.enforceN != 0 {
		t.Fatalf("MONITOR must NEVER call add_long_term_block (enforce count=%d)", sub.enforceN)
	}
	if statCount(m, statMonitor) != 1 {
		t.Fatalf("monitor stat=%d want 1", statCount(m, statMonitor))
	}
	if fs.pushN != 1 {
		t.Fatalf("recent feed should be pushed once, got %d", fs.pushN)
	}
}

// ENFORCE mode submits the firewall-tier add_long_term_block.
func TestSubmitOne_Enforce_LongTermBlock(t *testing.T) {
	fs := newFakeStore()
	sub := &fakeSubmitter{}
	m, _ := testMW(t, mwOpts{monitor: false, store: fs, client: sub})
	m.submitOne(context.Background(), submitJob{ip: "198.51.100.6", enforce: true, reason: "abuse"})
	if sub.enforceN != 1 || sub.monitorN != 0 {
		t.Fatalf("enforce should call add_long_term_block only: enforce=%d monitor=%d", sub.enforceN, sub.monitorN)
	}
	if statCount(m, statEnforce) != 1 {
		t.Fatalf("enforce stat=%d want 1", statCount(m, statEnforce))
	}
}

// Cluster-wide single-flight: only the winning task of 3 submits; the others count deduped.
func TestSubmitOne_SubmitOnce_NX_SingleFlight(t *testing.T) {
	fs := newFakeStore()
	sub := &fakeSubmitter{}
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: sub})
	job := submitJob{ip: "198.51.100.7", enforce: false}
	for i := 0; i < 3; i++ {
		m.submitOne(context.Background(), job)
	}
	if sub.monitorN != 1 {
		t.Fatalf("only ONE of the 3 submits should reach TTDF, got %d", sub.monitorN)
	}
	if statCount(m, statDeduped) != 2 {
		t.Fatalf("deduped=%d want 2", statCount(m, statDeduped))
	}
}

// Global rate cap suppresses the submission.
func TestSubmitOne_RateLimited(t *testing.T) {
	fs := newFakeStore()
	fs.rateAllow = false
	sub := &fakeSubmitter{}
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: sub})
	m.submitOne(context.Background(), submitJob{ip: "198.51.100.8"})
	if sub.monitorN != 0 {
		t.Fatalf("rate-limited candidate must not submit, got %d", sub.monitorN)
	}
	if statCount(m, statRateLimited) != 1 {
		t.Fatalf("rate_limited=%d want 1", statCount(m, statRateLimited))
	}
}

// An API error counts api_error, trips the breaker, and releases the dedupe key for retry.
func TestSubmitOne_APIError_FailsOpenAndReleases(t *testing.T) {
	fs := newFakeStore()
	sub := &fakeSubmitter{err: errors.New("ttdf api down")}
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: sub})
	m.submitOne(context.Background(), submitJob{ip: "198.51.100.9"})
	if statCount(m, statApiError) != 1 {
		t.Fatalf("api_error=%d want 1", statCount(m, statApiError))
	}
	if len(fs.released) != 1 {
		t.Fatalf("failed submit must release the dedupe key for retry, released=%v", fs.released)
	}
}

// A valkey error on the dedupe SET NX fails SAFE (no submit — cannot guarantee single-flight).
func TestSubmitOne_DedupeError_FailsSafeNoSubmit(t *testing.T) {
	fs := newFakeStore()
	fs.setNXErr = errors.New("valkey down")
	sub := &fakeSubmitter{}
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: sub})
	m.submitOne(context.Background(), submitJob{ip: "198.51.100.10"})
	if sub.monitorN != 0 {
		t.Fatalf("a dedupe-SETNX error must NOT submit (fail-safe), got %d", sub.monitorN)
	}
	if statCount(m, statApiError) != 1 {
		t.Fatalf("api_error=%d want 1", statCount(m, statApiError))
	}
}

// pollKill folds the cached valkey kill switch.
func TestPollKill_SetsCachedState(t *testing.T) {
	fs := newFakeStore()
	fs.killOn = true
	m, _ := testMW(t, mwOpts{monitor: true, store: fs, client: &fakeSubmitter{}})
	m.pollKill(context.Background())
	if !m.killCached.Load() {
		t.Fatal("pollKill should cache the valkey kill switch")
	}
	// A kill error keeps the last-known value (fail-open: never flips on).
	fs.killErr = errors.New("valkey down")
	fs.killOn = false
	m.pollKill(context.Background())
	if !m.killCached.Load() {
		t.Fatal("a kill-poll error must keep the last-known value")
	}
}

// ---- redaction ----

func TestRedactErr_StripsSecrets(t *testing.T) {
	m, _ := testMW(t, mwOpts{monitor: true, store: newFakeStore(), client: &fakeSubmitter{}})
	err := fmt.Errorf("dial failed key=SECRET_API_KEY pw=SECRET_VK_PW")
	got := m.redactErr(err)
	if containsAny(got, "SECRET_API_KEY", "SECRET_VK_PW") {
		t.Fatalf("redactErr leaked a secret: %q", got)
	}
}

// ---- small helpers ----

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// dynamicTTDFBlackhole builds a config pointed at an unroutable valkey + TTDF endpoint, so New()
// wires the real client + background workers but nothing can actually reach the network.
func dynamicTTDFBlackhole(monitor *bool) dynamic.TTDFBlock {
	return dynamic.TTDFBlock{
		Monitor:     monitor,
		ValkeyAddr:  "192.0.2.1:6379",
		APIEndpoint: "http://192.0.2.1:9/",
	}
}
