// boomcast-to-rss - Convert BOOMCast to RSS/XML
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
	binary := flag.Bool("binary", false, "Input is BOOM binary instead of JSON")
	flag.Parse()

	// Read input from stdin or file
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

	var doc *boom.BOOMCastDocument

	if *binary {
		// Decode from BOOM binary
		doc, err = boom.DecodeBOOMCast(input)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error decoding BOOM: %v\n", err)
			os.Exit(1)
		}
	} else {
		// Parse JSON
		doc = &boom.BOOMCastDocument{}
		if err := json.Unmarshal(input, doc); err != nil {
			fmt.Fprintf(os.Stderr, "Error parsing JSON: %v\n", err)
			os.Exit(1)
		}
	}

	// Convert to RSS
	rss := boom.ToRSS(doc)
	fmt.Println(rss)
}
