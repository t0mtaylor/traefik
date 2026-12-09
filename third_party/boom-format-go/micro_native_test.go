//go:build cgo && boom_native

// BOOM Micro conformance for the CGO binding.
//
// The gate is BYTE IDENTITY WITH THE JAVASCRIPT REFERENCE, not round-trip
// success: a codec that round-trips against itself and nothing else is a
// private format. Three suites, all on real data:
//
//	TestMicroCorpusByteIdentity  156 real API payloads (benchmarks/micro-json/corpus),
//	                             sha256(encode(input)) == the reference's sha256
//	TestMicroDerivedVectors      54 grammar vectors (pact/micro-vectors/derived-vectors.json)
//	                             reaching nine defect classes the corpus CANNOT reach
//	TestMicroManifestVectors     5 decode-bound vectors (pact/micro-vectors/MANIFEST.json)
//	                             including the hostile frames that must fail BY NAME
package boom

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const microRepoRoot = "../.."

func microSkipIfUnavailable(t *testing.T) {
	t.Helper()
	if !MicroAvailable() {
		t.Skipf("libboom_lz boom_micro_* exports unavailable (boom_ffi_version() = %d, need >= %d)",
			NativeVersion(), MicroMinFFIVersion)
	}
}

func microReadJSON(t *testing.T, rel string, v interface{}) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(microRepoRoot, rel))
	if err != nil {
		t.Fatalf("cannot read %s: %v", rel, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("cannot parse %s: %v", rel, err)
	}
}

// TestMicroCorpusByteIdentity encodes all 156 real corpus payloads and compares
// the sha256 of every frame against the JavaScript reference's, then decodes
// each frame back to the original bytes.
//
// Decoding our own output is decoding the REFERENCE's output here, and only
// here: the sha256 comparison one line earlier proves the two frames are the
// same bytes. (The 54 derived vectors additionally decode frames carried
// verbatim from the reference, so neither direction rests on that argument
// alone.)
func TestMicroCorpusByteIdentity(t *testing.T) {
	microSkipIfUnavailable(t)

	var goldens struct {
		Corpus string `json:"corpus"`
		Files  map[string]struct {
			InputBytes   int    `json:"inputBytes"`
			InputSha256  string `json:"inputSha256"`
			EncodeBytes  int    `json:"encodeBytes"`
			Header       string `json:"header"`
			EncodeSha256 string `json:"encodeSha256"`
		} `json:"files"`
	}
	microReadJSON(t, "pact/micro-vectors/corpus-goldens.json", &goldens)
	if len(goldens.Files) == 0 {
		t.Fatal("corpus-goldens.json carries no files")
	}

	var mismatches, roundTripFailures int
	for name, want := range goldens.Files {
		input, err := os.ReadFile(filepath.Join(microRepoRoot, goldens.Corpus, name))
		if err != nil {
			t.Fatalf("cannot read corpus file %s: %v", name, err)
		}
		if got := hex.EncodeToString(sha256Sum(input)); got != want.InputSha256 {
			t.Fatalf("%s: corpus file changed under the goldens (sha256 %s, expected %s)",
				name, got, want.InputSha256)
		}

		frame, err := MicroEncodeNative(input)
		if err != nil {
			t.Errorf("%s: encode failed: %v", name, err)
			mismatches++
			continue
		}
		got := hex.EncodeToString(sha256Sum(frame))
		if got != want.EncodeSha256 {
			mismatches++
			if mismatches <= 5 {
				t.Errorf("%s: NOT byte-identical to the reference: %d bytes sha256 %s, "+
					"reference %d bytes sha256 %s (first differing offset unknown - sizes %d vs %d)",
					name, len(frame), got, want.EncodeBytes, want.EncodeSha256,
					len(frame), want.EncodeBytes)
			}
			continue
		}

		decoded, err := MicroDecodeNative(frame)
		if err != nil {
			roundTripFailures++
			t.Errorf("%s: decode of a byte-identical frame failed: %v", name, err)
			continue
		}
		if !bytes.Equal(decoded, input) {
			roundTripFailures++
			t.Errorf("%s: decode returned %d bytes, expected %d", name, len(decoded), len(input))
		}
	}
	if mismatches > 0 || roundTripFailures > 0 {
		t.Fatalf("BOOM Micro corpus: %d/%d frames not byte-identical, %d round-trip failures",
			mismatches, len(goldens.Files), roundTripFailures)
	}
	t.Logf("BOOM Micro: %d/%d corpus files byte-identical to the JavaScript reference, "+
		"%d/%d round-tripped", len(goldens.Files), len(goldens.Files), len(goldens.Files), len(goldens.Files))
}

