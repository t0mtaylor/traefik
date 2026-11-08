package boom

import (
	"strings"
	"testing"
)

// TestTextLZRoundTrip verifies encode -> decode produces original text.
func TestTextLZRoundTrip(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		quality int
	}{
		{"empty", "", 6},
		{"tiny", "Hello", 6},
		{"short", "Hello, BOOM compression!", 6},
		{"medium_q1", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 1},
		{"medium_q2", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 2},
		{"medium_q3", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 3},
		{"medium_q4", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 4},
		{"medium_q5", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 5},
		{"medium_q6", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 6},
		{"medium_q7", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 7},
		{"medium_q8", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20), 8},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := TextEncode(tt.input, tt.quality)
			if err != nil {
				t.Fatalf("TextEncode error: %v", err)
			}

			decoded, err := TextDecode(encoded)
			if err != nil {
				t.Fatalf("TextDecode error: %v", err)
			}

			if decoded != tt.input {
				t.Errorf("round-trip mismatch: got %d bytes, want %d bytes",
					len(decoded), len(tt.input))
				if len(tt.input) < 200 {
					t.Errorf("  want: %q", tt.input)
					t.Errorf("  got:  %q", decoded)
				}
			}
		})
	}
}

// TestTextLZHeaderFormat verifies the output has correct BOOM header.
func TestTextLZHeaderFormat(t *testing.T) {
	input := strings.Repeat("BOOM Text LZ compression test data. ", 50)
	encoded, err := TextEncode(input, 6)
	if err != nil {
		t.Fatalf("TextEncode error: %v", err)
	}

	if len(encoded) < 7 {
		t.Fatalf("encoded too short: %d bytes", len(encoded))
	}

	// Check BOOM magic
	if encoded[0] != 0x42 || encoded[1] != 0x4F || encoded[2] != 0x4F || encoded[3] != 0x4D {
		t.Errorf("bad magic: %x %x %x %x", encoded[0], encoded[1], encoded[2], encoded[3])
	}

	// Check version
	if encoded[4] != 0x02 {
		t.Errorf("bad version: 0x%02x, want 0x02", encoded[4])
	}

	// Check flag
	if encoded[5] != FlagTextLZ {
		t.Errorf("bad flag: 0x%02x, want 0x%02x (FlagTextLZ)", encoded[5], FlagTextLZ)
	}

	t.Logf("original=%d compressed=%d ratio=%.1f%%",
		len(input), len(encoded), float64(len(encoded))*100/float64(len(input)))
}

// TestTextLZCompression verifies that compression actually reduces size.
func TestTextLZCompression(t *testing.T) {
	// Repetitive text should compress well
	input := strings.Repeat("body { margin: 0; padding: 0; } .container { width: 100%; max-width: 1200px; margin: 0 auto; } ", 100)
	encoded, err := TextEncode(input, 6)
	if err != nil {
		t.Fatalf("TextEncode error: %v", err)
	}

	ratio := float64(len(encoded)) / float64(len(input))
	t.Logf("CSS-like: original=%d compressed=%d ratio=%.1f%%", len(input), len(encoded), ratio*100)

	if ratio > 0.5 {
		t.Errorf("poor compression ratio %.1f%% (expected < 50%%)", ratio*100)
	}
}

// TestTextLZHTMLRoundTrip tests with HTML-like content.
func TestTextLZHTMLRoundTrip(t *testing.T) {
	html := `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Test Page</title>
    <style>
        body { font-family: sans-serif; margin: 0; padding: 20px; }
        .container { max-width: 1200px; margin: 0 auto; }
        .header { background: #333; color: white; padding: 10px 20px; }
        .content { padding: 20px; }
        .footer { background: #f5f5f5; padding: 10px 20px; text-align: center; }
    </style>
</head>
<body>
    <div class="container">
        <div class="header"><h1>Welcome to BOOM</h1></div>
        <div class="content">
            <p>This is a test page for BOOM Text LZ compression.</p>
            <p>It should round-trip perfectly through encode and decode.</p>
            <ul>
                <li>Item 1: Testing basic HTML elements</li>
                <li>Item 2: Testing repeated patterns</li>
                <li>Item 3: Testing various character types</li>
                <li>Item 4: Testing whitespace handling</li>
                <li>Item 5: Testing special characters &amp; &lt; &gt;</li>
            </ul>
        </div>
        <div class="footer">&copy; 2026 BOOM Format</div>
    </div>
</body>
</html>`

	// Test at multiple quality levels
	for q := 1; q <= 8; q++ {
		encoded, err := TextEncode(html, q)
		if err != nil {
			t.Fatalf("Q%d TextEncode error: %v", q, err)
		}

		decoded, err := TextDecode(encoded)
		if err != nil {
			t.Fatalf("Q%d TextDecode error: %v", q, err)
		}

		if decoded != html {
			t.Errorf("Q%d round-trip failed: got %d bytes, want %d bytes", q, len(decoded), len(html))
		} else {
			ratio := float64(len(encoded)) * 100 / float64(len(html))
			t.Logf("Q%d: %d -> %d (%.1f%%)", q, len(html), len(encoded), ratio)
		}
	}
}

