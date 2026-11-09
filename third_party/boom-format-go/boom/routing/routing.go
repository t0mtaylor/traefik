// Package boomrouting is the Go port of the BOOM routing brain.
//
// WHY THIS EXISTS. BOOM's engines already compete with brotli-11; the SELECTION
// is what loses. Sixteen language implementations and ~fourteen server modules
// each carried their own `if` ladder, and the fleet diverged by one byte for two
// years (`<` vs `<=` on the Micro ceiling). This package reads the GENERATED
// table in table_generated.go, which is produced from src/routing/routing-table.json
// by scripts/generate-routing-table.mjs, so a routing change is a one-file change
// plus a generator run.
//
// Three invariants are encoded in the TYPES rather than left to reviewer
// discipline, because each one has already shipped as a defect:
//
//  1. SIZE IS DECIDED BEFORE CONTENT TYPE. The table is a list of size Bands,
//     each containing content-shape Rows. A Row is not reachable without having
//     first selected a Band, so the nginx ordering bug (-73.2% on chunked JSON,
//     docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md) is unrepresentable rather
//     than merely documented. Features.Size is an int64, never a pointer.
//
//  2. A VALUE CODEC MAY NOT SERVE AN HTTP RESPONSE UNLESS THE BODY IS ALREADY
//     MINIFIED. Micro, Binary Object and JSON LZ Turbo decode to the
//     re-serialised document, not to the input. An HTTP content coding must
//     reproduce the origin's octets or ETags, signatures and subresource
//     integrity all break. See Exactness and the gate in Route.
//
//  3. NO THIRD-PARTY COMPRESSOR, ANYWHERE. brotli / gzip / zlib / zstd /
//     deflate are the BENCHMARK BOOM exists to beat and are never a candidate,
//     a stage or a fallback. When no BOOM engine survives, the body passes
//     through UNCOMPRESSED. Engine has no member for one and cannot gain one
//     without a table-schema change that this comment is attached to.
//
// The identifier spelling here (Binary_object, Json_lz_turbo, ShapeBoom_binary,
// ...) is dictated by the generator, which derives Go names mechanically from
// the JSON engine ids. Do not "fix" them by hand: table_generated.go references
// these exact names and a rename breaks the build on the next generator run.
package boomrouting

import (
	"fmt"
	"sort"
	"strings"
)

// Engine is one of the engines the brain may select. The decode side accepts
// more than this (accept-old); these are the only ones that may be CHOSEN.
type Engine string

// The selectable engines. Values match the `id` strings in routing-table.json
// and in pact/routing-vectors/routing-vectors.json, so the conformance vectors
// decode straight into these without a lookup table.
const (
	Micro         Engine = "micro"         // self-framed 0xB1 coded / 0xB9 stored, JSON only
	Binary_object Engine = "binary-object" // BOOM v1 flag 0x00, or 0x01 with the shared dictionary
	Json_lz_turbo Engine = "json-lz-turbo" // BOOM v2 flag 0x16
	// Columnar_entropy is self-framed 0xC1 coded / 0xC9 stored, JSON only. It
	// is a VALUE codec: its decoder returns MINIFIED JSON text, so it is a
	// valid Content-Encoding only for a body already in that form, which
	// KindDocument plus the exactness gate already expresses with no extra
	// rule. As of 2026-10-15 no language but JavaScript has a 0xC1 decoder, so
	// a server must leave it out of `available` until a client can read it.
	Columnar_entropy Engine = "columnar-entropy"
	Text_lz          Engine = "text-lz"      // BOOM v2 flag 0x01, store guard emits 0x06
	Streaming_lz     Engine = "streaming-lz" // BOOM v2 flag 0x81, block-based
	Quantum_json     Engine = "quantum-json" // BOOM v2 flag 0x25, RAW+ZSTD strategy 0x51 via libboom_lz
	Quantum_boom     Engine = "quantum-boom" // BOOM v2 flag 0x26, for an already-.boom body
)

// EngineKind is what a codec's decoder gives back, which decides how its
// round-trip can be compared and therefore whether it may serve an HTTP body
// at all.
type EngineKind string

