package boomproxy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

func TestDefaultWebTextConfigIsTheTable(t *testing.T) {
	p := boomrouting.Policy()
	c := DefaultWebTextConfig()
	if c.InlineMax != p.InlineMaxBytes.Default || c.SyncMax != p.SyncMaxBytes.Default ||
		c.CollectMax != p.CollectMaxBytes.Default || int64(c.EncodeSlots) != p.EncodeSlots.Default ||
		c.BusyWait != time.Duration(p.BusyWaitMs.Default)*time.Millisecond || c.CacheSize != p.CacheSizeBytes.Default ||
		c.ReleaseSize != p.ReleaseSizeBytes.Default || int64(c.AsyncMaxInflight) != p.AsyncMaxInflight.Default ||
		c.PpmdMax != p.PpmdMaxBytes.Default {
		t.Fatalf("defaults %+v differ from the routing table %+v", c, p)
	}
	if !c.Enabled || !c.CacheEnabled || c.DebugHeaders {
		t.Fatal("0x28 and the cache are on by default, debug headers off")
	}
	if c.Resolve() != c {
		t.Fatal("the defaults must resolve to themselves")
	}
}

func TestResolveClampsToTheTableBounds(t *testing.T) {
	p := boomrouting.Policy()
	// A config trying to lift every cap far past the table's bounds.
	r := WebTextConfig{
		InlineMax: 1 << 40, SyncMax: 1 << 40, CollectMax: 1 << 40, EncodeSlots: 10000,
		BusyWait: time.Hour, CacheSize: 1 << 40, ReleaseSize: 1 << 40, AsyncMaxInflight: 99, PpmdMax: 1 << 40,
	}.Resolve()
	if r.CollectMax != p.CollectMaxBytes.Max || r.SyncMax != p.SyncMaxBytes.Max || r.InlineMax != p.InlineMaxBytes.Max ||
		int64(r.EncodeSlots) != p.EncodeSlots.Max || r.BusyWait != time.Duration(p.BusyWaitMs.Max)*time.Millisecond ||
		r.CacheSize != p.CacheSizeBytes.Max || r.ReleaseSize != p.ReleaseSizeBytes.Max ||
		int64(r.AsyncMaxInflight) != p.AsyncMaxInflight.Max || r.PpmdMax != p.PpmdMaxBytes.Max {
		t.Fatalf("over-bound values not clamped: %+v", r)
	}
	// 0 means the default where min > 0, and stays 0 where 0 is legal (cache off, never release).
	z := WebTextConfig{}.Resolve()
	if z.CollectMax != p.CollectMaxBytes.Default || z.SyncMax != p.SyncMaxBytes.Default || z.InlineMax != p.InlineMaxBytes.Default ||
		int64(z.EncodeSlots) != p.EncodeSlots.Default {
		t.Fatalf("0 must mean the default, never unlimited: %+v", z)
	}
	if z.CacheSize != 0 || z.ReleaseSize != 0 || z.BusyWait != 0 || z.PpmdMax != 0 {
		t.Fatalf("0 is a legal cache size / release size / busy wait: %+v", z)
	}
	// Ordering: inline <= sync <= collect, whatever was asked.
	o := WebTextConfig{InlineMax: 60000, SyncMax: 50000, CollectMax: 4096}.Resolve()
	if o.CollectMax != 4096 || o.SyncMax != 4096 || o.InlineMax != 4096 {
		t.Fatalf("caps not ordered: inline %d sync %d collect %d", o.InlineMax, o.SyncMax, o.CollectMax)
	}
}

// TestPolicyHasNoHandKeptNumbers is the TODO-check the plan required, now permanent: the web-text
// policy numbers come ONLY from boomrouting.Policy(). It FAILS if a policy literal (a default or a
// bound in the table today) appears in this package's non-test code.
func TestPolicyHasNoHandKeptNumbers(t *testing.T) {
	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`\b(65536|8388608|16777216|67108864|60000|2147483647)\b`),
		regexp.MustCompile(`\b(8|16|64)\s*(<<\s*(10|20)|\*\s*1024)\b`),
		regexp.MustCompile(`\b1000\s*\*\s*time\.Millisecond\b|\btime\.Second\s*\*\s*60\b`),
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, line := range strings.Split(string(src), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j] // comments may NAME a value; code may not HOLD one
			}
			for _, re := range forbidden {
				if m := re.FindString(code); m != "" {
					t.Errorf("%s:%d holds the policy literal %q: read it from boomrouting.Policy()", f, i+1, m)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no source files")
	}
}
