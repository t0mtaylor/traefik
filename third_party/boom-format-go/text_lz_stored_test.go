package boom

import (
	"bytes"
	"testing"
)

// buildStoredBlock constructs the store-guard wire form (flag 0x06):
// magic + version(0x02) + flag(0x06) + varint(origSize) + raw bytes.
// Emitted by libboom_lz / JS encoders when the rANS LZ stream would
// expand past the raw input.
func buildStoredBlock(payload []byte) []byte {
	out := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x02, FlagTextStored}
	size := len(payload)
	for size >= 128 {
		out = append(out, byte(size&0x7F)|0x80)
		size >>= 7
	}
	out = append(out, byte(size))
	return append(out, payload...)
}

func TestTextDecodeStoredBlock(t *testing.T) {
	payload := []byte("incompressible-ish payload \x00\x7f\x13\x37 stored block")
	stored := buildStoredBlock(payload)

	got, err := TextDecode(stored)
	if err != nil {
		t.Fatalf("stored block must decode: %v", err)
	}
	if !bytes.Equal([]byte(got), payload) {
		t.Fatalf("stored block round-trip mismatch: got %q want %q", got, payload)
	}

	// Truncated stored block must error, not return garbage.
	if _, err := TextDecode(stored[:len(stored)-4]); err == nil {
		t.Fatal("truncated stored block must error")
	}

	// Flag 0x02 (Binary LZ — a different format) must still be rejected.
	binaryLZLike := append([]byte(nil), stored...)
	binaryLZLike[5] = 0x02
	if _, err := TextDecode(binaryLZLike); err == nil {
		t.Fatal("flag 0x02 (Binary LZ) must be rejected by TextDecode")
	}
}

func TestDecoderDispatchStoredBlock(t *testing.T) {
	payload := []byte("dispatch me via Decoder.Decode \xff\x00 stored")
	stored := buildStoredBlock(payload)

	d := NewDecoder()
	v, err := d.Decode(stored)
	if err != nil {
		t.Fatalf("Decoder.Decode must route flag 0x06 to TextDecode: %v", err)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("expected string, got %T", v)
	}
	if !bytes.Equal([]byte(s), payload) {
		t.Fatalf("dispatch round-trip mismatch")
	}
}
