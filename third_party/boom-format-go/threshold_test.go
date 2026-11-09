package boom

import (
	"net/http"
	"testing"
)

// TestSelectFormat tests format selection at various payload sizes
func TestSelectFormat(t *testing.T) {
	tests := []struct {
		name         string
		payloadSize  int
		config       *ThresholdConfig
		clientHint   string
		expectedMode BoomMode
		expectedDesc string // description of expected reason
	}{
		// Default config tests
		{
			name:         "below min size uses JSON",
			payloadSize:  500,
			config:       nil,
			clientHint:   "",
			expectedMode: ModeJSON,
			expectedDesc: "size-below-threshold",
		},
		{
			name:         "at min size uses BOOM",
			payloadSize:  1024,
			config:       nil,
			clientHint:   "",
			expectedMode: ModeBinary,
			expectedDesc: "default",
		},
		{
			name:         "between min and prefer uses BOOM",
			payloadSize:  5000,
			config:       nil,
			clientHint:   "",
			expectedMode: ModeBinary,
			expectedDesc: "default",
		},
		{
			name:         "above prefer size uses BOOM",
			payloadSize:  15000,
			config:       nil,
			clientHint:   "",
			expectedMode: ModeBinary,
			expectedDesc: "size-above-prefer",
		},
		{
			name:         "above force size uses BOOM",
			payloadSize:  200000,
			config:       nil,
			clientHint:   "",
			expectedMode: ModeBinary,
			expectedDesc: "size-above-force",
		},
		// Client hint tests
		{
			name:         "client hint 'large' overrides size",
			payloadSize:  500,
			config:       nil,
			clientHint:   "large",
			expectedMode: ModeBinary,
			expectedDesc: "client-hint",
		},
		{
			name:         "client hint 'small' overrides size",
			payloadSize:  200000,
			config:       nil,
			clientHint:   "small",
			expectedMode: ModeJSON,
			expectedDesc: "client-hint",
		},
		{
			name:         "client hint byte count large",
			payloadSize:  500,
			config:       nil,
			clientHint:   "50000",
			expectedMode: ModeBinary,
			expectedDesc: "client-hint",
		},
		{
			name:         "client hint byte count small",
			payloadSize:  50000,
			config:       nil,
			clientHint:   "100",
			expectedMode: ModeJSON,
			expectedDesc: "client-hint",
		},
		// Custom config tests
		{
			name:        "custom min size",
			payloadSize: 1500,
			config: &ThresholdConfig{
				MinSize:    2048,
				AutoDetect: true, // Must explicitly set to true
			},
			clientHint:   "",
			expectedMode: ModeJSON,
			expectedDesc: "size-below-threshold",
		},
		{
			name:        "auto-detect disabled",
			payloadSize: 100,
			config: &ThresholdConfig{
				AutoDetect: false,
			},
			clientHint:   "",
			expectedMode: ModeBinary,
			expectedDesc: "auto-detect-disabled",
		},
		{
			name:        "respect client hint disabled",
			payloadSize: 500,
			config: &ThresholdConfig{
				RespectClientHint: false,
				AutoDetect:        true, // Must explicitly set to true
			},
			clientHint:   "large",
			expectedMode: ModeJSON, // Should ignore hint
			expectedDesc: "size-below-threshold",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mode, reason := SelectFormat(tt.payloadSize, tt.config, tt.clientHint)
			if mode != tt.expectedMode {
				t.Errorf("SelectFormat() mode = %v, want %v (reason: %s)", mode, tt.expectedMode, reason)
			}
			if reason != tt.expectedDesc {
				t.Errorf("SelectFormat() reason = %v, want %v", reason, tt.expectedDesc)
			}
		})
	}
}

// TestDefaultThresholdConfig tests default configuration values
func TestDefaultThresholdConfig(t *testing.T) {
	cfg := DefaultThresholdConfig()

	if cfg.MinSize != DefaultMinSize {
		t.Errorf("MinSize = %d, want %d", cfg.MinSize, DefaultMinSize)
	}
	if cfg.PreferSize != DefaultPreferSize {
		t.Errorf("PreferSize = %d, want %d", cfg.PreferSize, DefaultPreferSize)
	}
	if cfg.ForceSize != DefaultForceSize {
		t.Errorf("ForceSize = %d, want %d", cfg.ForceSize, DefaultForceSize)
	}
	if !cfg.AutoDetect {
		t.Error("AutoDetect should be true by default")
	}
	if !cfg.RespectClientHint {
		t.Error("RespectClientHint should be true by default")
	}
}