const (
	// KindOctets: the decoder returns the ORIGINAL bytes. Micro, Text LZ,
	// Streaming LZ and Quantum BOOM Binary are all of this kind. A byte
	// comparison is available and total.
	KindOctets EngineKind = "octets"
	// KindDocument: the decoder returns a parsed JSON document which is then
	// re-serialised. Binary Object and JSON LZ Turbo are of this kind. Key
	// order, number formatting and whitespace are reconstructed, not preserved.
	KindDocument EngineKind = "document"
)

// Shape is the content shape the body is routed as. Derived from the
// Content-Type AND the first non-whitespace byte, because a Content-Type is a
// claim and the bytes are evidence.
type Shape string

const (
	ShapeJson        Shape = "json"        // parses as a JSON document
	ShapeText        Shape = "text"        // HTML / CSS / JS / XML / plain text
	ShapeBoom_binary Shape = "boom-binary" // already a BOOM frame; only Quantum applies
	ShapeOpaque      Shape = "opaque"      // anything else -> never encoded
)

// allShapes is a FIXED iteration order for Validate. Go map iteration is
// randomised, and a validator whose error message depends on the run is a
// validator nobody can diff.
var allShapes = []Shape{ShapeJson, ShapeText, ShapeBoom_binary, ShapeOpaque}

// Exactness is whether the consumer requires the original octets back.
type Exactness string

const (
	// ByteExact is the HTTP answer and the default everywhere. It is NOT merely
	// a filter: it also UPGRADES how a KindDocument engine is verified. A
	// document engine admitted under ByteExact is round-tripped and compared
	// BYTE for byte, so the comparison itself proves the normalisation was a
	// no-op. That makes the gate self-enforcing and immune to the
	// integer-precision blind spot: 12345678901234567890 re-serialises as
	// 12345678901234567000, the byte compare fails, and the candidate is
	// dropped with no number-literal pre-scan needed.
	ByteExact Exactness = "byte-exact"
	// ValueExact is for a declared non-HTTP context -- an internal cache, an RPC
	// payload, a store whose reader only ever parses -- where JSON
	// normalisation is acceptable and SAID SO at the call site.
	ValueExact Exactness = "value-exact"
)

// Profile is the CPU budget the caller is working to. Not a preference -- a
// MEASURED distinction: the decision itself is free (12-73 us), the full
// tournament is affordable below 10 KB and is not affordable above it
// (1.23 SECONDS for one 18 KB body).
type Profile string

const (
	ProfileInteractive Profile = "interactive" // a request being served now; the default
	ProfileBatch       Profile = "batch"       // build-time pre-compression, offline re-encoding
)

// RoutingProfiles is every profile the table must price. Adding one here makes
// it required of every row, which is what Validate enforces.
var RoutingProfiles = []Profile{ProfileInteractive, ProfileBatch}

// CompareShape is how a candidate's verify-on-selection round-trip is compared.
type CompareShape string

const (
	CompareBytes CompareShape = "bytes"
	CompareValue CompareShape = "value"
)

// GateCode says why an engine named by the matched row was not attempted.
//
// A STABLE CODE, not prose, because sixteen implementations must agree on it and
// an English sentence is not a contract. The distinction between these four is
// load-bearing and each one names a DIFFERENT knob: GateCodecUnavailable is a
// build problem to fix, GateNotByteExact is the gate working correctly,
// GateOverBudget is a deliberate CPU trade that RAISING maxCandidates would
// undo, and GateProfileExcluded is the engine declaring it is not for this
// profile at all -- which no budget can override.
type GateCode string

const (
	GateCodecUnavailable GateCode = "codec-unavailable"
	GateNotByteExact     GateCode = "not-byte-exact"
	GateOverBudget       GateCode = "over-budget"
	GateProfileExcluded  GateCode = "profile-excluded"
)

// DeclineReason says why a body is not being encoded at all. The empty string
// means "not declined" -- the Go stand-in for the reference's `null`.
type DeclineReason string

const (
	DeclineNone             DeclineReason = ""                   // not declined
	DeclineNotCompressible  DeclineReason = "not-compressible"   // shape opaque, or a shape with no row anywhere
	DeclineBelowMinLength   DeclineReason = "below-min-length"   // smaller than the band's floor for this shape
	DeclineNoEligibleEngine DeclineReason = "no-eligible-engine" // every candidate failed the exactness gate
	DeclineCodecUnavailable DeclineReason = "codec-unavailable"  // nothing in the row is built into this binary
)

