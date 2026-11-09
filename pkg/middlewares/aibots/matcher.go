package aibots

import (
	"regexp"
	"strings"
	"sync/atomic"
)

// This file implements the two-tier precompiled UA matcher.
//
// Tier 1 (substring): long / distinctive tokens (those containing a digit, a hyphen/underscore,
// or the literal "bot") are matched as case-insensitive substrings via a single-pass
// Aho-Corasick automaton with LONGEST-MATCH resolution — so "Applebot-Extended" beats "Applebot"
// and "Google-Extended" beats "Googlebot" when both are present in a User-Agent.
//
// Tier 2 (word-boundary): short dictionary-like tokens (e.g. Operator, Spider, Code) are matched
// with a case-insensitive word-boundary regex so they do not false-positive inside a longer word
// ("Operator" must not match inside "Cooperator", "Code" not inside "Barcode").
//
// The whole matcher lives behind an atomic.Pointer and is swapped wholesale on a list refresh,
// so hot-path readers never see a half-built matcher.

// botRecord is the metadata attached to a token the matcher can return on a hit.
type botRecord struct {
	Token        string
	Category     string // ai-training | ai-search | ai-assistant | search
	Respect      string // yes | no | unclear
	HighPriority bool   // respect == "no" (ignores robots.txt) ⇒ high priority
	Operator     string
}

// matcher is the compiled two-tier UA matcher. It is immutable once built.
type matcher struct {
	ac         *ahoCorasick // over the lowercased long-token patterns
	long       []botRecord  // index-aligned with ac patterns
	shortRE    *regexp.Regexp
	shortRecs  []botRecord // index-aligned with the shortRE sub-alternatives (via FindStringSubmatchIndex)
	shortNames []string    // the lowercased short tokens, index-aligned with shortRecs
	size       int
}

// isLongToken classifies a token as substring (long/distinctive) vs word-boundary (short,
// dictionary-like). A token is substring-matched when it contains a digit, a hyphen/underscore,
// or the literal "bot" (case-insensitive) — all of which make an accidental substring hit
// implausible. Everything else is a plain word that needs boundary anchoring.
func isLongToken(tok string) bool {
	lower := strings.ToLower(tok)
	if strings.Contains(lower, "bot") {
		return true
	}
	for _, r := range tok {
		if r == '-' || r == '_' || (r >= '0' && r <= '9') {
			return true
		}
	}
	return false
}

// buildMatcher compiles a matcher from the active bot records. Tokens are split into the two
// tiers by isLongToken. An empty record set yields a matcher that never matches (fail-open).
func buildMatcher(records []botRecord) *matcher {
	m := &matcher{}
	var longPats []string
	var shortAlt []string
	for _, r := range records {
		if r.Token == "" {
			continue
		}
		if isLongToken(r.Token) {
			longPats = append(longPats, strings.ToLower(r.Token))
			m.long = append(m.long, r)
		} else {
			shortAlt = append(shortAlt, regexp.QuoteMeta(r.Token))
			m.shortRecs = append(m.shortRecs, r)
			m.shortNames = append(m.shortNames, strings.ToLower(r.Token))
		}
	}
	m.size = len(m.long) + len(m.shortRecs)
	if len(longPats) > 0 {
		m.ac = newAhoCorasick(longPats)
	}
	if len(shortAlt) > 0 {
		// One case-insensitive, word-boundary alternation. We re-scan per short token below to
		// know WHICH token matched (there are only a handful of short tokens, so this is cheap).
		m.shortRE = regexp.MustCompile(`(?i)\b(?:` + strings.Join(shortAlt, "|") + `)\b`)
	}
	return m
}

// match runs the two-tier pass over ua (already truncated by the caller) and returns the
// best-matching bot record. The long (substring) tier wins over the short tier when both hit,
// and within the long tier the LONGEST matching token wins. ok=false ⇒ no AI bot matched.
func (m *matcher) match(ua string) (botRecord, bool) {
	if m == nil || ua == "" {
		return botRecord{}, false
	}
	bestLong := -1
	bestLongLen := 0
	if m.ac != nil {
		if idx, n, ok := m.ac.longestMatch(ua); ok {
			bestLong = int(idx)
			bestLongLen = n
		}
	}

	bestShort := -1
	bestShortLen := 0
	if m.shortRE != nil && m.shortRE.MatchString(ua) {
		// Identify which short token(s) hit; keep the longest.
		lower := strings.ToLower(ua)
		for i, name := range m.shortNames {
			if containsWord(lower, name) && len(name) > bestShortLen {
				bestShort = i
				bestShortLen = len(name)
			}
		}
	}

	switch {
	case bestLong >= 0 && bestLongLen >= bestShortLen:
		return m.long[bestLong], true
	case bestShort >= 0:
		return m.shortRecs[bestShort], true
	case bestLong >= 0:
		return m.long[bestLong], true
	default:
		return botRecord{}, false
	}
}