// TestMicroDerivedVectors runs the 54 encode-bound grammar vectors. They exist
// because the 156-file corpus cannot reach nine defect classes - strict-JSON
// grammar, condition-4-vs-framed-total, the empty-key truthiness guard, both
// eviction policies, the 255-length escape, unsafe-integer rejection,
// COMPACT-first and strip-one-newline - so a port can be 156/156 and wrong.
// Both directions are the gate: encode(input) == frame AND decode(frame) == input.
func TestMicroDerivedVectors(t *testing.T) {
	microSkipIfUnavailable(t)

	var derived struct {
		Count   int `json:"count"`
		Vectors []struct {
			Name        string `json:"name"`
			Covers      string `json:"covers"`
			Header      string `json:"header"`
			InputBase64 string `json:"inputBase64"`
			FrameBase64 string `json:"frameBase64"`
		} `json:"vectors"`
	}
	microReadJSON(t, "pact/micro-vectors/derived-vectors.json", &derived)
	if len(derived.Vectors) != derived.Count || derived.Count == 0 {
		t.Fatalf("derived-vectors.json declares %d vectors, carries %d", derived.Count, len(derived.Vectors))
	}

	covered := map[string]int{}
	for _, v := range derived.Vectors {
		input, err := base64.StdEncoding.DecodeString(v.InputBase64)
		if err != nil {
			t.Fatalf("%s: bad inputBase64: %v", v.Name, err)
		}
		wantFrame, err := base64.StdEncoding.DecodeString(v.FrameBase64)
		if err != nil {
			t.Fatalf("%s: bad frameBase64: %v", v.Name, err)
		}
		covered[v.Covers]++

		gotFrame, err := MicroEncodeNative(input)
		if err != nil {
			t.Errorf("%s (%s): encode failed: %v", v.Name, v.Covers, err)
			continue
		}
		if !bytes.Equal(gotFrame, wantFrame) {
			t.Errorf("%s (%s): encode NOT byte-identical: got %d bytes, want %d, first diff at %d",
				v.Name, v.Covers, len(gotFrame), len(wantFrame), firstDiff(gotFrame, wantFrame))
			continue
		}
		// Decode the frame the REFERENCE produced, not the one we just made.
		gotInput, err := MicroDecodeNative(wantFrame)
		if err != nil {
			t.Errorf("%s (%s): decode of the reference frame failed: %v", v.Name, v.Covers, err)
			continue
		}
		if !bytes.Equal(gotInput, input) {
			t.Errorf("%s (%s): decode returned %d bytes, want %d (first diff at %d)",
				v.Name, v.Covers, len(gotInput), len(input), firstDiff(gotInput, input))
		}
	}
	t.Logf("BOOM Micro derived vectors: %d vectors over %d coverage classes, both directions",
		len(derived.Vectors), len(covered))
}