// EngineSpec is the static description of one engine.
type EngineSpec struct {
	Kind EngineKind
	// Wire is a human-readable wire marker, for logs and docs. Never parsed.
	Wire string
	// Shapes are the shapes this engine can accept at all.
	Shapes []Shape
	// Profiles is the CPU profiles this engine may be CHOSEN in. The generated
	// artifact always lists them explicitly -- an engine with no `profiles` in
	// the JSON emits every profile -- so a nil slice here means the artifact is
	// stale, not that the engine is unrestricted.
	Profiles []Profile
}

// Accepts reports whether this engine can accept the given shape.
func (s EngineSpec) Accepts(shape Shape) bool {
	for _, sh := range s.Shapes {
		if sh == shape {
			return true
		}
	}
	return false
}

// Row is one content-shape row inside a size band.
type Row struct {
	ID string
	// MinSize is the smallest body this row will hand to an encoder. INCLUSIVE.
	MinSize int64
	// Candidates are in MEASURED best-first order. The selector still keeps the
	// smallest VERIFIED winner, not the first -- the order decides which ones
	// are worth spending an encode on when the profile's budget is smaller than
	// the list.
	Candidates []Engine
	// MaxCandidates is how many of Candidates may actually be encoded, PER CPU
	// PROFILE. Every profile must be priced for every row; Validate refuses a
	// partial map, because a missing profile would otherwise fall back to some
	// default and quietly change a row's behaviour.
	MaxCandidates map[Profile]int
	// Quality for the rANS engines; -1 where the engine has none (the Go
	// stand-in for the reference's `null`).
	Quality int
	Note    string
}

// Band is one size band. Rows are unreachable without first selecting a band,
// which is how "ask the size before the content type" becomes the only shape
// the data can take.
type Band struct {
	ID string
	// MinSize is the INCLUSIVE lower bound.
	MinSize int64
	// MaxSize is the EXCLUSIVE upper bound; -1 means unbounded.
	MaxSize int64
	Rows    map[Shape]Row
}

// Unbounded reports whether this band has no ceiling.
func (b Band) Unbounded() bool { return b.MaxSize < 0 }

// Features is everything the brain is allowed to look at. Computed once, in one
// pass over the body, by Probe. Every field is cheap by construction: no encode,
// no parse, no allocation proportional to the input.
type Features struct {
	// Size is the body length in BYTES. Never a pointer -- see invariant 1.
	Size      int64
	Shape     Shape
	Exactness Exactness
	// LooksMinified: the body contains no insignificant whitespace outside
	// string literals.
	//
	// NECESSARY but NOT SUFFICIENT for "equals the re-serialised form": number
	// formatting (1.0, 1e2) and string escapes normalise too. It is deliberately
	// a cheap O(n) no-allocation PRE-FILTER. The byte comparison in
	// verify-on-selection is the AUTHORITY. False negatives cost a candidate;
	// false positives cost a dropped candidate. Neither can ship a wrong body.
	LooksMinified bool
}

// Candidate is one encode attempt, with the comparison the gate decided it earns.
type Candidate struct {
	Engine  Engine
	Compare CompareShape
	// Quality is -1 when the engine has none.
	Quality int
}

// GatedEngine is an engine named by the matched row but not attempted.
type GatedEngine struct {
	Engine Engine
	Code   GateCode
	// Detail is human-readable, for logs only. Never compared, never a contract.
	Detail string
}

// Decision is the brain's answer. Candidates empty <=> Decline set.
type Decision struct {
	Candidates []Candidate
	// Band is the table band id that matched, for logs and for the conformance vectors.
	Band string
	// Row is the table row id that matched, or "" when the band had no row.
	Row string
	// Decline is DeclineNone ("") when the body is being encoded.
	Decline DeclineReason
	// Gated are engines named by the row but not attempted, each with a stable code.
	Gated []GatedEngine
}

// Bands exposes the generated table's bands. The returned slice aliases package
// state and must not be mutated; it exists so callers and tests can inspect the
// table without a second copy of it.
func Bands() []Band { return bands }

