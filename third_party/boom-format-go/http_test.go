package boom

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBoomModeContentType(t *testing.T) {
	tests := []struct {
		mode     BoomMode
		expected string
	}{
		{ModeBinary, "application/x-boom"},
		{ModeText, "application/x-boom-text"},
		{ModeJSON, "application/json"},
		{BoomMode("unknown"), "application/x-boom"},
	}

	for _, test := range tests {
		result := test.mode.ContentType()
		if result != test.expected {
			t.Errorf("BoomMode(%s).ContentType() = %s, want %s", test.mode, result, test.expected)
		}
	}
}

func TestNewClient(t *testing.T) {
	client := NewClient()
	if client.mode != ModeBinary {
		t.Errorf("Default mode = %s, want %s", client.mode, ModeBinary)
	}
	if client.httpClient != http.DefaultClient {
		t.Error("default HTTP client must be http.DefaultClient")
	}
}

func TestClientWithOptions(t *testing.T) {
	customClient := &http.Client{}
	client := NewClient(
		WithMode(ModeJSON),
		WithBaseURL("https://api.example.com"),
		WithHeader("Authorization", "Bearer token"),
		WithHTTPClient(customClient),
	)

	if client.mode != ModeJSON {
		t.Errorf("mode = %s, want %s", client.mode, ModeJSON)
	}
	if client.baseURL != "https://api.example.com" {
		t.Errorf("baseURL = %s, want https://api.example.com", client.baseURL)
	}
	if client.headers["Authorization"] != "Bearer token" {
		t.Errorf("header Authorization = %s, want Bearer token", client.headers["Authorization"])
	}
	if client.httpClient != customClient {
		t.Error("Custom HTTP client was not set")
	}
}

func TestClientSetGetMode(t *testing.T) {
	client := NewClient()

	client.SetMode(ModeJSON)
	if client.GetMode() != ModeJSON {
		t.Errorf("GetMode() = %s, want %s", client.GetMode(), ModeJSON)
	}

	client.SetMode(ModeBinary)
	if client.GetMode() != ModeBinary {
		t.Errorf("GetMode() = %s, want %s", client.GetMode(), ModeBinary)
	}
}

// echoJSONServer decodes the request body (BOOM or JSON by Content-Type) and
// answers it as application/json, recording what the client sent.
type echoJSONServer struct {
	srv         *httptest.Server
	method      string
	contentType string
	acceptEnc   string
}

