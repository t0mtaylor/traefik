// boomcast-encode - Encode BOOMCast JSON to BOOM binary
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	// Read JSON from stdin or file
	var input []byte
	var err error

	if len(os.Args) > 1 && os.Args[1] != "-" {
		input, err = os.ReadFile(os.Args[1])
	} else {
		input, err = io.ReadAll(os.Stdin)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading input: %v\n", err)
		os.Exit(1)
	}

	// Parse JSON to BOOMCast document
	var doc boom.BOOMCastDocument
	if err := json.Unmarshal(input, &doc); err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing JSON: %v\n", err)
		os.Exit(1)
	}

	// Validate
	if doc.BOOMCast.Version == "" {
		fmt.Fprintf(os.Stderr, "Error: Invalid BOOMCast format (missing version)\n")
		os.Exit(1)
	}

	// Encode to BOOM binary
	encoded, err := boom.EncodeBOOMCast(&doc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding: %v\n", err)
		os.Exit(1)
	}

	// Write binary to stdout
	os.Stdout.Write(encoded)
}
