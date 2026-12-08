// Package boomcodec is the BOOM foundation codec for the fork: a tiny, dependency-light
// wrapper around the pure-Go boom-format library (github.com/t0mtaylor/boom-format-go)
// that other fork planes code against.
//
// It is deliberately a stable, minimal API — Marshal / Unmarshal / Savings — because other
// background planes (the boomhttp middleware, future worker/export paths) depend on it and must
// not have to track the richer boom-format surface.
//
// Pure Go / CGO_ENABLED=0: the library's native (C++/cgo) fast paths live in files guarded by
// `//go:build cgo` and are auto-excluded when the fork is built with CGO_ENABLED=0 (as it always
// is — see build/build-single-317.sh). boom.Encode/Decode and the quantum path are pure Go and
// compile and run fine under CGO_ENABLED=0, which is why this codec only ever calls those.
//
// Counterfactual accounting: Marshal also JSON-marshals the value purely to MEASURE how many
// bytes BOOM saved versus JSON, and folds the result into process-global atomics. This is only
// ever called on BACKGROUND planes (never the request hot path), so paying for a second
// (JSON) encode to get the savings number is acceptable.
package boomcodec

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	boom "github.com/t0mtaylor/boom-format-go"
)

// Process-global savings counters. Atomics so any plane can read/add lock-free.
//
// TWO disjoint planes, kept separate so the /api/boom dashboard can sum them additively without
// double-counting (see handler_boom.go):
//   - WIRE / control plane: inter-instance BOOM payloads measured by Marshal. This is what the
//     boomhttp publisher writes to boom:savings:<node> and what the per-node tiles show.
//   - HTTP termination/decode plane: response bodies the boomhttp middleware BOOM-encoded for a
//     client, or backend-emitted BOOM it accounted on the way through (every payload PASSING
//     THROUGH traefik, incl. html/css/js). Recorded by AddHTTPSavings(For) and ALSO broken down
//     per interface in the registry below; published per interface to boom:iface:<tier>:<node>.
//
// HTTP savings deliberately do NOT touch the wire counters: the dashboard headline is
// sum(wire nodes) + sum(http interfaces), so conflating them here would double-count.
var (
	// WIRE / control plane (Marshal only).
	jsonBytesCtr atomic.Uint64
	boomBytesCtr atomic.Uint64
	payloadsCtr  atomic.Uint64

	// HTTP termination/decode plane (AddHTTPSavings / AddHTTPSavingsFor only).
	httpJSONBytesCtr atomic.Uint64
	httpBoomBytesCtr atomic.Uint64
	httpPayloadsCtr  atomic.Uint64
)

// Marshal encodes v with BOOM and returns the BOOM bytes.
//
// It ALSO JSON-marshals v to measure the counterfactual and, when both encodings succeed,
// atomically folds the sizes into the package savings counters (jsonBytes += len(jsonOut);
// boomBytes += len(boomOut); payloads++). The extra JSON encode is intentional and only paid on
// background planes. A BOOM encode error is returned; a JSON encode error is swallowed (the
// BOOM bytes are still returned) but then not counted, so the counters stay paired.
func Marshal(v any) ([]byte, error) {
	boomOut, err := boom.Encode(v)
	if err != nil {
		return nil, err
	}

	// Counterfactual measurement only — never affects the returned bytes.
	if jsonOut, jerr := json.Marshal(v); jerr == nil {
		jsonBytesCtr.Add(uint64(len(jsonOut)))
		boomBytesCtr.Add(uint64(len(boomOut)))
		payloadsCtr.Add(1)
	}

	return boomOut, nil
}