func newEchoJSONServer(t *testing.T) *echoJSONServer {
	t.Helper()
	e := &echoJSONServer{}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.method = r.Method
		e.contentType = r.Header.Get("Content-Type")
		e.acceptEnc = r.Header.Get("Accept-Encoding")
		input, err := decodeRequestBody(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if input == nil {
			input = map[string]interface{}{"status": "ok"}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]interface{}{"method": r.Method, "echo": input})
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func TestClientRequestBodyModes(t *testing.T) {
	e := newEchoJSONServer(t)
	payload := map[string]interface{}{"name": "test", "value": int64(42)}

	t.Run("binary mode sends application/x-boom", func(t *testing.T) {
		client := NewClient(WithBaseURL(e.srv.URL))
		result, err := client.Post("/api/test", payload)
		if err != nil {
			t.Fatalf("Post failed: %v", err)
		}
		if e.contentType != ContentTypeBoomBinary {
			t.Fatalf("request Content-Type = %q", e.contentType)
		}
		if e.acceptEnc != "boom" {
			t.Fatalf("request Accept-Encoding = %q, want boom", e.acceptEnc)
		}
		echo := result.(map[string]interface{})["echo"].(map[string]interface{})
		if echo["name"] != "test" || echo["value"] != float64(42) {
			t.Errorf("echo = %v", echo)
		}
	})

	t.Run("json mode sends application/json", func(t *testing.T) {
		client := NewClient(WithBaseURL(e.srv.URL), WithMode(ModeJSON))
		if _, err := client.Post("/api/test", payload); err != nil {
			t.Fatalf("Post failed: %v", err)
		}
		if e.contentType != ContentTypeJSON {
			t.Fatalf("request Content-Type = %q", e.contentType)
		}
	})

	t.Run("text mode falls back to JSON", func(t *testing.T) {
		client := NewClient(WithBaseURL(e.srv.URL), WithMode(ModeText))
		if _, err := client.Post("/api/test", payload); err != nil {
			t.Fatalf("Post failed: %v", err)
		}
		if e.contentType != ContentTypeBoomText {
			t.Fatalf("request Content-Type = %q", e.contentType)
		}
	})

	t.Run("threshold picks JSON for tiny bodies", func(t *testing.T) {
		client := NewClient(WithBaseURL(e.srv.URL), WithThreshold(DefaultThresholdConfig()))
		if _, err := client.Request(http.MethodPost, "/api/test", map[string]interface{}{"a": "b"}); err != nil {
			t.Fatalf("Request failed: %v", err)
		}
		if e.contentType != ContentTypeJSON {
			t.Fatalf("threshold request Content-Type = %q, want JSON below MinSize", e.contentType)
		}
		if client.GetThreshold() == nil {
			t.Fatal("GetThreshold() = nil")
		}
		client.SetThreshold(nil)
		if client.GetThreshold() != nil {
			t.Fatal("SetThreshold(nil) did not clear")
		}
	})

	t.Run("explicit mode", func(t *testing.T) {
		client := NewClient(WithBaseURL(e.srv.URL))
		if _, err := client.RequestWithMode(http.MethodPost, "/api/test", payload, ModeJSON); err != nil {
			t.Fatalf("RequestWithMode failed: %v", err)
		}
		if e.contentType != ContentTypeJSON {
			t.Fatalf("request Content-Type = %q", e.contentType)
		}
	})
}

func TestClientMethods(t *testing.T) {
	e := newEchoJSONServer(t)
	client := NewClient(WithBaseURL(e.srv.URL))
	calls := []struct {
		name string
		call func() (interface{}, error)
	}{
		{http.MethodGet, func() (interface{}, error) { return client.Get("/api/test") }},
		{http.MethodPost, func() (interface{}, error) { return client.Post("/api/test", map[string]interface{}{"d": "1"}) }},
		{http.MethodPut, func() (interface{}, error) { return client.Put("/api/test", map[string]interface{}{"d": "1"}) }},
		{http.MethodPatch, func() (interface{}, error) { return client.Patch("/api/test", map[string]interface{}{"d": "1"}) }},
		{http.MethodDelete, func() (interface{}, error) { return client.Delete("/api/test") }},
	}
	for _, c := range calls {
		result, err := c.call()
		if err != nil {
			t.Fatalf("%s failed: %v", c.name, err)
		}
		if e.method != c.name {
			t.Errorf("server saw %s, want %s", e.method, c.name)
		}
		if m := result.(map[string]interface{}); m["method"] != c.name {
			t.Errorf("%s: method = %v", c.name, m["method"])
		}
	}
}

func TestClientNonJSONResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, "hello")
		case "/bytes":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write([]byte{0, 1, 2})
		case "/missing":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, "<h1>gone</h1>")
		}
	}))
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL))

	if v, err := client.Get("/text"); err != nil || v != "hello" {
		t.Fatalf("/text = %#v, %v", v, err)
	}
	if v, err := client.Get("/bytes"); err != nil || len(v.([]byte)) != 3 {
		t.Fatalf("/bytes = %#v, %v", v, err)
	}
	resp, err := client.Do(http.MethodGet, "/missing", nil)
	if err != nil {
		t.Fatalf("/missing: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound || resp.Body != "<h1>gone</h1>" || resp.Encoded {
		t.Fatalf("/missing = %+v", resp)
	}
}

func TestClientRejectsForeignEncoding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		w.Write([]byte{1, 2, 3})
	}))
	defer srv.Close()
	_, err := NewClient(WithBaseURL(srv.URL)).Get("/x")
	if _, ok := err.(*UnsupportedEncodingError); !ok {
		t.Fatalf("want *UnsupportedEncodingError, got %v", err)
	}
}

