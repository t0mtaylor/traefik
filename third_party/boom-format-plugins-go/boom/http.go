// Package boom HTTP helpers for BOOM format
// Provides easy-to-use HTTP client and server utilities
package boom

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// BoomMode represents the serialization mode for HTTP requests/responses
type BoomMode string

const (
	// ModeBinary uses BOOM binary format (smallest size)
	ModeBinary BoomMode = "boom-binary"
	// ModeText uses BOOM text format (human-readable)
	ModeText BoomMode = "boom-text"
	// ModeJSON uses standard JSON format (debugging)
	ModeJSON BoomMode = "json"
)

// ContentType returns the HTTP Content-Type for the given mode
func (m BoomMode) ContentType() string {
	switch m {
	case ModeBinary:
		return "application/x-boom"
	case ModeText:
		return "application/x-boom-text"
	case ModeJSON:
		return "application/json"
	default:
		return "application/x-boom"
	}
}

// Content type constants
const (
	ContentTypeBoomBinary = "application/x-boom"
	ContentTypeBoomText   = "application/x-boom-text"
	ContentTypeJSON       = "application/json"
)

// Header constants for threshold negotiation.
// Servers announce their policy, clients can hint expected payload size.
// NOTE: The threshold system is OPTIONAL - BOOM aims to be faster than JSON always.
// Use thresholds when you need to optimize for very small payloads where JSON's
// native C++ implementation may have an edge.
const (
	// HeaderMinSize - Server announces minimum payload size for BOOM (below this, JSON acceptable)
	HeaderMinSize = "X-Boom-Min-Size"
	// HeaderPreferSize - Server announces payload size where BOOM is preferred
	HeaderPreferSize = "X-Boom-Prefer-Size"
	// HeaderForceSize - Server announces payload size where BOOM is required
	HeaderForceSize = "X-Boom-Force-Size"
	// HeaderExpectedSize - Client hints expected payload size: 'large', 'small', or byte count
	HeaderExpectedSize = "X-Boom-Expected-Size"
	// HeaderFormat - Server response indicates format used
	HeaderFormat = "X-Boom-Format"
	// HeaderReason - Server explains why format was chosen
	HeaderReason = "X-Boom-Reason"
)

// Default threshold values based on benchmark data:
// - Below 1KB: JSON is often faster (native C++ implementation)
// - 1KB-10KB: Depends on structure (BOOM better for tabular)
// - 10KB-100KB: BOOM consistently faster
// - Above 100KB: BOOM significantly faster (40-70% smaller, 2-5x faster decode)
const (
	// DefaultMinSize - Below this, use JSON (1KB)
	DefaultMinSize = 1024
	// DefaultPreferSize - Above this, prefer BOOM (10KB)
	DefaultPreferSize = 10240
	// DefaultForceSize - Above this, always use BOOM (100KB)
	DefaultForceSize = 102400
)

// ThresholdConfig configures automatic format selection based on payload size.
// NOTE: This is OPTIONAL - BOOM aims to be faster than JSON always.
type ThresholdConfig struct {
	// MinSize - Below this size in bytes, use JSON (default: 1024)
	MinSize int
	// PreferSize - Above this size in bytes, prefer BOOM (default: 10240)
	PreferSize int
	// ForceSize - Above this size in bytes, always use BOOM (default: 102400)
	ForceSize int
	// AutoDetect - Enable automatic format detection (default: true)
	AutoDetect bool
	// RespectClientHint - Honor client X-Boom-Expected-Size hints (default: true)
	RespectClientHint bool
}

// DefaultThresholdConfig returns the default threshold configuration.
func DefaultThresholdConfig() ThresholdConfig {
	return ThresholdConfig{
		MinSize:           DefaultMinSize,
		PreferSize:        DefaultPreferSize,
		ForceSize:         DefaultForceSize,
		AutoDetect:        true,
		RespectClientHint: true,
	}
}

