//go:build cgo && boom_native

// Flag 0x28 ENCODE through libboom_lz (primed_text_native.go), on REAL web text.
//
//   - modes 0 (batch) and 1 (interactive) are BYTE-IDENTICAL to plugins/native/boom-ppt-encode,
//     the native reference CLI that scripts/check-ppt-encode-identity.mjs proves identical to the
//     JS encoder. This is what catches a registration without the registry's minLen: the encoder
//     would then emit different frames (TestPrimedTextEncodeMatchesNativeCLI);
//   - mode 2 (per-request) is identical to mode 1 below the prune threshold, and every frame of
//     every mode decodes byte-exact through PrimedTextDecodeNative;
//   - each FFI version gate refuses by name on an older library;
//   - warm / release run on a runtime.LockOSThread'd goroutine, as a server encode lane does.
package boom

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

const pptRealDir = "../../integrations/servers/nginx/benchmark/real-world-content"

// pptRequestPruneMinBytes is the routing table's per-request prune threshold
// (BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES): below it mode 2 == mode 1.
const pptRequestPruneMinBytes = 10240

type pptFile struct {
	path string
	ct   PrimedTextType
	name string // css | js | html
}

// pptRealFiles picks, deterministically, per type: the first `per` real files (sorted by name)
// of size within [lo, hi). combined_* are concatenations, skipped as everywhere else.
func pptRealFiles(t *testing.T, per int, lo, hi int64) []pptFile {
	t.Helper()
	ents, err := os.ReadDir(pptRealDir)
	if err != nil {
		t.Fatalf("real web text corpus %s: %v", pptRealDir, err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	types := []struct {
		prefix, name string
		ct           PrimedTextType
	}{{"css_", "css", PrimedTextCSS}, {"js_", "js", PrimedTextJS}, {"html_", "html", PrimedTextHTML}}
	var out []pptFile
	for _, ty := range types {
		n := 0
		for _, nm := range names {
			if n >= per || !strings.HasPrefix(nm, ty.prefix) || strings.HasPrefix(nm, "combined_") {
				continue
			}
			fi, err := os.Stat(filepath.Join(pptRealDir, nm))
			if err != nil || fi.Size() < lo || fi.Size() >= hi {
				continue
			}
			out = append(out, pptFile{filepath.Join(pptRealDir, nm), ty.ct, ty.name})
			n++
		}
		if n < per {
			t.Fatalf("only %d real %s files in [%d, %d) B under %s (need %d)", n, ty.name, lo, hi, pptRealDir, per)
		}
	}
	return out
}

func pptRegister(t *testing.T) {
	t.Helper()
	if v := NativeVersion(); v < PrimedTextRequestModeMinFFIVersion {
		t.Fatalf("this test needs libboom_lz ffi >= %d (have %d): rebuild plugins/native", PrimedTextRequestModeMinFFIVersion, v)
	}
	if err := PrimedTextRegisterForEncode(PrimedTextAllTypes); err != nil {
		t.Fatalf("PrimedTextRegisterForEncode: %v", err)
	}
}

func TestPrimedTextEncodeMatchesNativeCLI(t *testing.T) {
	pptRegister(t)
	// BOOM_PPT_ENCODE_CLI: the CLI built for THIS platform (the unit row sets the Linux build from ensure_native);
	// plugins/native/boom-ppt-encode is the HOST build and cannot run in a Linux container on a macOS host.
	cli := os.Getenv("BOOM_PPT_ENCODE_CLI")
	if cli == "" {
		cli = filepath.Join("..", "native", "boom-ppt-encode")
	}
	if _, err := os.Stat(cli); err != nil {
		t.Fatalf("native reference CLI %s: %v (build: cd plugins/native && make)", cli, err)
	}
	modes := []struct {
		mode PrimedTextMode
		arg  string
	}{{PrimedTextModeInteractive, "interactive"}, {PrimedTextModeBatch, "batch"}}
	// XML is where the registry's minLen lives (all six minLen entries, ids 9-14, are the feed
	// dictionaries), so the real RSS fixtures are what make this test SEE a registration without
	// minLen: 599 / 4,146 / 4,358 B are below several of those entries' minLen (1,416 .. 6,171).
	files := pptRealFiles(t, 2, 2048, 24*1024)
	for _, nm := range []string{"minimal-podcast.xml", "unicode-podcast.xml", "full-podcast.xml", "extended-rss.xml"} {
		files = append(files, pptFile{filepath.Join("..", "..", "pact", "fixtures", "boomcast", nm), PrimedTextXML, "xml"})
	}
	checked := 0
	for _, f := range files {
		body, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range modes {
			goFrame, err := PrimedTextEncodeNative(body, f.ct, m.mode)
			if err != nil {
				t.Fatalf("%s %s: Go encode: %v", filepath.Base(f.path), m.arg, err)
			}
			cmd := exec.Command(cli, f.path, f.name, m.arg)
			dictDir, _ := filepath.Abs(primedTextDictDir()) // the SAME verified blobs the Go side registered
			// The library next to the CLI: ../native for the host build, the per-arch build dir for BOOM_PPT_ENCODE_CLI. A
			// fixed ../native made the Linux CLI load a STALE libboom_lz.so left there ("symbol not found", unit-rows #135).
			libDir := filepath.Dir(cli)
			cmd.Env = append(os.Environ(), "DYLD_LIBRARY_PATH="+libDir,
				"LD_LIBRARY_PATH="+libDir, "BOOM_PRIMED_TEXT_DICT_DIR="+dictDir)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			ref, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s %s: reference CLI: %v: %s", filepath.Base(f.path), m.arg, err, stderr.String())
			}
			if !bytes.Equal(goFrame, ref) {
				t.Fatalf("%s %s: Go frame (%d B) differs from the native reference (%d B) - a registration "+
					"without the registry's minLen produces exactly this", filepath.Base(f.path), m.arg, len(goFrame), len(ref))
			}
			back, err := PrimedTextDecodeNative(goFrame)
			if err != nil || !bytes.Equal(back, body) {
				t.Fatalf("%s %s: round-trip failed: %v", filepath.Base(f.path), m.arg, err)
			}
			checked++
		}
	}
	t.Logf("%d (file, mode) frames byte-identical to boom-ppt-encode and round-tripped", checked)
}

func TestPrimedTextRequestMode(t *testing.T) {
	pptRegister(t)
	small := pptRealFiles(t, 1, 2048, pptRequestPruneMinBytes)
	large := pptRealFiles(t, 1, pptRequestPruneMinBytes, 200*1024)
	for _, f := range append(small, large...) {
		body, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		req, err := PrimedTextEncodeNative(body, f.ct, PrimedTextModeRequest)
		if err != nil {
			t.Fatalf("%s mode 2: %v", filepath.Base(f.path), err)
		}
		back, err := PrimedTextDecodeNative(req)
		if err != nil || !bytes.Equal(back, body) {
			t.Fatalf("%s mode 2: round-trip failed: %v", filepath.Base(f.path), err)
		}
		if len(body) < pptRequestPruneMinBytes {
			inter, err := PrimedTextEncodeNative(body, f.ct, PrimedTextModeInteractive)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(req, inter) {
				t.Fatalf("%s (%d B, below the prune threshold): mode 2 must equal mode 1", filepath.Base(f.path), len(body))
			}
		}
		t.Logf("%s %d B -> mode 2 %d B", filepath.Base(f.path), len(body), len(req))
	}
}

func TestPrimedTextEncodeLaneWarmRelease(t *testing.T) {
	pptRegister(t)
	if _, err := PrimedTextPrime(PrimedTextAllTypes); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if _, err := PrimedTextPrefault(PrimedTextAllTypes); err != nil {
		t.Fatalf("prefault: %v", err)
	}
	f := pptRealFiles(t, 1, pptRequestPruneMinBytes, 200*1024)[0]
	body, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		warmed   int
		released int64
		err      error
	}
	done := make(chan result)
	go func() { // one encode lane: pinned to its OS thread, as a server's lane must be
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var r result
		if r.warmed, r.err = PrimedTextWarmThread(uint32(f.ct)); r.err != nil {
			done <- r
			return
		}
		if _, r.err = PrimedTextEncodeNative(body, f.ct, PrimedTextModeRequest); r.err != nil {
			done <- r
			return
		}
		r.released, r.err = PrimedTextReleaseThread()
		done <- r
	}()
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.warmed <= 0 || r.released <= 0 {
		t.Fatalf("lane: warmed %d entries, released %d bytes (both must be > 0)", r.warmed, r.released)
	}
	t.Logf("lane warmed %d entries, released %d bytes after a %d B encode", r.warmed, r.released, len(body))
}

