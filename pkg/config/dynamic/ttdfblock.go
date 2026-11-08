package dynamic

import (
	"time"

	ptypes "github.com/traefik/paerser/types"
)

// Default values for the TTDFBlock middleware.
const (
	// TTDFBlockDefaultAPIEndpoint is the fleet TTDF intake webhook.
	TTDFBlockDefaultAPIEndpoint = "https://ttdf.thetomtaylor.co.uk/api/webhook.php"
	// TTDFBlockDefaultAPIVersion is sent as the ?v= query param and the X-TTDF-Version header.
	TTDFBlockDefaultAPIVersion = "1"
	// TTDFBlockDefaultJail is the jail name reported on a monitor (ban) event.
	TTDFBlockDefaultJail = "traefik"
	// TTDFBlockDefaultBlockType is the enforce block tier (firewall-tier permanent block).
	TTDFBlockDefaultBlockType = "permanent"
	// TTDFBlockDefaultReason is the default reason string on an enforce submission.
	TTDFBlockDefaultReason = "traefik ttdf-block offender"
	// TTDFBlockDefaultSourceTag tags the origin of a submission (observability only).
	TTDFBlockDefaultSourceTag = "traefik-ttdfblock"
	// TTDFBlockDefaultStatsPrefix is the prefix for the per-node mirror stat counters.
	TTDFBlockDefaultStatsPrefix = "ttdf:stats:"
	// TTDFBlockDefaultDedupeKeyPrefix prefixes the cluster-wide single-flight SET NX keys.
	TTDFBlockDefaultDedupeKeyPrefix = "ttdf:submitted:"
	// TTDFBlockDefaultRateLimitPerMin caps the global (swarm-wide) submission rate.
	TTDFBlockDefaultRateLimitPerMin = 30
)