// EngineSpecFor returns the spec for an engine, and whether it is known.
func EngineSpecFor(engine Engine) (EngineSpec, bool) {
	spec, ok := engineSpecs[engine]
	return spec, ok
}

// BandFor returns the band for a given size. Binary search, so the decision
// stays O(log B) and does not degrade as bands are added.
func BandFor(size int64) Band {
	lo, hi := 0, len(bands)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if bands[mid].MinSize <= size {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return bands[lo]
}

// CompareFor returns the comparison a candidate earns, given the engine's kind
// and the exactness.
//
// A KindOctets engine is always byte-compared. A KindDocument engine under
// ByteExact is ALSO byte-compared, and that upgrade is what makes the gate
// self-enforcing rather than a promise: if the normalisation was not a no-op,
// the comparison fails and the candidate is dropped.
func CompareFor(kind EngineKind, ex Exactness) CompareShape {
	if kind == KindOctets {
		return CompareBytes
	}
	if ex == ValueExact {
		return CompareValue
	}
	// ByteExact, and anything unset, gets the SAFE answer. A caller who thinks
	// about none of this must not silently get the weaker comparison.
	return CompareBytes
}

// ShapeAppearsAbove reports whether some band ABOVE this size carries a row for
// this shape.
//
// This is what separates "too small to be worth encoding" from "we do not
// compress this at all", and the distinction is not cosmetic: a log that calls a
// 300 B JSON body not-compressible sends the reader looking for a missing MIME
// type when the real answer is that it is below a floor.
func ShapeAppearsAbove(shape Shape, size int64) bool {
	for _, band := range bands {
		if band.MinSize <= size {
			continue
		}
		if _, ok := band.Rows[shape]; ok {
			return true
		}
	}
	return false
}

func declineWith(band, row string, reason DeclineReason, gated []GatedEngine) Decision {
	if gated == nil {
		gated = []GatedEngine{}
	}
	return Decision{
		Candidates: []Candidate{},
		Band:       band,
		Row:        row,
		Decline:    reason,
		Gated:      gated,
	}
}

// profileAdmits reports whether the engine may be chosen in this profile. A nil
// or empty Profiles slice admits everything, which is the conservative reading:
// the generator always emits the full list, so the only way to see an empty one
// is a stale artifact, and silently refusing every engine there would turn a
// regeneration miss into a fleet-wide passthrough.
func profileAdmits(spec EngineSpec, profile Profile) bool {
	if len(spec.Profiles) == 0 {
		return true
	}
	for _, p := range spec.Profiles {
		if p == profile {
			return true
		}
	}
	return false
}

func joinProfiles(ps []Profile) string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = string(p)
	}
	return strings.Join(parts, "/")
}

