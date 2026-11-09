package dynamic

import (
	"time"

	ptypes "github.com/traefik/paerser/types"
)

// Default values for the AIBots middleware.
const (
	// AIBotsDefaultBlockStatus is the HTTP status returned when (and only when) block mode is
	// enabled and a request from a matched AI bot is blocked.
	AIBotsDefaultBlockStatus = 403
	// AIBotsDefaultStatsPrefix is the prefix for the per-node mirror stat counters read by
	// /api/aibots.
	AIBotsDefaultStatsPrefix = "aibots:stats:"
	// AIBotsDefaultListURL is the upstream source for the daily list refresh. The embedded
	// vendored copy is always used as a fallback, so an unreachable URL never empties the matcher.
	AIBotsDefaultListURL = "https://raw.githubusercontent.com/ai-robots-txt/ai.robots.txt/main/robots.json"
)

// AIBots holds the "AI Bots monitor" middleware configuration.
//
// The middleware inspects the request User-Agent against a precompiled matcher built from the
// MIT ai.robots.txt list (a vendored copy is embedded as an always-present fallback). In the
// default MONITOR mode it only counts + logs matches and passes every request to the backend
// (advisory, because a UA is trivially spoofable); in BLOCK mode a matched bot is answered with
// BlockStatus. Every step fails OPEN: the hot path never touches valkey and never blocks on an
// error.
//
// Mode is a pointer on purpose, mirroring WafQueue.Shadow: "default monitor" (observe-only) must
// hold under every configuration provider, and the file/yaml provider does not invoke
// SetDefaults on nested dynamic structs. nil or any value other than "block" ⇒ monitor; only an
// explicit mode: block can ever enable blocking.
//
// +k8s:deepcopy-gen=true
type AIBots struct {
	// Mode selects the enforcement mode. nil or anything other than "block" ⇒ "monitor"
	// (observe-only). Only an explicit "block" enables blocking. See IsMonitor.
	Mode *string `json:"mode,omitempty" toml:"mode,omitempty" yaml:"mode,omitempty" export:"true"`
	// BlockStatus is the HTTP status returned in block mode for a matched AI bot.
	BlockStatus int `json:"blockStatus,omitempty" toml:"blockStatus,omitempty" yaml:"blockStatus,omitempty" export:"true"`

	// MatchReferer, when true, also inspects the Referer header host against the AI-referral host
	// set and records a referral counter. It NEVER blocks (advisory only).
	MatchReferer bool `json:"matchReferer,omitempty" toml:"matchReferer,omitempty" yaml:"matchReferer,omitempty" export:"true"`
	// MatchOrigin, when true, also inspects the Origin header host the same way as MatchReferer.
	MatchOrigin bool `json:"matchOrigin,omitempty" toml:"matchOrigin,omitempty" yaml:"matchOrigin,omitempty" export:"true"`

	// Categories restricts which derived categories this instance acts on
	// (ai-training/ai-search/ai-assistant/search). Empty ⇒ all categories.
	Categories []string `json:"categories,omitempty" toml:"categories,omitempty" yaml:"categories,omitempty"`
	// Tokens restricts which exact list tokens this instance acts on. Empty ⇒ every token in the
	// list (subject to Categories).
	Tokens []string `json:"tokens,omitempty" toml:"tokens,omitempty" yaml:"tokens,omitempty"`
	// AllowList is a set of tokens to explicitly NOT act on, even if they are in the list and in
	// the selected categories (e.g. a bot you choose to allow). Removed from the matcher entirely.
	AllowList []string `json:"allowList,omitempty" toml:"allowList,omitempty" yaml:"allowList,omitempty"`

	// ScopeSkip are regexes matched against the request path; a match skips inspection entirely.
	// When empty a built-in set is used (static/stream/health/well-known/autodiscovery).
	ScopeSkip []string `json:"scopeSkip,omitempty" toml:"scopeSkip,omitempty" yaml:"scopeSkip,omitempty"`

	// ValkeyAddr is a single-node valkey host:port, used when no sentinels are configured. Valkey
	// is used only by the BACKGROUND plane (stats mirror + health heartbeat); the hot path never
	// touches it.
	ValkeyAddr string `json:"valkeyAddr,omitempty" toml:"valkeyAddr,omitempty" yaml:"valkeyAddr,omitempty"`
	// ValkeySentinels is the list of sentinel host:port endpoints for an HA deployment.
	ValkeySentinels []string `json:"valkeySentinels,omitempty" toml:"valkeySentinels,omitempty" yaml:"valkeySentinels,omitempty"`
	// ValkeyMaster is the sentinel master name (required when ValkeySentinels is set).
	ValkeyMaster string `json:"valkeyMaster,omitempty" toml:"valkeyMaster,omitempty" yaml:"valkeyMaster,omitempty"`
	// ValkeyPassword is the optional valkey auth password.
	ValkeyPassword string `json:"valkeyPassword,omitempty" toml:"valkeyPassword,omitempty" yaml:"valkeyPassword,omitempty" loggable:"false"`
	// ValkeyDB is the valkey database index.
	ValkeyDB int `json:"valkeyDB,omitempty" toml:"valkeyDB,omitempty" yaml:"valkeyDB,omitempty" export:"true"`

	// StatsPrefix is the prefix for the per-node mirror stat counters read by /api/aibots.
	StatsPrefix string `json:"statsPrefix,omitempty" toml:"statsPrefix,omitempty" yaml:"statsPrefix,omitempty" export:"true"`
	// ListURL is the upstream source for the optional daily list refresh. Empty ⇒ the default.
	ListURL string `json:"listURL,omitempty" toml:"listURL,omitempty" yaml:"listURL,omitempty" export:"true"`
	// RefreshInterval is how often the list is refreshed from ListURL. The embedded list is always
	// the fallback. 0 ⇒ 24h.
	RefreshInterval ptypes.Duration `json:"refreshInterval,omitempty" toml:"refreshInterval,omitempty" yaml:"refreshInterval,omitempty" export:"true"`
}

