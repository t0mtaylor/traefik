package nightowl

// verdict.go implements the NightOwl verdict tree layered on top of the async-WAF base
// copied from the wafqueue middleware. It mirrors the njs NightOwl decision() semantics:
//
//	ban (permanent hard-block)  >  queue (temporary)  >  valid cookie (pass)  >  check (challenge)
//
// pathAllow + whitelist are handled earlier in ServeHTTP. The IP blocklist trie — the shared
// PRO inspection state the worker writes to valkey — folds into the BLOCK tier here. Every
// path fails OPEN; shadow mode computes + logs the verdict but never serves a gate page.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// Tiers for LITE vs PROFESSIONAL feature gating.
const (
	tierLite = iota
	tierPro
)

// Verdicts (vPass => DECLINE to the backend).
const (
	vPass = iota
	vCheck
	vQueue
	vBlock
)

const cookieName = "__nightowl"

// matchAny reports whether s matches any compiled regex (case handled at compile time).
func matchAny(res []*regexp.Regexp, s string) bool {
	if s == "" {
		return false
	}
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// classify runs the NightOwl verdict tree and returns the verdict + a source label for
// stats/metrics. It is side-effect-free and allocation-light (the hot path).
func (m *nightOwl) classify(req *http.Request, ip netip.Addr) (int, string) {
	ua := req.UserAgent()

	// BAN tier (permanent) — checked before QUEUE so a ban always wins.
	if matchAny(m.uaBan, ua) {
		return vBlock, "ban-ua"
	}
	if ip.IsValid() && m.blocklist.Contains(ip) {
		return vBlock, SourceBlocklist
	}

	// QUEUE tier (temporary 1-hour waiting room).
	if matchAny(m.uaQueue, ua) {
		return vQueue, "queue-ua"
	}

	// A valid signed cookie proves a JS-executing browser passed the challenge.
	if m.cookieValid(req) {
		return vPass, ""
	}

	// njs parity: with no HMAC secret configured a CHECK challenge can never be
	// solved (no cookie can be minted or verified), so njs fails OPEN here rather
	// than looping every request on 503/CHECK. Ban/queue above still enforce.
	if len(m.cookieSecret) == 0 {
		return vPass, "no-secret-open"
	}

	// Otherwise a suspected (no-cookie) client -> CHECK challenge.
	return vCheck, "no-cookie"
}

// cookieValid verifies __nightowl == base64url(HMAC-SHA256(secret, "YYYYMMDD|uaHash")),
// accepting the current and previous UTC day (midnight grace). Mirrors the njs live scheme
// (ipPrefix dropped so dynamic-IP / CGNAT clients don't loop). Constant-time compare.
func (m *nightOwl) cookieValid(req *http.Request) bool {
	if len(m.cookieSecret) == 0 {
		return false // no secret -> cannot validate; classify() turns this into a fail-open PASS (njs parity)
	}
	c, err := req.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return false
	}
	ua := req.UserAgent()
	now := time.Now().UTC()
	if hmac.Equal([]byte(c.Value), []byte(m.mintToken(now, ua))) {
		return true
	}
	return hmac.Equal([]byte(c.Value), []byte(m.mintToken(now.AddDate(0, 0, -1), ua)))
}

// mintToken builds the expected cookie value for a given UTC day + UA.
func (m *nightOwl) mintToken(day time.Time, ua string) string {
	msg := day.Format("20060102") + "|" + uaHash(ua)
	mac := hmac.New(sha256.New, m.cookieSecret)
	_, _ = mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// uaHash mirrors the njs live uaHash EXACTLY (nightowl.js): a Java-style x31
// rolling hash (h = h*31 + c, i.e. (h<<5)-h+c) accumulated with int32 wraparound
// matching the JS `|0`, read back as uint32 (JS `>>> 0`), base36 lowercase. This
// makes a __nightowl cookie minted by the njs edge validate here and vice-versa
// (same day|uaHash HMAC message). Byte iteration matches njs charCodeAt for ASCII
// User-Agents (every real UA); a non-ASCII UA would diverge on multi-byte runes.
func uaHash(ua string) string {
	var h int32
	for i := 0; i < len(ua); i++ {
		h = (h << 5) - h + int32(ua[i])
	}
	return strconv.FormatUint(uint64(uint32(h)), 36)
}

// statusFor maps a verdict to its HTTP status + label.
func (m *nightOwl) statusFor(v int) (int, string) {
	switch v {
	case vBlock:
		return m.blockStatus, "block"
	case vQueue:
		return m.queueStatus, "queue"
	default:
		return m.checkStatus, "check"
	}
}

func statusLabel(v int) string {
	switch v {
	case vBlock:
		return "block"
	case vQueue:
		return "queue"
	default:
		return "check"
	}
}

// writeVerdict serves the enforced gate response. A block with status 444 drops the
// connection (reusing the base writeBlock hijack path); otherwise it writes the status with
// no-store headers. The branded interstitial body (and the PRO VQ / Hoo-Who / tarpit routes)
// are served by the companion plane — see the design doc; the scaffold writes a marker so the
// verdict is observable end-to-end.
func (m *nightOwl) writeVerdict(rw http.ResponseWriter, v, status int) {
	if v == vBlock && m.blockStatus == 444 {
		m.writeBlock(rw)
		return
	}
	rw.Header().Set("X-NightOwl", statusLabel(v)+"; enforce")
	rw.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	rw.Header().Set("X-Robots-Tag", "noindex")
	if v == vQueue {
		rw.Header().Set("Retry-After", "3600")
	}
	rw.WriteHeader(status)
	_, _ = rw.Write([]byte("NightOwl: " + statusLabel(v) + "\n"))
}

// logVerdict emits the structured verdict log line (enforce label or would_* in shadow).
func (m *nightOwl) logVerdict(req *http.Request, ip netip.Addr, label, source string) {
	log.Info().
		Str("middleware", m.name).
		Str("nightowl", label).
		Str("source", source).
		Str("site", m.siteName).
		Str("ip", ip.String()).
		Str("method", req.Method).
		Str("path", req.URL.Path).
		Str("host", requestHost(req)).
		Msg("NightOwl verdict")
}

// verifyLicense gates PROFESSIONAL features. It fails SAFE: an unparseable/absent key means
// "not licensed" (the caller degrades to LITE), never an error that affects a request.
//
// TODO(ship): verify an Ed25519 signature over "<payload>.<sig>" against the vendor public
// key embedded at build time, then check the payload's expiry + feature bitmap. The scaffold
// accepts a syntactically well-formed key so the LITE/PRO split can be exercised end-to-end.
func verifyLicense(key string) bool {
	key = strings.TrimSpace(key)
	return len(key) >= 16 && strings.Count(key, ".") == 1
}
