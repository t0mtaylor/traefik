package boomproxy

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testRegistry = "registry-sha" // a stand-in identity; the real one is boom.PrimedTextRegistrySHA256

func TestCacheHitNeedsTheSameBodyScopeAndIdentity(t *testing.T) {
	body := realBody(t, "css_0_google_com.css")
	c := NewEncodeCache(1 << 30)
	k := NewCacheKey(body, "text/css", "vhost-a", `"e1"`, "", testRegistry, 12600)
	c.Put(k, CachedFrame{Frame: []byte("frame"), Engine: "ppt28-interactive"})
	if v, ok := c.Get(NewCacheKey(body, "text/css", "vhost-a", `"e1"`, "", testRegistry, 12600)); !ok || string(v.Frame) != "frame" {
		t.Fatal("the same body + identity must hit")
	}
	other := append(append([]byte(nil), body[:len(body)-1]...), body[len(body)-1]^1) // one byte differs
	misses := map[string]CacheKey{
		"body":      NewCacheKey(other, "text/css", "vhost-a", `"e1"`, "", testRegistry, 12600),
		"length":    NewCacheKey(body[:len(body)-1], "text/css", "vhost-a", `"e1"`, "", testRegistry, 12600),
		"type":      NewCacheKey(body, "text/html", "vhost-a", `"e1"`, "", testRegistry, 12600),
		"scope":     NewCacheKey(body, "text/css", "vhost-b", `"e1"`, "", testRegistry, 12600),
		"etag":      NewCacheKey(body, "text/css", "vhost-a", `"e2"`, "", testRegistry, 12600),
		"last-mod":  NewCacheKey(body, "text/css", "vhost-a", `"e1"`, "Mon", testRegistry, 12600),
		"registry":  NewCacheKey(body, "text/css", "vhost-a", `"e1"`, "", "other", 12600),
		"ffi":       NewCacheKey(body, "text/css", "vhost-a", `"e1"`, "", testRegistry, 12700),
		"validator": NewCacheKey(body, "text/css", "vhost-a", "", `"e1"`, testRegistry, 12600), // ETag vs LM swap
	}
	for name, mk := range misses {
		if _, ok := c.Get(mk); ok {
			t.Fatalf("a different %s must miss", name)
		}
	}
}

// The key has no request input at all: 1,000 distinct request Hosts asking for the same body in
// one scope are ONE entry (the 87c36a44 Host-in-key flood, fixed in nginx by 3a51bba7).
func TestCacheThousandHostsAreOneEntry(t *testing.T) {
	body := realBody(t, "js_0_youtube_com.js")
	c := NewEncodeCache(1 << 30)
	for i := 0; i < 1000; i++ {
		host := fmt.Sprintf("h%d.example", i) // what an attacker controls; it has nowhere to go
		_ = host
		k := NewCacheKey(body, "application/javascript", "server", "", "", testRegistry, 12600)
		if _, ok := c.Get(k); !ok {
			c.Put(k, CachedFrame{Frame: []byte("f"), Engine: "ppt28-interactive"})
		}
	}
	if c.Len() != 1 || c.Stats().Stores != 1 || c.Stats().Hits != 999 {
		t.Fatalf("1,000 Hosts: %d entries, stats %+v (want 1 entry, 1 store, 999 hits)", c.Len(), c.Stats())
	}
}

func TestCacheByteCapEvictsLRUAndCountsOverhead(t *testing.T) {
	frame := realBody(t, "css_0_google_com.css")[:1000]
	key := func(i int) CacheKey {
		return NewCacheKey([]byte(fmt.Sprint(i)), "text/css", "s", "", "", testRegistry, 12600)
	}
	one := key(0).cost(len(frame))
	c := NewEncodeCache(3 * one)
	for i := 0; i < 3; i++ {
		c.Put(key(i), CachedFrame{Frame: frame})
	}
	c.Get(key(0)) // 0 is now the most recent; 1 is the LRU
	c.Put(key(3), CachedFrame{Frame: frame})
	if _, ok := c.Get(key(1)); ok {
		t.Fatal("the LRU entry must be the one evicted")
	}
	for _, i := range []int{0, 2, 3} {
		if _, ok := c.Get(key(i)); !ok {
			t.Fatalf("entry %d must survive", i)
		}
	}
	if c.Used() > 3*one || c.Len() != 3 {
		t.Fatalf("used %d of %d, %d entries", c.Used(), 3*one, c.Len())
	}
	// Tiny frames still pay the per-entry overhead: a flood of empty entries stays within the cap.
	t2 := NewEncodeCache(100 * cacheEntryOverhead)
	for i := 0; i < 10000; i++ {
		t2.Put(key(i), CachedFrame{})
	}
	if t2.Used() > 100*cacheEntryOverhead || t2.Len() > 100 {
		t.Fatalf("10,000 empty frames: %d entries, %d B used, cap %d", t2.Len(), t2.Used(), 100*cacheEntryOverhead)
	}
	// Larger than the whole cap: refused, nothing evicted for it.
	if c.Put(key(9), CachedFrame{Frame: make([]byte, 4*one)}) || c.Len() != 3 {
		t.Fatal("a frame larger than the cap must be refused without evicting")
	}
}

func TestCacheReplaceAndCopy(t *testing.T) {
	c := NewEncodeCache(1 << 20)
	k := NewCacheKey([]byte("body"), "text/css", "s", "", "", testRegistry, 12600)
	buf := []byte("request-frame")
	c.Put(k, CachedFrame{Frame: buf, Engine: "ppt28-interactive"})
	buf[0] = 'X' // the caller reuses its buffer
	if v, _ := c.Get(k); !bytes.Equal(v.Frame, []byte("request-frame")) {
		t.Fatal("the cache must own a copy of the frame")
	}
	c.Put(k, CachedFrame{Frame: []byte("batch"), Engine: "ppt28-batch"}) // the background fill's smaller frame
	if v, _ := c.Get(k); string(v.Frame) != "batch" || v.Engine != "ppt28-batch" || c.Len() != 1 || c.Stats().Replaces != 1 {
		t.Fatal("a fill replaces in place")
	}
	if c.Used() != k.cost(len("batch")) {
		t.Fatalf("used %d after replace, want %d", c.Used(), k.cost(len("batch")))
	}
	var nilc *EncodeCache = NewEncodeCache(0)
	if nilc != nil || nilc.Put(k, CachedFrame{}) {
		t.Fatal("cache size 0 = no cache, and its methods are no-op misses")
	}
	if _, ok := nilc.Get(k); ok {
		t.Fatal("a nil cache never hits")
	}
}

// The key builder must never grow a request parameter: NewCacheKey's signature is pinned, and no
// non-test file in this package passes request headers into it.
func TestCacheKeyTakesNoRequestInput(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		for i, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "NewCacheKey(") && !strings.HasPrefix(strings.TrimSpace(line), "//") &&
				(strings.Contains(line, "Host") || strings.Contains(line, "req.") || strings.Contains(line, "Request")) {
				t.Errorf("%s:%d builds a cache key from request data: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