// TestCreateThresholdHeaders tests header creation
func TestCreateThresholdHeaders(t *testing.T) {
	t.Run("default config", func(t *testing.T) {
		headers := CreateThresholdHeaders(nil)

		if headers[HeaderMinSize] != "1024" {
			t.Errorf("HeaderMinSize = %s, want 1024", headers[HeaderMinSize])
		}
		if headers[HeaderPreferSize] != "10240" {
			t.Errorf("HeaderPreferSize = %s, want 10240", headers[HeaderPreferSize])
		}
		if headers[HeaderForceSize] != "102400" {
			t.Errorf("HeaderForceSize = %s, want 102400", headers[HeaderForceSize])
		}
	})

	t.Run("custom config", func(t *testing.T) {
		config := &ThresholdConfig{
			MinSize:    2048,
			PreferSize: 20480,
			ForceSize:  204800,
		}
		headers := CreateThresholdHeaders(config)

		if headers[HeaderMinSize] != "2048" {
			t.Errorf("HeaderMinSize = %s, want 2048", headers[HeaderMinSize])
		}
		if headers[HeaderPreferSize] != "20480" {
			t.Errorf("HeaderPreferSize = %s, want 20480", headers[HeaderPreferSize])
		}
		if headers[HeaderForceSize] != "204800" {
			t.Errorf("HeaderForceSize = %s, want 204800", headers[HeaderForceSize])
		}
	})
}

// TestParseThresholdHeaders tests header parsing
func TestParseThresholdHeaders(t *testing.T) {
	t.Run("no headers returns nil", func(t *testing.T) {
		headers := http.Header{}
		result := ParseThresholdHeaders(headers)
		if result != nil {
			t.Error("Expected nil when no threshold headers present")
		}
	})

	t.Run("all headers present", func(t *testing.T) {
		headers := http.Header{}
		headers.Set(HeaderMinSize, "2048")
		headers.Set(HeaderPreferSize, "20480")
		headers.Set(HeaderForceSize, "204800")

		result := ParseThresholdHeaders(headers)
		if result == nil {
			t.Fatal("Expected non-nil result")
		}
		if result.MinSize != 2048 {
			t.Errorf("MinSize = %d, want 2048", result.MinSize)
		}
		if result.PreferSize != 20480 {
			t.Errorf("PreferSize = %d, want 20480", result.PreferSize)
		}
		if result.ForceSize != 204800 {
			t.Errorf("ForceSize = %d, want 204800", result.ForceSize)
		}
	})

	t.Run("partial headers", func(t *testing.T) {
		headers := http.Header{}
		headers.Set(HeaderMinSize, "4096")

		result := ParseThresholdHeaders(headers)
		if result == nil {
			t.Fatal("Expected non-nil result")
		}
		if result.MinSize != 4096 {
			t.Errorf("MinSize = %d, want 4096", result.MinSize)
		}
		if result.PreferSize != 0 {
			t.Errorf("PreferSize = %d, want 0 (not set)", result.PreferSize)
		}
	})
}

// TestEstimateSize tests size estimation for various types
func TestEstimateSize(t *testing.T) {
	tests := []struct {
		name     string
		value    interface{}
		minSize  int
		maxSize  int
	}{
		{
			name:    "nil",
			value:   nil,
			minSize: 1,
			maxSize: 1,
		},
		{
			name:    "bool",
			value:   true,
			minSize: 1,
			maxSize: 1,
		},
		{
			name:    "small int",
			value:   int64(42),
			minSize: 2,
			maxSize: 2,
		},
		{
			name:    "medium int",
			value:   int64(1000),
			minSize: 3,
			maxSize: 3,
		},
		{
			name:    "large int",
			value:   int64(100000),
			minSize: 5,
			maxSize: 5,
		},
		{
			name:    "float64",
			value:   3.14159,
			minSize: 9,
			maxSize: 9,
		},
		{
			name:    "short string",
			value:   "hello",
			minSize: 7,  // 2 + 5
			maxSize: 10, // Allow some overhead
		},
		{
			name:    "empty array",
			value:   []interface{}{},
			minSize: 2,
			maxSize: 2,
		},
		{
			name:    "array with items",
			value:   []interface{}{int64(1), int64(2), int64(3)},
			minSize: 8, // 2 + 3*2
			maxSize: 10,
		},
		{
			name:    "empty object",
			value:   map[string]interface{}{},
			minSize: 2,
			maxSize: 2,
		},
		{
			name: "object with keys",
			value: map[string]interface{}{
				"name": "test",
				"id":   int64(42),
			},
			minSize: 15,
			maxSize: 25,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size := EstimateSize(tt.value)
			if size < tt.minSize || size > tt.maxSize {
				t.Errorf("EstimateSize() = %d, want between %d and %d", size, tt.minSize, tt.maxSize)
			}
		})
	}
}

