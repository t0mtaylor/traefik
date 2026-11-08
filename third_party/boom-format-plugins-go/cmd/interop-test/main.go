// BOOM Interoperability Test - Go Plugin
// Decodes a BOOM binary file and outputs JSON for verification
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <input.boom>\n", os.Args[0])
		os.Exit(1)
	}

	// Read binary file
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading file: %v\n", err)
		os.Exit(1)
	}

	// Decode BOOM
	decoded, err := boom.Decode(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error decoding BOOM: %v\n", err)
		os.Exit(1)
	}

	// Output as JSON
	jsonData, err := json.Marshal(decoded)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
		os.Exit(1)
	}

	fmt.Println(string(jsonData))
}
