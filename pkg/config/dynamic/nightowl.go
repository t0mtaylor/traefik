package dynamic

import (
	"time"

	ptypes "github.com/traefik/paerser/types"
)

// Default values for the NightOwl middleware. Valkey keys are NightOwl-namespaced so the
// middleware never reads or writes the live wafQueue (waf:*) shared state.
const (
	NightOwlDefaultStreamKey          = "nightowl:stream"
	NightOwlDefaultBannedKey          = "nightowl:banned"
	NightOwlDefaultStatsPrefix        = "nightowl:stats:"
	NightOwlDefaultStreamMaxLen int64 = 1000000
	NightOwlDefaultBlockStatus        = 403
	NightOwlDefaultQueueStatus        = 429
	NightOwlDefaultCheckStatus        = 503
	NightOwlDefaultCookieTTL          = 86400
)

// NightOwl holds the native NightOwl WAF middleware configuration.
//
// It is the async-WAF base (real-IP + CIDR trie + valkey enqueue, copied verbatim from the
// wafQueue middleware) PLUS the NightOwl verdict layer: a multi-tier verdict (check / queue /
// block), an HMAC cookie challenge, UA/path regex tiers, and LITE vs PROFESSIONAL feature
// gating behind a license key.
//
// Shadow is a pointer on purpose (same rationale as WafQueue): the file/yaml provider does
// not call SetDefaults on nested structs, so a plain bool would default to false (enforce)
// and break the observe-only safety guarantee. nil or absent => shadow; only an explicit
// shadow: false enables enforcement.
//
// +k8s:deepcopy-gen=true
type NightOwl struct {
	// --- valkey / shared inspection state (PRO) ---
	ValkeyAddr      string   `json:"valkeyAddr,omitempty" toml:"valkeyAddr,omitempty" yaml:"valkeyAddr,omitempty"`
	ValkeySentinels []string `json:"valkeySentinels,omitempty" toml:"valkeySentinels,omitempty" yaml:"valkeySentinels,omitempty"`
	ValkeyMaster    string   `json:"valkeyMaster,omitempty" toml:"valkeyMaster,omitempty" yaml:"valkeyMaster,omitempty"`
	ValkeyPassword  string   `json:"valkeyPassword,omitempty" toml:"valkeyPassword,omitempty" yaml:"valkeyPassword,omitempty" loggable:"false"`
	ValkeyDB        int      `json:"valkeyDB,omitempty" toml:"valkeyDB,omitempty" yaml:"valkeyDB,omitempty" export:"true"`

	// Shadow (nil/true => observe-only; explicit false => enforce).
	Shadow *bool `json:"shadow,omitempty" toml:"shadow,omitempty" yaml:"shadow,omitempty" export:"true"`

	// Tier selects the feature set. "lite" (default) = UA/IP blocklist + shadow/enforce +
	// HMAC challenge. "pro" (needs a valid LicenseKey) = + whitelist, valkey inspection
	// plane, VQ, tarpit, PoW, external feeds, stats dashboard, reputation reporting.
	Tier       string `json:"tier,omitempty" toml:"tier,omitempty" yaml:"tier,omitempty" export:"true"`
	LicenseKey string `json:"licenseKey,omitempty" toml:"licenseKey,omitempty" yaml:"licenseKey,omitempty" loggable:"false"`

	// --- verdict layer ---
	SiteName       string   `json:"siteName,omitempty" toml:"siteName,omitempty" yaml:"siteName,omitempty" export:"true"`
	CookieSecret   string   `json:"cookieSecret,omitempty" toml:"cookieSecret,omitempty" yaml:"cookieSecret,omitempty" loggable:"false"`
	CookieTTL      int      `json:"cookieTTL,omitempty" toml:"cookieTTL,omitempty" yaml:"cookieTTL,omitempty" export:"true"`
	CheckStatus    int      `json:"checkStatus,omitempty" toml:"checkStatus,omitempty" yaml:"checkStatus,omitempty" export:"true"`
	QueueStatus    int      `json:"queueStatus,omitempty" toml:"queueStatus,omitempty" yaml:"queueStatus,omitempty" export:"true"`
	BlockStatus    int      `json:"blockStatus,omitempty" toml:"blockStatus,omitempty" yaml:"blockStatus,omitempty" export:"true"`
	UABanRegex     []string `json:"uaBanRegex,omitempty" toml:"uaBanRegex,omitempty" yaml:"uaBanRegex,omitempty"`
	UAQueueRegex   []string `json:"uaQueueRegex,omitempty" toml:"uaQueueRegex,omitempty" yaml:"uaQueueRegex,omitempty"`
	PathAllowRegex []string `json:"pathAllowRegex,omitempty" toml:"pathAllowRegex,omitempty" yaml:"pathAllowRegex,omitempty"`

	// --- async-WAF base (shared with the wafQueue design) ---
	StreamKey      string   `json:"streamKey,omitempty" toml:"streamKey,omitempty" yaml:"streamKey,omitempty" export:"true"`
	StreamMaxLen   int64    `json:"streamMaxLen,omitempty" toml:"streamMaxLen,omitempty" yaml:"streamMaxLen,omitempty" export:"true"`
	BannedKey      string   `json:"bannedKey,omitempty" toml:"bannedKey,omitempty" yaml:"bannedKey,omitempty" export:"true"`
	StatsPrefix    string   `json:"statsPrefix,omitempty" toml:"statsPrefix,omitempty" yaml:"statsPrefix,omitempty" export:"true"`
	WhitelistKeys  []string `json:"whitelistKeys,omitempty" toml:"whitelistKeys,omitempty" yaml:"whitelistKeys,omitempty"`
	BlocklistKeys  []string `json:"blocklistKeys,omitempty" toml:"blocklistKeys,omitempty" yaml:"blocklistKeys,omitempty"`
	ScopeSkip      []string `json:"scopeSkip,omitempty" toml:"scopeSkip,omitempty" yaml:"scopeSkip,omitempty"`
	RealIPHeaders  []string `json:"realIPHeaders,omitempty" toml:"realIPHeaders,omitempty" yaml:"realIPHeaders,omitempty"`
	TrustedProxies []string `json:"trustedProxies,omitempty" toml:"trustedProxies,omitempty" yaml:"trustedProxies,omitempty"`
	InlineRoutes   []string `json:"inlineRoutes,omitempty" toml:"inlineRoutes,omitempty" yaml:"inlineRoutes,omitempty"`

	BanTTL          ptypes.Duration `json:"banTTL,omitempty" toml:"banTTL,omitempty" yaml:"banTTL,omitempty" export:"true"`
	RefreshInterval ptypes.Duration `json:"refreshInterval,omitempty" toml:"refreshInterval,omitempty" yaml:"refreshInterval,omitempty" export:"true"`
}

