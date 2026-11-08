package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "Usage: boom-bench <input.json> <output.boom> [iterations]")
		os.Exit(1)
	}

	inputFile := os.Args[1]
	outputFile := os.Args[2]
	iterations := 100
	if len(os.Args) > 3 {
		if n, err := strconv.Atoi(os.Args[3]); err == nil {
			iterations = n
		}
	}

	// Load JSON
	jsonData, err := os.ReadFile(inputFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error reading input:", err)
		os.Exit(1)
	}

	var data interface{}
	if err := json.Unmarshal(jsonData, &data); err != nil {
		fmt.Fprintln(os.Stderr, "Error parsing JSON:", err)
		os.Exit(1)
	}

	// Check for fixtures wrapper
	if m, ok := data.(map[string]interface{}); ok {
		if fixtures, ok := m["fixtures"]; ok {
			data = fixtures
		}
	}

	// Warmup JSON
	for i := 0; i < 10; i++ {
		json.Marshal(data)
	}

	// JSON Encode benchmark
	start := time.Now()
	var jsonBytes []byte
	for i := 0; i < iterations; i++ {
		jsonBytes, _ = json.Marshal(data)
	}
	jsonEncMs := float64(time.Since(start).Microseconds()) / float64(iterations) / 1000.0

	// JSON Decode benchmark
	start = time.Now()
	for i := 0; i < iterations; i++ {
		var tmp interface{}
		json.Unmarshal(jsonBytes, &tmp)
	}
	jsonDecMs := float64(time.Since(start).Microseconds()) / float64(iterations) / 1000.0

	// Warmup BOOM
	for i := 0; i < 10; i++ {
		boom.Encode(data)
	}

	// BOOM Encode benchmark
	start = time.Now()
	var boomBytes []byte
	for i := 0; i < iterations; i++ {
		boomBytes, _ = boom.Encode(data)
	}
	boomEncMs := float64(time.Since(start).Microseconds()) / float64(iterations) / 1000.0

	// Write output file
	if err := os.WriteFile(outputFile, boomBytes, 0644); err != nil {
		fmt.Fprintln(os.Stderr, "Error writing output:", err)
		os.Exit(1)
	}

	// BOOM Decode benchmark
	start = time.Now()
	for i := 0; i < iterations; i++ {
		boom.Decode(boomBytes)
	}
	boomDecMs := float64(time.Since(start).Microseconds()) / float64(iterations) / 1000.0

	// Output: json_enc|json_dec|boom_enc|boom_dec|size
	fmt.Printf("%.4f|%.4f|%.4f|%.4f|%d\n", jsonEncMs, jsonDecMs, boomEncMs, boomDecMs, len(boomBytes))
}
