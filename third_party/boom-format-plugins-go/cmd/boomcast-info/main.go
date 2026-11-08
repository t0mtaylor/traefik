// boomcast-info - Show BOOMCast feed information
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

	// Get info
	info := boom.GetBOOMCastInfo(doc)

	if *jsonOutput {
		output, _ := json.MarshalIndent(info, "", "  ")
		fmt.Println(string(output))
	} else {
		fmt.Printf("BOOMCast Feed Information\n")
		fmt.Printf("========================\n\n")
		fmt.Printf("Version:        %s\n", info.Version)
		fmt.Printf("Title:          %s\n", info.Title)
		fmt.Printf("Author:         %s\n", info.Author)
		fmt.Printf("Episodes:       %d\n", info.EpisodeCount)
		fmt.Printf("Total Duration: %s\n", formatDuration(info.TotalDuration))
		fmt.Printf("\nFeatures:\n")
		fmt.Printf("  Chapters:     %v\n", info.Features.HasChapters)
		fmt.Printf("  Transcripts:  %v\n", info.Features.HasTranscripts)
		fmt.Printf("  Ad Markers:   %v\n", info.Features.HasAdMarkers)
		fmt.Printf("  Clips:        %v\n", info.Features.HasClips)
		fmt.Printf("  Live:         %v\n", info.Features.HasLiveEpisodes)
		fmt.Printf("  Tiers:        %v\n", info.Features.HasTiers)
		fmt.Printf("  Value4Value:  %v\n", info.Features.HasValue4Value)
		fmt.Printf("  Social:       %v\n", info.Features.HasSocial)
		fmt.Printf("  Platforms:    %v\n", info.Features.HasPlatforms)
		fmt.Printf("  Extensions:   %v\n", info.Features.HasExtensions)

		if len(info.Extensions) > 0 {
			fmt.Printf("\nExtensions: %v\n", info.Extensions)
		}
	}
}

func formatDuration(seconds int) string {
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60

	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}