// TestMicroManifestVectors runs the 5 decode-bound vectors. Four are hostile
// frames that MUST fail - and fail attributably, BY THE NAME MANIFEST.json
// asks for.
//
// Against libboom_lz >= 1.7.0 all four are *MicroLimitError: the two
// header-expressible conditions from micro.go's pre-validation, and the two
// work-budget frames from the library's rc=-3. Against 10600 the work-budget
// pair can only be the *MicroIntegrityError superclass, because that build
// folds every failure into -1 - so the expectation follows MicroNamesLimits()
// rather than being hard-coded, and a run against either library is honest.
func TestMicroManifestVectors(t *testing.T) {
	microSkipIfUnavailable(t)

	var manifest struct {
		Vectors []struct {
			Name   string `json:"name"`
			Expect string `json:"expect"`
			Covers string `json:"covers"`
		} `json:"vectors"`
	}
	microReadJSON(t, "pact/micro-vectors/MANIFEST.json", &manifest)
	if len(manifest.Vectors) == 0 {
		t.Fatal("MANIFEST.json carries no vectors")
	}

	// Every MicroLimitError condition the binding can name against the library
	// it is actually linked to. The header-expressible pair is named on any
	// version (micro.go validates it before the call); the work-budget pair
	// needs rc=-3, i.e. boom_ffi_version() >= MicroLimitNamingFFIVersion.
	namesLimit := map[string]bool{
		"length_over_cap.micro":     true,
		"length_eight_groups.micro": true,
	}
	if MicroNamesLimits() {
		namesLimit["work_budget_truncated.micro"] = true
		namesLimit["work_budget_lying_length.micro"] = true
	} else {
		t.Logf("libboom_lz boom_ffi_version() = %d < %d: the work-budget vectors can only be "+
			"classified as the *MicroIntegrityError superclass on this library",
			NativeVersion(), MicroLimitNamingFFIVersion)
	}

	for _, v := range manifest.Vectors {
		frame, err := os.ReadFile(filepath.Join(microRepoRoot, "pact/micro-vectors", v.Name))
		if err != nil {
			t.Fatalf("cannot read vector %s: %v", v.Name, err)
		}

		switch v.Expect {
		case "decode":
			expected, err := os.ReadFile(filepath.Join(microRepoRoot, "pact/micro-vectors",
				v.Name[:len(v.Name)-len(".micro")]+".expected"))
			if err != nil {
				t.Fatalf("cannot read %s expectation: %v", v.Name, err)
			}
			got, err := MicroDecodeNative(frame)
			if err != nil {
				t.Errorf("%s (%s): expected a decode, got error: %v", v.Name, v.Covers, err)
				continue
			}
			if !bytes.Equal(got, expected) {
				t.Errorf("%s: decoded %d bytes, expected %d (first diff at %d)",
					v.Name, len(got), len(expected), firstDiff(got, expected))
			}

		case "MicroLimitError":
			got, err := MicroDecodeNative(frame)
			if err == nil {
				t.Errorf("%s (%s): expected MicroLimitError, got %d decoded bytes - a VALUE is the "+
					"one outcome that is never acceptable here", v.Name, v.Covers, len(got))
				continue
			}
			if got != nil {
				t.Errorf("%s: returned %d bytes alongside an error; a failed decode must return nothing",
					v.Name, len(got))
			}
			// Every one of these is at least an integrity failure, by name.
			if !errors.Is(err, ErrMicroIntegrity) {
				t.Errorf("%s (%s): error %T (%v) is not classified as an integrity failure",
					v.Name, v.Covers, err, err)
				continue
			}
			if namesLimit[v.Name] {
				var limit *MicroLimitError
				if !errors.As(err, &limit) {
					t.Errorf("%s (%s): expected *MicroLimitError BY NAME, got %T: %v",
						v.Name, v.Covers, err, err)
					continue
				}
				t.Logf("%s: *MicroLimitError - %v", v.Name, err)
			} else {
				var integrity *MicroIntegrityError
				if !errors.As(err, &integrity) {
					t.Errorf("%s (%s): expected *MicroIntegrityError, got %T: %v",
						v.Name, v.Covers, err, err)
					continue
				}
				t.Logf("%s: *MicroIntegrityError (work budget, unnameable on libboom_lz %d) - %v",
					v.Name, NativeVersion(), err)
			}

		default:
			t.Fatalf("%s: unknown expectation %q", v.Name, v.Expect)
		}
	}
}

