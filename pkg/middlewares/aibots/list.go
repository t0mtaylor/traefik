package aibots

import (
	_ "embed"
	"encoding/json"
	"sort"
	"strings"
)

// robotsJSON is a vendored copy of the MIT-licensed ai.robots.txt robots.json
// (https://github.com/ai-robots-txt/ai.robots.txt). It is embedded so the matcher is ALWAYS
// populated from a known-good set even when the optional daily refresh cannot reach the network.
// The optional refresh (list.refresh) overlays a fresher copy but can never empty the matcher.
//
//go:embed robots.json
var robotsJSON []byte

// robotEntry is the native shape of each value in robots.json (keyed by the bot token).
type robotEntry struct {
	Operator    string `json:"operator"`
	Respect     string `json:"respect"`
	Function    string `json:"function"`
	Frequency   string `json:"frequency"`
	Description string `json:"description"`
}

// botList is a parsed, deduplicated list of bot records derived from a robots.json document.
type botList struct {
	records []botRecord
}

// categories is the fixed set of derived categories. The stats collector pre-creates counters
// for each, so this list must stay in sync with deriveCategory's outputs.
var categories = []string{"ai-training", "ai-search", "ai-assistant", "search"}

// parseRobotsJSON parses a robots.json document (the native object-keyed-by-token shape) into a
// botList. Policy/usage keys (prefixed "__") are skipped. A parse error returns nil so the caller
// can fall back to the embedded list. Entries are sorted by token for determinism.
func parseRobotsJSON(data []byte) *botList {
	var raw map[string]robotEntry
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	bl := &botList{}
	for token, e := range raw {
		if token == "" || strings.HasPrefix(token, "__") {
			continue
		}
		bl.records = append(bl.records, botRecord{
			Token:        token,
			Category:     deriveCategory(e.Function),
			Respect:      normalizeRespect(e.Respect),
			HighPriority: normalizeRespect(e.Respect) == "no",
			Operator:     cleanOperator(e.Operator),
		})
	}
	sort.Slice(bl.records, func(i, j int) bool { return bl.records[i].Token < bl.records[j].Token })
	return bl
}

// embeddedList parses the vendored robots.json. It must never fail in a built binary (the file is
// embedded at compile time), but on the impossible parse error it returns an empty list rather
// than panicking.
func embeddedList() *botList {
	if bl := parseRobotsJSON(robotsJSON); bl != nil {
		return bl
	}
	return &botList{}
}

// deriveCategory maps the free-form robots.json "function" text to one of the four derived
// categories. The order matters: training is the dominant intent for data scrapers, so it is
// checked first; assistant/agent next; then search; everything else falls back to ai-training
// (the list is, at root, AI data scrapers).
func deriveCategory(fn string) string {
	f := strings.ToLower(fn)
	switch {
	case strings.Contains(f, "train"):
		return "ai-training"
	case strings.Contains(f, "assistant") || strings.Contains(f, "agent"):
		return "ai-assistant"
	case strings.Contains(f, "search"):
		return "ai-search"
	case strings.Contains(f, "index") || strings.Contains(f, "rss") || strings.Contains(f, "share"):
		return "search"
	case strings.Contains(f, "scrap") || strings.Contains(f, "llm") || strings.Contains(f, "data") || strings.Contains(f, "model"):
		return "ai-training"
	default:
		return "ai-training"
	}
}

// normalizeRespect reduces the robots.json "respect" field (which may be "Yes", "No", a markdown
// link "[Yes](url)", or "Unclear at this time.") to one of yes | no | unclear. "No" (does not
// honour robots.txt) ⇒ high priority.
func normalizeRespect(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	l = strings.TrimPrefix(l, "[")
	switch {
	case strings.HasPrefix(l, "yes"):
		return "yes"
	case strings.HasPrefix(l, "no"):
		return "no"
	default:
		return "unclear"
	}
}

// cleanOperator strips the markdown link wrapper from an operator field, keeping just the name.
func cleanOperator(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") {
		if i := strings.Index(s, "]"); i > 1 {
			return s[1:i]
		}
	}
	return s
}

// selection is the per-attachment filter choosing which tokens this instance acts on.
type selection struct {
	categories map[string]bool // empty ⇒ all
	tokens     map[string]bool // empty ⇒ all
	allowList  map[string]bool // removed entirely
}

func newSelection(cats, tokens, allow []string) selection {
	return selection{
		categories: toLowerSet(cats),
		tokens:     toSet(tokens),
		allowList:  toSet(allow),
	}
}

func toSet(ss []string) map[string]bool {
	if len(ss) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ss))
	for _, s := range ss {
		m[s] = true
	}
	return m
}

func toLowerSet(ss []string) map[string]bool {
	if len(ss) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ss))
	for _, s := range ss {
		m[strings.ToLower(s)] = true
	}
	return m
}

// apply returns the records of bl kept under the selection: a record survives when it is not in
// the allow list, its category is selected (or no category filter), and its token is selected (or
// no token filter).
func (s selection) apply(bl *botList) []botRecord {
	out := make([]botRecord, 0, len(bl.records))
	for _, r := range bl.records {
		if s.allowList != nil && s.allowList[r.Token] {
			continue
		}
		if s.categories != nil && !s.categories[strings.ToLower(r.Category)] {
			continue
		}
		if s.tokens != nil && !s.tokens[r.Token] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// aiReferralHosts is a small, bounded set of AI-product hostnames. When Referer/Origin matching is
// enabled, a request whose Referer/Origin host ends in one of these is recorded as an "AI
// referral" (advisory — it NEVER blocks). Kept bounded so the referral:<host> counter cardinality
// stays small.
var aiReferralHosts = []string{
	"chatgpt.com",
	"chat.openai.com",
	"openai.com",
	"claude.ai",
	"anthropic.com",
	"perplexity.ai",
	"gemini.google.com",
	"bard.google.com",
	"copilot.microsoft.com",
	"bing.com",
	"you.com",
	"poe.com",
	"grok.com",
	"x.ai",
	"mistral.ai",
	"kagi.com",
	"phind.com",
	"duckduckgo.com",
}

// matchReferralHost returns the canonical AI-referral host that h (a request host, already lower-
// cased, no port) belongs to, or "" if none. Suffix match on a dot boundary so "foo.openai.com"
// maps to "openai.com".
func matchReferralHost(h string) string {
	for _, known := range aiReferralHosts {
		if h == known || strings.HasSuffix(h, "."+known) {
			return known
		}
	}
	return ""
}
