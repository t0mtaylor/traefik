// BOOM boom-text-encode CLI - Go plugin.
//
// Compresses arbitrary bytes (HTML/CSS/JS/XML/JSON text) with buffered Text LZ.
// Output carries version 0x02 and flag 0x01, or flag 0x06 when the encoder's
// store guard fires because the rANS stream would have EXPANDED the input -
// the output therefore never exceeds input+8 bytes.
//
// Quality comes from $BOOM_QUALITY (1-11), default 6.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-text-encode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	q := quality()

	// Prefer libboom_lz: every server module encodes through the same C++
	// implementation, so the container's output is byte-identical to the wire
	// bytes a client will really see. Pure Go is the fallback for a build
	// without cgo.
	var out []byte
	if boom.NativeAvailable() {
		out, err = boom.TextEncodeNative(string(data), q)
	} else {
		out, err = boom.TextEncode(string(data), q)
	}
	if err != nil {
		fail(2, "Text LZ encode failed at quality %d: %v", q, err)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fail(1, "cannot write to stdout: %v", err)
	}
}

func quality() int {
	raw := os.Getenv("BOOM_QUALITY")
	if raw == "" {
		return 6
	}
	q, err := strconv.Atoi(raw)
	if err != nil || q < 1 || q > 11 {
		fail(1, "BOOM_QUALITY must be an integer 1-11, got %q", raw)
	}
	return q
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
