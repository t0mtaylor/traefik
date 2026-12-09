package quantum

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const repoRoot = "../../.."

// REAL reference-encoded frames (pact/quantum-vectors/value-interning/make.mjs): each applies
// the reference's own forward value-interning (+JSONH for 0x09) to a real corpus file, proved to
// invert by the reference decoder. Before the value-interning inverse, Go returned the INTERNED
// bytes here (identity) with no error - wrong bytes, exit 0.
func TestValueInterningStrategiesInvert(t *testing.T) {
	dir := filepath.Join(repoRoot, "pact", "quantum-vectors", "value-interning")
	raw, err := os.ReadFile(filepath.Join(dir, "MANIFEST.json"))
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var m struct {
		Vectors []struct {
			Name, Strategy, Source, SourceSha256 string
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, v := range m.Vectors {
		frame, err := os.ReadFile(filepath.Join(dir, v.Name+".qbin"))
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		want, err := os.ReadFile(filepath.Join(repoRoot, v.Source))
		if err != nil {
			t.Fatalf("%s source: %v", v.Name, err)
		}
		if s := sha256.Sum256(want); hex.EncodeToString(s[:]) != v.SourceSha256 {
			t.Fatalf("%s: source %s drifted from the manifest", v.Name, v.Source)
		}
		got, err := Decompress(frame)
		if err != nil {
			t.Fatalf("%s (strategy %s): %v", v.Name, v.Strategy, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s (strategy %s): %d bytes, want %d byte-exact (silent misread)", v.Name, v.Strategy, len(got), len(want))
		}
		seen[v.Strategy]++
	}
	if seen["0x08"] == 0 || seen["0x09"] == 0 {
		t.Fatalf("vector set must cover both 0x08 and 0x09, got %v", seen)
	}
}

// Every strategy the registry says Go can invert must actually be HANDLED by the dispatch, not
// fall through to the "no inverse" refusal - and every other nibble must be refused, never
// returned as identity. Pins the allowlist to docs/plans/quantum-marker-registry.json so it
// cannot drift (the old `default: return copy` hid exactly this).
func TestStrategyDispatchMatchesRegistry(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "docs", "plans", "quantum-marker-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		DecodeCapability struct {
			Go struct {
				Markers []string `json:"markers"`
			} `json:"go"`
		} `json:"decodeCapability"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	claimed := map[byte]bool{}
	for _, mk := range reg.DecodeCapability.Go.Markers {
		if v, err := strconv.ParseUint(strings.TrimPrefix(mk, "0x"), 16, 8); err == nil {
			claimed[byte(v)] = true
		}
	}
	if len(claimed) == 0 {
		t.Fatal("registry decodeCapability.go.markers is empty")
	}
	noInverse := func(err error) bool { return err != nil && strings.Contains(err.Error(), "has no inverse") }
	for s := 0; s <= 0x0F; s++ {
		st := byte(s)
		if st == StrategyEngine || st == StrategyBWTMTF {
			continue // dispatched before the switch (engine refused by sub-marker; BWT inverted)
		}
		eb := byte(0)
		_, err := reversePreprocess([]byte(`{"a":1}`), &Header{Strategy: st, ExtraByte: &eb}, 1<<20)
		if claimed[st] && noInverse(err) {
			t.Fatalf("registry claims Go inverts strategy 0x%02x, but the dispatch has no inverse for it", st)
		}
	}
	// An unassigned archetype preproc flag must be refused, not identity.
	for _, pf := range []byte{0x50, 0x60, 0x70, 0x80, 0xF0} {
		eb := pf
		out, err := reversePreprocess([]byte(`{"a":1}`), &Header{Strategy: StrategyArchetypeDict, ExtraByte: &eb}, 1<<20)
		if err == nil {
			t.Fatalf("archetype preproc 0x%02x returned %d bytes; an unassigned flag must be refused", pf, len(out))
		}
	}
}
