// BOOM boom-stream-encode CLI - Go plugin.
//
// Block-based Streaming LZ (version 0x02, flag 0x81) - what every server module
// emits for responses >= 10 KB. Quality from $BOOM_QUALITY (1-11), default 6.
//
// Go has no pure-Go streaming ENCODER: the only implementation reachable from
// this SDK is libboom_lz through cgo. Without it the tool refuses by name
// rather than silently emitting a buffered payload under a different flag.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"

	boom "github.com/t0mtaylor/boom-format-go"
)

const tool = "boom-stream-encode"

func main() {
	data, err := readInput()
	if err != nil {
		fail(1, "%v", err)
	}
	if !boom.NativeAvailable() {
		fail(3, "Streaming LZ (version 0x02 flag 0x81) encoding needs libboom_lz; this build has no cgo binding")
	}
	q := quality()
	out, err := boom.TextEncodeStreamingNative(string(data), q)
	if err != nil {
		fail(2, "Streaming LZ encode failed at quality %d: %v", q, err)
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
