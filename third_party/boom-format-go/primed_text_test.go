//go:build cgo && boom_native

// Flag 0x28 (primed PPMd text) binding tests, driven by the REAL shared vector set
// pact/primed-ppmd-text-vectors/MANIFEST.json (real web files + the hostile frames
// it declares) plus the 0x27/0x29 conformance fixtures through DecodeBody.
// Run: CGO_ENABLED=1 go test -tags boom_native -race -run 'PrimedText|HTTPPpmd' ./...
package boom

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const primedVectorsDir = "../../pact/primed-ppmd-text-vectors"

type primedVector struct {
	Name           string `json:"name"`
	RC             int    `json:"rc"`
	Expected       string `json:"expected"`
	ExpectedSha256 string `json:"expectedSha256"`
	ExpectedLength int    `json:"expectedLength"`
	FrameSha256    string `json:"frameSha256"`
}

func loadPrimedVectors(t *testing.T) []primedVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(primedVectorsDir, "MANIFEST.json"))
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var m struct {
		Vectors []primedVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if len(m.Vectors) < 40 {
		t.Fatalf("manifest lists only %d vectors", len(m.Vectors))
	}
	return m.Vectors
}

func requirePrimedText(t *testing.T) {
	t.Helper()
	// A missing capability on the row that is supposed to prove it is a FAILURE,
	// never a skip.
	if !PrimedTextAvailable() {
		t.Fatalf("libboom_lz ffi %d < %d: flag 0x28 entry points unavailable", NativeVersion(), PrimedTextMinFFIVersion)
	}
}

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// namesPrimedCM reports whether the frame names a primed-CM registry entry.
func namesPrimedCM(t *testing.T, frame []byte) bool {
	ids, err := primedTextFrameDictIDs(frame)
	if err != nil {
		return false
	}
	reg, err := primedTextLoadRegistry()
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	for _, id := range ids {
		for _, e := range reg.Entries {
			if e.ID == id && e.Coder == "cm" {
				return true
			}
		}
	}
	return false
}

func TestPrimedTextManifestVectors(t *testing.T) {
	requirePrimedText(t)
	decoded, refused, cmGap := 0, 0, 0
	for _, v := range loadPrimedVectors(t) {
		frame, err := os.ReadFile(filepath.Join(primedVectorsDir, v.Name+".boom"))
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		if shaHex(frame) != v.FrameSha256 {
			t.Fatalf("%s: frame sha256 does not match the manifest", v.Name)
		}
		out, err := PrimedTextDecodeNative(frame)
		wantRC := v.RC
		// Primed-CM entries cannot be registered before ffi 11600: the library
		// answers -4. Recorded as a KNOWN GAP, asserted exactly - it must flip to
		// a byte-exact decode the moment the export exists.
		if wantRC == 0 && namesPrimedCM(t, frame) && !PrimedTextCMAvailable() {
			wantRC = -4
			cmGap++
		}
		if wantRC == 0 {
			if err != nil {
				t.Errorf("%s: %v", v.Name, err)
				continue
			}
			if len(out) != v.ExpectedLength || shaHex(out) != v.ExpectedSha256 {
				t.Errorf("%s: %d bytes sha %s, want %d bytes sha %s", v.Name, len(out), shaHex(out), v.ExpectedLength, v.ExpectedSha256)
				continue
			}
			if v.Expected != "" {
				want, err := os.ReadFile(filepath.Join("..", "..", v.Expected))
				if err != nil {
					t.Fatalf("%s expected: %v", v.Name, err)
				}
				if !bytes.Equal(out, want) {
					t.Errorf("%s: bytes differ from %s", v.Name, v.Expected)
					continue
				}
			}
			decoded++
			continue
		}
		if err == nil || out != nil {
			t.Errorf("%s: expected refusal rc=%d, got %d bytes", v.Name, wantRC, len(out))
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "flag 0x28") || !strings.Contains(msg, fmt.Sprintf("rc=%d", wantRC)) {
			t.Errorf("%s: refusal not named as flag 0x28 rc=%d: %q", v.Name, wantRC, msg)
			continue
		}
		if wantRC == -4 && !errors.Is(err, ErrPrimedTextUnknownDict) {
			t.Errorf("%s: -4 refusal does not wrap ErrPrimedTextUnknownDict", v.Name)
		}
		refused++
	}
	t.Logf("flag 0x28: %d decoded byte-exact, %d refused with the manifest code, %d primed-CM gap (-4, ffi %d, CM export %v)",
		decoded, refused, cmGap, NativeVersion(), PrimedTextCMAvailable())
	if decoded < 8 {
		t.Fatalf("only %d vectors decoded", decoded)
	}
}

func TestPrimedTextVersionQualified(t *testing.T) {
	requirePrimedText(t)
	good, err := os.ReadFile(filepath.Join(primedVectorsDir, "ppt_css_primed.boom"))
	if err != nil {
		t.Fatal(err)
	}
	v1 := append([]byte(nil), good...)
	v1[4] = 0x01
	if _, err := PrimedTextDecodeNative(v1); err == nil || !strings.Contains(err.Error(), "flag 0x28") {
		t.Fatalf("v1-qualified frame not refused by name: %v", err)
	}
	if _, err := PrimedTextDecodeNative(good[:6]); err == nil || !strings.Contains(err.Error(), "flag 0x28") {
		t.Fatalf("header-only frame: %v", err)
	}
}

