// Package boom - Text LZ compression using Zlib deflate wrapped in a BOOM envelope.
//
// Format: BOOM magic (4 bytes) + version 0x02 + flag 0x03 (Text Zlib) +
// quality byte + varint original size + Zlib-compressed data.
//
// Flag 0x03 distinguishes this from the rANS-based Text LZ (flag 0x01) used
// by the JS/C++/Rust implementations.  Quality levels 1-11 map to Go's
// flate.BestSpeed (1) through flate.BestCompression (9).
package boom

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"io"
)

// TextEncodeZlib compresses text content (HTML, CSS, JS, XML, etc.) into BOOM
// Text Zlib format (version 0x02, flag 0x03).
//
// Quality must be 1-11 (clamped to 6 if out of range).  Higher values produce
// smaller output at the cost of slower encoding.
//
// Deprecated: Use TextEncode() which uses the real rANS Text LZ (flag 0x01).
func TextEncodeZlib(text string, quality int) ([]byte, error) {
	if quality < 1 || quality > 11 {
		quality = 6
	}

	level := qualityToFlateLevel(quality)
	input := []byte(text)
	origSize := len(input)

	var buf bytes.Buffer
	buf.Grow(len(input)/2 + 16) // rough pre-allocation

	// --- BOOM header (7 bytes) ---
	buf.Write(magicBytes)            // 4 bytes: "BOOM"
	buf.WriteByte(0x02)              // version 2
	buf.WriteByte(FlagTextZlib)      // flag 0x03
	buf.WriteByte(byte(quality))     // quality level

	// Varint-encode the original size
	writeVarint(&buf, uint64(origSize))

	// Zlib/deflate compress
	w, err := flate.NewWriter(&buf, level)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(input); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// TextDecodeZlib decompresses BOOM Text Zlib data (version 0x02, flag 0x03)
// back to a UTF-8 string.
//
// Deprecated: Use TextDecode() which handles flag 0x01 (rANS Text LZ).
func TextDecodeZlib(data []byte) (string, error) {
	if len(data) < 8 {
		return "", ErrBufferTooShort
	}

	// Validate magic
	if data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		return "", ErrInvalidMagic
	}

	// Validate version + flag
	if data[4] != 0x02 {
		return "", ErrInvalidVersion
	}
	if data[5] != FlagTextZlib {
		return "", errors.New("boom: not Text Zlib format")
	}

	// Skip quality byte at position 6
	pos := 7

	// Read varint original size
	origSize, n := readVarint(data[pos:])
	if n <= 0 {
		return "", errors.New("boom: invalid varint in Text Zlib header")
	}
	pos += n

	// Handle empty content
	if origSize == 0 {
		return "", nil
	}

	// Decompress
	r := flate.NewReader(bytes.NewReader(data[pos:]))
	defer r.Close()

	result, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}

	if uint64(len(result)) != origSize {
		return "", errors.New("boom: Text Zlib size mismatch")
	}

	return string(result), nil
}

// qualityToFlateLevel maps BOOM quality (1-11) to flate compression level (1-9).
func qualityToFlateLevel(quality int) int {
	switch {
	case quality <= 2:
		return flate.BestSpeed // 1
	case quality <= 4:
		return 3
	case quality <= 6:
		return 6 // flate.DefaultCompression equivalent
	case quality <= 8:
		return 7
	default:
		return flate.BestCompression // 9
	}
}

// writeVarint writes a variable-length unsigned integer to the buffer.
func writeVarint(buf *bytes.Buffer, v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	buf.Write(tmp[:n])
}

// readVarint reads a variable-length unsigned integer from data.
// Returns the value and the number of bytes consumed.
func readVarint(data []byte) (uint64, int) {
	return binary.Uvarint(data)
}