// Route chooses the candidates for one body. Pure: no I/O, no encode, no clock,
// no globals beyond the generated table.
//
// The exactness gate lives here and nowhere else. Its rule, stated once:
//
//	A KindDocument engine (Binary Object, JSON LZ Turbo) may serve a ByteExact
//	consumer only when the body already LOOKS minified.
//
// Those engines decode to the re-serialised document. When the input is already
// in that form the normalisation is a no-op and the engine is byte-exact in
// fact; when it is not, the client reconstructs a DIFFERENT document under a
// Content-Encoding that promises the same octets. That is live today: nginx
// serves Binary Object for pretty-printed JSON, and pact/fixtures/edge-cases.json
// goes out at 964 B and comes back 682 B.
//
// The gate is a PRE-FILTER, not the proof. CompareFor upgrades an admitted
// document engine to a BYTE comparison, so verification re-establishes the
// property independently.
//
// Two cases the TypeScript type system makes unrepresentable and Go does not,
// both resolved to the SAFE answer rather than to the literal comparison:
// an empty Profile is read as ProfileInteractive (the reference's default
// parameter), and an empty Exactness is read as ByteExact, so the document-codec
// gate still applies. A literal `== ByteExact` would have let an unset field
// admit a document codec for a pretty-printed body -- the exact defect this gate
// exists to stop.
func Route(f Features, available map[Engine]bool, profile Profile) Decision {
	if profile == "" {
		profile = ProfileInteractive
	}

	// ---- SIZE FIRST, structurally: the band must be chosen before a row ----
	band := BandFor(f.Size)

	if f.Shape == ShapeOpaque {
		return declineWith(band.ID, "", DeclineNotCompressible, nil)
	}

	row, ok := band.Rows[f.Shape]
	if !ok {
		// No row in THIS band. If a larger band carries one, the body is merely
		// too small; only if no band anywhere wants this shape is it
		// not-compressible.
		reason := DeclineNotCompressible
		if ShapeAppearsAbove(f.Shape, f.Size) {
			reason = DeclineBelowMinLength
		}
		return declineWith(band.ID, "", reason, nil)
	}

	if f.Size < row.MinSize {
		return declineWith(band.ID, row.ID, DeclineBelowMinLength, nil)
	}

	gated := []GatedEngine{}
	chosen := []Candidate{}
	budget := row.MaxCandidates[profile]

	// ELIGIBILITY BEFORE AFFORDABILITY. Asking "can we afford it" first makes a
	// gated engine report as over-budget, which sends the reader to the CPU knob
	// when the real answer is that the engine was never allowed to serve this
	// body. The chosen candidates are identical either way -- the budget still
	// caps the ELIGIBLE list -- so this ordering costs nothing and is the only
	// one whose log can be trusted.
	for _, engine := range row.Candidates {
		spec := engineSpecs[engine]

		if !available[engine] {
			gated = append(gated, GatedEngine{Engine: engine, Code: GateCodecUnavailable})
			continue
		}

		if spec.Kind == KindDocument && f.Exactness != ValueExact && !f.LooksMinified {
			gated = append(gated, GatedEngine{
				Engine: engine,
				Code:   GateNotByteExact,
				Detail: "a document codec re-serialises, and this body is not minified",
			})
			continue
		}

		// PROFILE EXCLUSION IS ELIGIBILITY, NOT AFFORDABILITY. An engine that
		// declares Profiles can never be admitted by raising the budget, so
		// reporting it as over-budget would point the reader at a knob that
		// cannot move it. It also has to run BEFORE the budget check so a
		// batch-only engine does not consume an interactive slot.
		if !profileAdmits(spec, profile) {
			gated = append(gated, GatedEngine{
				Engine: engine,
				Code:   GateProfileExcluded,
				Detail: fmt.Sprintf("engine is declared for %s only, not '%s'",
					joinProfiles(spec.Profiles), profile),
			})
			continue
		}

		if len(chosen) >= budget {
			gated = append(gated, GatedEngine{
				Engine: engine,
				Code:   GateOverBudget,
				Detail: fmt.Sprintf("profile '%s' encodes at most %d eligible candidate(s)", profile, budget),
			})
			continue
		}

		chosen = append(chosen, Candidate{
			Engine:  engine,
			Compare: CompareFor(spec.Kind, f.Exactness),
			Quality: row.Quality,
		})
	}

	if len(chosen) == 0 {
		// Distinguish "nothing is built in" from "the gate took everything": the
		// first is a build problem and the second is a correctness success, and
		// conflating them in a log makes the gate look like a bug.
		allUnavailable := true
		for _, g := range gated {
			if g.Code != GateCodecUnavailable {
				allUnavailable = false
				break
			}
		}
		reason := DeclineNoEligibleEngine
		if allUnavailable {
			reason = DeclineCodecUnavailable
		}
		return declineWith(band.ID, row.ID, reason, gated)
	}

	return Decision{Candidates: chosen, Band: band.ID, Row: row.ID, Decline: DeclineNone, Gated: gated}
}

// TableError is the error Validate returns. A malformed table is a routing bug
// in sixteen languages at once.
type TableError struct{ Message string }

func (e *TableError) Error() string { return e.Message }

func tableErrf(format string, args ...interface{}) error {
	return &TableError{Message: fmt.Sprintf(format, args...)}
}