// A tampered blob must be refused before it is ever registered.
func TestPrimedTextBlobPinEnforced(t *testing.T) {
	requirePrimedText(t)
	reg, err := primedTextLoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := primedTextDictDir()
	for _, b := range reg.Blobs {
		data, err := os.ReadFile(filepath.Join(src, b.Name+".bin"))
		if err != nil {
			t.Fatalf("blob %s: %v", b.Name, err)
		}
		data[len(data)/2] ^= 0x01
		if err := os.WriteFile(filepath.Join(dir, b.Name+".bin"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BOOM_PRIMED_TEXT_DICT_DIR", dir)
	if _, err := primedTextResolve(1); err == nil || !strings.Contains(err.Error(), "fails its registry pin") {
		t.Fatalf("tampered blob not refused: %v", err)
	}
	if _, err := primedTextResolve(99); !errors.Is(err, ErrPrimedTextUnknownDict) {
		t.Fatalf("unknown id 99: %v", err)
	}
}

func TestPrimedTextConcurrentDecode(t *testing.T) {
	requirePrimedText(t)
	names := []string{"ppt_css_primed", "ppt_js_cold", "ppt_html_lrd"}
	frames := map[string][]byte{}
	want := map[string]string{}
	for _, v := range loadPrimedVectors(t) {
		for _, n := range names {
			if v.Name == n {
				f, _ := os.ReadFile(filepath.Join(primedVectorsDir, n+".boom"))
				frames[n], want[n] = f, v.ExpectedSha256
			}
		}
	}
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 8; i++ {
		for n, f := range frames {
			wg.Add(1)
			go func(n string, f []byte) {
				defer wg.Done()
				out, err := PrimedTextDecodeNative(f)
				if err != nil || shaHex(out) != want[n] {
					// name the CAUSE (refusal text / rc, or wrong bytes) - a bare name hid it (unit-rows #135)
					errs <- fmt.Sprintf("%s: err=%v, %d bytes sha %s (want sha %s)", n, err, len(out), shaHex(out), want[n])
				}
			}(n, f)
		}
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("concurrent decode failed: %s", e)
	}
}

// The HTTP CLIENT dispatcher is a different code path from the CLI; every PPMd
// flag must decode through it to the ORIGINAL bytes, not pass through.
func TestHTTPPpmdFlagsDecodeThroughDispatcher(t *testing.T) {
	requirePrimedText(t)
	cases := []struct {
		frame, expected string
		format          Format
	}{
		{"../../pact/conformance/fixtures/json_ppmd_dict.boom", "../../pact/conformance/fixtures/json_ppmd_dict.expected", FormatJSONPpmdDict},
		{"../../pact/conformance/fixtures/json_ppmd_dict_cold.boom", "../../pact/conformance/fixtures/json_ppmd_dict_cold.expected", FormatJSONPpmdDict},
		{"../../pact/conformance/fixtures/json_struct_ppmd_tokpack.boom", "../../pact/conformance/fixtures/json_struct_ppmd_tokpack.expected", FormatJSONStructPpmd},
		{"../../pact/conformance/fixtures/json_struct_ppmd_dict.boom", "../../pact/conformance/fixtures/json_struct_ppmd_dict.expected", FormatJSONStructPpmd},
		{primedVectorsDir + "/ppt_css_primed.boom", "../../integrations/servers/nginx/benchmark/real-world-content/css_106_bestbuy_com.css", FormatPrimedText},
		{primedVectorsDir + "/ppt_html_all.boom", "../../integrations/servers/nginx/benchmark/real-world-content/html_77_cdnjs_com.html", FormatPrimedText},
	}
	for _, c := range cases {
		body, err := os.ReadFile(c.frame)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(c.expected)
		if err != nil {
			t.Fatal(err)
		}
		d, err := DecodeBody(body)
		if err != nil {
			t.Fatalf("%s: %v", c.frame, err)
		}
		if d.Format != c.format || d.IsValue || !bytes.Equal(d.Bytes, want) {
			t.Fatalf("%s: format %s isValue %v, %d bytes (want %s, %d bytes)", c.frame, d.Format, d.IsValue, len(d.Bytes), c.format, len(want))
		}
	}
	// Hostile frames are refused by the dispatcher too, never passed through.
	for _, n := range []string{primedVectorsDir + "/ppt_bomb_declared_2p40.boom", primedVectorsDir + "/ppt_unknown_dict.boom",
		"../../pact/conformance/fixtures/json_struct_ppmd_bomb_nested.boom"} {
		body, _ := os.ReadFile(n)
		if d, err := DecodeBody(body); err == nil {
			t.Fatalf("%s: dispatcher returned %d bytes for a hostile frame", n, len(d.Bytes))
		}
	}
}

// PrimedTextRegistrySHA256 is the sha256 of the registry bytes this process parsed: an
// encode-once cache keys on it, so it must equal the file's own hash.
func TestPrimedTextRegistrySHA256(t *testing.T) {
	got, err := PrimedTextRegistrySHA256()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(primedTextRegistryPath())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if want := hex.EncodeToString(sum[:]); got != want || len(got) != 64 {
		t.Fatalf("registry sha256 %q, the file hashes to %q", got, want)
	}
}