// SelectFormat returns the optimal format based on payload size and configuration.
// Returns the recommended BoomMode and a reason string explaining the selection.
//
// Example:
//
//	mode, reason := SelectFormat(500, nil, "")
//	// mode: ModeJSON, reason: "size-below-threshold"
//
//	mode, reason := SelectFormat(200000, nil, "")
//	// mode: ModeBinary, reason: "size-above-force"
//
//	mode, reason := SelectFormat(500, nil, "large")
//	// mode: ModeBinary, reason: "client-hint"
func SelectFormat(payloadSize int, config *ThresholdConfig, clientHint string) (mode BoomMode, reason string) {
	cfg := DefaultThresholdConfig()
	if config != nil {
		if config.MinSize > 0 {
			cfg.MinSize = config.MinSize
		}
		if config.PreferSize > 0 {
			cfg.PreferSize = config.PreferSize
		}
		if config.ForceSize > 0 {
			cfg.ForceSize = config.ForceSize
		}
		cfg.AutoDetect = config.AutoDetect
		cfg.RespectClientHint = config.RespectClientHint
	}

	// If auto-detect is disabled, use binary mode (BOOM default)
	if !cfg.AutoDetect {
		return ModeBinary, "auto-detect-disabled"
	}

	// Check client hint first (if enabled and provided)
	if cfg.RespectClientHint && clientHint != "" {
		if clientHint == "large" {
			return ModeBinary, "client-hint"
		}
		if clientHint == "small" {
			return ModeJSON, "client-hint"
		}
		// Try to parse as byte count
		var hintSize int
		if _, err := fmt.Sscanf(clientHint, "%d", &hintSize); err == nil {
			if hintSize >= cfg.PreferSize {
				return ModeBinary, "client-hint"
			}
			if hintSize < cfg.MinSize {
				return ModeJSON, "client-hint"
			}
			// Middle range (between minSize and preferSize): use BOOM
			return ModeBinary, "client-hint"
		}
	}

	// Select based on payload size
	if payloadSize < cfg.MinSize {
		return ModeJSON, "size-below-threshold"
	}
	if payloadSize >= cfg.ForceSize {
		return ModeBinary, "size-above-force"
	}
	if payloadSize >= cfg.PreferSize {
		return ModeBinary, "size-above-prefer"
	}

	// In the middle range (minSize <= size < preferSize), use binary as default
	return ModeBinary, "default"
}

// EstimateSize estimates the encoded size of a value (for format selection before encoding).
// This is a fast approximation - actual encoded size may vary slightly.
func EstimateSize(value interface{}) int {
	return estimateSizeRecursive(value, 0)
}

func estimateSizeRecursive(value interface{}, depth int) int {
	if depth > 64 {
		return 10 // Prevent stack overflow
	}

	if value == nil {
		return 1
	}

	switch v := value.(type) {
	case bool:
		return 1
	case int:
		return estimateIntSize(int64(v))
	case int8:
		return 2
	case int16:
		return 3
	case int32:
		return 5
	case int64:
		return estimateIntSize(v)
	case uint:
		return estimateUintSize(uint64(v))
	case uint8:
		return 2
	case uint16:
		return 3
	case uint32:
		return 5
	case uint64:
		return estimateUintSize(v)
	case float32:
		return 5
	case float64:
		return 9
	case string:
		return 2 + len(v) // type + varint + chars
	case []byte:
		return 2 + len(v)
	case []interface{}:
		size := 2 // type + length varint
		for _, item := range v {
			size += estimateSizeRecursive(item, depth+1)
		}
		return size
	case map[string]interface{}:
		size := 2 // type + count varint
		for key, val := range v {
			size += 2 + len(key) // key string
			size += estimateSizeRecursive(val, depth+1)
		}
		return size
	default:
		return 10 // fallback
	}
}

