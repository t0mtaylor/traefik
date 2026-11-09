// BOOM boom-micro-decode CLI - Go plugin.
//
// Reads a BOOM Micro frame (argv[1] or stdin) and writes the ORIGINAL JSON
// BYTES to stdout verbatim - never JSON-stringified, never with an added
// newline.
//
// Byte 0 is the WHOLE header and carries the version in its low three bits, so
// 0xB2 is a FUTURE version and is rejected by name rather than decoded as v1.
// Matching on (byte & 0xF0) is the conformance violation this dispatch avoids.
//
// Exit codes: 0 ok | 1 usage/IO | 2 decode error (damaged frame, spent work
// budget) | 3 not a BOOM Micro v1 frame, or no codec in this build.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-micro-decode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if len(data) == 0 {
		fail(1, "empty input: not a BOOM Micro frame")
	}
	if !boom.MicroAvailable() {
		fail(3, "BOOM Micro needs libboom_lz >= 1.6.0 (the boom_micro_* exports); "+
			"this binary was built without it (boom_ffi_version() = %d). "+
			"Rebuild with CGO_ENABLED=1 -tags boom_native after: cd plugins/native && make",
			boom.NativeVersion())
	}

	out, err := boom.MicroDecodeNative(data)
	if err != nil {
		// "not this format" and "this frame is damaged" are different answers
		// and get different exit codes; neither ever prints bytes.
		var format *boom.MicroFormatError
		if errors.As(err, &format) {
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