// Unmarshal decodes data. If it carries the BOOM magic it is BOOM-decoded; otherwise it falls
// back to JSON. This lets a consumer accept either wire format transparently.
func Unmarshal(data []byte) (any, error) {
	if boom.IsValidBoom(data) {
		return boom.Decode(data)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// AddHTTPSavings records an already-measured compression result (e.g. from the boomhttp
// middleware, which compresses response bodies directly rather than through Marshal) into the
// HTTP termination/decode-plane counters — kept SEPARATE from the wire/control-plane counters so
// the /api/boom headline can add the HTTP plane to the per-node wire plane without double-counting
// (the HTTP bytes are surfaced to the dashboard via the per-interface registry, not Savings()).
// originalBytes is counted as the JSON (pre-compression) size and compressedBytes as the BOOM
// size. A non-positive originalBytes is ignored.
func AddHTTPSavings(originalBytes, compressedBytes int) {
	if originalBytes <= 0 {
		return
	}
	httpJSONBytesCtr.Add(uint64(originalBytes))
	httpBoomBytesCtr.Add(uint64(compressedBytes))
	httpPayloadsCtr.Add(1)
}

// --- Per-interface (per-HTTP-host) savings registry -------------------------------------------
//
// The boomhttp middleware attributes each HTTP savings measurement to the request Host (the
// "interface"), so the /api/boom dashboard can break the node/global totals down per site
// (gamegearstation, ppr, betaradio, …). Bounded to maxInterfaces distinct hosts so a flood of
// random/forged Host headers can never grow this map without limit; past the cap, new hosts fold
// into a shared "other" bucket. All counters are atomics behind an RWMutex that is only taken for
// the rare first-touch of a new host, so the steady-state path is lock-free reads + atomic adds.

const maxInterfaces = 256

// Content-type kinds the HTTP plane is broken down by. BOOM over HTTP compresses HTML/CSS/JS as
// well as JSON, so the dashboard splits savings by kind rather than labelling everything "JSON".
// Order is the canonical display order; "other" catches anything unclassified (xml, text, …).
const (
	kindJSON = iota
	kindHTML
	kindCSS
	kindJS
	kindXML
	kindRSS
	kindText
	kindOther
	numKinds
)

// ContentKinds is the canonical ordered list of content-type bucket names
// (json|html|css|js|xml|rss|txt|other).
var ContentKinds = [numKinds]string{"json", "html", "css", "js", "xml", "rss", "txt", "other"}

// ClassifyContentType maps a response Content-Type to one of the fixed kind buckets. Substring
// match, case-insensitive; the order matters: javascript before the generic cases; xhtml+xml
// stays html; a feed's rss+xml/atom+xml is counted as rss before the generic xml bucket; and
// text/plain is txt. An empty or unrecognised type is "other".
func ClassifyContentType(ct string) int {
	ct = strings.ToLower(ct)
	switch {
	case strings.Contains(ct, "json"):
		return kindJSON
	case strings.Contains(ct, "javascript"), strings.Contains(ct, "ecmascript"):
		return kindJS
	case strings.Contains(ct, "css"):
		return kindCSS
	case strings.Contains(ct, "html"):
		return kindHTML
	case strings.Contains(ct, "rss"), strings.Contains(ct, "atom+xml"):
		return kindRSS
	case strings.Contains(ct, "xml"):
		return kindXML
	case strings.Contains(ct, "plain"):
		return kindText
	default:
		return kindOther
	}
}

// TypeStat is one content-type bucket's cumulative BOOM accounting (a value snapshot).
type TypeStat struct {
	JSONBytes uint64
	BoomBytes uint64
	Payloads  uint64
}

// IfaceStat is one interface's cumulative BOOM accounting (a value snapshot).
type IfaceStat struct {
	JSONBytes   uint64 // counterfactual JSON (pre-BOOM) bytes
	BoomBytes   uint64 // actual BOOM bytes
	Payloads    uint64 // measured BOOM payloads
	Intercepted uint64 // backend-emitted BOOM bodies decoded here (accept/intercept)
	Encoded     uint64 // bodies this middleware BOOM-encoded for a boom-capable client
	// ByType breaks this interface's savings down per content-type (json|html|css|js|other). The
	// per-type JSON/BOOM/Payloads sum EXACTLY to the aggregate above (every measurement lands in
	// exactly one bucket), so the dashboard can show per-type boxes without double-counting.
	ByType map[string]TypeStat
}

type typeCtr struct {
	jsonBytes atomic.Uint64
	boomBytes atomic.Uint64
	payloads  atomic.Uint64
}

type ifaceCtr struct {
	jsonBytes   atomic.Uint64
	boomBytes   atomic.Uint64
	payloads    atomic.Uint64
	intercepted atomic.Uint64
	encoded     atomic.Uint64
	byKind      [numKinds]typeCtr // per content-type sub-counters; sum == the aggregate above
}

var (
	ifaceMu  sync.RWMutex
	ifaceReg = map[string]*ifaceCtr{}
)

func ifaceFor(name string) *ifaceCtr {
	if name == "" {
		name = "unknown"
	}
	ifaceMu.RLock()
	c := ifaceReg[name]
	ifaceMu.RUnlock()
	if c != nil {
		return c
	}
	ifaceMu.Lock()
	defer ifaceMu.Unlock()
	if c = ifaceReg[name]; c != nil {
		return c
	}
	if len(ifaceReg) >= maxInterfaces {
		if c = ifaceReg["other"]; c != nil {
			return c
		}
		c = &ifaceCtr{}
		ifaceReg["other"] = c
		return c
	}
	c = &ifaceCtr{}
	ifaceReg[name] = c
	return c
}

// AddHTTPSavingsFor records an HTTP savings measurement AND attributes it to one interface
// (iface, typically the request Host). It folds into the HTTP termination/decode-plane counters
// via AddHTTPSavings AND into this interface's entry, so the global HTTP total (HTTPSavings) and
// the per-interface totals stay consistent — and both stay disjoint from the wire/control plane.
// intercepted selects whether this was a backend-emitted BOOM body decoded here
// (true, an accept/intercept) or a body this middleware BOOM-encoded for a boom-capable client
// (false). contentType is the ORIGINAL response Content-Type (pre-BOOM), used to attribute the
// measurement to a content-type bucket (json|html|css|js|other). A non-positive originalBytes is
// ignored (mirrors AddHTTPSavings).
func AddHTTPSavingsFor(iface string, originalBytes, compressedBytes int, intercepted bool, contentType string) {
	if originalBytes <= 0 {
		return
	}
	AddHTTPSavings(originalBytes, compressedBytes)
	c := ifaceFor(iface)
	c.jsonBytes.Add(uint64(originalBytes))
	c.boomBytes.Add(uint64(compressedBytes))
	c.payloads.Add(1)
	if intercepted {
		c.intercepted.Add(1)
	} else {
		c.encoded.Add(1)
	}
	k := ClassifyContentType(contentType)
	c.byKind[k].jsonBytes.Add(uint64(originalBytes))
	c.byKind[k].boomBytes.Add(uint64(compressedBytes))
	c.byKind[k].payloads.Add(1)
}

// InterfaceSavings returns a snapshot of every interface's cumulative savings.
func InterfaceSavings() map[string]IfaceStat {
	ifaceMu.RLock()
	defer ifaceMu.RUnlock()
	out := make(map[string]IfaceStat, len(ifaceReg))
	for k, c := range ifaceReg {
		var bt map[string]TypeStat
		for ki := 0; ki < numKinds; ki++ {
			p := c.byKind[ki].payloads.Load()
			if p == 0 {
				continue // omit empty buckets to keep the snapshot/wire compact
			}
			if bt == nil {
				bt = make(map[string]TypeStat, numKinds)
			}
			bt[ContentKinds[ki]] = TypeStat{
				JSONBytes: c.byKind[ki].jsonBytes.Load(),
				BoomBytes: c.byKind[ki].boomBytes.Load(),
				Payloads:  p,
			}
		}
		out[k] = IfaceStat{
			JSONBytes:   c.jsonBytes.Load(),
			BoomBytes:   c.boomBytes.Load(),
			Payloads:    c.payloads.Load(),
			Intercepted: c.intercepted.Load(),
			Encoded:     c.encoded.Load(),
			ByType:      bt,
		}
	}
	return out
}

// Savings returns the cumulative WIRE / control-plane counters: total JSON (counterfactual)
// bytes, total BOOM bytes, and the number of inter-instance payloads measured by Marshal. It does
// NOT include HTTP termination/decode savings — those are returned by HTTPSavings (and broken down
// by InterfaceSavings) so the dashboard can sum the two planes without double-counting.
func Savings() (jsonBytes, boomBytes, payloads uint64) {
	return jsonBytesCtr.Load(), boomBytesCtr.Load(), payloadsCtr.Load()
}

// HTTPSavings returns the cumulative HTTP termination/decode-plane counters: the bytes BOOM saved
// on response bodies passing THROUGH traefik (encoded for a boom client, or backend-emitted BOOM
// accounted on the way through), summed across every interface. Disjoint from Savings().
func HTTPSavings() (jsonBytes, boomBytes, payloads uint64) {
	return httpJSONBytesCtr.Load(), httpBoomBytesCtr.Load(), httpPayloadsCtr.Load()
}

// WireEnabled reports whether BOOM wire encoding is enabled for inter-instance background-plane
// payloads, via the BOOM_WIRE env flag (accepting 1/true/yes/on, case-insensitive). Default OFF.
//
// This gate ONLY controls whether WRITERS emit BOOM; decoders always read-both (see
// UnmarshalWire). That asymmetry is what makes the two-phase fleet migration safe: roll out a
// build that reads-both everywhere with BOOM_WIRE off (still writing JSON), then once every task
// can decode BOOM, flip BOOM_WIRE on fleet-wide. No task ever receives a format it cannot read,
// so a staggered swarm roll never hits a mixed-fleet decode failure.
func WireEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BOOM_WIRE"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// MarshalWire encodes v for an inter-instance payload honouring the BOOM_WIRE flag. When the flag
// is OFF it returns plain JSON, byte-for-byte as before BOOM existed. When ON it returns BOOM
// bytes via Marshal (which also records the bytes saved vs JSON onto the /api/boom counters).
//
// boom.Encode only accepts maps, slices and scalars, so a struct (e.g. a health heartbeat) is
// first normalised to a generic value via a JSON round-trip, which also makes the BOOM object's
// keys match the type's json tags. On ANY normalisation or BOOM-encode error it falls back to
// JSON so a background write is never lost; the read side reads-both regardless.
func MarshalWire(v any) ([]byte, error) {
	if !WireEnabled() {
		return json.Marshal(v)
	}
	gv, err := toGeneric(v)
	if err != nil {
		return json.Marshal(v)
	}
	b, err := Marshal(gv)
	if err != nil {
		return json.Marshal(v)
	}
	return b, nil
}

// UnmarshalWire decodes an inter-instance payload (BOOM or JSON) into the typed value out. It
// ALWAYS reads-both, independent of BOOM_WIRE: BOOM bytes are BOOM-decoded, anything else is
// JSON-decoded (via Unmarshal), then the decoded generic value is mapped into out through a JSON
// round-trip. This unconditional read-both is the guarantee that a mixed fleet mid-migration can
// always decode a peer's heartbeat whichever format it was written in.
func UnmarshalWire(data []byte, out any) error {
	v, err := Unmarshal(data)
	if err != nil {
		return err
	}
	jb, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(jb, out)
}

// toGeneric reduces an arbitrary value (including a struct) to the generic map/slice/scalar shape
// boom.Encode accepts, via a JSON round-trip so json tags are honoured.
func toGeneric(v any) (any, error) {
	jb, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(jb, &out); err != nil {
		return nil, err
	}
	return out, nil
}