// TTDFBlock holds the configuration for the TTDF blocker middleware.
//
// The middleware resolves the real client IP, checks an in-memory whitelist CIDR trie
// (trusted proxies + Wikimedia + configured whitelist keys — always wins), and on a trigger
// pushes the offending IP onto a bounded channel. ALL valkey + TTDF-API work happens on a
// background submit loop behind a circuit breaker: the request hot path only does in-memory
// work plus a non-blocking channel send and is never delayed or blocked.
//
// Monitor is a pointer on purpose: "default true" (evidence-only; submits only the
// non-destructive ban event, never a firewall-tier block) must hold under EVERY configuration
// provider, and the file/yaml provider does not invoke SetDefaults on nested dynamic structs —
// a plain bool would default to false (ENFORCE) and defeat the safety guarantee. nil or absent
// ⇒ monitor; only an explicit monitor: false can ever submit add_long_term_block.
//
// +k8s:deepcopy-gen=true
type TTDFBlock struct {
	// Monitor, when nil or true, keeps the middleware evidence-only: it submits only the
	// non-destructive webhook ban event and NEVER the firewall-tier add_long_term_block. Only
	// an explicit false enables enforcement.
	Monitor *bool `json:"monitor,omitempty" toml:"monitor,omitempty" yaml:"monitor,omitempty" export:"true"`
	// KillSwitch, when true, disables all submission: the hot path passes every request with no
	// work. A valkey kill key (ttdf:killswitch) is ALSO honoured out-of-band.
	KillSwitch bool `json:"killSwitch,omitempty" toml:"killSwitch,omitempty" yaml:"killSwitch,omitempty" export:"true"`

	// APIEndpoint is the TTDF intake webhook URL.
	APIEndpoint string `json:"apiEndpoint,omitempty" toml:"apiEndpoint,omitempty" yaml:"apiEndpoint,omitempty" export:"true"`
	// APIKey is the TTDF API key (X-API-Key header + api_key body field). Never logged/exported.
	APIKey string `json:"apiKey,omitempty" toml:"apiKey,omitempty" yaml:"apiKey,omitempty" loggable:"false"`
	// APIVersion is sent as ?v= and X-TTDF-Version.
	APIVersion string `json:"apiVersion,omitempty" toml:"apiVersion,omitempty" yaml:"apiVersion,omitempty" export:"true"`
	// ServerName identifies the reporting node on a monitor (ban) event (defaults to hostname).
	ServerName string `json:"serverName,omitempty" toml:"serverName,omitempty" yaml:"serverName,omitempty" export:"true"`

	// ResolveIPs is reserved: extra CIDRs/IPs to always treat as resolvable real clients. Parsed
	// and exposed; it does not change the fail-open resolver behaviour.
	ResolveIPs []string `json:"resolveIPs,omitempty" toml:"resolveIPs,omitempty" yaml:"resolveIPs,omitempty"`

	// BanTTL is the enforce block lifetime (0 ⇒ permanent / duration_days 0).
	BanTTL ptypes.Duration `json:"banTTL,omitempty" toml:"banTTL,omitempty" yaml:"banTTL,omitempty" export:"true"`
	// Reason is the reason string on an enforce submission.
	Reason string `json:"reason,omitempty" toml:"reason,omitempty" yaml:"reason,omitempty" export:"true"`
	// SourceTag tags the submission origin (observability only).
	SourceTag string `json:"sourceTag,omitempty" toml:"sourceTag,omitempty" yaml:"sourceTag,omitempty" export:"true"`
	// BlockType is the enforce block tier (default "permanent").
	BlockType string `json:"blockType,omitempty" toml:"blockType,omitempty" yaml:"blockType,omitempty" export:"true"`
	// SubmitMode is reserved for future submission transports ("" ⇒ http). Parsed and exposed.
	SubmitMode string `json:"submitMode,omitempty" toml:"submitMode,omitempty" yaml:"submitMode,omitempty" export:"true"`
	// Jail is the jail name on a monitor (ban) event.
	Jail string `json:"jail,omitempty" toml:"jail,omitempty" yaml:"jail,omitempty" export:"true"`

	// ValkeyAddr is a single-node valkey host:port, used when no sentinels are configured.
	ValkeyAddr string `json:"valkeyAddr,omitempty" toml:"valkeyAddr,omitempty" yaml:"valkeyAddr,omitempty" export:"true"`
	// ValkeySentinels is the list of sentinel host:port endpoints for an HA deployment.
	ValkeySentinels []string `json:"valkeySentinels,omitempty" toml:"valkeySentinels,omitempty" yaml:"valkeySentinels,omitempty"`
	// ValkeyMaster is the sentinel master name (required when ValkeySentinels is set).
	ValkeyMaster string `json:"valkeyMaster,omitempty" toml:"valkeyMaster,omitempty" yaml:"valkeyMaster,omitempty" export:"true"`
	// ValkeyPassword is the optional valkey auth password. Never logged/exported.
	ValkeyPassword string `json:"valkeyPassword,omitempty" toml:"valkeyPassword,omitempty" yaml:"valkeyPassword,omitempty" loggable:"false"`
	// ValkeyDB is the valkey database index.
	ValkeyDB int `json:"valkeyDB,omitempty" toml:"valkeyDB,omitempty" yaml:"valkeyDB,omitempty" export:"true"`

	// StatsPrefix is the prefix for the per-node mirror stat counters read by /api/ttdf.
	StatsPrefix string `json:"statsPrefix,omitempty" toml:"statsPrefix,omitempty" yaml:"statsPrefix,omitempty" export:"true"`
	// DedupeKeyPrefix prefixes the cluster-wide single-flight SET NX keys.
	DedupeKeyPrefix string `json:"dedupeKeyPrefix,omitempty" toml:"dedupeKeyPrefix,omitempty" yaml:"dedupeKeyPrefix,omitempty" export:"true"`
	// DedupeTTL is the single-flight window: one submission per IP per window, swarm-wide.
	DedupeTTL ptypes.Duration `json:"dedupeTTL,omitempty" toml:"dedupeTTL,omitempty" yaml:"dedupeTTL,omitempty" export:"true"`
	// RateLimitPerMin caps the global submission rate (swarm-wide INCR window).
	RateLimitPerMin int `json:"rateLimitPerMin,omitempty" toml:"rateLimitPerMin,omitempty" yaml:"rateLimitPerMin,omitempty" export:"true"`

	// RealIPHeaders is the ordered list of headers consulted for the real client IP (only when
	// the immediate peer is a TrustedProxies member).
	RealIPHeaders []string `json:"realIPHeaders,omitempty" toml:"realIPHeaders,omitempty" yaml:"realIPHeaders,omitempty"`
	// TrustedProxies are CIDRs whose immediate peer may set a real-IP header. ALSO seeded into
	// the whitelist trie (a CDN/internal proxy must never be submitted).
	TrustedProxies []string `json:"trustedProxies,omitempty" toml:"trustedProxies,omitempty" yaml:"trustedProxies,omitempty"`
	// WhitelistKeys are valkey set keys unioned into the whitelist CIDR trie (never submitted).
	WhitelistKeys []string `json:"whitelistKeys,omitempty" toml:"whitelistKeys,omitempty" yaml:"whitelistKeys,omitempty"`
	// WhitelistRefresh is the whitelist-trie refresh period from valkey.
	WhitelistRefresh ptypes.Duration `json:"whitelistRefresh,omitempty" toml:"whitelistRefresh,omitempty" yaml:"whitelistRefresh,omitempty" export:"true"`

	// Threshold is the number of hits in a dedupe window before an IP escalates. 0/1 ⇒ escalate
	// on the first hit (the cluster-wide dedupe already enforces once-per-window).
	Threshold int `json:"threshold,omitempty" toml:"threshold,omitempty" yaml:"threshold,omitempty" export:"true"`
}

