package dynamic

import "strings"

// Default values for the BoomHTTP middleware. These mirror the application/boom HTTP
// compression spec (docs/BOOM-HTTP-COMPRESSION-PIPELINE.md) and the reference Traefik plugin.
const (
	// BoomHTTPDefaultQuality is the default BOOM compression level (1-11).
	BoomHTTPDefaultQuality = 6
	// BoomHTTPDefaultMinLength is the default minimum body size before compression is attempted;
	// below it, rANS/entropy overhead tends to expand the body, so it is passed through.
	BoomHTTPDefaultMinLength = 2048
	// BoomHTTPDefaultSavingsPrefix is the valkey key prefix the middleware publishes this node's
	// cumulative codec savings under (boom:savings:<node>), read swarm-wide by /api/boom.
	BoomHTTPDefaultSavingsPrefix = "boom:savings:"
	// BoomHTTPDefaultIfacePrefix is the valkey key prefix the middleware publishes this instance's
	// PER-INTERFACE (per-request-Host) savings map under (boom:iface:<tier>:<node>), read
	// swarm-wide by /api/boom. Kept separate + tier-scoped from the node-totals key so the ext and
	// int tiers never collide on the same key (they share the hostname-keyed node-totals key).
	BoomHTTPDefaultIfacePrefix = "boom:iface:"
	// BoomHTTPDefaultHistPrefix is the valkey key prefix the middleware publishes this node's
	// ROLLING-WINDOW time series (cumulative snapshots) under (boom:hist:<tier>:<node>), the HOT
	// recent-bucket layer read by /api/boom to compute 10m/1h/1d/1w/1month windows. Tier-scoped like
	// the iface key. The durable long-history copy lives on the shared filesystem (see HistoryDir).
	BoomHTTPDefaultHistPrefix = "boom:hist:"
	// BoomHTTPDefaultHistoryDir is the shared (GFS) directory where each node writes its OWN durable
	// rolling-window snapshot (boom-savings-history.<node>.json), so the day/week/month history
	// survives a valkey flush/restart and is shared across all traefik instances. It is the same
	// mount traefik already uses for the real-ip cache (my-traefik-real-ip writes real-ip-cache.json
	// here), so the path is known-writable from every node.
	BoomHTTPDefaultHistoryDir = "/media/gfs/ptmx/traefik/cache"
	// BoomHistoryFilePrefix + "<node>.json" is the per-node durable snapshot filename. Each node
	// writes ONLY its own file (atomically: temp + rename), and the dashboard MERGES every node's
	// file on read — so there is never a read-modify-write race on one shared file.
	BoomHistoryFilePrefix = "boom-savings-history."
)

// BoomSavingsTierPrefix derives the TIER-SCOPED node-savings key prefix
// (boom:savings:<tier>:) from the base savings prefix and this instance's tier segment, so the
// full per-node key is boom:savings:<tier>:<node>. Tier-scoping keeps the ext and int tiers from
// colliding on the shared bare hostname key (which caused the dashboard's "Per node" rows to
// flicker between tiers). The middleware publisher and the /api/boom reader both call this so they
// always agree on the key space.
func BoomSavingsTierPrefix(savingsPrefix, tierSeg string) string {
	if savingsPrefix == "" {
		savingsPrefix = BoomHTTPDefaultSavingsPrefix
	}
	return savingsPrefix + tierSeg + ":"
}

// BoomHistTierPrefix derives the TIER-SCOPED rolling-window history key prefix
// (boom:hist:<tier>:) from the configured node-savings prefix and this instance's tier segment, so
// the full per-node key is boom:hist:<tier>:<node>. Tier-scoped like the iface key so ext and int
// never collide. The middleware publisher and the /api/boom reader both call this.
func BoomHistTierPrefix(savingsPrefix, tierSeg string) string {
	base := BoomHTTPDefaultHistPrefix
	if savingsPrefix != "" && strings.Contains(savingsPrefix, "savings") {
		base = strings.Replace(savingsPrefix, "savings", "hist", 1)
	}
	return base + tierSeg + ":"
}

// BoomIfacePrefix derives the per-interface key prefix from the configured node-savings prefix,
// so a custom SavingsPrefix carries through (boom:savings: -> boom:iface:). The middleware
// publisher and the /api/boom reader both call this so they always agree on the key space.
func BoomIfacePrefix(savingsPrefix string) string {
	if savingsPrefix == "" {
		return BoomHTTPDefaultIfacePrefix
	}
	if strings.Contains(savingsPrefix, "savings") {
		return strings.Replace(savingsPrefix, "savings", "iface", 1)
	}
	return savingsPrefix + "iface:"
}

// BoomHTTPDefaultTypes is the default list of compressible MIME types (a response whose
// Content-Type contains any of these is eligible).
var BoomHTTPDefaultTypes = []string{
	"application/json",
	"text/html",
	"text/css",
	"text/javascript",
	"application/javascript",
	"application/xml",
	"text/xml",
	"text/plain",
}

