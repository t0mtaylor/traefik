//go:build cgo && boom_native

package boomhttp

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	boom "github.com/t0mtaylor/boom-format-go"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// TestInjectUpstreamBoomDecodesNativeJS is the decode-roundtrip proof for the native build. It
// proves that with InjectUpstreamBoom=true the middleware:
//   - injects Accept-Encoding: boom on the upstream hop for a browser (non-boom) client,
//   - decodes a native streaming-LZ (flag 0x81) JS body the backend emits — the exact format a
//     pure-Go (CGO-off) build CANNOT decode (it returns *NativeRequiredError),
//   - delivers the original bytes with no Content-Encoding: boom, restores the client's
//     Accept-Encoding so an outer compress middleware re-encodes, and
//   - accounts the internal-leg savings under the per-type "js" bucket (not just html).
func TestInjectUpstreamBoomDecodesNativeJS(t *testing.T) {
	if !boom.NativeAvailable() {
		t.Skip("native libboom_lz not linked")
	}
	src := strings.Repeat("function hello(name){console.log('hello '+name);return name.length;}\n", 400)
	boomBody, err := boom.TextEncodeStreamingNative(src, 6)
	if err != nil {
		t.Fatalf("TextEncodeStreamingNative: %v", err)
	}
	if boom.SniffFormat(boomBody) != boom.FormatStreamingLZ {
		t.Fatalf("fixture sniffed as %v, want streaming-LZ (0x81)", boom.SniffFormat(boomBody))
	}
	if len(boomBody) >= len(src) {
		t.Fatalf("fixture did not compress: %d >= %d", len(boomBody), len(src))
	}

	injected := false
	next := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") == "boom" {
			injected = true
		}
		rw.Header().Set("Content-Type", "application/javascript")
		rw.Header().Set("Content-Encoding", "boom")
		rw.Header().Set("X-Boom-Original-Size", strconv.Itoa(len(src)))
		rw.Header().Set("X-Boom-Compressed-Size", strconv.Itoa(len(boomBody)))
		rw.Header().Set("X-Boom-Original-Content-Type", "application/javascript")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(boomBody)
	})
	h := newTestMiddlewareCfg(t, next, func(c *dynamic.BoomHTTP) { c.InjectUpstreamBoom = true })

	// A unique iface so this test never collides with another test's global boomcodec totals
	// (boomcodec.InterfaceSavings() is a process-wide accumulator shared across the suite).
	const iface = "ggs-inject-native.example"
	b0 := boomcodec.InterfaceSavings()[iface].ByType["js"]

	req := httptest.NewRequest(http.MethodGet, "http://"+iface+"/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, br") // a browser, not boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !injected {
		t.Fatal("upstream request did not carry Accept-Encoding: boom (injection failed)")
	}
	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce == "boom" {
		t.Fatalf("served Content-Encoding: boom to a non-boom client")
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/javascript" {
		t.Fatalf("Content-Type = %q, want application/javascript", ct)
	}
	if got := rec.Body.String(); got != src {
		t.Fatalf("decoded body mismatch: got %d bytes, want %d", len(got), len(src))
	}
	if ae := req.Header.Get("Accept-Encoding"); ae != "gzip, br" {
		t.Fatalf("client Accept-Encoding not restored before finish(): %q", ae)
	}

	b1 := boomcodec.InterfaceSavings()[iface].ByType["js"]
	if b1.Payloads-b0.Payloads != 1 {
		t.Fatalf("js payloads delta = %d, want 1 (per-type accounting)", b1.Payloads-b0.Payloads)
	}
	if b1.JSONBytes-b0.JSONBytes != uint64(len(src)) {
		t.Fatalf("js original-bytes delta = %d, want %d", b1.JSONBytes-b0.JSONBytes, len(src))
	}
	if b1.BoomBytes-b0.BoomBytes != uint64(len(boomBody)) {
		t.Fatalf("js boom-bytes delta = %d, want %d", b1.BoomBytes-b0.BoomBytes, len(boomBody))
	}
}

// TestInjectDisabledWhenNativeOrFlagOff asserts injection stays off (pure pass-through) when the
// flag is not set — the default — so a browser response is untouched.
func TestInjectDisabledByDefault(t *testing.T) {
	sawBoomAE := false
	next := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") == "boom" {
			sawBoomAE = true
		}
		rw.Header().Set("Content-Type", "application/javascript")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write([]byte("console.log(1);"))
	})
	h := newTestMiddleware(t, next) // InjectUpstreamBoom defaults false
	req := httptest.NewRequest(http.MethodGet, "http://ggs-inject-off.example/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if sawBoomAE {
		t.Fatal("upstream Accept-Encoding was set to boom with the flag off")
	}
	if rec.Body.String() != "console.log(1);" {
		t.Fatalf("body altered: %q", rec.Body.String())
	}
}
