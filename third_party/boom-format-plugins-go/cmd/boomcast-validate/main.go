// boomcast-validate - Validate a BOOMCast feed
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
	jsonOutput := flag.Bool("json", false, "Output as JSON")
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

	// Validate
	result := boom.ValidateBOOMCast(doc)

	if *jsonOutput {
		output, _ := json.MarshalIndent(result, "", "  ")
		fmt.Println(string(output))
	} else {
		if result.Valid {
			fmt.Println("✓ Valid BOOMCast document")
		} else {
			fmt.Println("✗ Invalid BOOMCast document")
		}

		if len(result.Errors) > 0 {
			fmt.Println("\nErrors:")
			for _, e := range result.Errors {
				fmt.Printf("  - %s\n", e)
			}
		}

		if len(result.Warnings) > 0 {
			fmt.Println("\nWarnings:")
			for _, w := range result.Warnings {
				fmt.Printf("  - %s\n", w)
			}
		}
	}

	if !result.Valid {
		os.Exit(1)
	}
}
