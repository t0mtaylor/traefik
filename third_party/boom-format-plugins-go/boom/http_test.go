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
}

func TestClientWithOptions(t *testing.T) {
	client := NewClient(
		WithMode(ModeJSON),
		WithBaseURL("https://api.example.com"),
		WithHeader("Authorization", "Bearer token"),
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

		// Send first chunk
		chunk1 := encoded[:5]
		messages, err := decoder.Push(chunk1)
		if err != nil {
			t.Fatalf("Push chunk1 failed: %v", err)
		}
		if len(messages) != 0 {
			t.Errorf("Expected 0 messages after chunk1, got %d", len(messages))
		}
		if !decoder.HasPending() {
			t.Error("Expected HasPending() = true")
		}

		// Send rest
		chunk2 := encoded[5:]
		messages, err = decoder.Push(chunk2)
		if err != nil {
			t.Fatalf("Push chunk2 failed: %v", err)
		}
		if len(messages) != 1 {
			t.Fatalf("Expected 1 message after chunk2, got %d", len(messages))
		}
	})

	t.Run("multiple messages in one chunk", func(t *testing.T) {
		decoder := NewStreamDecoder()

		data1 := map[string]interface{}{"id": int64(1)}
		data2 := map[string]interface{}{"id": int64(2)}

		encoded1, _ := EncodeWithLength(data1)
		encoded2, _ := EncodeWithLength(data2)

		combined := append(encoded1, encoded2...)
		messages, err := decoder.Push(combined)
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
}

func TestEncodeWithLength(t *testing.T) {
	data := map[string]interface{}{"test": "value"}
	encoded, err := EncodeWithLength(data)
	if err != nil {
		t.Fatalf("EncodeWithLength failed: %v", err)
	}

	// Should have 4-byte length prefix
	if len(encoded) < 4 {
		t.Fatal("Encoded data too short")
	}

	// Check length prefix
	expectedLen := len(encoded) - 4
	actualLen := int(encoded[0]) | int(encoded[1])<<8 | int(encoded[2])<<16 | int(encoded[3])<<24
	if actualLen != expectedLen {
		t.Errorf("Length prefix = %d, want %d", actualLen, expectedLen)
	}

	// Should be valid BOOM after prefix
	if !IsValidBoom(encoded[4:]) {
		t.Error("Data after length prefix is not valid BOOM")
	}
}

func TestHandler(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		// Echo back with modification
		if input == nil {
			return map[string]interface{}{"status": "ok"}, nil
		}
		m := input.(map[string]interface{})
		m["processed"] = true
		return m, nil
	}, ModeBinary)

	t.Run("GET request with BOOM response", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
		req.Header.Set("Accept", ContentTypeBoomBinary)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		if w.Header().Get("Content-Type") != ContentTypeBoomBinary {
			t.Errorf("Content-Type = %s, want %s", w.Header().Get("Content-Type"), ContentTypeBoomBinary)
		}

		if !IsValidBoom(w.Body.Bytes()) {
			t.Error("Response is not valid BOOM")
		}

		decoded, err := Decode(w.Body.Bytes())
		if err != nil {
			t.Fatalf("Decode failed: %v", err)
		}

		result := decoded.(map[string]interface{})
		if result["status"] != "ok" {
			t.Errorf("status = %v, want ok", result["status"])
		}
	})

	t.Run("GET request with JSON response", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
		req.Header.Set("Accept", ContentTypeJSON)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		if w.Header().Get("Content-Type") != ContentTypeJSON {
			t.Errorf("Content-Type = %s, want %s", w.Header().Get("Content-Type"), ContentTypeJSON)
		}

		var result map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatalf("JSON unmarshal failed: %v", err)
		}

		if result["status"] != "ok" {
			t.Errorf("status = %v, want ok", result["status"])
		}
	})
}

func TestMiddleware(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("OK"))
	})

	wrapped := Middleware(handler)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()

	wrapped.ServeHTTP(w, req)

	// Check CORS headers
	if w.Header().Get("Access-Control-Allow-Headers") != "Content-Type, Accept" {
		t.Error("Missing Access-Control-Allow-Headers header")
	}
	if w.Header().Get("Access-Control-Expose-Headers") != "Content-Type" {
		t.Error("Missing Access-Control-Expose-Headers header")
	}
}

