// BOOM boom-http-decode CLI - Go plugin.
//
// SURFACE: http_dispatch (pact/conformance/flag-matrix.json). This CLI drives
// boom.DecodeHTTPResponse - the HTTP CLIENT BODY DISPATCHER in http_format.go -
// and deliberately does NOT share a code path with cmd/interop-test (boom-decode),
// which dispatches on the bytes alone. The HTTP dispatcher additionally gates on
// Content-Encoding, context-frames BOOM Micro, refuses chained encodings and passes
// non-BOOM bodies through untouched. Those extra rules are where all 11 known bugs
// lived: on 2026-09-14 the conformance checker reported BOOM Micro byte-verified in
// all 16 implementations while 11 of 12 SDK HTTP clients could not read a Micro body
// at all, because the surface where the bugs lived was declared and never probed.
// A CLI here that called boom.DecodeBody would prove nothing and recreate the defect.
//
//	boom-http-decode [--content-encoding=V] [--content-type=V] <body-file>
//	boom-http-decode --probe-surface
//
// --probe-surface prints the marker the conformance checker looks for. It exists
// because several image entrypoints route an unrecognised argv[1] to boom-decode
// rather than failing, so a MISSING CLI would otherwise be scored on whatever
// boom-decode did with the option flags as filenames - a fabricated verdict for a
// surface that does not exist in that image.
//
// The decoded body goes to stdout VERBATIM. A value is re-serialised only when the
// dispatcher itself parsed it, which is what a JSON Content-Type asks for; request
// application/octet-stream and the original bytes come back untouched. That
// distinction is not academic: re-serialising a Micro body through Go's JSON
// decoder turned 12345678901234567890 into ...567000 (real data loss, 2026-09-16).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	boom "github.com/t0mtaylor/boom-format-go"
)

const surfaceMarker = "boom-http-decode: surface=http_dispatch impl=go"

// Exit codes (shared by every BOOM CLI):
//
//	0 success | 1 usage/IO error | 2 decode error | 3 format not supported here
const (
	exitUsage       = 1
	exitDecodeError = 2
	exitUnsupported = 3
)

// The word "error" is deliberate: the conformance scorer classifies a refusal from
// its TEXT, and a conformant rejection that reads as unrecognisable is scored
// `unknown`, which satisfies no declared expectation.
func die(code int, format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "boom-http-decode: error "+format+"\n", a...)
	os.Exit(code)
}

func main() {
	var contentEncoding, contentType string
	var positional []string

	for _, arg := range os.Args[1:] {
		switch {
		case arg == "--probe-surface":
			fmt.Println(surfaceMarker)
			return
		case strings.HasPrefix(arg, "--content-encoding="):
			contentEncoding = strings.TrimPrefix(arg, "--content-encoding=")
		case strings.HasPrefix(arg, "--content-type="):
			contentType = strings.TrimPrefix(arg, "--content-type=")
		case strings.HasPrefix(arg, "--"):
			die(exitUsage, "[usage] unknown option %s", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) == 0 {
		die(exitUsage, "[usage] usage: boom-http-decode [--content-encoding=V] [--content-type=V] <body-file>")
	}

	body, err := os.ReadFile(positional[0])
	if err != nil {
		die(exitUsage, "[usage] cannot read %s: %v", positional[0], err)
	}

	shaped, err := boom.DecodeHTTPResponse(contentEncoding, contentType, body)
	if err != nil {
		var unsupportedEncoding *boom.UnsupportedEncodingError
		var unsupportedFormat *boom.UnsupportedFormatError
		if errors.As(err, &unsupportedEncoding) || errors.As(err, &unsupportedFormat) ||
			errors.Is(err, boom.ErrNativeRequired) || errors.Is(err, boom.ErrNativeUnavailable) {
			die(exitUnsupported, "[unsupported] %v", err)
		}
		die(exitDecodeError, "[decode-failed] %v", err)
	}

	switch v := shaped.(type) {
	case []byte:
		os.Stdout.Write(v)
	case string:
		os.Stdout.WriteString(v)
	default:
		out, err := json.Marshal(v)
		if err != nil {
			die(exitDecodeError, "[decode-failed] cannot render the decoded value as JSON: %v", err)
		}
		os.Stdout.Write(out)
	}
}