// TestMicroDamagedFrameIsNotALimit is the other half of the rc=-3 contract, and
// the reason -3 is worth having at all: a limit must be named, AND a frame that
// is merely damaged must NOT be promoted to one. A binding that mapped every
// failure to MicroLimitError would satisfy the MANIFEST vectors and still be
// wrong, so both directions are asserted here exactly as test_ffi.c asserts
// them at the ABI.
func TestMicroDamagedFrameIsNotALimit(t *testing.T) {
	microSkipIfUnavailable(t)

	intact, err := os.ReadFile(filepath.Join(microRepoRoot, "pact/micro-vectors/intact.micro"))
	if err != nil {
		t.Fatalf("cannot read intact.micro: %v", err)
	}
	if _, err := MicroDecodeNative(intact); err != nil {
		t.Fatalf("the control vector must decode: %v", err)
	}

	cases := []struct {
		name  string
		frame []byte
	}{
		// A flipped byte in the coded body: the length and varint are intact,
		// so nothing about this is a declared limit - it is a checksum failure.
		{"bit-flipped body", func() []byte {
			f := append([]byte(nil), intact...)
			f[len(f)/2] ^= 0xFF
			return f
		}()},
		// Truncated well past the header: the declared length is still legal.
		{"truncated to 28 of 121 bytes", append([]byte(nil), intact[:28]...)},
	}

	for _, c := range cases {
		out, err := MicroDecodeNative(c.frame)
		if err == nil {
			t.Errorf("%s: decoded to %d bytes; a damaged frame must never return a value",
				c.name, len(out))
			continue
		}
		if out != nil {
			t.Errorf("%s: returned %d bytes alongside an error", c.name, len(out))
		}
		var integrity *MicroIntegrityError
		if !errors.As(err, &integrity) {
			t.Errorf("%s: expected *MicroIntegrityError, got %T: %v", c.name, err, err)
			continue
		}
		var limit *MicroLimitError
		if errors.As(err, &limit) {
			t.Errorf("%s: reported as *MicroLimitError; damage is not a declared limit "+
				"and must not be promoted to one: %v", c.name, err)
		}
	}
}

// TestMicroFutureVersionRejected pins the version-qualification rule: 0xB2 is a
// FUTURE version, not a v1 payload, and must be reported as "not this format"
// rather than decoded. Matching on (byte & 0xF0) is what this test forbids.
func TestMicroFutureVersionRejected(t *testing.T) {
	microSkipIfUnavailable(t)

	src, err := os.ReadFile(filepath.Join(microRepoRoot, "pact/micro-vectors/intact.micro"))
	if err != nil {
		t.Fatalf("cannot read intact.micro: %v", err)
	}
	// 0xB2 is now a REAL version (v2 infix-LZ); the remaining bytes are the
	// reserved/future headers this build must still report as "not this format".
	for _, b := range []byte{0xB0, 0xB3, 0xB7, 0xB8, 0xBA, 0xBF} {
		forged := append([]byte(nil), src...)
		forged[0] = b
		out, err := MicroDecodeNative(forged)
		if err == nil {
			t.Errorf("header byte 0x%02x decoded to %d bytes; a non-v1 header must be rejected",
				b, len(out))
			continue
		}
		var fe *MicroFormatError
		if !errors.As(err, &fe) {
			t.Errorf("header byte 0x%02x: expected *MicroFormatError, got %T: %v", b, err, err)
		}
	}
}

// TestMicroStoredFrameRoundTrip covers the 0xB9 stored form on real bytes the
// codec cannot model - the encoder's fallback, which must still frame and
// verify like any other payload.
func TestMicroStoredFrameRoundTrip(t *testing.T) {
	microSkipIfUnavailable(t)

	// A real corpus file's bytes, deliberately handed over as non-JSON.
	input, err := os.ReadFile(filepath.Join(microRepoRoot,
		"benchmarks/micro-json/corpus/doh_amazon.com_A.json"))
	if err != nil {
		t.Fatalf("cannot read corpus file: %v", err)
	}
	notJSON := append([]byte("this is not JSON: "), input...)

	frame, err := MicroEncodeNative(notJSON)
	if err != nil {
		t.Fatalf("encode of non-JSON failed: %v", err)
	}
	if frame[0] != MicroHeaderStored {
		t.Fatalf("non-JSON should take the stored form 0x%02x, got header 0x%02x",
			MicroHeaderStored, frame[0])
	}
	if len(frame) > len(notJSON)+9 {
		t.Errorf("stored frame is %d bytes for a %d-byte input; the ceiling is input+9",
			len(frame), len(notJSON))
	}
	got, err := MicroDecodeNative(frame)
	if err != nil {
		t.Fatalf("decode of the stored frame failed: %v", err)
	}
	if !bytes.Equal(got, notJSON) {
		t.Errorf("stored round-trip returned %d bytes, expected %d", len(got), len(notJSON))
	}
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func firstDiff(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return n
	}
	return -1
}