func TestClientWithServer(t *testing.T) {
	// Create test server that echoes BOOM data
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read and decode body
		if r.Body != nil && r.ContentLength > 0 {
			body := make([]byte, r.ContentLength)
			r.Body.Read(body)

			if IsValidBoom(body) {
				// Echo back as BOOM
				w.Header().Set("Content-Type", ContentTypeBoomBinary)
				w.Write(body)
				return
			}
		}

		// Default response
		response, _ := Encode(map[string]interface{}{"status": "ok"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))

	t.Run("GET request", func(t *testing.T) {
		result, err := client.Get("/api/test")
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["status"] != "ok" {
			t.Errorf("status = %v, want ok", m["status"])
		}
	})

	t.Run("POST request with body", func(t *testing.T) {
		data := map[string]interface{}{"name": "test", "value": int64(42)}
		result, err := client.Post("/api/test", data)
		if err != nil {
			t.Fatalf("Post failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["name"] != "test" {
			t.Errorf("name = %v, want test", m["name"])
		}
	})
}

// Additional HTTP tests for improved coverage

func TestDefaultBoomModeContentType(t *testing.T) {
	// Test default case for unknown mode
	var unknownMode BoomMode = "unknown"
	result := unknownMode.ContentType()
	// Default should be application/x-boom
	if result != "application/x-boom" {
		t.Errorf("Unknown mode ContentType() = %s, want application/x-boom", result)
	}
}

func TestClientWithHTTPClient(t *testing.T) {
	customClient := &http.Client{}
	client := NewClient(WithHTTPClient(customClient))

	if client.httpClient != customClient {
		t.Error("Custom HTTP client was not set")
	}
}

func TestClientPut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("Expected PUT, got %s", r.Method)
		}
		response, _ := Encode(map[string]interface{}{"method": "put"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))
	result, err := client.Put("/api/test", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["method"] != "put" {
		t.Errorf("method = %v, want put", m["method"])
	}
}

func TestClientPatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("Expected PATCH, got %s", r.Method)
		}
		response, _ := Encode(map[string]interface{}{"method": "patch"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))
	result, err := client.Patch("/api/test", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Patch failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["method"] != "patch" {
		t.Errorf("method = %v, want patch", m["method"])
	}
}

func TestClientDelete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("Expected DELETE, got %s", r.Method)
		}
		response, _ := Encode(map[string]interface{}{"method": "delete"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))
	result, err := client.Delete("/api/test")
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["method"] != "delete" {
		t.Errorf("method = %v, want delete", m["method"])
	}
}

func TestClientWithJSONMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check that request content-type is JSON
		if r.ContentLength > 0 {
			contentType := r.Header.Get("Content-Type")
			if contentType != ContentTypeJSON {
				t.Errorf("Expected Content-Type %s, got %s", ContentTypeJSON, contentType)
			}
		}
		w.Header().Set("Content-Type", ContentTypeJSON)
		w.Write([]byte(`{"status": "ok"}`))
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL), WithMode(ModeJSON))
	result, err := client.Post("/api/test", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Post failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["status"] != "ok" {
		t.Errorf("status = %v, want ok", m["status"])
	}
}

func TestClientWithTextMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Text mode falls back to JSON encoding
		w.Header().Set("Content-Type", ContentTypeJSON)
		w.Write([]byte(`{"status": "ok"}`))
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL), WithMode(ModeText))
	result, err := client.Post("/api/test", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Post failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["status"] != "ok" {
		t.Errorf("status = %v, want ok", m["status"])
	}
}

func TestClientDecodeResponseWithCharset(t *testing.T) {
	t.Run("JSON with charset", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Write([]byte(`{"status": "ok"}`))
		}))
		defer server.Close()

		client := NewClient(WithBaseURL(server.URL))
		result, err := client.Get("/api/test")
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["status"] != "ok" {
			t.Errorf("status = %v, want ok", m["status"])
		}
	})

	t.Run("BOOM with charset", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response, _ := Encode(map[string]interface{}{"status": "ok"})
			w.Header().Set("Content-Type", "application/x-boom; charset=utf-8")
			w.Write(response)
		}))
		defer server.Close()

		client := NewClient(WithBaseURL(server.URL))
		result, err := client.Get("/api/test")
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["status"] != "ok" {
			t.Errorf("status = %v, want ok", m["status"])
		}
	})
}

func TestClientDecodeResponseTextMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ContentTypeBoomText)
		w.Write([]byte("some text"))
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))
	_, err := client.Get("/api/test")
	if err != ErrUnsupportedContentType {
		t.Errorf("Expected ErrUnsupportedContentType, got %v", err)
	}
}

func TestClientDecodeResponseUnknownContentType(t *testing.T) {
	t.Run("unknown content type with valid BOOM", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response, _ := Encode(map[string]interface{}{"status": "ok"})
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(response)
		}))
		defer server.Close()

		client := NewClient(WithBaseURL(server.URL))
		result, err := client.Get("/api/test")
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["status"] != "ok" {
			t.Errorf("status = %v, want ok", m["status"])
		}
	})

	t.Run("unknown content type with valid JSON", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(`{"status": "ok"}`))
		}))
		defer server.Close()

		client := NewClient(WithBaseURL(server.URL))
		result, err := client.Get("/api/test")
		if err != nil {
			t.Fatalf("Get failed: %v", err)
		}

		m := result.(map[string]interface{})
		if m["status"] != "ok" {
			t.Errorf("status = %v, want ok", m["status"])
		}
	})
}

func TestClientWithThresholdRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, _ := Encode(map[string]interface{}{"status": "ok"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(
		WithBaseURL(server.URL),
		WithThreshold(DefaultThresholdConfig()),
	)

	// Small payload - should use JSON based on threshold
	result, err := client.Request(http.MethodPost, "/api/test", map[string]interface{}{"a": "b"})
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["status"] != "ok" {
		t.Errorf("status = %v, want ok", m["status"])
	}
}

func TestClientRequestWithMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, _ := Encode(map[string]interface{}{"status": "ok"})
		w.Header().Set("Content-Type", ContentTypeBoomBinary)
		w.Write(response)
	}))
	defer server.Close()

	client := NewClient(WithBaseURL(server.URL))

	// Explicitly use binary mode
	result, err := client.RequestWithMode(http.MethodGet, "/api/test", nil, ModeBinary)
	if err != nil {
		t.Fatalf("RequestWithMode failed: %v", err)
	}

	m := result.(map[string]interface{})
	if m["status"] != "ok" {
		t.Errorf("status = %v, want ok", m["status"])
	}
}

func TestHandlerWithBOOMRequestBody(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		if input == nil {
			return map[string]interface{}{"input": "none"}, nil
		}
		m := input.(map[string]interface{})
		return map[string]interface{}{"received": m["data"]}, nil
	}, ModeBinary)

	// Send BOOM-encoded body
	body, _ := Encode(map[string]interface{}{"data": "test"})
	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("Content-Type", ContentTypeBoomBinary)
	req.Header.Set("Accept", ContentTypeBoomBinary)
	req.Body = newReadCloser(body)
	req.ContentLength = int64(len(body))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	decoded, err := Decode(w.Body.Bytes())
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}

	result := decoded.(map[string]interface{})
	if result["received"] != "test" {
		t.Errorf("received = %v, want test", result["received"])
	}
}

func TestHandlerWithJSONRequestBody(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		if input == nil {
			return map[string]interface{}{"input": "none"}, nil
		}
		m := input.(map[string]interface{})
		return map[string]interface{}{"received": m["data"]}, nil
	}, ModeBinary)

	// Send JSON body
	body := []byte(`{"data": "test"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("Content-Type", ContentTypeJSON)
	req.Header.Set("Accept", ContentTypeJSON)
	req.Body = newReadCloser(body)
	req.ContentLength = int64(len(body))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	var result map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("JSON unmarshal failed: %v", err)
	}

	if result["received"] != "test" {
		t.Errorf("received = %v, want test", result["received"])
	}
}

func TestHandlerWithAutoDetectBody(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		if input == nil {
			return map[string]interface{}{"input": "none"}, nil
		}
		m := input.(map[string]interface{})
		return map[string]interface{}{"received": m["data"]}, nil
	}, ModeBinary)

	t.Run("auto detect BOOM", func(t *testing.T) {
		body, _ := Encode(map[string]interface{}{"data": "boom"})
		req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
		req.Header.Set("Accept", ContentTypeBoomBinary)
		// No Content-Type set - should auto-detect
		req.Body = newReadCloser(body)
		req.ContentLength = int64(len(body))

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		decoded, _ := Decode(w.Body.Bytes())
		result := decoded.(map[string]interface{})
		if result["received"] != "boom" {
			t.Errorf("received = %v, want boom", result["received"])
		}
	})

	t.Run("auto detect JSON", func(t *testing.T) {
		body := []byte(`{"data": "json"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
		req.Header.Set("Accept", ContentTypeJSON)
		// No Content-Type set - should auto-detect
		req.Body = newReadCloser(body)
		req.ContentLength = int64(len(body))

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		var result map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &result)
		if result["received"] != "json" {
			t.Errorf("received = %v, want json", result["received"])
		}
	})
}

