// BOOM boom-micro-encode CLI - Go plugin.
//
// Reads JSON (argv[1] or stdin) and writes a BOOM Micro frame to stdout,
// BYTE-IDENTICAL to the JavaScript reference microEncode() and to the Python
// and C++ ports over all 156 files of benchmarks/micro-json/corpus.
//
// The frame is SELF-FRAMED: byte 0 (0xB1 coded, 0xB9 stored) is the whole
// header, version included. There is no 6-byte "BOOM" envelope, because on a
// sub-2 KB payload it would be a double-digit percentage of the output.
//
// Output is raw bytes with no trailing newline: the output IS the frame.
package main

import (
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-micro-encode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if len(data) == 0 {
		fail(1, "empty input: nothing to encode")
	}
	if !boom.MicroAvailable() {
		fail(3, "BOOM Micro needs libboom_lz >= 1.6.0 (the boom_micro_* exports); "+
			"this binary was built without it (boom_ffi_version() = %d). "+
			"Rebuild with CGO_ENABLED=1 -tags boom_native after: cd plugins/native && make",
			boom.NativeVersion())
	}
	frame, err := boom.MicroEncodeNative(data)
	if err != nil {
		fail(2, "encode failed: %v", err)
	}
	if _, err := os.Stdout.Write(frame); err != nil {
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
