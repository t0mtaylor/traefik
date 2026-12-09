//go:build cgo && boom_native

// Flag 0x1B ENCODE through libboom_lz (PpmdTextEncodeBoundedNative), on REAL web text.
//
//   - every frame is BYTE-IDENTICAL to the JS reference ppmdTextEncodeBytes (src/text-ppmd.ts,
//     var.H order 32) run with the SAME memCode the fleet policy picked (boom_ppmd_memcode_for).
//     The memCode is in the frame (params byte, offset 7): measured 2026-11-17, the policy's
//     memCode 0 and the JS default memCode 2 give frames that differ in exactly that one byte and
//     share an identical coded stream - so "identical to the former memCode 2" holds for the
//     STREAM, not the frame;
//   - every frame decodes byte-exact through PpmdTextDecodeNative;
//   - a maxStream no frame can meet is DECLINED through the abort-early ceiling, never an error.
//
// Needs node and dist/index.js (npm run build). Their absence FAILS: a skipped identity check is
// a green-while-untested suite.
package boom

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func ppmdJSReference(t *testing.T, path string, memCode int) []byte {
	t.Helper()
	node := os.Getenv("BOOM_NODE")
	if node == "" {
		var err error
		if node, err = exec.LookPath("node"); err != nil {
			t.Fatalf("node is required for the JS identity check (set BOOM_NODE): %v", err)
		}
	}
	dist, _ := filepath.Abs(filepath.Join("..", "..", "dist", "index.js"))
	if _, err := os.Stat(dist); err != nil {
		t.Fatalf("JS reference %s: %v (npm run build)", dist, err)
	}
	abs, _ := filepath.Abs(path)
	script := `import(process.argv[1]).then(B => { const fs = require("fs");
process.stdout.write(Buffer.from(B.ppmdTextEncodeBytes(new Uint8Array(fs.readFileSync(process.argv[2])),
  { memCode: Number(process.argv[3]) }))); })`
	cmd := exec.Command(node, "-e", script, dist, abs, strconv.Itoa(memCode))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("JS reference encode of %s: %v: %s", filepath.Base(path), err, stderr.String())
	}
	return out
}

func TestPpmdTextEncodeMatchesJS(t *testing.T) {
	if v := NativeVersion(); v < PpmdTextEncodeMinFFIVersion {
		t.Fatalf("needs libboom_lz ffi >= %d (have %d)", PpmdTextEncodeMinFFIVersion, v)
	}
	// the 0x1B server band: >= 10 KB text (it competes with 0x28 there), up to the 256 KiB inline cap
	files := pptRealFiles(t, 2, 10*1024, 256*1024)
	for _, f := range files {
		body, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := PpmdTextEncodeBoundedNative(body, len(body))
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(f.path), err)
		}
		if ref := ppmdJSReference(t, f.path, ppmdMemCodeFor(len(body))); !bytes.Equal(frame, ref) {
			t.Fatalf("%s: Go 0x1B frame (%d B) differs from the JS reference (%d B)", filepath.Base(f.path), len(frame), len(ref))
		}
		back, err := PpmdTextDecodeNative(frame)
		if err != nil || !bytes.Equal(back, body) {
			t.Fatalf("%s: round-trip failed: %v", filepath.Base(f.path), err)
		}
		t.Logf("%s %d B -> 0x1B %d B, identical to JS", filepath.Base(f.path), len(body), len(frame))
	}
}

func TestPpmdTextEncodeAbortEarlyDeclines(t *testing.T) {
	f := pptRealFiles(t, 1, 10*1024, 256*1024)[0]
	body, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PpmdTextEncodeBoundedNative(body, 16); !errors.Is(err, ErrPpmdTextDeclined) {
		t.Fatalf("a 16 B ceiling no real frame can meet must DECLINE (abort early); got %v", err)
	}
}