func estimateIntSize(val int64) int {
	if val >= -128 && val <= 127 {
		return 2
	}
	if val >= -32768 && val <= 32767 {
		return 3
	}
	if val >= -2147483648 && val <= 2147483647 {
		return 5
	}
	return 9
}

func estimateUintSize(val uint64) int {
	if val <= 255 {
		return 2
	}
	if val <= 65535 {
		return 3
	}
	if val <= 4294967295 {
		return 5
	}
	return 9
}

// CreateThresholdHeaders creates headers for server responses announcing threshold policy.
//
// Example:
//
//	// In HTTP handler
//	headers := CreateThresholdHeaders(nil)
//	for k, v := range headers {
//	    w.Header().Set(k, v)
//	}
func CreateThresholdHeaders(config *ThresholdConfig) map[string]string {
	cfg := DefaultThresholdConfig()
	if config != nil {
		if config.MinSize > 0 {
			cfg.MinSize = config.MinSize
		}
		if config.PreferSize > 0 {
			cfg.PreferSize = config.PreferSize
		}
		if config.ForceSize > 0 {
			cfg.ForceSize = config.ForceSize
		}
	}

	return map[string]string{
		HeaderMinSize:    fmt.Sprintf("%d", cfg.MinSize),
		HeaderPreferSize: fmt.Sprintf("%d", cfg.PreferSize),
		HeaderForceSize:  fmt.Sprintf("%d", cfg.ForceSize),
	}
}

// ParseThresholdHeaders parses threshold configuration from response headers.
// Returns nil if no threshold headers are present.
func ParseThresholdHeaders(headers http.Header) *ThresholdConfig {
	minSize := headers.Get(HeaderMinSize)
	preferSize := headers.Get(HeaderPreferSize)
	forceSize := headers.Get(HeaderForceSize)

	if minSize == "" && preferSize == "" && forceSize == "" {
		return nil
	}

	result := &ThresholdConfig{
		AutoDetect:        true,
		RespectClientHint: true,
	}

	if minSize != "" {
		fmt.Sscanf(minSize, "%d", &result.MinSize)
	}
	if preferSize != "" {
		fmt.Sscanf(preferSize, "%d", &result.PreferSize)
	}
	if forceSize != "" {
		fmt.Sscanf(forceSize, "%d", &result.ForceSize)
	}

	return result
}

// Common errors
var (
	ErrUnsupportedContentType = errors.New("boom: unsupported content type")
	ErrInvalidResponse        = errors.New("boom: invalid response")
)

// Client is an HTTP client that automatically handles BOOM encoding/decoding
type Client struct {
	httpClient *http.Client
	mode       BoomMode
	baseURL    string
	headers    map[string]string
	encoder    *Encoder
	decoder    *Decoder
	// threshold enables automatic format selection based on payload size (OPTIONAL)
	threshold *ThresholdConfig
}

// ClientOption is a function that configures a Client
type ClientOption func(*Client)

// WithHTTPClient sets a custom HTTP client
func WithHTTPClient(c *http.Client) ClientOption {
	return func(client *Client) {
		client.httpClient = c
	}
}

// WithMode sets the default boom mode
func WithMode(mode BoomMode) ClientOption {
	return func(client *Client) {
		client.mode = mode
	}
}

// WithBaseURL sets the base URL for all requests
func WithBaseURL(url string) ClientOption {
	return func(client *Client) {
		client.baseURL = url
	}
}

// WithHeader adds a default header to all requests
func WithHeader(key, value string) ClientOption {
	return func(client *Client) {
		client.headers[key] = value
	}
}

// WithThreshold enables automatic format selection based on payload size.
// NOTE: This is OPTIONAL - BOOM aims to be faster than JSON always.
// Use this when you need to optimize for very small payloads.
func WithThreshold(config ThresholdConfig) ClientOption {
	return func(client *Client) {
		client.threshold = &config
	}
}

