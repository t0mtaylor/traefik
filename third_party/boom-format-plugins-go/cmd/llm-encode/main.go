// BOOM LLM Text Encoder CLI
// Reads JSON and outputs BOOM LLM Text format
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <input.json>\n", os.Args[0])
		os.Exit(1)
	}

	// Read JSON file
	jsonData, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading file: %v\n", err)
		os.Exit(1)
	}

	// Parse JSON
	var data interface{}
	if err := json.Unmarshal(jsonData, &data); err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing JSON: %v\n", err)
		os.Exit(1)
	}

	// Check for "fixtures" key
	if m, ok := data.(map[string]interface{}); ok {
		if fixtures, exists := m["fixtures"]; exists {
			data = fixtures
		}
	}

	// Encode to LLM text format
	llmText := boom.StringifyLLM(data, nil)

	// Output
	fmt.Print(llmText)
}
