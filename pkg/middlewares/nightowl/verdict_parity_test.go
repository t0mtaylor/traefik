package nightowl

// verdict_parity_test.go — cross-port PARITY tests for the Traefik NightOwl plugin.
//
// Consumes the SHARED fixture testdata/verdict-fixtures.json (the SAME file the njs
// oracle, C module and MCP suites use). The njs decision() at /etc/nginx/njs/nightowl.js
// is the parity ORACLE; this suite asserts the Go port reaches the SAME canonical tier for
// every case tagged with port "go". Cases tagged njs-only (WAIT/TARPIT/CAPTCHA/ASN-exempt/
// geo/off/non-GET/queue-by-IP) are intentionally skipped here — the Go LITE core tree does
// not implement them (documented in /root/docs/nightowl-tests-2026-12-09.md §DIVERGENCES).
//
// Run:  go test ./pkg/middlewares/nightowl/ -run Parity -v

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type fixtureReq struct {
	URI    string `json:"uri"`
	Method string `json:"method"`
	UA     string `json:"ua"`
	IP     string `json:"ip"`
	ASN    string `json:"asn"`
	Host   string `json:"host"`
	Cookie string `json:"cookie"`
}
type fixtureCase struct {
	ID    string     `json:"id"`
	Desc  string     `json:"desc"`
	Mode  string     `json:"mode"`
	Req   fixtureReq `json:"req"`
	Tier  string     `json:"tier"`
	Serve string     `json:"serve"`
	Ports []string   `json:"ports"`
}
type fixtureConfig struct {
	PathAllowRegex []string `json:"pathAllowRegex"`
	BanUaRegex     []string `json:"banUaRegex"`
	BanIps         []string `json:"banIps"`
	QueueUaRegex   []string `json:"queueUaRegex"`
	QueueIps       []string `json:"queueIps"`
}
type fixtureFile struct {
	Config fixtureConfig `json:"config"`
	Cases  []fixtureCase `json:"cases"`
}

const parityDefaultUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131 Safari/537.36"

func loadFixtures(t *testing.T) fixtureFile {
	t.Helper()
	b, err := os.ReadFile("testdata/verdict-fixtures.json")
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var f fixtureFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	return f
}

// buildGuard constructs a nightOwl with ONLY the core-tree fields classify()/cookieValid()/
// pathAllow use. Go folds the IP blocklist into the BLOCK tier (banIps -> blocklist); the
// njs/C "temporary queue-by-IP" tier has no Go equivalent, so queueIps is NOT loaded.
func buildGuard(cfg fixtureConfig, shadow bool) *nightOwl {
	lg := zerolog.New(zerolog.Nop())
	m := &nightOwl{
		name:         "parity",
		shadow:       shadow,
		tier:         tierLite,
		siteName:     "parity.test",
		cookieSecret: []byte("nightowl-test-secret-xyz"),
		checkStatus:  503,
		queueStatus:  429,
		blockStatus:  403,
		uaBan:        compileRegexes(cfg.BanUaRegex, &lg),
		uaQueue:      compileRegexes(cfg.QueueUaRegex, &lg),
		pathAllow:    compileRegexes(cfg.PathAllowRegex, &lg),
		whitelist:    NewMatcher(),
		blocklist:    NewMatcher(),
		resolver:     NewRealIPResolver(nil, nil),
		metrics:      NewMetrics(),
	}
	m.stats = newStatsCollector(nil, "", "parity") // nil store: counters stay in-memory, nil-safe
	m.blocklist.Swap(BuildTrie(cfg.BanIps))        // Go: IP blocklist -> BLOCK
	return m
}

func tierFromVerdict(v int, cookiePass bool) string {
	switch v {
	case vBlock:
		return "BLOCK"
	case vQueue:
		return "QUEUE"
	case vCheck:
		return "CHECK"
	case vPass:
		if cookiePass {
			return "PASS_COOKIE"
		}
		return "EXEMPT"
	}
	return "UNKNOWN"
}

func TestParityVerdicts(t *testing.T) {
	f := loadFixtures(t)
	ran, skipped := 0, 0
	for _, c := range f.Cases {
		applies := false
		for _, p := range c.Ports {
			if p == "go" {
				applies = true
			}
		}
		if !applies {
			skipped++
			continue
		}
		c := c
		t.Run(c.ID, func(t *testing.T) {
			ran++
			ua := c.Req.UA
			if ua == "" {
				ua = parityDefaultUA
			}
			method := c.Req.Method
			if method == "" {
				method = http.MethodGet
			}
			uri := c.Req.URI
			if uri == "" {
				uri = "/page/"
			}
			ipStr := c.Req.IP
			if ipStr == "" {
				ipStr = "203.0.113.44"
			}
			ip, err := netip.ParseAddr(ipStr)
			if err != nil {
				t.Fatalf("bad ip %q: %v", ipStr, err)
			}

			m := buildGuard(f.Config, c.Mode == "shadow")

			req := httptest.NewRequest(method, "http://parity.test"+uri, nil)
			req.Header.Set("User-Agent", ua)
			cookiePass := false
			switch c.Req.Cookie {
			case "valid":
				req.AddCookie(&http.Cookie{Name: cookieName, Value: m.mintToken(time.Now().UTC(), ua)})
				cookiePass = true
			case "bad":
				req.AddCookie(&http.Cookie{Name: cookieName, Value: "deadbeefdeadbeef"})
			}

			var got string
			// EXEMPT (pathAllow) is decided in ServeHTTP before classify — mirror that here.
			if matchAny(m.pathAllow, req.URL.Path) {
				got = "EXEMPT"
			} else {
				v, _ := m.classify(req, ip)
				got = tierFromVerdict(v, cookiePass && v == vPass)
			}

			if got != c.Tier {
				t.Fatalf("tier mismatch: got=%s want=%s (%s)", got, c.Tier, c.Desc)
			}
			// Shadow must never enforce: ServeHTTP declines when m.shadow. We assert the
			// contract flag here (serve path is covered by TestParityShadowServes).
			if c.Mode == "shadow" && !m.shadow {
				t.Fatalf("shadow case %s but guard not in shadow mode", c.ID)
			}
		})
	}
	t.Logf("parity: ran=%d go-cases, skipped=%d non-go cases", ran, skipped)
}

