// BOOM Interoperability Test - Go Plugin Encoder
// Reads JSON fixtures and outputs BOOM binary
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <fixtures.json>\n", os.Args[0])
		os.Exit(1)
	}

	// Read JSON file
	jsonData, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading file: %v\n", err)
		os.Exit(1)
	}

	// Parse JSON - first try as raw interface{}
	var rawData interface{}
	if err := json.Unmarshal(jsonData, &rawData); err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing JSON: %v\n", err)
		os.Exit(1)
	}

	// Check if there's a "fixtures" key (for test-data.json format)
	// Otherwise use the raw data directly (for small/medium/large/tabular.json format)
	dataToEncode := rawData
	if m, ok := rawData.(map[string]interface{}); ok {
		if fixtures, exists := m["fixtures"]; exists {
			dataToEncode = fixtures
		}
	}

	// Encode to BOOM with standard encoding (no columnar) for interop compatibility
	opts := boom.DefaultOptions()
	opts.ForCompression = false
	enc := boom.NewEncoderWithOptions(opts)
	encoded, err := enc.Encode(dataToEncode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding BOOM: %v\n", err)
		os.Exit(1)
	}

	// Write binary to stdout
	os.Stdout.Write(encoded)
}
