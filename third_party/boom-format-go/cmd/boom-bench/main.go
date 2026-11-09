package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	boom "github.com/t0mtaylor/boom-format-go"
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

	// The JSON baseline is measured on encoding/json's own value tree; BOOM is
	// measured on the order-preserving tree boom-encode uses, so the artifact
	// this tool writes is byte-identical to boom-encode's. Parsing once and
	// sharing the tree would either randomise the BOOM bytes (map iteration
	// order) or route json.Marshal through Object.MarshalJSON, which is not
	// the baseline being claimed.
	var jsonValue interface{}
	if err := json.Unmarshal(jsonData, &jsonValue); err != nil {
		fmt.Fprintln(os.Stderr, "Error parsing JSON:", err)
		os.Exit(1)
	}
	// ParseJSONForBinaryObject, not ParseJSON: the artifact this tool writes
	// must be byte-identical to boom-encode's, and that means typing integer
	// literals as integers rather than inheriting encoding/json's float64.
	boomValue, err := boom.ParseJSONForBinaryObject(jsonData)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error parsing JSON:", err)
		os.Exit(1)
	}

	// Check for fixtures wrapper
	if m, ok := jsonValue.(map[string]interface{}); ok {
		if fixtures, ok := m["fixtures"]; ok {
			jsonValue = fixtures
		}
	}
	if o, ok := boomValue.(*boom.Object); ok {
		if fixtures, ok := o.Get("fixtures"); ok {
			boomValue = fixtures
		}
	}

	// Warmup JSON
	for i := 0; i < 10; i++ {
		json.Marshal(jsonValue)
	}

	// JSON Encode benchmark
	start := time.Now()
	var jsonBytes []byte
	for i := 0; i < iterations; i++ {
		jsonBytes, _ = json.Marshal(jsonValue)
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
		boom.Encode(boomValue)
	}

	// BOOM Encode benchmark
	start = time.Now()
	var boomBytes []byte
	for i := 0; i < iterations; i++ {
		boomBytes, _ = boom.Encode(boomValue)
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