func TestPrimedTextFFIGatesNameTheVersion(t *testing.T) {
	gates := map[string]int{
		"prime": PrimedTextPrimeMinFFIVersion, "register_dict_ex": PrimedTextRegisterExMinFFIVersion,
		"warm/release": PrimedTextThreadMinFFIVersion, "mode 2": PrimedTextRequestModeMinFFIVersion,
		"prefault": PrimedTextPrefaultMinFFIVersion,
	}
	want := map[string]int{"prime": 12100, "register_dict_ex": 12200, "warm/release": 12400, "mode 2": 12500, "prefault": 12600}
	for k, v := range gates {
		if v != want[k] {
			t.Fatalf("%s gate is %d, libboom_lz exports it since %d", k, v, want[k])
		}
	}
	// An older library: every gate must refuse BY NAME, never call into a missing symbol.
	err := primedTextNeed(NativeVersion()+1, "encode (mode 2)")
	if err == nil || !strings.Contains(err.Error(), "needs libboom_lz ffi >=") || !strings.Contains(err.Error(), "encode (mode 2)") {
		t.Fatalf("an older library must be refused by name; got %v", err)
	}
	if _, err := PrimedTextEncodeNative([]byte("x"), PrimedTextType(3), PrimedTextModeInteractive); err == nil {
		t.Fatal("content type 3 is not a 0x28 type and must be refused")
	}
}