// containsWord reports whether needle occurs in haystack (both already lowercased) at a word
// boundary (non-alphanumeric or string edge on both sides). Zero-alloc.
func containsWord(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	from := 0
	for {
		i := strings.Index(haystack[from:], needle)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(needle)
		if !isWordByte(boundaryByte(haystack, start-1)) && !isWordByte(boundaryByte(haystack, end)) {
			return true
		}
		from = start + 1
		if from >= len(haystack) {
			return false
		}
	}
}

func boundaryByte(s string, i int) byte {
	if i < 0 || i >= len(s) {
		return 0 // treated as a boundary (string edge)
	}
	return s[i]
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ---- Aho-Corasick (byte automaton over lowercased ASCII) ----

// ahoCorasick is a minimal Aho-Corasick automaton for case-insensitive substring search over a
// set of lowercased patterns. The input is folded to lowercase ASCII inline during the walk, so
// no input allocation is needed. Each terminal node carries the index + length of the longest
// pattern ending there (via output links collapsed at build time).
type ahoCorasick struct {
	// goto/children: map of byte -> next node index, per node. A map keeps memory bounded when
	// the alphabet actually used is small (lowercased ASCII of bot tokens).
	children []map[byte]int32
	fail     []int32
	// out holds, per node, the index of the longest pattern matched when at this node (-1 none),
	// and that pattern's length.
	outPat []int32
	outLen []int32
}

func newAhoCorasick(patterns []string) *ahoCorasick {
	ac := &ahoCorasick{}
	ac.newNode() // root = 0
	for pi, p := range patterns {
		cur := int32(0)
		for i := 0; i < len(p); i++ {
			b := lowerByte(p[i])
			nxt, ok := ac.children[cur][b]
			if !ok {
				nxt = ac.newNode()
				ac.children[cur][b] = nxt
			}
			cur = nxt
		}
		// Record this pattern at its terminal node, keeping the longest if two coincide.
		if ac.outLen[cur] < int32(len(p)) {
			ac.outPat[cur] = int32(pi)
			ac.outLen[cur] = int32(len(p))
		}
	}
	ac.buildFail()
	return ac
}

func (ac *ahoCorasick) newNode() int32 {
	ac.children = append(ac.children, map[byte]int32{})
	ac.fail = append(ac.fail, 0)
	ac.outPat = append(ac.outPat, -1)
	ac.outLen = append(ac.outLen, 0)
	return int32(len(ac.children) - 1)
}

// buildFail computes fail links (BFS) and collapses output links so each node's outPat/outLen
// already reflects the longest pattern reachable via the fail chain.
func (ac *ahoCorasick) buildFail() {
	queue := make([]int32, 0, len(ac.children))
	for _, nxt := range ac.children[0] {
		ac.fail[nxt] = 0
		queue = append(queue, nxt)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		// Merge output from the fail node (longest wins).
		f := ac.fail[cur]
		if ac.outLen[f] > ac.outLen[cur] {
			ac.outPat[cur] = ac.outPat[f]
			ac.outLen[cur] = ac.outLen[f]
		}
		for b, nxt := range ac.children[cur] {
			// Compute fail link for nxt.
			f := ac.fail[cur]
			for f != 0 {
				if _, ok := ac.children[f][b]; ok {
					break
				}
				f = ac.fail[f]
			}
			if nf, ok := ac.children[f][b]; ok && nf != nxt {
				ac.fail[nxt] = nf
			} else {
				ac.fail[nxt] = 0
			}
			queue = append(queue, nxt)
		}
	}
}

// longestMatch scans s (lowercased inline) and returns the pattern index + length of the longest
// pattern that matches anywhere in s. ok=false ⇒ no pattern matched. Single pass, zero-alloc.
func (ac *ahoCorasick) longestMatch(s string) (int32, int, bool) {
	cur := int32(0)
	bestPat := int32(-1)
	bestLen := 0
	for i := 0; i < len(s); i++ {
		b := lowerByte(s[i])
		for {
			if nxt, ok := ac.children[cur][b]; ok {
				cur = nxt
				break
			}
			if cur == 0 {
				break
			}
			cur = ac.fail[cur]
		}
		if ac.outPat[cur] >= 0 && int(ac.outLen[cur]) > bestLen {
			bestPat = ac.outPat[cur]
			bestLen = int(ac.outLen[cur])
		}
	}
	if bestPat < 0 {
		return -1, 0, false
	}
	return bestPat, bestLen, true
}

func lowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// swappableMatcher holds the live matcher behind an atomic pointer for lock-free hot-path reads
// and wholesale swap on refresh.
type swappableMatcher struct {
	v atomic.Pointer[matcher]
}

func newSwappableMatcher() *swappableMatcher {
	s := &swappableMatcher{}
	s.v.Store(buildMatcher(nil))
	return s
}

func (s *swappableMatcher) swap(m *matcher) {
	if m == nil {
		return
	}
	s.v.Store(m)
}

func (s *swappableMatcher) match(ua string) (botRecord, bool) {
	return s.v.Load().match(ua)
}

func (s *swappableMatcher) len() int { return s.v.Load().size }