// NewClient creates a new BOOM-aware HTTP client
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		httpClient: http.DefaultClient,
		mode:       ModeBinary,
		headers:    make(map[string]string),
		encoder:    NewEncoder(),
		decoder:    NewDecoder(),
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// SetMode changes the serialization mode
func (c *Client) SetMode(mode BoomMode) {
	c.mode = mode
}

// GetMode returns the current serialization mode
func (c *Client) GetMode() BoomMode {
	return c.mode
}

// GetThreshold returns the current threshold configuration, or nil if not set.
func (c *Client) GetThreshold() *ThresholdConfig {
	return c.threshold
}

// SetThreshold sets the threshold configuration for automatic format selection.
// Pass nil to disable threshold-based selection.
func (c *Client) SetThreshold(config *ThresholdConfig) {
	c.threshold = config
}

// Request makes an HTTP request with BOOM encoding
// If threshold configuration is set, automatically selects format based on payload size.
func (c *Client) Request(method, url string, body interface{}) (interface{}, error) {
	mode := c.mode
	// If threshold is configured, select format based on estimated payload size
	if c.threshold != nil && body != nil {
		estimatedSize := EstimateSize(body)
		mode, _ = SelectFormat(estimatedSize, c.threshold, "")
	}
	return c.RequestWithMode(method, url, body, mode)
}

// RequestWithMode makes an HTTP request with a specific mode
func (c *Client) RequestWithMode(method, url string, body interface{}, mode BoomMode) (interface{}, error) {
	fullURL := c.baseURL + url

	var bodyReader io.Reader
	if body != nil {
		encoded, err := c.encodeBody(body, mode)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequest(method, fullURL, bodyReader)
	if err != nil {
		return nil, err
	}

	// Set content type
	contentType := mode.ContentType()
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", contentType)

	// Add default headers
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return c.decodeResponse(resp)
}

// Get makes a GET request
func (c *Client) Get(url string) (interface{}, error) {
	return c.Request(http.MethodGet, url, nil)
}

// Post makes a POST request
func (c *Client) Post(url string, body interface{}) (interface{}, error) {
	return c.Request(http.MethodPost, url, body)
}

// Put makes a PUT request
func (c *Client) Put(url string, body interface{}) (interface{}, error) {
	return c.Request(http.MethodPut, url, body)
}

// Patch makes a PATCH request
func (c *Client) Patch(url string, body interface{}) (interface{}, error) {
	return c.Request(http.MethodPatch, url, body)
}

// Delete makes a DELETE request
func (c *Client) Delete(url string) (interface{}, error) {
	return c.Request(http.MethodDelete, url, nil)
}

func (c *Client) encodeBody(body interface{}, mode BoomMode) ([]byte, error) {
	switch mode {
	case ModeBinary:
		return c.encoder.Encode(body)
	case ModeJSON:
		return json.Marshal(body)
	case ModeText:
		// Text mode not fully implemented in Go yet, fall back to JSON
		return json.Marshal(body)
	default:
		return c.encoder.Encode(body)
	}
}

func (c *Client) decodeResponse(resp *http.Response) (interface{}, error) {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	contentType := resp.Header.Get("Content-Type")

	switch contentType {
	case ContentTypeBoomBinary, "application/x-boom; charset=utf-8":
		return c.decoder.Decode(body)
	case ContentTypeJSON, "application/json; charset=utf-8":
		var result interface{}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, err
		}
		return result, nil
	case ContentTypeBoomText:
		// Text mode not fully implemented in Go yet
		return nil, ErrUnsupportedContentType
	default:
		// Try BOOM binary first, fall back to JSON
		if IsValidBoom(body) {
			return c.decoder.Decode(body)
		}
		var result interface{}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, err
		}
		return result, nil
	}
}

// StreamDecoder decodes length-prefixed BOOM messages from a stream
type StreamDecoder struct {
	buffer  []byte
	decoder *Decoder
}

