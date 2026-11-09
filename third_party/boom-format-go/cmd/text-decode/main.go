// BOOM boom-text-decode CLI - Go plugin.
//
// Accepts ONLY buffered Text LZ (version 0x02, flag 0x01) and Stored Text
// (version 0x02, flag 0x06) and writes the ORIGINAL BYTES verbatim - no JSON
// stringification, no added newline. Every other (version, flag) pair is
// rejected by name; in particular (1,0x01) is a Binary Object using the shared
// dictionary and is NOT a Text LZ payload despite the identical flag byte.
package main

import (
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-text-decode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if len(data) < 6 || data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		fail(3, "not a BOOM payload: no \"BOOM\" magic, so no version/flag envelope to dispatch on")
	}
	v, f := data[4], data[5]
	if v != 0x02 || (f != 0x01 && f != 0x06) {
		fail(3, "expected Text LZ (version 0x02 flag 0x01) or Stored Text (version 0x02 flag 0x06), got version 0x%02x flag 0x%02x (%s)",
			v, f, boom.FlagDescription(f))
	}

	var out []byte
	if boom.NativeAvailable() {
		out, err = boom.TextDecodeNativeBytes(data)
	} else {
		var text string
		text, err = boom.TextDecode(data)
		out = []byte(text)
	}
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