func TestHandlerWithTextAccept(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		return map[string]interface{}{"status": "ok"}, nil
	}, ModeBinary)

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.Header.Set("Accept", ContentTypeBoomText)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Text mode falls back to JSON
	if w.Header().Get("Content-Type") != ContentTypeJSON {
		t.Errorf("Content-Type = %s, want %s", w.Header().Get("Content-Type"), ContentTypeJSON)
	}
}

func TestHandlerError(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		return nil, ErrInvalidResponse
	}, ModeBinary)

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.Header.Set("Accept", ContentTypeBoomBinary)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("Status code = %d, want %d", w.Code, http.StatusInternalServerError)
	}
}

func TestHandlerInvalidBOOMBody(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		return map[string]interface{}{"status": "ok"}, nil
	}, ModeBinary)

	// Send invalid BOOM body
	body := []byte{0x42, 0x4F, 0x4F, 0x4D, 0xFF, 0x00} // Invalid version
	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("Content-Type", ContentTypeBoomBinary)
	req.Body = newReadCloser(body)
	req.ContentLength = int64(len(body))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("Status code = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandlerInvalidJSONBody(t *testing.T) {
	handler := NewHandler(func(input interface{}) (interface{}, error) {
		return map[string]interface{}{"status": "ok"}, nil
	}, ModeBinary)

	// Send invalid JSON body
	body := []byte(`{invalid json}`)
	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("Content-Type", ContentTypeJSON)
	req.Body = newReadCloser(body)
	req.ContentLength = int64(len(body))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("Status code = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestStreamDecoderInvalidMessage(t *testing.T) {
	decoder := NewStreamDecoder()

	// Create message with valid length but invalid BOOM content
	// Length prefix (4 bytes) + invalid BOOM data
	invalidData := []byte{
		0x06, 0x00, 0x00, 0x00, // Length: 6 bytes
		0x42, 0x4F, 0x4F, 0x4D, 0xFF, 0x00, // Invalid version
	}

	_, err := decoder.Push(invalidData)
	if err == nil {
		t.Error("Expected error for invalid BOOM data")
	}
}

func TestStreamDecoderPartialLength(t *testing.T) {
	decoder := NewStreamDecoder()

	// Only 2 bytes of 4-byte length prefix
	partialData := []byte{0x10, 0x00}
	messages, err := decoder.Push(partialData)
	if err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if len(messages) != 0 {
		t.Errorf("Expected 0 messages, got %d", len(messages))
	}

	if !decoder.HasPending() {
		t.Error("Expected HasPending() = true")
	}
}

func TestStreamDecoderEmptyPush(t *testing.T) {
	decoder := NewStreamDecoder()

	messages, err := decoder.Push([]byte{})
	if err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if len(messages) != 0 {
		t.Errorf("Expected 0 messages, got %d", len(messages))
	}

	if decoder.HasPending() {
		t.Error("Expected HasPending() = false")
	}
}

// Helper to create io.ReadCloser from bytes
type readCloser struct {
	data []byte
	pos  int
}

func newReadCloser(data []byte) *readCloser {
	return &readCloser{data: data, pos: 0}
}

func (r *readCloser) Read(p []byte) (n int, err error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n = copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

func (r *readCloser) Close() error {
	return nil
}

func TestEstimateSizeAllTypes(t *testing.T) {
	tests := []struct {
		name     string
		value    interface{}
		minSize  int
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
