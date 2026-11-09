package boom

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Paths relative to this package directory (plugins/go/boom) inside the repo.
const (
	httpLiveFixtureDir  = "../../test/fixtures/http-live"
	pactFixtureDir      = "../../pact/fixtures"
	realWorldContentDir = "../../integrations/servers/nginx/benchmark/real-world-content"
)

// httpLiveManifest mirrors test/fixtures/http-live/manifest.json.
type httpLiveManifest struct {
	Entries []httpLiveEntry `json:"entries"`
}

type httpLiveEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	ContentType string `json:"content_type"`
	// Format is the RAW manifest value: the on-wire flag byte only. Read it
	// through normalisedFormat(), never directly -- byte 5 alone is not the
	// format. (version 0x01, flag 0x01) is a dictionary Binary Object;
	// (version 0x02, flag 0x01) is Text LZ, a different format entirely.
	Format          string `json:"format"`
	Version         *int   `json:"version"`
	PlainBytes      int    `json:"plain_bytes"`
	BoomBytes       int    `json:"boom_bytes"`
	ContentEncoding string `json:"content_encoding"`
	XBoom           *struct {
		OriginalSize        int64  `json:"original_size"`
		CompressedSize      int64  `json:"compressed_size"`
		Quality             int    `json:"quality"`
		OriginalContentType string `json:"original_content_type"`
		Source              string `json:"source"`
		Mode                string `json:"mode"`
	} `json:"x_boom"`
	Probe *struct {
		Pointer string `json:"pointer"`
		Value   string `json:"value"`
	} `json:"probe"`
	Files struct {
		Boom    string `json:"boom"`
		Headers string `json:"headers"`
		Plain   string `json:"plain"`
	} `json:"files"`
}

type httpLiveRecording struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
}

// loadHTTPLiveManifest reads the recorded-response manifest or skips the test
// when the fixtures are not present (the Go module published on its own).
func loadHTTPLiveManifest(t *testing.T) httpLiveManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(httpLiveFixtureDir, "manifest.json"))
	if err != nil {
		t.Skipf("http-live fixtures not available (%v); run from the boom repo checkout", err)
	}
	var m httpLiveManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	if len(m.Entries) == 0 {
		t.Fatal("manifest.json has no entries")
	}
	return m
}

// normalisedFormat maps the manifest's (version, flag) pair onto the label
// SniffFormat reports, so a dictionary Binary Object is never mistaken for
// Text LZ -- which would wrongly classify it as native-only and skip the one
// fixture proving Go reads what the servers now emit.
func (e httpLiveEntry) normalisedFormat() Format {
	if e.Format == string(FormatTextLZ) && e.Version != nil && *e.Version == 1 {
		return FormatBinaryObjectDict
	}
	return Format(e.Format)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(httpLiveFixtureDir, name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

func readRecording(t *testing.T, name string) httpLiveRecording {
	t.Helper()
	var rec httpLiveRecording
	if err := json.Unmarshal(readFixture(t, name), &rec); err != nil {
		t.Fatalf("recording %s: %v", name, err)
	}
	return rec
}

func readPactFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pactFixtureDir, name))
	if err != nil {
		t.Skipf("PACT fixture %s not available (%v)", name, err)
	}
	return b
}

// realWorldFiles returns real top-100 CSS/JS/HTML files (never combined_*)
// no larger than maxBytes, at most limit of them, or skips.
func realWorldFiles(t *testing.T, maxBytes int64, limit int) []string {
	t.Helper()
	entries, err := os.ReadDir(realWorldContentDir)
	if err != nil {
		t.Skipf("real-world content not available (%v)", err)
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !(strings.HasPrefix(name, "css_") || strings.HasPrefix(name, "js_") || strings.HasPrefix(name, "html_")) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 || info.Size() > maxBytes {
			continue
		}
		out = append(out, filepath.Join(realWorldContentDir, name))
		if len(out) == limit {
			break
		}
	}
	if len(out) == 0 {
		t.Skip("no real-world files matched")
	}
	return out
}

// canonicalJSON renders any decoded value as sorted-key compact JSON with
// integral numbers printed as integers, so Binary Object output (int64,
// []float64, ...) compares equal to encoding/json output (float64).
func canonicalJSON(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case string:
		b, _ := json.Marshal(t)
		return string(b)
	case json.Number:
		f, _ := t.Float64()
		return canonicalJSON(f)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return fmt.Sprintf("%d", int64(t))
		}
		b, _ := json.Marshal(t)
		return string(b)
	case float32:
		return canonicalJSON(float64(t))
	case int:
		return fmt.Sprintf("%d", t)
	case int8:
		return fmt.Sprintf("%d", t)
	case int16:
		return fmt.Sprintf("%d", t)
	case int32:
		return fmt.Sprintf("%d", t)
	case int64:
		return fmt.Sprintf("%d", t)
	case uint8:
		return fmt.Sprintf("%d", t)
	case uint16:
		return fmt.Sprintf("%d", t)
	case uint32:
		return fmt.Sprintf("%d", t)
	case uint64:
		return fmt.Sprintf("%d", t)
	case []interface{}:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = canonicalJSON(e)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case map[string]interface{}:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			kb, _ := json.Marshal(k)
			parts[i] = string(kb) + ":" + canonicalJSON(t[k])
		}
		return "{" + strings.Join(parts, ",") + "}"
	default:
		// Typed slices from packed arrays ([]int64, []float64, []bool, ...):
		// round-trip through encoding/json into generic values.
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("<%T>", t)
		}
		var g interface{}
		if err := json.Unmarshal(b, &g); err != nil {
			return string(b)
		}
		return canonicalJSON(g)
	}
}

// canonicalJSONText parses JSON text and renders it canonically.
func canonicalJSONText(t *testing.T, text []byte) string {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal(text, &v); err != nil {
		t.Fatalf("plain body is not JSON: %v", err)
	}
	return canonicalJSON(v)
}

// jsonPointer resolves an RFC 6901 pointer against a decoded value.
func jsonPointer(v interface{}, pointer string) (interface{}, bool) {
	if pointer == "" {
		return v, true
	}
	for _, part := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch cur := v.(type) {
		case map[string]interface{}:
			next, ok := cur[part]
			if !ok {
				return nil, false
			}
			v = next
		case []interface{}:
			var idx int
			if _, err := fmt.Sscanf(part, "%d", &idx); err != nil || idx < 0 || idx >= len(cur) {
				return nil, false
			}
			v = cur[idx]
		default:
			return nil, false
		}
	}
	return v, true
}

// nativeOnlyFormat reports whether a format can only be decoded with libboom_lz.
func nativeOnlyFormat(f Format) bool {
	return f == FormatStreamingLZ || f == FormatTextLZ || f == FormatCSSMicroCM || f == FormatCSSMicroCL
}
