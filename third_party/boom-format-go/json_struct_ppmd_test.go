//go:build cgo && boom_native

// Flag 0x29 (structural PPMd) binding tests against the REAL conformance
// fixtures. Run: CGO_ENABLED=1 go test -tags boom_native -race -run StructPpmd ./...
package boom

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const structPpmdFixtures = "../../pact/conformance/fixtures"

func structPpmdRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(structPpmdFixtures, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return b
}

func requireStructPpmd(t *testing.T) {
	t.Helper()
	// A missing capability on a row that is supposed to prove it is a FAILURE,
	// not a skip (CLAUDE.md: assumeTrue is a green-while-broken generator).
	if !JSONStructPpmdAvailable() {
		t.Fatalf("libboom_lz ffi %d < %d: flag 0x29 entry points unavailable", NativeVersion(), JsonStructPpmdMinFFIVersion)
	}
}

// tokpack* exercise transform bit 0x08 (ffi >= 11300), tokref* bit 0x10 (ffi >= 11500).
var structPpmdGood = []string{"json_struct_ppmd", "json_struct_ppmd_dict", "json_struct_ppmd_dedup",
	"json_struct_ppmd_tokpack", "json_struct_ppmd_tokpack_doh", "json_struct_ppmd_tokref", "json_struct_ppmd_tokref_lit"}

func TestStructPpmdFixturesByteExact(t *testing.T) {
	requireStructPpmd(t)
	if NativeVersion() < 11500 {
		t.Fatalf("libboom_lz ffi %d < 11500: the TOKPACK (0x08) / TOKREF (0x10) fixtures need it", NativeVersion())
	}
	for _, n := range structPpmdGood {
		frame := structPpmdRead(t, n+".boom")
		want := structPpmdRead(t, n+".expected")
		if !IsJSONStructPpmdFrame(frame) {
			t.Fatalf("%s: header check rejected a real (2,0x29) frame", n)
		}
		got, err := JSONStructPpmdDecodeNative(frame)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: %d bytes, want %d (byte mismatch)", n, len(got), len(want))
		}
	}
}

func TestStructPpmdBombsRefusedByName(t *testing.T) {
	requireStructPpmd(t)
	for _, n := range []string{"json_struct_ppmd_bomb_len", "json_struct_ppmd_bomb_nested", "json_struct_ppmd_bomb_flat",
		"json_struct_ppmd_bomb_tokpack", "json_struct_ppmd_bomb_tokref_copy", "json_struct_ppmd_bomb_tokref_run"} {
		out, err := JSONStructPpmdDecodeNative(structPpmdRead(t, n+".boom"))
		if err == nil || out != nil {
			t.Fatalf("%s: expected a refusal, got %d bytes err=%v", n, len(out), err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "flag 0x29") || !strings.Contains(msg, "rc=-3") {
			t.Fatalf("%s: refusal not named as a flag 0x29 amplification bomb: %q", n, msg)
		}
	}
}

func TestStructPpmdRefusesOtherFlags(t *testing.T) {
	requireStructPpmd(t)
	frame := structPpmdRead(t, "json_ppmd_dict.boom") // a real (2,0x27) frame
	if IsJSONStructPpmdFrame(frame) {
		t.Fatal("a 0x27 frame passed the 0x29 header check")
	}
	_, err := JSONStructPpmdDecodeNative(frame)
	if err == nil || !strings.Contains(err.Error(), "flag 0x29") {
		t.Fatalf("0x27 frame not refused by name: %v", err)
	}
	// Version-qualified: a v1 header with byte 5 = 0x29 is not this format.
	good := structPpmdRead(t, "json_struct_ppmd.boom")
	v1 := append([]byte(nil), good...)
	v1[4] = 0x01
	if _, err := JSONStructPpmdDecodeNative(v1); err == nil || !strings.Contains(err.Error(), "flag 0x29") {
		t.Fatalf("v1-qualified frame not refused by name: %v", err)
	}
	// A corrupted payload byte must be a named error (CRC or data), never output.
	// A MID-payload byte: the last 4 bytes are range-coder flush bytes that do
	// not influence the decoded output (flipping them still yields the CRC-valid
	// original, measured 2026-11-14), so they cannot prove anything here.
	bad := append([]byte(nil), good...)
	bad[len(bad)/2] ^= 0xFF
	if out, err := JSONStructPpmdDecodeNative(bad); err == nil || out != nil || !strings.Contains(err.Error(), "flag 0x29") {
		t.Fatalf("corrupt frame: out=%d err=%v", len(out), err)
	}
	// Truncated to the bare header.
	if _, err := JSONStructPpmdDecodeNative(good[:6]); err == nil || !strings.Contains(err.Error(), "flag 0x29") {
		t.Fatalf("header-only frame: %v", err)
	}
}

// TestStructPpmdConcurrentDecode drives the shared 0x27 resolver caches and the
// C decoder from many goroutines; run under -race.
func TestStructPpmdConcurrentDecode(t *testing.T) {
	requireStructPpmd(t)
	frames := map[string][2][]byte{}
	for _, n := range []string{"json_struct_ppmd", "json_struct_ppmd_dict"} {
		frames[n] = [2][]byte{structPpmdRead(t, n+".boom"), structPpmdRead(t, n+".expected")}
	}
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 16; i++ {
		for n, fe := range frames {
			wg.Add(1)
			go func(n string, frame, want []byte) {
				defer wg.Done()
				got, err := JSONStructPpmdDecodeNative(frame)
				if err != nil || !bytes.Equal(got, want) {
					errs <- n
				}
			}(n, fe[0], fe[1])
		}
	}
	wg.Wait()
	close(errs)
	for n := range errs {
		t.Fatalf("concurrent decode of %s failed", n)
	}
}
