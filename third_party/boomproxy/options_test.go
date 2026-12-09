package boomproxy

import (
	"encoding/json"
	"testing"
	"time"

	boomrouting "github.com/t0mtaylor/boom-format-go/boom/routing"
)

func TestWebTextOptionsJSONResolveToTheTable(t *testing.T) {
	var o WebTextOptions
	if err := json.Unmarshal([]byte(`{}`), &o); err != nil {
		t.Fatal(err)
	}
	if o.Policy() != DefaultWebTextConfig() {
		t.Fatalf("empty options = the table defaults: %+v", o.Policy())
	}
	p := boomrouting.Policy()
	if err := json.Unmarshal([]byte(`{"encode_slots":500,"busy_wait_ms":99999999,"collect_max":4096,"no_cache":true,"debug_headers":true}`), &o); err != nil {
		t.Fatal(err)
	}
	c := o.Policy()
	if int64(c.EncodeSlots) != p.EncodeSlots.Max || c.BusyWait != time.Duration(p.BusyWaitMs.Max)*time.Millisecond ||
		c.CollectMax != 4096 || c.SyncMax != 4096 || c.CacheEnabled || !c.DebugHeaders {
		t.Fatalf("options must be clamped like the flags: %+v", c)
	}
}

func TestServerForDisabledHasNoLanes(t *testing.T) {
	s, differs, err := ServerFor(WebTextOptions{Disabled: true, CacheScope: "site-a", DebugHeaders: true}, Config{})
	if err != nil || differs || s.Web != nil || s.Scope != "site-a" || !s.Debug {
		t.Fatalf("disabled: %+v differs %v err %v", s, differs, err)
	}
}
