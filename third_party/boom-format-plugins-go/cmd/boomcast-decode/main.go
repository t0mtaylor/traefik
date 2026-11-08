// boomcast-decode - Decode BOOM binary to BOOMCast JSON
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	// Read binary from stdin or file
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

	// Decode BOOM binary to BOOMCast
	doc, err := boom.DecodeBOOMCast(input)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error decoding: %v\n", err)
		os.Exit(1)
	}

	// Output as JSON
	output, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error marshaling JSON: %v\n", err)
		os.Exit(1)
	}

	fmt.Println(string(output))
}