// TestEstimateSizeDeepNesting tests size estimation with deep nesting
func TestEstimateSizeDeepNesting(t *testing.T) {
	// Create deeply nested structure (should not stack overflow)
	var nested interface{}
	nested = map[string]interface{}{"value": int64(1)}
	for i := 0; i < 100; i++ {
		nested = map[string]interface{}{"child": nested}
	}

	// Should not panic and should return a reasonable estimate
	size := EstimateSize(nested)
	if size < 100 {
		t.Errorf("EstimateSize() for deep nesting = %d, expected much larger", size)
	}
}

// TestClientWithThreshold tests client with threshold configuration
func TestClientWithThreshold(t *testing.T) {
	t.Run("client with default threshold", func(t *testing.T) {
		client := NewClient(WithThreshold(DefaultThresholdConfig()))

		threshold := client.GetThreshold()
		if threshold == nil {
			t.Fatal("Expected non-nil threshold")
		}
		if threshold.MinSize != DefaultMinSize {
			t.Errorf("MinSize = %d, want %d", threshold.MinSize, DefaultMinSize)
		}
	})

	t.Run("client with custom threshold", func(t *testing.T) {
		config := ThresholdConfig{
			MinSize:    2048,
			PreferSize: 20480,
			ForceSize:  204800,
		}
		client := NewClient(WithThreshold(config))

		threshold := client.GetThreshold()
		if threshold == nil {
			t.Fatal("Expected non-nil threshold")
		}
		if threshold.MinSize != 2048 {
			t.Errorf("MinSize = %d, want 2048", threshold.MinSize)
		}
	})

	t.Run("client without threshold", func(t *testing.T) {
		client := NewClient()

		threshold := client.GetThreshold()
		if threshold != nil {
			t.Error("Expected nil threshold for client without threshold config")
		}
	})

	t.Run("set threshold after creation", func(t *testing.T) {
		client := NewClient()

		config := &ThresholdConfig{MinSize: 512}
		client.SetThreshold(config)

		threshold := client.GetThreshold()
		if threshold == nil {
			t.Fatal("Expected non-nil threshold")
		}
		if threshold.MinSize != 512 {
			t.Errorf("MinSize = %d, want 512", threshold.MinSize)
		}

		// Clear threshold
		client.SetThreshold(nil)
		if client.GetThreshold() != nil {
			t.Error("Expected nil threshold after clearing")
		}
	})
}

// TestHeaderConstants tests that header constants match expected values
func TestHeaderConstants(t *testing.T) {
	if HeaderMinSize != "X-Boom-Min-Size" {
		t.Errorf("HeaderMinSize = %s, want X-Boom-Min-Size", HeaderMinSize)
	}
	if HeaderPreferSize != "X-Boom-Prefer-Size" {
		t.Errorf("HeaderPreferSize = %s, want X-Boom-Prefer-Size", HeaderPreferSize)
	}
	if HeaderForceSize != "X-Boom-Force-Size" {
		t.Errorf("HeaderForceSize = %s, want X-Boom-Force-Size", HeaderForceSize)
	}
	if HeaderExpectedSize != "X-Boom-Expected-Size" {
		t.Errorf("HeaderExpectedSize = %s, want X-Boom-Expected-Size", HeaderExpectedSize)
	}
	if HeaderFormat != "X-Boom-Format" {
		t.Errorf("HeaderFormat = %s, want X-Boom-Format", HeaderFormat)
	}
	if HeaderReason != "X-Boom-Reason" {
		t.Errorf("HeaderReason = %s, want X-Boom-Reason", HeaderReason)
	}
}

// TestDefaultThresholdValues tests that default threshold values match spec
func TestDefaultThresholdValues(t *testing.T) {
	if DefaultMinSize != 1024 {
		t.Errorf("DefaultMinSize = %d, want 1024", DefaultMinSize)
	}
	if DefaultPreferSize != 10240 {
		t.Errorf("DefaultPreferSize = %d, want 10240", DefaultPreferSize)
	}
	if DefaultForceSize != 102400 {
		t.Errorf("DefaultForceSize = %d, want 102400", DefaultForceSize)
	}
}

// BenchmarkSelectFormat benchmarks format selection performance
func BenchmarkSelectFormat(b *testing.B) {
	config := DefaultThresholdConfig()

	b.Run("small payload", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			SelectFormat(500, &config, "")
		}
	})

	b.Run("large payload", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			SelectFormat(200000, &config, "")
		}
	})

	b.Run("with client hint", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			SelectFormat(5000, &config, "large")
		}
	})
}