// Validate proves the generated table is total and unambiguous.
//
// This returns rather than repairing: a gap between bands would silently pass
// bodies through uncompressed, and an overlap would make the chosen engine
// depend on iteration order. Both are exactly the class of defect the table
// exists to remove, so neither is tolerated.
func Validate() error {
	if TableSchema != 1 {
		return tableErrf("unsupported schema %d; this build reads 1", TableSchema)
	}
	if len(bands) == 0 {
		return tableErrf("table has no bands")
	}

	var expected int64
	for i := range bands {
		band := bands[i]
		if band.MinSize != expected {
			return tableErrf(
				"band '%s' starts at %d; bands must be contiguous from 0 (expected %d) "+
					"so every size has exactly one band", band.ID, band.MinSize, expected)
		}
		last := i == len(bands)-1
		if last {
			if !band.Unbounded() {
				return tableErrf("final band '%s' must be unbounded (maxSize -1)", band.ID)
			}
		} else {
			if band.Unbounded() {
				return tableErrf("band '%s' is unbounded but is not the final band", band.ID)
			}
			if band.MaxSize <= band.MinSize {
				return tableErrf("band '%s' is empty or inverted (%d..%d)",
					band.ID, band.MinSize, band.MaxSize)
			}
			expected = band.MaxSize
		}

		// Fixed shape order: a validator's error must not depend on Go's
		// randomised map iteration.
		for _, shape := range allShapes {
			row, ok := band.Rows[shape]
			if !ok {
				continue
			}
			if err := validateRow(band, shape, row); err != nil {
				return err
			}
		}
		// A shape not in allShapes would be invisible to the loop above, which
		// would make this validator silently incomplete.
		for shape := range band.Rows {
			if !knownShape(shape) {
				return tableErrf("band '%s' has a row for unknown shape '%s'", band.ID, shape)
			}
		}
	}
	return nil
}

func knownShape(shape Shape) bool {
	for _, s := range allShapes {
		if s == shape {
			return true
		}
	}
	return false
}

func validateRow(band Band, shape Shape, row Row) error {
	if len(row.Candidates) == 0 {
		return tableErrf("row '%s' has no candidates; omit the row instead", row.ID)
	}
	for _, profile := range RoutingProfiles {
		n, ok := row.MaxCandidates[profile]
		if !ok {
			return tableErrf("row '%s' does not price profile '%s'; every row must price every profile",
				row.ID, profile)
		}
		if n < 1 || n > len(row.Candidates) {
			return tableErrf("row '%s' maxCandidates.%s is %d, outside 1..%d",
				row.ID, profile, n, len(row.Candidates))
		}
	}
	// Pricing a profile the table does not know is as much a drift signal as
	// failing to price one it does.
	for profile := range row.MaxCandidates {
		if !knownProfile(profile) {
			return tableErrf("row '%s' prices unknown profile '%s'", row.ID, profile)
		}
	}
	seen := map[Engine]bool{}
	for _, engine := range row.Candidates {
		spec, ok := engineSpecs[engine]
		if !ok {
			return tableErrf("row '%s' names unknown engine '%s'", row.ID, engine)
		}
		if seen[engine] {
			return tableErrf("row '%s' lists engine '%s' twice", row.ID, engine)
		}
		seen[engine] = true
		if !spec.Accepts(shape) {
			names := make([]string, len(spec.Shapes))
			for i, s := range spec.Shapes {
				names[i] = string(s)
			}
			return tableErrf("row '%s' (shape '%s') names engine '%s', which accepts only %s",
				row.ID, shape, engine, strings.Join(names, "/"))
		}
	}
	// A row whose floor exceeds its band can never fire.
	if !band.Unbounded() && row.MinSize >= band.MaxSize {
		return tableErrf("row '%s' floor %d is at or above its band's ceiling %d: the row is unreachable",
			row.ID, row.MinSize, band.MaxSize)
	}
	if row.MinSize < band.MinSize {
		return tableErrf("row '%s' floor %d is below its band's floor %d: "+
			"the floor would never bind, which hides it from review",
			row.ID, row.MinSize, band.MinSize)
	}
	return nil
}

func knownProfile(profile Profile) bool {
	for _, p := range RoutingProfiles {
		if p == profile {
			return true
		}
	}
	return false
}

// KnownEngines returns every engine the table knows, sorted, for diagnostics.
func KnownEngines() []Engine {
	out := make([]Engine, 0, len(engineSpecs))
	for engine := range engineSpecs {
		out = append(out, engine)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// AllAvailable is the availability set for a build with every engine compiled
// in. Convenience for callers and tests; a real caller passes what it actually has.
func AllAvailable() map[Engine]bool {
	out := make(map[Engine]bool, len(engineSpecs))
	for engine := range engineSpecs {
		out[engine] = true
	}
	return out
}
