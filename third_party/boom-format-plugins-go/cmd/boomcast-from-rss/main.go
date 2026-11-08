// boomcast-from-rss - Convert RSS/XML to BOOMCast
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	binary := flag.Bool("binary", false, "Output BOOM binary instead of JSON")
	flag.Parse()

	// Read RSS from stdin or file
	var input []byte
	var err error

	args := flag.Args()
	if len(args) > 0 && args[0] != "-" {
		input, err = os.ReadFile(args[0])
	} else {
		input, err = io.ReadAll(os.Stdin)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading input: %v\n", err)
		os.Exit(1)
	}

	// Parse RSS to BOOMCast
	doc, err := boom.FromRSS(string(input))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing RSS: %v\n", err)
		os.Exit(1)
	}

	if *binary {
		// Output as BOOM binary
		encoded, err := boom.EncodeBOOMCast(doc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error encoding: %v\n", err)
			os.Exit(1)
		}
		os.Stdout.Write(encoded)
	} else {
		// Output as JSON
		output, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error marshaling JSON: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(output))
	}
}