// SetDefaults sets the default values for a NightOwl middleware.
func (n *NightOwl) SetDefaults() {
	shadow := true
	n.Shadow = &shadow
	n.Tier = "lite"
	n.StreamKey = NightOwlDefaultStreamKey
	n.BannedKey = NightOwlDefaultBannedKey
	n.StatsPrefix = NightOwlDefaultStatsPrefix
	n.StreamMaxLen = NightOwlDefaultStreamMaxLen
	n.BlockStatus = NightOwlDefaultBlockStatus
	n.QueueStatus = NightOwlDefaultQueueStatus
	n.CheckStatus = NightOwlDefaultCheckStatus
	n.CookieTTL = NightOwlDefaultCookieTTL
	n.BanTTL = ptypes.Duration(time.Hour)
	n.RefreshInterval = ptypes.Duration(60 * time.Second)
}

// IsShadow reports observe-only mode. nil Shadow reads as true (enforce needs explicit false).
func (n *NightOwl) IsShadow() bool {
	return n.Shadow == nil || *n.Shadow
}

// DeepCopyInto copies the receiver into out. out must be non-nil.
func (in *NightOwl) DeepCopyInto(out *NightOwl) {
	*out = *in
	if in.ValkeySentinels != nil {
		out.ValkeySentinels = make([]string, len(in.ValkeySentinels))
		copy(out.ValkeySentinels, in.ValkeySentinels)
	}
	if in.Shadow != nil {
		out.Shadow = new(bool)
		*out.Shadow = *in.Shadow
	}
	copyStrs := func(s []string) []string {
		if s == nil {
			return nil
		}
		d := make([]string, len(s))
		copy(d, s)
		return d
	}
	out.UABanRegex = copyStrs(in.UABanRegex)
	out.UAQueueRegex = copyStrs(in.UAQueueRegex)
	out.PathAllowRegex = copyStrs(in.PathAllowRegex)
	out.WhitelistKeys = copyStrs(in.WhitelistKeys)
	out.BlocklistKeys = copyStrs(in.BlocklistKeys)
	out.ScopeSkip = copyStrs(in.ScopeSkip)
	out.RealIPHeaders = copyStrs(in.RealIPHeaders)
	out.TrustedProxies = copyStrs(in.TrustedProxies)
	out.InlineRoutes = copyStrs(in.InlineRoutes)
}

// DeepCopy creates a new NightOwl by copying the receiver.
func (in *NightOwl) DeepCopy() *NightOwl {
	if in == nil {
		return nil
	}
	out := new(NightOwl)
	in.DeepCopyInto(out)
	return out
}
