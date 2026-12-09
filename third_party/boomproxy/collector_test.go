package boomproxy

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

// realBody is a real web-text response (CLAUDE.md: never synthetic data for these paths).
func realBody(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../servers/nginx/benchmark/real-world-content/" + name)
	if err != nil {
		t.Fatalf("real corpus file %s: %v", name, err)
	}
	return b
}

// feed sends body through a collector in chunks of size `chunk`, the way a chunked upstream
// delivers it, and returns what a transport would emit when over cap: Prefix(), the refused chunk,
// then every later chunk. Under the cap it returns the collected body.
func feed(t *testing.T, c *Collector, body []byte, chunk int) (out []byte, over bool) {
	t.Helper()
	var tail bytes.Buffer
	for off := 0; off < len(body); off += chunk {
		end := off + chunk
		if end > len(body) {
			end = len(body)
		}
		p := body[off:end]
		if c.Over() {
			tail.Write(p)
			continue
		}
		if err := c.Add(p); err != nil {
			if !errors.Is(err, ErrOverCap) {
				t.Fatal(err)
			}
			tail.Write(p)
		}
		if c.Len() > c.cap {
			t.Fatalf("collector holds %d B, above its %d B cap", c.Len(), c.cap)
		}
	}
	return append(append([]byte(nil), c.Prefix()...), tail.Bytes()...), c.Over()
}

func TestCollectorChunkedCapIsByteExact(t *testing.T) {
	body := realBody(t, "html_0_google_com.html") // 50,470 B
	for _, capBytes := range []int64{4096, 16384, int64(len(body)) - 1, int64(len(body))} {
		for _, chunk := range []int{1, 1000, 4096, 65535} { // chunked x4
			c := NewCollector(capBytes, -1)
			out, over := feed(t, c, body, chunk)
			if !bytes.Equal(out, body) {
				t.Fatalf("cap %d chunk %d: output is not the body byte-exact", capBytes, chunk)
			}
			if wantOver := int64(len(body)) > capBytes; over != wantOver {
				t.Fatalf("cap %d chunk %d: over = %v, want %v", capBytes, chunk, over, wantOver)
			}
			if int64(cap(c.Prefix())) > capBytes { // ALLOCATED, not just held
				t.Fatalf("cap %d chunk %d: buffer allocated %d B", capBytes, chunk, cap(c.Prefix()))
			}
		}
	}
}

func TestCollectorKnownLengthAboveCapNeverCollects(t *testing.T) {
	body := realBody(t, "css_0_google_com.css")
	c := NewCollector(1024, int64(len(body)))
	if !c.Over() || c.Len() != 0 {
		t.Fatal("a Content-Length above the cap must never be collected")
	}
	if err := c.Add(body[:10]); !errors.Is(err, ErrOverCap) || c.Len() != 0 {
		t.Fatal("an over-cap collector must refuse every chunk")
	}
	c = NewCollector(int64(len(body)), int64(len(body)))
	if out, over := feed(t, c, body, 777); over || !bytes.Equal(out, body) || cap(c.Prefix()) != len(body) {
		t.Fatal("a Content-Length within the cap: whole body, buffer sized exactly")
	}
	if c := NewCollector(0, -1); !c.Over() {
		t.Fatal("a cap < 1 collects nothing (it is never 'unlimited')")
	}
}