// TestParityShadowServes proves the SERVE contract: in shadow mode a would-block/would-check
// request is DECLINED to the backend (never gated), while in enforce the same request is gated.
func TestParityShadowServes(t *testing.T) {
	f := loadFixtures(t)
	backendHit := false
	next := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		backendHit = true
		rw.WriteHeader(http.StatusOK)
	})

	// a plain no-cookie GET -> CHECK verdict in both modes.
	for _, mode := range []string{"shadow", "enforce"} {
		backendHit = false
		m := buildGuard(f.Config, mode == "shadow")
		m.next = next
		rw := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://parity.test/whats-on/x/", nil)
		req.Header.Set("User-Agent", parityDefaultUA)
		req.RemoteAddr = "203.0.113.44:12345"
		m.ServeHTTP(rw, req)
		if mode == "shadow" {
			if !backendHit {
				t.Fatalf("shadow: expected backend to be hit (declined), got status %d", rw.Code)
			}
		} else {
			if backendHit {
				t.Fatalf("enforce: backend should NOT be hit for a CHECK verdict")
			}
			if rw.Code != 503 {
				t.Fatalf("enforce: expected 503 CHECK gate, got %d", rw.Code)
			}
		}
	}
}

// TestParityFailOpen proves the no-secret path fails fully OPEN (vPass), matching the njs
// oracle (pass_exempt): with no secret the CHECK challenge is unsatisfiable (mintToken == ""),
// so the guard passes rather than challenge-looping. Ban/queue still enforce above this.
// (Was a documented DIVERGENCE D2 — now RESOLVED by no_native; verdict.go returns vPass with
// source "no-secret-open".)
func TestParityFailOpen(t *testing.T) {
	f := loadFixtures(t)
	m := buildGuard(f.Config, false)
	m.cookieSecret = nil // no secret
	req := httptest.NewRequest(http.MethodGet, "http://parity.test/page/", nil)
	req.Header.Set("User-Agent", parityDefaultUA)
	ip := netip.MustParseAddr("203.0.113.44")
	v, _ := m.classify(req, ip)
	if v != vPass {
		t.Fatalf("no-secret no-cookie: expected vPass (fail-open, njs parity), got verdict=%d", v)
	}
}

// TestUaHashParity locks the Go uaHash to the njs oracle's ×31 Java-style rolling hash
// (h=(h<<5)-h+c, read back as uint32, base36 lowercase). These expected values were computed
// from the live njs uaHash and independently confirmed by no_native. Equal uaHash + the
// already-matching HMAC/day-bucket/base64url means a __nightowl cookie minted at an njs edge
// validates at a Go edge and vice-versa (D1 — cookie portability — RESOLVED).
func TestUaHashParity(t *testing.T) {
	cases := map[string]string{
		"HeadlessChrome/120":   "112fg5v",
		"python-requests/2.31": "2axo0k",
		"":                     "0",
	}
	for ua, want := range cases {
		if got := uaHash(ua); got != want {
			t.Fatalf("uaHash(%q) = %q, want %q (njs ×31 parity)", ua, got, want)
		}
	}
}

// TestCrossEdgeCookie proves a cookie minted with the njs scheme validates in Go: it builds the
// expected token independently (njs ×31 uaHash -> HMAC-SHA256(secret, "YYYYMMDD|uaHash") ->
// base64url) and asserts both that Go's mintToken produces the identical string AND that
// cookieValid accepts it. If Go and njs ever diverge on the hash again, this fails.
func TestCrossEdgeCookie(t *testing.T) {
	f := loadFixtures(t)
	m := buildGuard(f.Config, false)
	ua := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131 Safari/537.36"
	now := time.Now().UTC()

	// njs-side token, computed here from first principles (no dependency on Go's helpers).
	njsHash := njsUaHash(ua)
	mac := hmac.New(sha256.New, m.cookieSecret)
	_, _ = mac.Write([]byte(now.Format("20060102") + "|" + njsHash))
	njsToken := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if goToken := m.mintToken(now, ua); goToken != njsToken {
		t.Fatalf("mintToken mismatch: go=%q njs=%q (hash %q)", goToken, njsToken, njsHash)
	}
	req := httptest.NewRequest(http.MethodGet, "http://parity.test/page/", nil)
	req.Header.Set("User-Agent", ua)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: njsToken})
	if !m.cookieValid(req) {
		t.Fatalf("Go rejected an njs-minted cookie (cross-edge portability broken)")
	}
}

// njsUaHash is the reference njs ×31 rolling hash, transcribed for the cross-edge test. It is
// the ORACLE spec; Go's own uaHash must agree with it (asserted in TestUaHashParity).
func njsUaHash(ua string) string {
	var h int32
	for _, c := range []byte(ua) {
		h = (h << 5) - h + int32(c)
	}
	return strconv.FormatUint(uint64(uint32(h)), 36)
}
