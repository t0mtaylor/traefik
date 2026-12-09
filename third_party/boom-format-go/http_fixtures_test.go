package boom

// Contract tests on the REAL boom-nginx responses recorded in
// test/fixtures/http-live (docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md,
// Verification 2). They run without a server in every Docker row:
//   - CGO row (libboom_lz linked): every entry decodes and reproduces <key>.plain;
//   - non-CGO row: 0x00 and plain entries decode; 0x81 / CSS Micro entries must
//     return a *NativeRequiredError naming the format — never raw bytes.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sha256hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// responseFromRecording rebuilds an *http.Response from a recorded headers.json.
func responseFromRecording(rec httpLiveRecording) *http.Response {
	h := make(http.Header, len(rec.Headers))
	for k, v := range rec.Headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: rec.Status, Header: h}
}

// assertShapedBody checks a decoded body against the plain recording.
func assertShapedBody(t *testing.T, entry httpLiveEntry, body interface{}, plain []byte) {
	t.Helper()
	switch {
	case IsJSONContentType(entry.ContentType):
		got := canonicalJSON(body)
		want := canonicalJSONText(t, plain)
		if got != want {
			t.Fatalf("%s: decoded JSON differs from plain (got %d chars, want %d)", entry.Name, len(got), len(want))
		}
		if entry.Probe != nil {
			v, ok := jsonPointer(body, entry.Probe.Pointer)
			if !ok {
				t.Fatalf("%s: probe pointer %s not found", entry.Name, entry.Probe.Pointer)
			}
			if s, _ := v.(string); s != entry.Probe.Value {
				t.Fatalf("%s: probe %s = %q, want %q", entry.Name, entry.Probe.Pointer, v, entry.Probe.Value)
			}
		}
	case IsTextContentType(entry.ContentType):
		s, ok := body.(string)
		if !ok {
			t.Fatalf("%s: text content type must yield string, got %T", entry.Name, body)
		}
		if sha256hex([]byte(s)) != sha256hex(plain) {
			t.Fatalf("%s: decoded text differs from plain (%d B vs %d B)", entry.Name, len(s), len(plain))
		}
	default:
		b, ok := body.([]byte)
		if !ok {
			t.Fatalf("%s: binary content type must yield []byte, got %T", entry.Name, body)
		}
		if sha256hex(b) != sha256hex(plain) {
			t.Fatalf("%s: decoded bytes differ from plain", entry.Name)
		}
	}
}