// SetDefaults sets the default values for a TTDFBlock middleware. Honoured by the label/KV
// decoders; the file (yaml) provider does not call it, which is why Monitor is a pointer that
// reads as true when nil (see IsMonitor).
func (t *TTDFBlock) SetDefaults() {
	monitor := true
	t.Monitor = &monitor
	t.APIEndpoint = TTDFBlockDefaultAPIEndpoint
	t.APIVersion = TTDFBlockDefaultAPIVersion
	t.Jail = TTDFBlockDefaultJail
	t.BlockType = TTDFBlockDefaultBlockType
	t.Reason = TTDFBlockDefaultReason
	t.SourceTag = TTDFBlockDefaultSourceTag
	t.StatsPrefix = TTDFBlockDefaultStatsPrefix
	t.DedupeKeyPrefix = TTDFBlockDefaultDedupeKeyPrefix
	t.DedupeTTL = ptypes.Duration(time.Hour)
	t.RateLimitPerMin = TTDFBlockDefaultRateLimitPerMin
	t.WhitelistRefresh = ptypes.Duration(60 * time.Second)
}

// IsMonitor reports whether the middleware is in evidence-only (monitor) mode. A nil Monitor
// (absent from the config, e.g. via the file provider) reads as true, so enforcement requires
// an explicit monitor: false.
func (t *TTDFBlock) IsMonitor() bool {
	return t.Monitor == nil || *t.Monitor
}

// DeepCopyInto is a deepcopy function, copying the receiver, writing into out. in must be non-nil.
func (in *TTDFBlock) DeepCopyInto(out *TTDFBlock) {
	*out = *in
	if in.Monitor != nil {
		in, out := &in.Monitor, &out.Monitor
		*out = new(bool)
		**out = **in
	}
	if in.ResolveIPs != nil {
		in, out := &in.ResolveIPs, &out.ResolveIPs
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ValkeySentinels != nil {
		in, out := &in.ValkeySentinels, &out.ValkeySentinels
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.RealIPHeaders != nil {
		in, out := &in.RealIPHeaders, &out.RealIPHeaders
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.TrustedProxies != nil {
		in, out := &in.TrustedProxies, &out.TrustedProxies
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.WhitelistKeys != nil {
		in, out := &in.WhitelistKeys, &out.WhitelistKeys
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	return
}

// DeepCopy is a deepcopy function, copying the receiver, creating a new TTDFBlock.
func (in *TTDFBlock) DeepCopy() *TTDFBlock {
	if in == nil {
		return nil
	}
	out := new(TTDFBlock)
	in.DeepCopyInto(out)
	return out
}
