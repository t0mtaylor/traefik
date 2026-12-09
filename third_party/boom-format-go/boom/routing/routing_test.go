package boomrouting

// Conformance test for the Go port of the routing brain.
//
// The oracle is pact/routing-vectors/routing-vectors.json, GENERATED from the
// TypeScript reference in src/routing. A disagreement here is a finding about
// this port (or about the reference) -- never a reason to edit the vector or the
// expectation. The vector file says so itself, and CLAUDE.md's rule for
// pact/conformance applies verbatim: "Never edit an expectation to match an
// observation."
//
// The probe tests at the bottom use REAL repo files for the pretty/minified
// distinction, because a hand-written string cannot prove that
// pact/fixtures/small.json is in fact pretty-printed on disk -- which is the
// property the document-codec gate turns on.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// vector file
// ---------------------------------------------------------------------------

type vectorFile struct {
	Schema        int                 `json:"schema"`
	TableSchema   int                 `json:"tableSchema"`
	AvailableSets map[string][]string `json:"availableSets"`
	Coverage      []string            `json:"coverage"`
	Vectors       []vector            `json:"vectors"`
	Classify      []classifyVector    `json:"classifyVectors"`
}

// classifyVector: (body bytes, Content-Type) -> Probe's shape / looksMinified / size.
type classifyVector struct {
	ID     string `json:"id"`
	Covers string `json:"covers"`
	Input  struct {
		ContentType *string `json:"contentType"`
		BodyHex     string  `json:"bodyHex"`
	} `json:"input"`
	Expect struct {
		Shape         string `json:"shape"`
		LooksMinified bool   `json:"looksMinified"`
		Size          int64  `json:"size"`
	} `json:"expect"`
}

type vector struct {
	ID     string `json:"id"`
	Covers string `json:"covers"`
	Input  struct {
		Features struct {
			Size          int64  `json:"size"`
			Shape         string `json:"shape"`
			Exactness     string `json:"exactness"`
			LooksMinified bool   `json:"looksMinified"`
			StreamedBody  bool   `json:"streamedBody"`
		} `json:"features"`
		Available string `json:"available"`
		Profile   string `json:"profile"`
	} `json:"input"`
	Expect struct {
		Band       string  `json:"band"`
		Row        *string `json:"row"`
		Decline    *string `json:"decline"`
		Candidates []struct {
			Engine  string `json:"engine"`
			Compare string `json:"compare"`
			// null in JSON where the engine has no quality; -1 in the table.
			Quality *int `json:"quality"`
		} `json:"candidates"`
		Gated []struct {
			Engine string `json:"engine"`
			Code   string `json:"code"`
		} `json:"gated"`
	} `json:"expect"`
}

// repoRoot resolves the repository root from THIS file's location, so the test
// works from any working directory. plugins/go/boom/routing -> four levels up.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed; cannot locate the repo root")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", ".."))
	// Prove it, rather than trusting the arithmetic: a wrong depth would
	// otherwise surface as a confusing "no such file" much later.
	marker := filepath.Join(root, "pact", "routing-vectors", "routing-vectors.json")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("repo root resolved to %q but %q is not there: %v", root, marker, err)
	}
	return root
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	path := filepath.Join(repoRoot(t), "pact", "routing-vectors", "routing-vectors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var vf vectorFile
	if err := json.Unmarshal(raw, &vf); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(vf.Vectors) == 0 {
		t.Fatalf("%s carried no vectors; an empty oracle passes everything", path)
	}
	return vf
}

func availabilityFor(t *testing.T, vf vectorFile, name string) map[Engine]bool {
	t.Helper()
	ids, ok := vf.AvailableSets[name]
	if !ok {
		t.Fatalf("vector names available set %q, which availableSets does not define", name)
	}
	out := map[Engine]bool{}
	for _, id := range ids {
		engine := Engine(id)
		if _, known := EngineSpecFor(engine); !known {
			t.Fatalf("availableSets[%q] names engine %q, which this build does not know", name, id)
		}
		out[engine] = true
	}
	return out
}