// BoomHTTP holds the BOOM response-compression middleware configuration.
//
// When a client advertises `Accept-Encoding: boom`, the middleware buffers the response, and if
// the body is an eligible Content-Type and at least MinLength bytes, re-encodes it with the
// pure-Go boom-format codec, sets Content-Encoding/Vary/X-Boom-* headers, and emits the compact
// body. Anything else (no boom hint, too small, wrong type, or a body that would expand) passes
// through byte-for-byte. It never blocks or errors the request: on any failure it falls back to
// the original body.
//
// The valkey fields are OPTIONAL and used only by a background goroutine that publishes this
// node's cumulative savings to valkey every few seconds (fail-soft, off the request path) so the
// /api/boom dashboard can aggregate swarm-wide. They mirror dynamic.WafQueue's connection fields.
//
// +k8s:deepcopy-gen=true
type BoomHTTP struct {
	// Quality controls the BOOM compression level (1-11, default 6).
	Quality int `json:"quality,omitempty" toml:"quality,omitempty" yaml:"quality,omitempty" export:"true"`
	// MinLength is the minimum response body size (bytes) before compression is attempted.
	MinLength int `json:"minLength,omitempty" toml:"minLength,omitempty" yaml:"minLength,omitempty" export:"true"`
	// Types lists the MIME types eligible for compression (substring match on Content-Type).
	Types []string `json:"types,omitempty" toml:"types,omitempty" yaml:"types,omitempty"`

	// AccountBackendBoom, when true, makes the middleware also account savings for a response a
	// BACKEND service already emitted as application/boom, even when the client did NOT advertise
	// Accept-Encoding: boom. The response is buffered and, if its body is already BOOM (magic
	// bytes), the JSON-counterfactual-vs-actual-BOOM byte delta is folded into the /api/boom
	// savings counters exactly once. A client that cannot read BOOM is served the decoded JSON; a
	// client that can is forwarded the BOOM body byte-for-byte. Default false (zero value): the
	// middleware then only counts the client->Traefik direction, as before.
	AccountBackendBoom bool `json:"accountBackendBoom,omitempty" toml:"accountBackendBoom,omitempty" yaml:"accountBackendBoom,omitempty" export:"true"`

	// InjectUpstreamBoom, when true AND this build can decode native BOOM (NativeAvailable), makes
	// the middleware request BOOM from the backend on the server-side hop: it sets the upstream
	// Accept-Encoding to "boom" for a client that did NOT itself advertise boom, then decodes the
	// BOOM response to the original bytes before delivery, restoring the client's Accept-Encoding so
	// an OUTER compress middleware re-encodes gzip/br for the browser. This makes the internal
	// transport BOOM for ALL traffic (not only boom-aware clients), so css/js/html savings are
	// accounted per type on the /api/boom dashboard. Requires a CGO -tags boom_native build with
	// libboom_lz bundled; in a pure-Go build NativeAvailable() is false and injection is a no-op.
	// Default false (zero value): no upstream negotiation change, as before.
	InjectUpstreamBoom bool `json:"injectUpstreamBoom,omitempty" toml:"injectUpstreamBoom,omitempty" yaml:"injectUpstreamBoom,omitempty" export:"true"`

	// ValkeyAddr is a single-node valkey host:port for publishing per-node savings (optional).
	ValkeyAddr string `json:"valkeyAddr,omitempty" toml:"valkeyAddr,omitempty" yaml:"valkeyAddr,omitempty"`
	// ValkeySentinels is the list of sentinel host:port endpoints for an HA deployment.
	ValkeySentinels []string `json:"valkeySentinels,omitempty" toml:"valkeySentinels,omitempty" yaml:"valkeySentinels,omitempty"`
	// ValkeyMaster is the sentinel master name (required when ValkeySentinels is set).
	ValkeyMaster string `json:"valkeyMaster,omitempty" toml:"valkeyMaster,omitempty" yaml:"valkeyMaster,omitempty"`
	// ValkeyPassword is the optional valkey auth password.
	ValkeyPassword string `json:"valkeyPassword,omitempty" toml:"valkeyPassword,omitempty" yaml:"valkeyPassword,omitempty" loggable:"false"`
	// ValkeyDB is the valkey database index.
	ValkeyDB int `json:"valkeyDB,omitempty" toml:"valkeyDB,omitempty" yaml:"valkeyDB,omitempty" export:"true"`
	// SavingsPrefix is the valkey key prefix the node savings are published under.
	SavingsPrefix string `json:"savingsPrefix,omitempty" toml:"savingsPrefix,omitempty" yaml:"savingsPrefix,omitempty" export:"true"`
	// Node overrides the node id in the savings key (defaults to env BOOM_NODE then hostname).
	Node string `json:"node,omitempty" toml:"node,omitempty" yaml:"node,omitempty" export:"true"`
	// HistoryDir is the shared-filesystem directory for the durable rolling-window snapshot
	// (boom-savings-history.<node>.json). Empty disables the durable file (valkey-only history).
	// Defaults to BoomHTTPDefaultHistoryDir.
	HistoryDir string `json:"historyDir,omitempty" toml:"historyDir,omitempty" yaml:"historyDir,omitempty" export:"true"`
}

// SetDefaults sets the default values for a BoomHTTP middleware.
func (b *BoomHTTP) SetDefaults() {
	b.Quality = BoomHTTPDefaultQuality
	b.MinLength = BoomHTTPDefaultMinLength
	b.Types = append([]string(nil), BoomHTTPDefaultTypes...)
	b.SavingsPrefix = BoomHTTPDefaultSavingsPrefix
	b.HistoryDir = BoomHTTPDefaultHistoryDir
}

// DeepCopyInto is a deepcopy function, copying the receiver, writing into out. in must be non-nil.
func (in *BoomHTTP) DeepCopyInto(out *BoomHTTP) {
	*out = *in
	if in.Types != nil {
		in, out := &in.Types, &out.Types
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

// DeepCopy is a deepcopy function, copying the receiver, creating a new BoomHTTP.
func (in *BoomHTTP) DeepCopy() *BoomHTTP {
	if in == nil {
		return nil
	}
	out := new(BoomHTTP)
	in.DeepCopyInto(out)
	return out
}
