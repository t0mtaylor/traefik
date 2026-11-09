// BOOM Interoperability Test - Go Plugin Encoder
// Reads JSON fixtures and outputs BOOM binary
package main

import (
	"fmt"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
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

	// Parse with boom.ParseJSONForBinaryObject, NOT json.Unmarshal and NOT
	// boom.ParseJSON:
	//   - json.Unmarshal builds map[string]interface{}, whose iteration order
	//     Go randomises, so the encoder emitted different bytes on every run.
	//   - ParseJSON keeps document order but inherits encoding/json's number
	//     semantics, where every number is a float64. That put "id":12345 on
	//     the wire as 0x21 + 8 bytes where java/python/swift/php/dotnet emit
	//     0x11 + 2, making Go's small.json 155 B against everyone else's 149 B.
	// ParseJSONForBinaryObject keeps document order AND types integer literals
	// as integers, which is what Go's own HTTP middleware already did.
	rawData, err := boom.ParseJSONForBinaryObject(jsonData)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing JSON: %v\n", err)
		os.Exit(1)
	}

	// Check if there's a "fixtures" key (for test-data.json format)
	// Otherwise use the raw data directly (for small/medium/large/tabular.json format)
	dataToEncode := rawData
	if o, ok := rawData.(*boom.Object); ok {
		if fixtures, exists := o.Get("fixtures"); exists {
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