// quality normalises the vector's `null` to the table's -1.
func quality(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func candidateString(c Candidate) string {
	return fmt.Sprintf("%s/%s/q=%d", c.Engine, c.Compare, c.Quality)
}

func gatedString(g GatedEngine) string {
	return fmt.Sprintf("%s/%s", g.Engine, g.Code)
}

// ---------------------------------------------------------------------------
// the table itself
// ---------------------------------------------------------------------------

func TestTableSchemaIsTheOneThisBuildReads(t *testing.T) {
	if TableSchema != 1 {
		t.Fatalf("TableSchema = %d, want 1", TableSchema)
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestVectorFileAgreesOnTableSchema(t *testing.T) {
	vf := loadVectors(t)
	if vf.TableSchema != TableSchema {
		t.Fatalf("vectors were generated against table schema %d; this build reads %d",
			vf.TableSchema, TableSchema)
	}
}

// BandFor is a binary search, so prove it hits every band and both sides of
// every boundary -- a search whose midpoint arithmetic is off by one still
// returns A band, and a decision that silently lands in the wrong band is the
// -73.2% nginx regression all over again.
func TestBandForCoversEveryBoundary(t *testing.T) {
	all := Bands()
	for i, band := range all {
		if got := BandFor(band.MinSize); got.ID != band.ID {
			t.Errorf("BandFor(%d) = %q, want %q (band floor)", band.MinSize, got.ID, band.ID)
		}
		if !band.Unbounded() {
			if got := BandFor(band.MaxSize - 1); got.ID != band.ID {
				t.Errorf("BandFor(%d) = %q, want %q (last byte of band)",
					band.MaxSize-1, got.ID, band.ID)
			}
			want := all[i+1].ID
			if got := BandFor(band.MaxSize); got.ID != want {
				t.Errorf("BandFor(%d) = %q, want %q (first byte of next band)",
					band.MaxSize, got.ID, want)
			}
		}
	}
	if got := BandFor(1 << 40); got.ID != all[len(all)-1].ID {
		t.Errorf("BandFor(1<<40) = %q, want the final band %q", got.ID, all[len(all)-1].ID)
	}
}

func TestCompareForUpgradesDocumentCodecsUnderByteExact(t *testing.T) {
	cases := []struct {
		kind EngineKind
		ex   Exactness
		want CompareShape
	}{
		{KindOctets, ByteExact, CompareBytes},
		{KindOctets, ValueExact, CompareBytes},
		{KindDocument, ByteExact, CompareBytes},
		{KindDocument, ValueExact, CompareValue},
	}
	for _, c := range cases {
		if got := CompareFor(c.kind, c.ex); got != c.want {
			t.Errorf("CompareFor(%q, %q) = %q, want %q", c.kind, c.ex, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// the conformance vectors
// ---------------------------------------------------------------------------

func TestRoutingVectors(t *testing.T) {
	vf := loadVectors(t)

	for _, v := range vf.Vectors {
		v := v
		// Name the subtest by id AND covers, so a failure says what broke
		// without anyone having to open the vector file.
		name := v.ID + "/" + strings.ReplaceAll(v.Covers, "/", "|")
		t.Run(name, func(t *testing.T) {
			available := availabilityFor(t, vf, v.Input.Available)
			features := Features{
				Size:          v.Input.Features.Size,
				Shape:         Shape(v.Input.Features.Shape),
				Exactness:     Exactness(v.Input.Features.Exactness),
				LooksMinified: v.Input.Features.LooksMinified,
				StreamedBody:  v.Input.Features.StreamedBody,
			}
			got := Route(features, available, Profile(v.Input.Profile))

			if got.Band != v.Expect.Band {
				t.Errorf("band = %q, want %q", got.Band, v.Expect.Band)
			}
			if wantRow := deref(v.Expect.Row); got.Row != wantRow {
				t.Errorf("row = %q, want %q", got.Row, wantRow)
			}
			if wantDecline := DeclineReason(deref(v.Expect.Decline)); got.Decline != wantDecline {
				t.Errorf("decline = %q, want %q", got.Decline, wantDecline)
			}

			// candidates: engine + compare + quality, IN ORDER.
			if len(got.Candidates) != len(v.Expect.Candidates) {
				t.Errorf("candidates: got %d (%s), want %d",
					len(got.Candidates), joinCandidates(got.Candidates), len(v.Expect.Candidates))
			} else {
				for i, want := range v.Expect.Candidates {
					g := got.Candidates[i]
					if string(g.Engine) != want.Engine ||
						string(g.Compare) != want.Compare ||
						g.Quality != quality(want.Quality) {
						t.Errorf("candidate[%d] = %s, want %s/%s/q=%d",
							i, candidateString(g), want.Engine, want.Compare, quality(want.Quality))
					}
				}
			}

			// gated: engine + code, IN ORDER. `detail` is deliberately NOT
			// compared -- it is prose for logs, and the vectors do not carry it.
			if len(got.Gated) != len(v.Expect.Gated) {
				t.Errorf("gated: got %d (%s), want %d",
					len(got.Gated), joinGated(got.Gated), len(v.Expect.Gated))
			} else {
				for i, want := range v.Expect.Gated {
					g := got.Gated[i]
					if string(g.Engine) != want.Engine || string(g.Code) != want.Code {
						t.Errorf("gated[%d] = %s, want %s/%s",
							i, gatedString(g), want.Engine, want.Code)
					}
				}
			}

			// The documented invariant: candidates empty <=> decline set.
			if (len(got.Candidates) == 0) != (got.Decline != DeclineNone) {
				t.Errorf("invariant broken: %d candidate(s) with decline %q",
					len(got.Candidates), got.Decline)
			}
		})
	}
}

// TestClassifyVectors runs Probe over the shared CLASSIFY vectors: real (derived)
// bytes + Content-Type -> shape. They pin ClassifyShape and ValidUTF8 to the JS
// reference, which the feature->decision vectors cannot.
func TestClassifyVectors(t *testing.T) {
	vf := loadVectors(t)
	if len(vf.Classify) < 18 {
		t.Fatalf("routing-vectors.json has %d classify vectors; 18 were generated on 2026-11-17", len(vf.Classify))
	}
	for _, v := range vf.Classify {
		v := v
		t.Run(v.ID+"/"+strings.ReplaceAll(v.Covers, "/", "|"), func(t *testing.T) {
			body, err := hex.DecodeString(v.Input.BodyHex)
			if err != nil {
				t.Fatalf("bodyHex: %v", err)
			}
			ct := ""
			if v.Input.ContentType != nil {
				ct = *v.Input.ContentType
			}
			f := Probe(body, ct, ByteExact)
			if string(f.Shape) != v.Expect.Shape || f.LooksMinified != v.Expect.LooksMinified || f.Size != v.Expect.Size {
				t.Errorf("Probe = {%s, minified %v, %d B}, want {%s, minified %v, %d B}",
					f.Shape, f.LooksMinified, f.Size, v.Expect.Shape, v.Expect.LooksMinified, v.Expect.Size)
			}
			// The port's validator must agree with the standard library's definition too.
			if ValidUTF8(body) != utf8.Valid(body) {
				t.Errorf("ValidUTF8 = %v, utf8.Valid = %v", ValidUTF8(body), utf8.Valid(body))
			}
		})
	}
}

// json-octets (2026-11-17): the rules its rows obey, stated so a table edit that
// breaks one fails with the rule's name rather than only as a vector diff.
func TestJSONOctetsRows(t *testing.T) {
	var withRow []string
	for _, b := range Bands() {
		if _, ok := b.Rows[ShapeJson_octets]; ok {
			withRow = append(withRow, b.ID)
		}
	}
	if strings.Join(withRow, ",") != "sub-rans,streamed" {
		t.Fatalf("json-octets rows in %v, want sub-rans and streamed only (no buffered row: 0x27 won 1/4 there)", withRow)
	}
	all := map[Engine]bool{}
	for e := range engineSpecs {
		all[e] = true
	}
	for _, p := range []Profile{ProfileInteractive, ProfileBatch} {
		for _, size := range []int64{2048, 5000, 10239} {
			d := Route(Features{Size: size, Shape: ShapeJson_octets, Exactness: ByteExact}, all, p)
			if len(d.Candidates) != 0 || d.Decline != DeclineBelowMinLength || d.Row != "" {
				t.Errorf("%d B json-octets %s: row %q decline %q, %d candidate(s); want no row, below-min-length",
					size, p, d.Row, d.Decline, len(d.Candidates))
			}
		}
	}
	spec, ok := EngineSpecFor(Json_ppmd_dict)
	if !ok || spec.Kind != KindOctets || spec.Streamable || len(spec.Profiles) != 1 || spec.Profiles[0] != ProfileBatch ||
		len(spec.Shapes) != 1 || spec.Shapes[0] != ShapeJson_octets {
		t.Errorf("json-ppmd-dict spec = %+v, want octets, batch-only, not streamable, json-octets only", spec)
	}
}

// A guard against the oracle quietly shrinking. 33 vectors on 2026-10-14; this
// asserts a FLOOR, so adding vectors does not break the build but losing them
// does.
func TestVectorFileHasNotShrunk(t *testing.T) {
	vf := loadVectors(t)
	if len(vf.Vectors) < 33 {
		t.Fatalf("routing-vectors.json has %d vectors; 33 were generated on 2026-10-14. "+
			"A shrinking oracle silently reduces coverage", len(vf.Vectors))
	}
}

func joinCandidates(cs []Candidate) string {
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = candidateString(c)
	}
	return strings.Join(parts, ", ")
}

func joinGated(gs []GatedEngine) string {
	parts := make([]string, len(gs))
	for i, g := range gs {
		parts[i] = gatedString(g)
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// probes, over REAL repo files
// ---------------------------------------------------------------------------

func readRepoFile(t *testing.T, rel ...string) []byte {
	t.Helper()
	path := filepath.Join(append([]string{repoRoot(t)}, rel...)...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) == 0 {
		t.Fatalf("%s is empty; it cannot prove anything", path)
	}
	return raw
}

// pact/fixtures/small.json is pretty-printed ON DISK -- that is the fact the
// document-codec gate turns on, and the reason this test reads the file rather
// than a literal. The minified form is produced from the SAME real bytes by
// json.Compact, so both sides of the distinction come from real data.
func TestLooksMinifiedOnRealFixture(t *testing.T) {
	pretty := readRepoFile(t, "pact", "fixtures", "small.json")

	if LooksMinified(pretty) {
		t.Errorf("LooksMinified(pact/fixtures/small.json) = true; the file is pretty-printed on "+
			"disk (first 40 bytes: %q) and a document codec must NOT be admitted for it",
			string(pretty[:min(40, len(pretty))]))
	}

	minified, err := compactJSON(pretty)
	if err != nil {
		t.Fatalf("compact small.json: %v", err)
	}
	if !LooksMinified(minified) {
		t.Errorf("LooksMinified(minified small.json) = false, want true (got %q)", minified)
	}
	if len(minified) >= len(pretty) {
		t.Fatalf("minifying small.json did not shrink it (%d -> %d); the fixture is not "+
			"pretty-printed and this test proves nothing", len(pretty), len(minified))
	}

	// A string literal containing whitespace must not defeat the probe: the
	// whitespace inside "Test User" is significant and is not a reason to
	// reject the body.
	if !strings.Contains(string(minified), "Test User") {
		t.Fatal("small.json no longer carries a string with an embedded space; " +
			"the in-string whitespace case is no longer covered by this fixture")
	}
}

func TestProbeOnRealFixtures(t *testing.T) {
	pretty := readRepoFile(t, "pact", "fixtures", "small.json")

	f := Probe(pretty, "application/json; charset=utf-8", ByteExact)
	if f.Shape != ShapeJson {
		t.Errorf("shape = %q, want %q", f.Shape, ShapeJson)
	}
	if f.Size != int64(len(pretty)) {
		t.Errorf("size = %d, want %d", f.Size, len(pretty))
	}
	if f.LooksMinified {
		t.Error("looksMinified = true for the pretty-printed fixture, want false")
	}
	if f.Exactness != ByteExact {
		t.Errorf("exactness = %q, want %q", f.Exactness, ByteExact)
	}

	// The whole point of the gate, end to end on a real body: a pretty-printed
	// JSON response must not be served by a document codec.
	d := Route(f, AllAvailable(), ProfileInteractive)
	for _, c := range d.Candidates {
		spec, _ := EngineSpecFor(c.Engine)
		if spec.Kind == KindDocument {
			t.Errorf("pretty-printed small.json admitted document codec %q", c.Engine)
		}
	}

	// A real CSS file, under its real content type.
	css := readRepoFile(t, "integrations", "servers", "nginx", "benchmark",
		"real-world-content", "css_0_google_com.css")
	if got := Probe(css, "text/css", ByteExact).Shape; got != ShapeText {
		t.Errorf("real css shape = %q, want %q", got, ShapeText)
	}
	// looksMinified is only MEANINGFUL for json, and must be false for every
	// other shape. Proving that needs a body whose bytes WOULD pass the probe,
	// which a real CSS file does not -- so this reuses the mechanically minified
	// small.json under a non-json content type. Without this case a port that
	// computes the probe for every shape passes the whole suite: verified by
	// mutation on 2026-10-14.
	minifiedJSON, err := compactJSON(readRepoFile(t, "pact", "fixtures", "small.json"))
	if err != nil {
		t.Fatalf("compact small.json: %v", err)
	}
	if !LooksMinified(minifiedJSON) {
		t.Fatal("the minified fixture does not satisfy LooksMinified; " +
			"the non-json case below would then prove nothing")
	}
	asText := Probe(minifiedJSON, "text/plain", ByteExact)
	if asText.Shape != ShapeText {
		t.Fatalf("minified json under text/plain classified %q, want %q", asText.Shape, ShapeText)
	}
	if asText.LooksMinified {
		t.Error("looksMinified = true for a text-shaped body whose bytes happen to be " +
			"whitespace-free; the field is only meaningful for json and must be false otherwise")
	}
	if Probe(css, "text/css", ByteExact).LooksMinified {
		t.Error("looksMinified = true for a real css body; it is only meaningful for json")
	}

	// EVIDENCE BEATS THE CLAIM: a real HTML file labelled application/json is
	// classified text, not json. Routing it to a JSON engine buys a
	// guaranteed-failed encode.
	html := readRepoFile(t, "integrations", "servers", "nginx", "benchmark",
		"real-world-content", "html_0_google_com.html")
	if got := Probe(html, "application/json", ByteExact).Shape; got != ShapeText {
		t.Errorf("html body claiming application/json classified %q, want %q "+
			"(first non-space byte %#x)", got, ShapeText, FirstNonSpaceByte(html))
	}

	// No content type at all is opaque, whatever the bytes are.
	if got := Probe(pretty, "", ByteExact).Shape; got != ShapeOpaque {
		t.Errorf("no content type classified %q, want %q", got, ShapeOpaque)
	}
}

// A real BOOM frame from the conformance fixtures, not a hand-typed magic.
func TestBoomBinaryDetectionOnRealFrame(t *testing.T) {
	frame := readRepoFile(t, "pact", "conformance", "fixtures", "binary_object.boom")

	if !HasBoomMagic(frame) {
		t.Fatalf("HasBoomMagic(binary_object.boom) = false; first 6 bytes %#v",
			frame[:min(6, len(frame))])
	}
	// The magic wins over the content type, in both directions: a BOOM frame
	// served as application/octet-stream is still boom-binary, and one
	// mislabelled application/json is too.
	for _, ct := range []string{"application/octet-stream", "application/json", ""} {
		if got := ClassifyShape(frame, ct, nil); got != ShapeBoom_binary {
			t.Errorf("ClassifyShape(real BOOM frame, %q) = %q, want %q", ct, got, ShapeBoom_binary)
		}
	}

	// And it routes to Quantum alone.
	f := Probe(frame, "application/x-boom", ByteExact)
	if f.Shape != ShapeBoom_binary {
		t.Fatalf("shape = %q, want %q", f.Shape, ShapeBoom_binary)
	}
	d := Route(f, AllAvailable(), ProfileInteractive)
	if f.Size >= 50 {
		if len(d.Candidates) != 1 || d.Candidates[0].Engine != Quantum_boom {
			t.Errorf("%d B BOOM frame routed to %s, want quantum-boom alone",
				f.Size, joinCandidates(d.Candidates))
		}
	} else if d.Decline != DeclineBelowMinLength {
		t.Errorf("%d B BOOM frame is below the 50 B floor but declined %q",
			f.Size, d.Decline)
	}

	// A truncated prefix is not a BOOM frame. Real bytes, real truncation.
	if HasBoomMagic(frame[:3]) {
		t.Error("HasBoomMagic accepted a 3-byte prefix")
	}
	if FirstNonSpaceByte(nil) != -1 {
		t.Error("FirstNonSpaceByte(nil) should be -1")
	}
	if FirstNonSpaceByte([]byte(" \t\r\n")) != -1 {
		t.Error("FirstNonSpaceByte(all whitespace) should be -1")
	}
}

func TestBareContentType(t *testing.T) {
	cases := map[string]string{
		"Application/JSON; charset=utf-8": "application/json",
		"  text/CSS  ":                    "text/css",
		"text/html;charset=UTF-8":         "text/html",
		"":                                "",
		";charset=utf-8":                  "",
	}
	for in, want := range cases {
		if got := BareContentType(in); got != want {
			t.Errorf("BareContentType(%q) = %q, want %q", in, got, want)
		}
	}
}

// compactJSON minifies real JSON bytes with encoding/json's own compactor,
// which strips exactly the insignificant whitespace and touches nothing else.
// Keeping it mechanical is what lets the test claim both sides of the
// pretty/minified distinction come from the same real bytes.
func compactJSON(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, src); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