// TestTextLZJavaScriptRoundTrip tests with JS-like content.
func TestTextLZJavaScriptRoundTrip(t *testing.T) {
	js := `(function() {
    'use strict';
    var BOOM = BOOM || {};
    BOOM.version = '2.0.0';
    BOOM.config = { quality: 6, windowSize: 65536, hashChainLen: 48 };

    BOOM.encode = function(data, options) {
        options = options || {};
        var quality = options.quality || BOOM.config.quality;
        var windowSize = options.windowSize || BOOM.config.windowSize;
        var hashChainLen = options.hashChainLen || BOOM.config.hashChainLen;

        // Tokenize the input data
        var tokens = BOOM.tokenize(data, windowSize, hashChainLen);

        // Build frequency tables
        var tagCounts = new Array(109).fill(0);
        var litCounts = new Array(256).fill(0);
        var distCounts = new Array(22).fill(0);

        for (var i = 0; i < tokens.length; i++) {
            var token = tokens[i];
            if (token.type === 'lit') {
                tagCounts[0]++;
                litCounts[token.byte]++;
            } else {
                var lenCode = BOOM.getLenCode(token.length);
                var jointTag = BOOM.getJointTag(token.repIdx, lenCode);
                tagCounts[jointTag]++;
            }
        }

        // rANS encode
        var tagTable = BOOM.buildFreqTable(tagCounts);
        var litTable = BOOM.buildFreqTable(litCounts);
        var distTable = BOOM.buildFreqTable(distCounts);

        return BOOM.pack(tokens, tagTable, litTable, distTable);
    };

    BOOM.decode = function(data) {
        // Validate header
        if (data[0] !== 0x42 || data[1] !== 0x4F || data[2] !== 0x4F || data[3] !== 0x4D) {
            throw new Error('Invalid BOOM header');
        }
        return BOOM.decompress(data);
    };

    if (typeof module !== 'undefined') module.exports = BOOM;
})();
`
	// Repeat to get a decent size
	input := strings.Repeat(js, 3)

	encoded, err := TextEncode(input, 6)
	if err != nil {
		t.Fatalf("TextEncode error: %v", err)
	}

	decoded, err := TextDecode(encoded)
	if err != nil {
		t.Fatalf("TextDecode error: %v", err)
	}

	if decoded != input {
		t.Errorf("JS round-trip failed: got %d bytes, want %d bytes", len(decoded), len(input))
	}

	ratio := float64(len(encoded)) * 100 / float64(len(input))
	t.Logf("JS: %d -> %d (%.1f%%)", len(input), len(encoded), ratio)
}

// TestTextLZEmptyInput tests edge case of empty input.
func TestTextLZEmptyInput(t *testing.T) {
	encoded, err := TextEncode("", 6)
	if err != nil {
		t.Fatalf("TextEncode error: %v", err)
	}

	decoded, err := TextDecode(encoded)
	if err != nil {
		t.Fatalf("TextDecode error: %v", err)
	}

	if decoded != "" {
		t.Errorf("empty input round-trip failed: got %q", decoded)
	}
}

// TestTextLZAllQualities tests all quality levels produce valid output.
func TestTextLZAllQualities(t *testing.T) {
	input := strings.Repeat("ABCDEFGHIJKLMNOPQRSTUVWXYZ abcdefghijklmnopqrstuvwxyz 0123456789 ", 100)

	for q := 1; q <= 8; q++ {
		t.Run(strings.Repeat("Q", 1)+string(rune('0'+q)), func(t *testing.T) {
			encoded, err := TextEncode(input, q)
			if err != nil {
				t.Fatalf("Q%d encode error: %v", q, err)
			}

			decoded, err := TextDecode(encoded)
			if err != nil {
				t.Fatalf("Q%d decode error: %v", q, err)
			}

			if decoded != input {
				t.Errorf("Q%d round-trip mismatch", q)
			}
		})
	}
}

// TestTextLZInvalidHeader tests that invalid headers are rejected.
func TestTextLZInvalidHeader(t *testing.T) {
	_, err := TextDecode([]byte{0x00, 0x00, 0x00, 0x00, 0x02, 0x01, 0x00})
	if err == nil {
		t.Error("expected error for invalid magic")
	}

	_, err = TextDecode([]byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x01, 0x00})
	if err == nil {
		t.Error("expected error for wrong version")
	}

	_, err = TextDecode([]byte{0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x03, 0x00})
	if err == nil {
		t.Error("expected error for wrong flag")
	}
}

// TestTextLZLargerContent tests with larger content to exercise more code paths.
func TestTextLZLargerContent(t *testing.T) {
	// Build a larger test with mixed content patterns
	var sb strings.Builder
	for i := 0; i < 500; i++ {
		switch i % 5 {
		case 0:
			sb.WriteString("<div class=\"item-" + strings.Repeat("x", i%10+1) + "\">\n")
		case 1:
			sb.WriteString("  <p>Content block " + strings.Repeat("text ", i%20+1) + "</p>\n")
		case 2:
			sb.WriteString("  <span style=\"color: #333; font-size: 14px;\">" + strings.Repeat("data", i%5+1) + "</span>\n")
		case 3:
			sb.WriteString("  <a href=\"/page/" + strings.Repeat("path/", i%3+1) + "\">Link</a>\n")
		case 4:
			sb.WriteString("</div>\n")
		}
	}
	input := sb.String()

	for _, q := range []int{1, 4, 6, 8} {
		encoded, err := TextEncode(input, q)
		if err != nil {
			t.Fatalf("Q%d encode error: %v", q, err)
		}

		decoded, err := TextDecode(encoded)
		if err != nil {
			t.Fatalf("Q%d decode error: %v", q, err)
		}

		if decoded != input {
			t.Errorf("Q%d round-trip mismatch: got %d bytes, want %d bytes", q, len(decoded), len(input))
		}

		ratio := float64(len(encoded)) * 100 / float64(len(input))
		t.Logf("Q%d: %d -> %d (%.1f%%)", q, len(input), len(encoded), ratio)
	}
}
