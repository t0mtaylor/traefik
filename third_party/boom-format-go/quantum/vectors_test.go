package quantum

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Cross-implementation Quantum strategy-marker vectors.
//
//	pact/quantum-vectors/MANIFEST.json      -- the vector list and its gate
//	pact/quantum-vectors/vectors/<n>.qbin   -- the BARE Quantum payload (byte 0
//	                                           is the marker byte)
//	pact/quantum-vectors/vectors/<n>.expected -- what the reference decoder returns
//
// Every .expected was produced by RUNNING the reference decoder, and the whole
// set was proved to invert through the built libboom_lz before being committed,
// so a divergence here is a divergence in THIS port, not a bad expectation.
//
// Why this test exists: Go does not use the libboom_lz Quantum decoder. It has
// its own port in this package, so relinking against a newer libboom_lz tells
// Go nothing and only a vector run can say whether the two agree. The first run
// of this set found exactly one real divergence - strategy 0x0E embeds a RAW
// prefix dictionary and this port was handing it to zstd.WithDecoderDicts,
// which parses a FRAMED dictionary and refused it with "magic number mismatch".
// That was a silent one-marker interop break: 14 of 15 markers passed, so a
// smaller suite would have called this port correct.
//
// Vectors needing the out-of-band dictionary set are skipped here BY NAME, not
// assumed: the gate is that a vector with "expect": "reject", and a dictionary
// vector with no store configured, must be refused with a NAMED error and must
// never decode and never return empty.
const quantumVectorsRelDir = "../../../pact/quantum-vectors"

type quantumVectorManifest struct {
	Vectors []struct {
		Name               string `json:"name"`
		Marker             string `json:"marker"`
		Payload            string `json:"payload"`
		Expected           string `json:"expected"`
		ExpectedBytes      int    `json:"expectedBytes"`
		NeedsDictionarySet bool   `json:"needsDictionarySet"`
		Expect             string `json:"expect"`
		Covers             string `json:"covers"`
	} `json:"vectors"`
}

// quantumVectorsDir returns the vectors directory, or "" when it is absent (the
// Go plugin is also built from a source snapshot where pact/ does not exist).
func quantumVectorsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(quantumVectorsRelDir)
	if err != nil {
		t.Fatalf("resolve %s: %v", quantumVectorsRelDir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "MANIFEST.json")); err != nil {
		return ""
	}
	return dir
}

func TestQuantumStrategyMarkerVectors(t *testing.T) {
	dir := quantumVectorsDir(t)
	if dir == "" {
		t.Skipf("no quantum vectors at %s (source-snapshot build)", quantumVectorsRelDir)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "MANIFEST.json"))
	if err != nil {
		t.Fatalf("read MANIFEST.json: %v", err)
	}
	var manifest quantumVectorManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse MANIFEST.json: %v", err)
	}
	if len(manifest.Vectors) == 0 {
		t.Fatal("MANIFEST.json declares no vectors")
	}

	decoded, refused := 0, 0
	for _, v := range manifest.Vectors {
		v := v
		t.Run(v.Name, func(t *testing.T) {
			payload, err := os.ReadFile(filepath.Join(dir, "vectors", v.Payload))
			if err != nil {
				t.Fatalf("read payload: %v", err)
			}

			out, derr := Decompress(payload)

			// A vector that needs the out-of-band dictionary set, or that the
			// manifest marks "reject", must fail with a NAMED error. Succeeding
			// is a failure; so is failing with an empty message.
			if v.Expect == "reject" || v.NeedsDictionarySet {
				if derr == nil {
					t.Fatalf("marker %s decoded to %d bytes but must be refused (%s)",
						v.Marker, len(out), v.Covers)
				}
				if derr.Error() == "" {
					t.Fatalf("marker %s refused with an EMPTY error message; the refusal must name a reason", v.Marker)
				}
				t.Logf("marker %s refused by name: %v", v.Marker, derr)
				refused++
				return
			}

			if derr != nil {
				t.Fatalf("marker %s must decode (%s) but failed: %v", v.Marker, v.Covers, derr)
			}
			want, err := os.ReadFile(filepath.Join(dir, "vectors", v.Expected))
			if err != nil {
				t.Fatalf("read expected: %v", err)
			}
			if len(want) != v.ExpectedBytes {
				t.Fatalf("manifest says %s is %d bytes, the file is %d - the manifest and the fixture disagree",
					v.Expected, v.ExpectedBytes, len(want))
			}
			if !bytes.Equal(out, want) {
				t.Fatalf("marker %s decoded %d bytes, expected %d - NOT byte-exact (%s)",
					v.Marker, len(out), len(want), v.Covers)
			}
			t.Logf("marker %s byte-exact at %d bytes", v.Marker, len(out))
			decoded++
		})
	}

	if decoded == 0 {
		t.Fatal("no vector decoded; this suite cannot have passed by proving nothing")
	}
	t.Logf("%d byte-exact, %d refused by name, %d vectors total", decoded, refused, len(manifest.Vectors))
}

// Pins the mechanism behind the 0x0E divergence directly, so a future
// refactor cannot reunify the two dictionary paths without a red test.
// A framed ZSTD dictionary and raw prefix content are NOT interchangeable.
func TestEmbeddedPatternDictIsRawNotFramed(t *testing.T) {
	dir := quantumVectorsDir(t)
	if dir == "" {
		t.Skipf("no quantum vectors at %s (source-snapshot build)", quantumVectorsRelDir)
	}
	payload, err := os.ReadFile(filepath.Join(dir, "vectors", "me1.qbin"))
	if err != nil {
		t.Fatalf("read me1.qbin: %v", err)
	}
	header, err := ParseHeader(payload)
	if err != nil {
		t.Fatalf("ParseHeader: %v", err)
	}
	if header.Strategy != StrategyPatternDict {
		t.Fatalf("me1 is strategy 0x%02x, expected 0x%02x", header.Strategy, StrategyPatternDict)
	}
	if len(header.EmbeddedDict) == 0 {
		t.Fatal("me1 carries no embedded dictionary; the vector or ParseHeader changed")
	}

	// The framed-dictionary magic 0xEC30A437, little-endian on the wire.
	framed := []byte{0x37, 0xA4, 0x30, 0xEC}
	if bytes.HasPrefix(header.EmbeddedDict, framed) {
		t.Fatal("the embedded dictionary is FRAMED; zstdDecompressWithRawDict is then the wrong " +
			"call and the raw/framed split in zstdDecompress needs revisiting, not deleting")
	}

	// And the raw path is the one that actually inverts it.
	if _, err := zstdDecompressWithDict(payload[header.DataOffset:], header.EmbeddedDict); err == nil {
		t.Fatal("the FRAMED decoder accepted raw dictionary content; this test's premise no longer holds")
	}
	out, err := zstdDecompressWithRawDict(payload[header.DataOffset:], header.EmbeddedDict)
	if err != nil {
		t.Fatalf("raw-prefix decode failed: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("raw-prefix decode returned nothing")
	}
}
