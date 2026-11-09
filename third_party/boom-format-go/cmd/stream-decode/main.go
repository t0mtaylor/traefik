// BOOM boom-stream-decode CLI - Go plugin.
//
// Accepts ONLY Streaming LZ (version 0x02, flag 0x81) and writes the ORIGINAL
// BYTES verbatim. Any other (version, flag) pair is rejected by name.
package main

import (
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-stream-decode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if len(data) < 6 || data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		fail(3, "not a BOOM payload: no \"BOOM\" magic, so no version/flag envelope to dispatch on")
	}
	v, f := data[4], data[5]
	if v != 0x02 || f != 0x81 {
		fail(3, "expected Streaming LZ (version 0x02 flag 0x81), got version 0x%02x flag 0x%02x (%s)",
			v, f, boom.FlagDescription(f))
	}
	out, err := boom.TextDecodeStreamingNative(data)
	if err != nil {
		fail(2, "version 0x%02x flag 0x%02x decode failed: %v", v, f, err)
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