// BenchmarkEstimateSize benchmarks size estimation performance
func BenchmarkEstimateSize(b *testing.B) {
	smallObj := map[string]interface{}{"name": "test", "id": int64(42)}
	largeObj := make(map[string]interface{})
	for i := 0; i < 100; i++ {
		largeObj["field_"+string(rune('a'+i%26))] = "value"
	}

	b.Run("small object", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			EstimateSize(smallObj)
		}
	})

	b.Run("large object", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			EstimateSize(largeObj)
		}
	})
}

// Additional tests for improved coverage

func TestSelectFormatClientHintMiddleValue(t *testing.T) {
	// Test client hint with a byte count in the middle range
	mode, reason := SelectFormat(500, nil, "5000")
	if mode != ModeBinary {
		t.Errorf("SelectFormat() mode = %v, want %v", mode, ModeBinary)
	}
	if reason != "client-hint" {
		t.Errorf("SelectFormat() reason = %v, want client-hint", reason)
	}
}

func TestSelectFormatInvalidClientHint(t *testing.T) {
	// Test with invalid (non-numeric, non-keyword) client hint
	mode, reason := SelectFormat(500, nil, "invalid")
	// Should fall through to size-based selection since hint is invalid
	if mode != ModeJSON {
		t.Errorf("SelectFormat() mode = %v, want %v", mode, ModeJSON)
	}
	if reason != "size-below-threshold" {
		t.Errorf("SelectFormat() reason = %v, want size-below-threshold", reason)
	}
}

func TestSelectFormatCustomPreferSize(t *testing.T) {
	config := &ThresholdConfig{
		PreferSize: 5000,
		AutoDetect: true,
	}
	mode, reason := SelectFormat(6000, config, "")
	if mode != ModeBinary {
		t.Errorf("SelectFormat() mode = %v, want %v", mode, ModeBinary)
	}
	if reason != "size-above-prefer" {
		t.Errorf("SelectFormat() reason = %v, want size-above-prefer", reason)
	}
}

func TestSelectFormatCustomForceSize(t *testing.T) {
	config := &ThresholdConfig{
		ForceSize:  50000,
		AutoDetect: true,
	}
	mode, reason := SelectFormat(60000, config, "")
	if mode != ModeBinary {
		t.Errorf("SelectFormat() mode = %v, want %v", mode, ModeBinary)
	}
	if reason != "size-above-force" {
		t.Errorf("SelectFormat() reason = %v, want size-above-force", reason)
	}
}

func TestEstimateSizeVeryLargeInt64(t *testing.T) {
	// Test int64 that requires full 8 bytes
	size := EstimateSize(int64(9223372036854775807))
	if size != 9 {
		t.Errorf("EstimateSize(max int64) = %d, want 9", size)
	}
}

func TestEstimateSizeVeryLargeUint64(t *testing.T) {
	// Test uint64 that requires full 8 bytes
	size := EstimateSize(uint64(18446744073709551615))
	if size != 9 {
		t.Errorf("EstimateSize(max uint64) = %d, want 9", size)
	}
}

func TestEstimateSizeMediumUint64(t *testing.T) {
	// Test uint64 in medium range (fits in uint32)
	size := EstimateSize(uint64(100000))
	if size != 5 {
		t.Errorf("EstimateSize(uint64(100000)) = %d, want 5", size)
	}
}

func TestEstimateSizeSmallUint64(t *testing.T) {
	// Test uint64 in small range (fits in uint16)
	size := EstimateSize(uint64(1000))
	if size != 3 {
		t.Errorf("EstimateSize(uint64(1000)) = %d, want 3", size)
	}
}

func TestEstimateSizeNegativeInt64(t *testing.T) {
	// Test negative int64 values
	tests := []struct {
		value    int64
		expected int
	}{
		{-100, 2},        // fits in int8
		{-1000, 3},       // fits in int16
		{-100000, 5},     // fits in int32
		{-10000000000, 9}, // requires int64
	}

	for _, tt := range tests {
		size := EstimateSize(tt.value)
		if size != tt.expected {
			t.Errorf("EstimateSize(%d) = %d, want %d", tt.value, size, tt.expected)
		}
	}
}

func TestCreateThresholdHeadersPartial(t *testing.T) {
	// Test with only some values set
	config := &ThresholdConfig{
		MinSize: 512, // Only MinSize set
	}
	headers := CreateThresholdHeaders(config)

	if headers[HeaderMinSize] != "512" {
		t.Errorf("HeaderMinSize = %s, want 512", headers[HeaderMinSize])
	}
	// PreferSize and ForceSize should use defaults
	if headers[HeaderPreferSize] != "10240" {
		t.Errorf("HeaderPreferSize = %s, want 10240", headers[HeaderPreferSize])
	}
	if headers[HeaderForceSize] != "102400" {
		t.Errorf("HeaderForceSize = %s, want 102400", headers[HeaderForceSize])
	}
}
