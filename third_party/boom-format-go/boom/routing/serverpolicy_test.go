package boomrouting

// The generated server policy (routing-table.json serverPolicy -> table_generated.go):
//   - every JSON value maps to exactly one ServerPolicy field, both ways, with equal values;
//   - Validate() refuses each malformed policy by name.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestServerPolicyMatchesJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "src/routing/routing-table.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		ServerPolicy map[string]json.RawMessage `json:"serverPolicy"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	p := reflect.ValueOf(Policy())
	seen := map[string]bool{}
	for k, msg := range table.ServerPolicy {
		if k == "$comment" {
			continue
		}
		var v struct {
			Default, Min, Max int64
			Unit              string
		}
		if err := json.Unmarshal(msg, &v); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		field := strings.ToUpper(k[:1]) + k[1:]
		f := p.FieldByName(field)
		if !f.IsValid() {
			t.Fatalf("serverPolicy.%s has no ServerPolicy.%s", k, field)
		}
		got := f.Interface().(PolicyValue)
		if got != (PolicyValue{v.Default, v.Min, v.Max, v.Unit}) {
			t.Fatalf("%s: Go %+v, JSON %+v", k, got, v)
		}
		seen[field] = true
	}
	for i := 0; i < p.NumField(); i++ {
		if name := p.Type().Field(i).Name; !seen[name] {
			t.Fatalf("ServerPolicy.%s has no JSON value", name)
		}
	}
	if len(seen) != 10 {
		t.Fatalf("%d policy values; the table defines 10", len(seen))
	}
	// pinned: the defaults nginx / Apache hard-coded (2026-11-17); adopting them changes nothing
	sp := Policy()
	if sp.InlineMaxBytes.Default != 65536 || sp.CollectMaxBytes.Default != 16<<20 || sp.SyncMaxBytes.Default != 8<<20 ||
		sp.EncodeSlots.Default != 2 || sp.BusyWaitMs.Default != 1000 || sp.CacheSizeBytes.Default != 64<<20 {
		t.Fatalf("a default moved: %+v", sp)
	}
	if sp.EncodeSlots.Clamp(999) != 64 || sp.EncodeSlots.Clamp(0) != 1 || sp.BusyWaitMs.Clamp(500) != 500 {
		t.Fatal("Clamp")
	}
}

func TestValidateRefusesBadServerPolicy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ServerPolicy)
		want   string
	}{
		{"negative", func(p *ServerPolicy) { p.CacheSizeBytes.Min = -1 }, "cacheSizeBytes.min must be an integer"},
		{"above 31 bits", func(p *ServerPolicy) { p.CollectMaxBytes.Max = 1 << 31 }, "collectMaxBytes.max must be an integer"},
		{"bad unit", func(p *ServerPolicy) { p.BusyWaitMs.Unit = "s" }, "busyWaitMs.unit 's'"},
		{"missing (zero value)", func(p *ServerPolicy) { p.ReleaseSizeBytes = PolicyValue{} }, "releaseSizeBytes.unit ''"},
		{"min > max", func(p *ServerPolicy) { p.EncodeSlots.Min = 65 }, "encodeSlots min 65 is above max 64"},
		{"default out of bounds", func(p *ServerPolicy) { p.EncodeSlots.Default = 65 }, "encodeSlots.default 65 is outside"},
		{"zero slots", func(p *ServerPolicy) { p.EncodeSlots.Min = 0 }, "encodeSlots.min must be >= 1"},
		{"zero = unlimited", func(p *ServerPolicy) { p.CollectMaxBytes.Min = 0 }, "collectMaxBytes.min must be >= 1"},
		{"zero in flight", func(p *ServerPolicy) { p.AsyncMaxInflight = PolicyValue{0, 0, 0, "count"} }, "asyncMaxInflight.min must be >= 1"},
		{"sync > collect", func(p *ServerPolicy) { p.SyncMaxBytes.Default = 32 << 20 }, "syncMaxBytes.default 33554432 exceeds collectMaxBytes"},
		{"inline > collect", func(p *ServerPolicy) {
			p.InlineMaxBytes = PolicyValue{32 << 20, 1, 32 << 20, "bytes"}
			p.SyncMaxBytes.Default = 32 << 20
		}, "inlineMaxBytes.default 33554432 exceeds collectMaxBytes"},
		{"inline > sync", func(p *ServerPolicy) { p.SyncMaxBytes.Default = 1024 }, "inlineMaxBytes.default 65536 exceeds syncMaxBytes"},
	}
	orig := serverPolicy
	defer func() { serverPolicy = orig }()
	for _, c := range cases {
		mut := orig
		c.mutate(&mut)
		serverPolicy = mut
		err := Validate()
		serverPolicy = orig
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: Validate() = %v, want an error naming %q", c.name, err, c.want)
		}
	}
	if err := Validate(); err != nil {
		t.Fatalf("the shipped table must validate: %v", err)
	}
}
