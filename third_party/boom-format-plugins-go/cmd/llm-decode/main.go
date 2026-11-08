// BOOM LLM Text Decoder CLI
// Reads BOOM LLM Text format and outputs JSON
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <input.llm>\n", os.Args[0])
		os.Exit(1)
	}

	// Read LLM text file
	llmData, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading file: %v\n", err)
		os.Exit(1)
	}

	// Parse LLM text
	data, err := boom.ParseLLM(string(llmData))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing LLM text: %v\n", err)
		os.Exit(1)
	}

	// Output as JSON
	jsonData, err := json.Marshal(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
		os.Exit(1)
	}

	fmt.Println(string(jsonData))
}