// NewStreamDecoder creates a new stream decoder
func NewStreamDecoder() *StreamDecoder {
	return &StreamDecoder{
		buffer:  make([]byte, 0, 4096),
		decoder: NewDecoder(),
	}
}

// Push adds data to the stream decoder and returns decoded messages
func (s *StreamDecoder) Push(data []byte) ([]interface{}, error) {
	s.buffer = append(s.buffer, data...)
	return s.extractMessages()
}

// HasPending returns true if there's pending data in the buffer
func (s *StreamDecoder) HasPending() bool {
	return len(s.buffer) > 0
}

// Clear clears the pending buffer
func (s *StreamDecoder) Clear() {
	s.buffer = s.buffer[:0]
}

func (s *StreamDecoder) extractMessages() ([]interface{}, error) {
	var messages []interface{}

	for len(s.buffer) >= 4 {
		// Read length prefix (4 bytes, little-endian)
		msgLen := binary.LittleEndian.Uint32(s.buffer[:4])

		// Check if we have the full message
		if len(s.buffer) < 4+int(msgLen) {
			break
		}

		// Extract and decode message
		msgData := s.buffer[4 : 4+msgLen]
		decoded, err := s.decoder.Decode(msgData)
		if err != nil {
			return messages, err
		}

		messages = append(messages, decoded)

		// Remove processed data from buffer
		s.buffer = s.buffer[4+msgLen:]
	}

	return messages, nil
}

// EncodeWithLength encodes a value with a 4-byte length prefix
func EncodeWithLength(v interface{}) ([]byte, error) {
	encoded, err := Encode(v)
	if err != nil {
		return nil, err
	}

	result := make([]byte, 4+len(encoded))
	binary.LittleEndian.PutUint32(result[:4], uint32(len(encoded)))
	copy(result[4:], encoded)

	return result, nil
}

// Handler wraps an HTTP handler to automatically handle BOOM encoding/decoding
type Handler struct {
	handler func(interface{}) (interface{}, error)
	mode    BoomMode
}

// NewHandler creates a new BOOM-aware HTTP handler
func NewHandler(handler func(interface{}) (interface{}, error), mode BoomMode) *Handler {
	return &Handler{
		handler: handler,
		mode:    mode,
	}
}

// ServeHTTP implements http.Handler
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Determine response mode from Accept header or use default
	accept := r.Header.Get("Accept")
	responseMode := h.mode
	switch accept {
	case ContentTypeBoomBinary:
		responseMode = ModeBinary
	case ContentTypeBoomText:
		responseMode = ModeText
	case ContentTypeJSON:
		responseMode = ModeJSON
	}

	// Decode request body
	var input interface{}
	if r.Body != nil && r.ContentLength > 0 {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		contentType := r.Header.Get("Content-Type")
		switch contentType {
		case ContentTypeBoomBinary:
			decoded, err := Decode(body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			input = decoded
		case ContentTypeJSON:
			if err := json.Unmarshal(body, &input); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		default:
			// Try BOOM first, then JSON
			if IsValidBoom(body) {
				decoded, err := Decode(body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				input = decoded
			} else {
				if err := json.Unmarshal(body, &input); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
			}
		}
	}

	// Call handler
	result, err := h.handler(input)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Encode response
	var response []byte
	switch responseMode {
	case ModeBinary:
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		response, err = Encode(result)
	case ModeJSON:
		w.Header().Set("Content-Type", ContentTypeJSON)
		response, err = json.Marshal(result)
	case ModeText:
		// Text mode not fully implemented, fall back to JSON
		w.Header().Set("Content-Type", ContentTypeJSON)
		response, err = json.Marshal(result)
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Write(response)
}

// Middleware returns HTTP middleware that auto-detects and handles BOOM format
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Set CORS headers for BOOM content types
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Type")

		next.ServeHTTP(w, r)
	})
}
