//go:build cgo && boom_native

package boom

// ffi-outbuf (2026-12-06): an FFI decode buffer is never sized from what a frame DECLARES.
// pact/ffi-outbuf-vectors/ffi_outbuf_text_declared_huge is the real 809 B frame
// text_lz_fse_tables.boom with its length varint rewritten to 200,000,000 B. It must be
// refused by name, and the Go heap the decode allocates must stay input-tied
// (nativeDecodeBound: max(64 KiB, 1024 x input)), never the declaration or the fixed
// 64 MiB ceiling. Its control (the untouched frame) still decodes byte-exact.
// Failures read "FAIL vector <name>".

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func outbufRepo(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("FAIL vector %s: cannot read %s: %v", filepath.Base(rel), rel, err)
	}
	return b
}

func TestNativeDecodeOutBufDeclaredHuge(t *testing.T) {
	const name = "ffi_outbuf_text_declared_huge"
	frame := outbufRepo(t, "pact/ffi-outbuf-vectors/"+name+".boom")

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	out, err := TextDecodeNativeBytes(frame)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc

	if err == nil {
		t.Errorf("FAIL vector %s: decoded %d bytes from a %d-byte frame declaring 200000000 B; want a named refusal", name, len(out), len(frame))
	}
	bound := uint64(nativeDecodeBound(len(frame))) + 1<<20
	if allocated > bound {
		t.Errorf("FAIL vector %s: the decode allocated %d B of Go heap, over the input-tied %d B (declared 200000000 B)", name, allocated, bound)
	}
}

func TestNativeDecodeOutBufControl(t *testing.T) {
	frame := outbufRepo(t, "pact/conformance/fixtures/text_lz_fse_tables.boom")
	want := outbufRepo(t, "pact/conformance/fixtures/text_lz_fse_tables.expected")
	got, err := TextDecodeNativeBytes(frame)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("FAIL vector ffi_outbuf_text_control: err=%v, %d bytes, want %d byte-exact", err, len(got), len(want))
	}
}
