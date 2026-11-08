package boomhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	boom "github.com/t0mtaylor/boom-format/plugins/go/boom"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// eligibleJSONBody builds a repetitive JSON array that is well over MinLength and compresses
// substantially under BOOM (uniform object array → columnar encode).
func eligibleJSONBody(t *testing.T) []byte {
	t.Helper()
	rows := make([]any, 0, 120)
	for i := 0; i < 120; i++ {
		rows = append(rows, map[string]any{
			"id":       strconv.Itoa(i),
			"name":     "great-sankey-parish-council",
			"category": "meetings",
			"status":   "published",
		})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	if len(b) < dynamic.BoomHTTPDefaultMinLength {
		t.Fatalf("fixture too small (%d) for the test", len(b))
	}
	return b
}

func newTestMiddleware(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	// No valkey configured -> no background publisher started.
	cfg := dynamic.BoomHTTP{}
	cfg.SetDefaults()
	h, err := New(context.Background(), next, cfg, "test-boom")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

func TestCompressesEligibleResponse(t *testing.T) {
	body := eligibleJSONBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Encoding"); got != "boom" {
		t.Fatalf("Content-Encoding = %q, want boom", got)
	}
	if got := res.Header.Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if got := res.Header.Get("X-Boom-Original-Size"); got != strconv.Itoa(len(body)) {
		t.Fatalf("X-Boom-Original-Size = %q, want %d", got, len(body))
	}
	out := rec.Body.Bytes()
	if len(out) == 0 || len(out) >= len(body) {
		t.Fatalf("compressed size %d not smaller than original %d", len(out), len(body))
	}
	if !boom.IsValidBoom(out) {
		t.Fatal("compressed body is not valid BOOM")
	}
	// Round-trips via boom.Decode.
	decoded, err := boom.Decode(out)
	if err != nil {
		t.Fatalf("boom.Decode: %v", err)
	}
	arr, ok := decoded.([]any)
	if !ok || len(arr) != 120 {
		t.Fatalf("decoded shape wrong: %T len=%d", decoded, func() int { a, _ := decoded.([]any); return len(a) }())
	}
}

func TestBelowMinLengthPassthrough(t *testing.T) {
	body := []byte(`{"small":"json"}`) // well under MinLength
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/small", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding set (%q) on a below-min-length body", ce)
	}
	if got := rec.Body.Bytes(); string(got) != string(body) {
		t.Fatalf("body altered: %q", got)
	}
}

func TestNonEligibleContentTypePassthrough(t *testing.T) {
	// Big enough to pass MinLength, but a non-eligible content type.
	body := make([]byte, 4096)
	for i := range body {
		body[i] = byte('a' + i%26)
	}
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "image/png")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/img", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding set (%q) on a non-eligible type", ce)
	}
	if len(rec.Body.Bytes()) != len(body) {
		t.Fatalf("body altered: got %d want %d", len(rec.Body.Bytes()), len(body))
	}
}

func TestNoBoomHintPassthrough(t *testing.T) {
	body := eligibleJSONBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "gzip") // no boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if ce := rec.Result().Header.Get("Content-Encoding"); ce == "boom" {
		t.Fatal("compressed despite no boom Accept-Encoding")
	}
	if len(rec.Body.Bytes()) != len(body) {
		t.Fatal("body altered without boom hint")
	}
}
