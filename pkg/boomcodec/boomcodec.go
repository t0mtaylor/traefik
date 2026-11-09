// Package boomcodec is the BOOM foundation codec for the fork: a tiny, dependency-light
// wrapper around the pure-Go boom-format library (github.com/t0mtaylor/boom-format/plugins/go)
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
	"sync/atomic"

	boom "github.com/t0mtaylor/boom-format/plugins/go/boom"
)

// Process-global savings counters. Atomics so any plane can read/add lock-free.
var (
	jsonBytesCtr atomic.Uint64
	boomBytesCtr atomic.Uint64
	payloadsCtr  atomic.Uint64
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
// same process savings counters, so byte savings made on the HTTP plane aggregate alongside the
// codec's on the /api/boom dashboard. originalBytes is counted as the JSON (pre-compression)
// size and compressedBytes as the BOOM size. A non-positive originalBytes is ignored.
func AddHTTPSavings(originalBytes, compressedBytes int) {
	if originalBytes <= 0 {
		return
	}
	jsonBytesCtr.Add(uint64(originalBytes))
	boomBytesCtr.Add(uint64(compressedBytes))
	payloadsCtr.Add(1)
}

// Savings returns the cumulative counters: total JSON (counterfactual) bytes, total BOOM bytes,
// and the number of payloads measured.
func Savings() (jsonBytes, boomBytes, payloads uint64) {
	return jsonBytesCtr.Load(), boomBytesCtr.Load(), payloadsCtr.Load()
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