// SetDefaults sets the default values for an AIBots middleware. This is honoured by the
// label/KV decoders; the file (yaml) provider does not call it, which is why Mode is a pointer
// that reads as "monitor" when nil (see IsMonitor).
func (a *AIBots) SetDefaults() {
	mode := "monitor"
	a.Mode = &mode
	a.BlockStatus = AIBotsDefaultBlockStatus
	a.StatsPrefix = AIBotsDefaultStatsPrefix
	a.ListURL = AIBotsDefaultListURL
	a.RefreshInterval = ptypes.Duration(24 * time.Hour)
}

// IsMonitor reports whether the middleware is in observe-only (monitor) mode. A nil Mode (absent
// from the config, e.g. via the file provider) reads as monitor, so blocking requires an
// explicit mode: block.
func (a *AIBots) IsMonitor() bool {
	return a.Mode == nil || *a.Mode != "block"
}

// DeepCopyInto is a deepcopy function, copying the receiver, writing into out. in must be non-nil.
func (in *AIBots) DeepCopyInto(out *AIBots) {
	*out = *in
	if in.Mode != nil {
		in, out := &in.Mode, &out.Mode
		*out = new(string)
		**out = **in
	}
	if in.Categories != nil {
		in, out := &in.Categories, &out.Categories
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Tokens != nil {
		in, out := &in.Tokens, &out.Tokens
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AllowList != nil {
		in, out := &in.AllowList, &out.AllowList
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ScopeSkip != nil {
		in, out := &in.ScopeSkip, &out.ScopeSkip
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ValkeySentinels != nil {
		in, out := &in.ValkeySentinels, &out.ValkeySentinels
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	return
}

// DeepCopy is a deepcopy function, copying the receiver, creating a new AIBots.
func (in *AIBots) DeepCopy() *AIBots {
	if in == nil {
		return nil
	}
	out := new(AIBots)
	in.DeepCopyInto(out)
	return out
}