func TestHTTPLiveFixturesDecodeResponse(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	for _, entry := range m.Entries {
		entry := entry
		t.Run(entry.Name, func(t *testing.T) {
			raw := readFixture(t, entry.Files.Boom)
			plain := readFixture(t, entry.Files.Plain)
			rec := readRecording(t, entry.Files.Headers)

			if len(raw) != entry.BoomBytes || len(plain) != entry.PlainBytes {
				t.Fatalf("fixture sizes do not match manifest: boom %d/%d plain %d/%d", len(raw), entry.BoomBytes, len(plain), entry.PlainBytes)
			}
			wantFormat := entry.normalisedFormat()
			if got := SniffFormat(raw); got != wantFormat {
				t.Fatalf("SniffFormat = %s, manifest says %s", got, wantFormat)
			}

			resp, err := DecodeResponse(responseFromRecording(rec), raw)
			if resp == nil {
				t.Fatalf("DecodeResponse returned nil response: %v", err)
			}
			if resp.Format != wantFormat {
				t.Fatalf("Response.Format = %s, want %s", resp.Format, wantFormat)
			}

			if nativeOnlyFormat(resp.Format) && !NativeAvailable() {
				var nre *NativeRequiredError
				if !errors.As(err, &nre) {
					t.Fatalf("non-CGO build must return *NativeRequiredError for %s, got %v (body %T)", wantFormat, err, resp.Body)
				}
				if nre.Format != wantFormat {
					t.Fatalf("NativeRequiredError.Format = %s, want %s", nre.Format, wantFormat)
				}
				if !errors.Is(err, ErrNativeRequired) || !errors.Is(err, ErrNativeUnavailable) {
					t.Fatalf("errors.Is must match ErrNativeRequired and ErrNativeUnavailable: %v", err)
				}
				if !strings.Contains(err.Error(), string(wantFormat)) {
					t.Fatalf("error must name the format %s: %v", wantFormat, err)
				}
				t.Logf("SKIP decode (expected without CGO): %v", err)
				return
			}
			if err != nil {
				t.Fatalf("DecodeResponse: %v", err)
			}

			wantEncoded := wantFormat != "plain"
			if resp.Encoded != wantEncoded {
				t.Fatalf("Response.Encoded = %v, want %v", resp.Encoded, wantEncoded)
			}
			if resp.ContentType != entry.ContentType {
				t.Fatalf("Response.ContentType = %q, want %q (BOOM never changes it)", resp.ContentType, entry.ContentType)
			}
			assertShapedBody(t, entry, resp.Body, plain)

			// Stats mirror the X-Boom-* headers of the recording.
			if entry.XBoom == nil {
				if resp.Stats.Present() {
					t.Fatalf("plain response must carry no stats, got %+v", resp.Stats)
				}
			} else {
				x := entry.XBoom
				if resp.Stats.OriginalSize != x.OriginalSize || resp.Stats.CompressedSize != x.CompressedSize ||
					resp.Stats.Quality != x.Quality || resp.Stats.OriginalType != x.OriginalContentType ||
					resp.Stats.Source != x.Source || resp.Stats.Mode != x.Mode {
					t.Fatalf("Stats = %+v, manifest x_boom = %+v", resp.Stats, *x)
				}
				if resp.Stats.CompressedSize != int64(len(raw)) {
					t.Fatalf("X-Boom-Compressed-Size %d != wire body %d", resp.Stats.CompressedSize, len(raw))
				}
			}

			// The header-less path (proxy stripped Content-Encoding) must sniff
			// the same bytes to the same result.
			sniffed, err := DecodeHTTPResponse("", entry.ContentType, raw)
			if err != nil {
				t.Fatalf("DecodeHTTPResponse without Content-Encoding: %v", err)
			}
			assertShapedBody(t, entry, sniffed, plain)
		})
	}
}

// TestHTTPLiveFixturesClient replays each recording through a real HTTP
// round trip: the test server serves the recorded bytes + headers and asserts
// the client negotiated with Accept-Encoding: boom.
func TestHTTPLiveFixturesClient(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	for _, entry := range m.Entries {
		entry := entry
		t.Run(entry.Name, func(t *testing.T) {
			raw := readFixture(t, entry.Files.Boom)
			plain := readFixture(t, entry.Files.Plain)
			rec := readRecording(t, entry.Files.Headers)

			var sawAcceptEncoding, sawAccept string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawAcceptEncoding = r.Header.Get("Accept-Encoding")
				sawAccept = r.Header.Get("Accept")
				if r.URL.Path != entry.Path {
					http.NotFound(w, r)
					return
				}
				for k, v := range rec.Headers {
					switch strings.ToLower(k) {
					case "content-length", "connection", "date", "transfer-encoding":
						continue
					}
					w.Header().Set(k, v)
				}
				w.WriteHeader(rec.Status)
				w.Write(raw)
			}))
			defer srv.Close()

			client := NewClient(WithBaseURL(srv.URL), WithHeader("Accept", "application/json, */*"))
			resp, err := client.Do(http.MethodGet, entry.Path, nil)
			if sawAcceptEncoding != "boom" {
				t.Fatalf("client sent Accept-Encoding %q, want \"boom\"", sawAcceptEncoding)
			}
			if sawAccept != "application/json, */*" {
				t.Fatalf("client must keep the caller's Accept, sent %q", sawAccept)
			}

			if nativeOnlyFormat(entry.normalisedFormat()) && !NativeAvailable() {
				if !errors.Is(err, ErrNativeRequired) {
					t.Fatalf("expected ErrNativeRequired without CGO, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("client.Do: %v", err)
			}
			if resp.StatusCode != rec.Status {
				t.Fatalf("status %d, want %d", resp.StatusCode, rec.Status)
			}
			assertShapedBody(t, entry, resp.Body, plain)

			// Get returns just the shaped body.
			body, err := client.Get(entry.Path)
			if err != nil {
				t.Fatalf("client.Get: %v", err)
			}
			assertShapedBody(t, entry, body, plain)
		})
	}
}

