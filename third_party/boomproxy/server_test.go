package boomproxy

import (
	"flag"
	"testing"
	"time"

	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

func TestWebTextFlagsAreClampedOperatorSettings(t *testing.T) {
	p := boomrouting.Policy()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	f := RegisterWebTextFlags(fs)
	if c, scope := f.Config(); c != DefaultWebTextConfig() || scope != "" {
		t.Fatalf("no flags = the table defaults: %+v", c)
	}
	err := fs.Parse([]string{"-boom-encode-slots=999", "-boom-collect-max=0", "-boom-busy-wait-ms=3600000",
		"-boom-sync-max=99999999999", "-boom-cache=false", "-boom-cache-scope=vhost-a", "-boom-ppmd-max=0"})
	if err != nil {
		t.Fatal(err)
	}
	c, scope := f.Config()
	if int64(c.EncodeSlots) != p.EncodeSlots.Max || c.CollectMax != p.CollectMaxBytes.Default ||
		c.BusyWait != time.Duration(p.BusyWaitMs.Max)*time.Millisecond || c.SyncMax != c.CollectMax ||
		c.CacheEnabled || scope != "vhost-a" || c.PpmdMax != 0 {
		t.Fatalf("flags must be clamped to the table: %+v scope %q", c, scope)
	}
}

func TestServerNeverEncodesATruncatedOrOverCapBody(t *testing.T) {
	body := realBody(t, "css_0_google_com.css")
	s := &Server{Web: &WebText{cfg: WebTextConfig{Enabled: true, CollectMax: 4096}}}
	if r := s.Encode(ResponseMeta{ContentType: "text/css", Truncated: true}, body); r.OK() || r.Reason != ReasonTruncated {
		t.Fatalf("a truncated body: %+v", r.Result)
	}
	if r := s.Encode(ResponseMeta{ContentType: "text/css"}, body); r.OK() || r.Reason != ReasonOverCap {
		t.Fatalf("a body above the collection cap: %+v", r.Result)
	}
	if s.DebugHeaders(WebTextResult{Cache: CacheHit}) != nil {
		t.Fatal("debug headers are off by default")
	}
	s.Debug = true
	if h := s.DebugHeaders(WebTextResult{Cache: CacheHit, Fallback: ReasonBusy}); h["X-Boom-Cache"] != "hit" || h["X-Boom-Fallback"] != "busy" {
		t.Fatalf("debug headers when on: %v", h)
	}
	if h := s.DebugHeaders(WebTextResult{Fallback: ReasonOverCap}); h["X-Boom-Fallback"] != "over-cap; async=collect-max" {
		t.Fatalf("the collection ceiling in the fleet's vocabulary: %q", h["X-Boom-Fallback"])
	}
	s.Web.cfg = DefaultWebTextConfig()
	if h := s.DebugHeaders(WebTextResult{}); h["X-Boom-Limits"] != "inline=65536; max=8388608; cache=67108864; collect=16777216; slots=2; busy-wait=1000; ppmd=262144" {
		t.Fatalf("X-Boom-Limits = %q", h["X-Boom-Limits"])
	}
}