func TestStreamDecoder(t *testing.T) {
	t.Run("single complete message", func(t *testing.T) {
		decoder := NewStreamDecoder()

		data := map[string]interface{}{"message": "hello"}
		encoded, err := EncodeWithLength(data)
		if err != nil {
			t.Fatalf("EncodeWithLength failed: %v", err)
		}

		messages, err := decoder.Push(encoded)
		if err != nil {
			t.Fatalf("Push failed: %v", err)
		}

		if len(messages) != 1 {
			t.Fatalf("Expected 1 message, got %d", len(messages))
		}

		result := messages[0].(map[string]interface{})
		if result["message"] != "hello" {
			t.Errorf("message = %v, want hello", result["message"])
		}
	})

	t.Run("chunked message", func(t *testing.T) {
		decoder := NewStreamDecoder()

		data := map[string]interface{}{"message": "hello world"}
		encoded, err := EncodeWithLength(data)
		if err != nil {
			t.Fatalf("EncodeWithLength failed: %v", err)
		}

		messages, err := decoder.Push(encoded[:5])
		if err != nil {
			t.Fatalf("Push chunk1 failed: %v", err)
		}
		if len(messages) != 0 {
			t.Errorf("Expected 0 messages after chunk1, got %d", len(messages))
		}
		if !decoder.HasPending() {
			t.Error("Expected HasPending() = true")
		}

		messages, err = decoder.Push(encoded[5:])
		if err != nil {
			t.Fatalf("Push chunk2 failed: %v", err)
		}
		if len(messages) != 1 {
			t.Fatalf("Expected 1 message after chunk2, got %d", len(messages))
		}
	})

	t.Run("multiple messages in one chunk", func(t *testing.T) {
		decoder := NewStreamDecoder()

		encoded1, _ := EncodeWithLength(map[string]interface{}{"id": int64(1)})
		encoded2, _ := EncodeWithLength(map[string]interface{}{"id": int64(2)})

		messages, err := decoder.Push(append(encoded1, encoded2...))
		if err != nil {
			t.Fatalf("Push failed: %v", err)
		}
		if len(messages) != 2 {
			t.Fatalf("Expected 2 messages, got %d", len(messages))
		}
	})

	t.Run("clear pending", func(t *testing.T) {
		decoder := NewStreamDecoder()
		decoder.Push([]byte{0x10, 0x00, 0x00, 0x00}) // Partial message
		if !decoder.HasPending() {
			t.Error("Expected HasPending() = true")
		}
		decoder.Clear()
		if decoder.HasPending() {
			t.Error("Expected HasPending() = false after Clear()")
		}
	})

	t.Run("invalid message", func(t *testing.T) {
		decoder := NewStreamDecoder()
		invalidData := []byte{
			0x06, 0x00, 0x00, 0x00, // Length: 6 bytes
			0x42, 0x4F, 0x4F, 0x4D, 0xFF, 0x00, // Invalid version
		}
		if _, err := decoder.Push(invalidData); err == nil {
			t.Error("Expected error for invalid BOOM data")
		}
	})

	t.Run("partial length prefix", func(t *testing.T) {
		decoder := NewStreamDecoder()
		messages, err := decoder.Push([]byte{0x10, 0x00})
		if err != nil {
			t.Fatalf("Push failed: %v", err)
		}
		if len(messages) != 0 || !decoder.HasPending() {
			t.Errorf("Expected 0 messages and pending data")
		}
	})

	t.Run("empty push", func(t *testing.T) {
		decoder := NewStreamDecoder()
		messages, err := decoder.Push([]byte{})
		if err != nil {
			t.Fatalf("Push failed: %v", err)
		}
		if len(messages) != 0 || decoder.HasPending() {
			t.Errorf("Expected 0 messages and no pending data")
		}
	})
}

func TestEncodeWithLength(t *testing.T) {
	data := map[string]interface{}{"test": "value"}
	encoded, err := EncodeWithLength(data)
	if err != nil {
		t.Fatalf("EncodeWithLength failed: %v", err)
	}

	if len(encoded) < 4 {
		t.Fatal("Encoded data too short")
	}

	expectedLen := len(encoded) - 4
	actualLen := int(encoded[0]) | int(encoded[1])<<8 | int(encoded[2])<<16 | int(encoded[3])<<24
	if actualLen != expectedLen {
		t.Errorf("Length prefix = %d, want %d", actualLen, expectedLen)
	}

	if !IsValidBoom(encoded[4:]) {
		t.Error("Data after length prefix is not valid BOOM")
	}
}

func TestEstimateSizeAllTypes(t *testing.T) {
	tests := []struct {
		name    string
		value   interface{}
		minSize int
	}{
		{"int", int(42), 1},
		{"int8", int8(42), 1},
		{"int16", int16(1000), 1},
		{"int32", int32(100000), 1},
		{"int64_small", int64(42), 1},
		{"int64_medium", int64(1000), 1},
		{"int64_large", int64(100000), 1},
		{"int64_very_large", int64(10000000000), 1},
		{"uint", uint(42), 1},
		{"uint8", uint8(42), 1},
		{"uint16", uint16(1000), 1},
		{"uint32", uint32(100000), 1},
		{"uint64_small", uint64(42), 1},
		{"uint64_medium", uint64(1000), 1},
		{"uint64_large", uint64(100000), 1},
		{"uint64_very_large", uint64(10000000000), 1},
		{"float32", float32(3.14), 1},
		{"float64", float64(3.14), 1},
		{"bytes", []byte{1, 2, 3}, 1},
		{"unknown type", make(chan int), 1}, // Should return fallback
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size := EstimateSize(tt.value)
			if size < tt.minSize {
				t.Errorf("EstimateSize() = %d, expected >= %d", size, tt.minSize)
			}
		})
	}
}