func TestDecodeHTTPResponseErrors(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	var raw00, plainJSON []byte
	for _, e := range m.Entries {
		switch e.Name {
		case "json_00":
			raw00 = readFixture(t, e.Files.Boom)
		case "json_pass":
			plainJSON = readFixture(t, e.Files.Boom)
		}
	}
	if raw00 == nil || plainJSON == nil {
		t.Fatal("manifest lacks json_00 / json_pass")
	}

	t.Run("chained encoding is refused", func(t *testing.T) {
		_, err := DecodeHTTPResponse("boom, gzip", "application/json", raw00)
		var uee *UnsupportedEncodingError
		if !errors.As(err, &uee) || uee.Encoding != "boom, gzip" {
			t.Fatalf("want *UnsupportedEncodingError{boom, gzip}, got %v", err)
		}
	})

	t.Run("foreign encoding is refused", func(t *testing.T) {
		_, err := DecodeHTTPResponse("br", "application/json", plainJSON)
		var uee *UnsupportedEncodingError
		if !errors.As(err, &uee) {
			t.Fatalf("want *UnsupportedEncodingError, got %v", err)
		}
	})

	t.Run("boom header without magic", func(t *testing.T) {
		_, err := DecodeHTTPResponse("boom", "application/json", plainJSON)
		if !errors.Is(err, ErrEncodingMismatch) {
			t.Fatalf("want ErrEncodingMismatch, got %v", err)
		}
	})

	t.Run("identity header with BOOM bytes is sniffed", func(t *testing.T) {
		v, err := DecodeHTTPResponse("identity", "application/json", raw00)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := v.(map[string]interface{}); !ok {
			t.Fatalf("want object, got %T", v)
		}
	})

	t.Run("case-insensitive header", func(t *testing.T) {
		if _, err := DecodeHTTPResponse("BOOM", "application/json", raw00); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("unknown flag names the flag", func(t *testing.T) {
		bad := append([]byte(nil), raw00...)
		bad[5] = 0x7f
		_, err := DecodeHTTPResponse("boom", "application/json", bad)
		var ufe *UnsupportedFormatError
		if !errors.As(err, &ufe) || ufe.Format != "0x7f" {
			t.Fatalf("want *UnsupportedFormatError{0x7f}, got %v", err)
		}
	})

	// Stale since 55cff3b1 routed 0x16 to boom_json_lz_turbo_decode: Go DOES decode Turbo
	// now, through libboom_lz. The contract this pins is the one that matters for a body
	// that cannot be decoded here - a NAMED refusal, never bytes: the pure-Go build says
	// the native library is required (naming 0x16); a native build refuses this forged
	// frame (a Binary Object tree under a Turbo header) as a decode error naming 0x16.
	t.Run("JSON LZ Turbo is refused by name when undecodable", func(t *testing.T) {
		bad := append([]byte(nil), raw00...)
		bad[4], bad[5] = 0x02, 0x16
		res, err := DecodeHTTPResponse("boom", "application/json", bad)
		if err == nil {
			t.Fatalf("forged 0x16 frame decoded to %+v", res)
		}
		if !NativeAvailable() && !errors.Is(err, ErrNativeRequired) {
			t.Fatalf("pure-Go build: want ErrNativeRequired for 0x16, got %v", err)
		}
		if !strings.Contains(err.Error(), "0x16") {
			t.Fatalf("refusal does not name 0x16: %v", err)
		}
	})

	t.Run("dead flag 0x03 is refused", func(t *testing.T) {
		bad := append([]byte(nil), raw00...)
		bad[4], bad[5] = 0x02, 0x03
		_, err := DecodeHTTPResponse("boom", "application/json", bad)
		var ufe *UnsupportedFormatError
		if !errors.As(err, &ufe) || ufe.Format != "0x03" {
			t.Fatalf("flag 0x03 must be refused, got %v", err)
		}
	})

	t.Run("shape follows content type", func(t *testing.T) {
		// A plain JSON body served as text/plain is a string; as octet-stream, bytes.
		s, err := DecodeHTTPResponse("", "text/plain; charset=utf-8", plainJSON)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.(string); !ok {
			t.Fatalf("text/plain must yield string, got %T", s)
		}
		b, err := DecodeHTTPResponse("", "application/octet-stream", plainJSON)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := b.([]byte); !ok {
			t.Fatalf("octet-stream must yield []byte, got %T", b)
		}
		v, err := DecodeHTTPResponse("", "application/vnd.api+json", plainJSON)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := v.(map[string]interface{}); !ok {
			t.Fatalf("+json must yield a value, got %T", v)
		}
	})

	t.Run("empty encoded body", func(t *testing.T) {
		v, err := DecodeHTTPResponse("boom", "application/json", nil)
		if err != nil || v != nil {
			t.Fatalf("empty body: got %v, %v", v, err)
		}
	})
}

// TestStoredTextBlockDecodesEverywhere: flag 0x06 (store guard) is raw bytes
// behind a varint length, so it decodes in pure Go in every build.
func TestStoredTextBlockDecodesEverywhere(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	for _, e := range m.Entries {
		if e.Name != "css_small" {
			continue
		}
		plain := readFixture(t, e.Files.Plain)
		stored := buildStoredBlock(plain)
		if SniffFormat(stored) != FormatTextStored {
			t.Fatalf("format %s", SniffFormat(stored))
		}
		shaped, err := DecodeHTTPResponse("boom", "text/css", stored)
		if err != nil {
			t.Fatalf("0x06: %v", err)
		}
		if shaped.(string) != string(plain) {
			t.Fatal("0x06 body differs from plain")
		}
		return
	}
	t.Fatal("css_small entry missing")
}

func TestClientDoRequestKeepsCallerAcceptEncoding(t *testing.T) {
	var saw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/x", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	resp, err := NewClient().DoRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if saw != "gzip, br, boom" {
		t.Fatalf("Accept-Encoding sent = %q, want \"gzip, br, boom\"", saw)
	}
	if resp.Encoded || resp.Format != FormatPlain {
		t.Fatalf("plain JSON must pass through: %+v", resp)
	}
	if m, ok := resp.Body.(map[string]interface{}); !ok || m["ok"] != true {
		t.Fatalf("body = %#v", resp.Body)
	}

	// A default header value is honoured the same way.
	c := NewClient(WithBaseURL(srv.URL), WithHeader("Accept-Encoding", "boom"))
	if _, err := c.Get("/x"); err != nil {
		t.Fatal(err)
	}
	if saw != "boom" {
		t.Fatalf("Accept-Encoding sent = %q, want \"boom\"", saw)
	}
}

func TestAcceptsBoomParsing(t *testing.T) {
	cases := map[string]bool{
		"":                   false,
		"gzip":               false,
		"boom":               true,
		"BOOM":               true,
		"gzip, boom":         true,
		"boom;q=0.5, gzip":   true,
		"boom;q=0":           false,
		"boom ; q=0.0":       false,
		"boomerang":          false,
		"gzip, br, boom":     true,
		"*":                  false, // wildcard is not an explicit opt-in
		"identity, boom;q=1": true,
	}
	for in, want := range cases {
		if got := acceptsBoom(in); got != want {
			t.Errorf("acceptsBoom(%q) = %v, want %v", in, got, want)
		}
	}
	if got := withBoomAcceptEncoding(""); got != "boom" {
		t.Errorf("withBoomAcceptEncoding(\"\") = %q", got)
	}
	if got := withBoomAcceptEncoding("gzip"); got != "gzip, boom" {
		t.Errorf("withBoomAcceptEncoding(gzip) = %q", got)
	}
	if got := withBoomAcceptEncoding("boom, gzip"); got != "boom, gzip" {
		t.Errorf("withBoomAcceptEncoding(boom, gzip) = %q", got)
	}
}
