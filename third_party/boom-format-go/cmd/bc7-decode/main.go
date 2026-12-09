// BOOM boom-bc7-decode CLI - Go plugin.
//
// Reads a BOOMStorage BC7 lossless standalone-DDS payload (argv[1] or stdin) -
// the Quantum-native wire format boom_bc7_encode_lossless / the Rust reference
// quantum::compress() emit (byte 0 = 0xD1, byte 1 = 0x70, NO BOOM header) - and
// writes the decoded .dds BYTES to stdout verbatim.
//
// This is the decode half of the BC7 game-asset PACT contract (pact/bc7-test.js):
// the native-cpp reference encodes a real GACL .dds, every language that ships
// this CLI decodes it back byte-identical. Point BOOM_BC7_GO_DECODE at this
// binary (or run the Docker matrix) and the Go cell populates.
//
// Exit codes: 0 ok | 1 usage/IO | 2 decode error (corrupt/truncated frame) |
// 3 unsupported sub-format (e.g. a lossy BLER payload), or no native codec in
// this build.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-bc7-decode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if len(data) == 0 {
		fail(1, "empty input: not a BC7 standalone-DDS payload")
	}
	if !boom.Bc7Available() {
		fail(3, "BOOMStorage BC7 needs libboom_lz (the boom_bc7_* exports); this binary "+
			"was built without it (CGO_ENABLED=0 or no -tags boom_native). "+
			"Rebuild with CGO_ENABLED=1 -tags boom_native after: cd plugins/native && make")
	}

	out, err := boom.Bc7DecodeLosslessNative(data)
	if err != nil {
		// "unsupported sub-format" and "damaged frame" are different answers and
		// get different exit codes; neither ever prints bytes.
		var unsupported *boom.UnsupportedFormatError
		var nativeReq *boom.NativeRequiredError
		if errors.As(err, &unsupported) || errors.As(err, &nativeReq) {
			fail(3, "%v", err)
		}
		fail(2, "%v", err)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fail(1, "cannot write to stdout: %v", err)
	}
}

func readInput() ([]byte, error) {
	if len(os.Args) >= 2 && os.Args[1] != "-" {
		data, err := os.ReadFile(os.Args[1])
		if err != nil {
			return nil, fmt.Errorf("%s: cannot read file %s: %v", tool, os.Args[1], err)
		}
		return data, nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read stdin: %v", tool, err)
	}
	return data, nil
}

func fail(code int, format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, tool+": "+format+"\n", a...)
	os.Exit(code)
}
