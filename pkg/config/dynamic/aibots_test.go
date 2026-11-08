package dynamic

import (
	"testing"
	"time"

	ptypes "github.com/traefik/paerser/types"
)

func TestAIBots_IsMonitorDefault(t *testing.T) {
	// nil Mode ⇒ monitor (safe), mirroring WafQueue.Shadow. The file provider does not call
	// SetDefaults on nested structs, so this must hold with Mode left nil.
	if !(&AIBots{Mode: nil}).IsMonitor() {
		t.Error("nil Mode must read as monitor (safe default)")
	}
	block := "block"
	if (&AIBots{Mode: &block}).IsMonitor() {
		t.Error("mode: block must NOT be monitor")
	}
	monitor := "monitor"
	if !(&AIBots{Mode: &monitor}).IsMonitor() {
		t.Error("mode: monitor must be monitor")
	}
}

func TestAIBots_SetDefaults(t *testing.T) {
	a := &AIBots{}
	a.SetDefaults()
	if a.Mode == nil || *a.Mode != "monitor" {
		t.Errorf("SetDefaults Mode = %v, want monitor", a.Mode)
	}
	if a.BlockStatus != AIBotsDefaultBlockStatus {
		t.Errorf("SetDefaults BlockStatus = %d", a.BlockStatus)
	}
	if a.StatsPrefix != AIBotsDefaultStatsPrefix {
		t.Errorf("SetDefaults StatsPrefix = %q", a.StatsPrefix)
	}
	if time.Duration(a.RefreshInterval) != 24*time.Hour {
		t.Errorf("SetDefaults RefreshInterval = %v", time.Duration(a.RefreshInterval))
	}
}

func TestAIBots_DeepCopy(t *testing.T) {
	mode := "block"
	in := &AIBots{
		Mode:            &mode,
		BlockStatus:     429,
		Categories:      []string{"ai-training"},
		Tokens:          []string{"GPTBot"},
		AllowList:       []string{"Applebot"},
		ScopeSkip:       []string{`\.js$`},
		ValkeySentinels: []string{"s1:26379", "s2:26379"},
		RefreshInterval: ptypes.Duration(12 * time.Hour),
	}
	out := in.DeepCopy()
	if out == in {
		t.Fatal("DeepCopy must allocate a new struct")
	}
	if out.Mode == in.Mode {
		t.Fatal("Mode pointer must be deep-copied")
	}
	if *out.Mode != "block" {
		t.Fatalf("Mode value lost: %q", *out.Mode)
	}
	// Mutating the copy's slices must not affect the original.
	out.Categories[0] = "search"
	if in.Categories[0] != "ai-training" {
		t.Fatal("Categories slice was not deep-copied")
	}
	out.ValkeySentinels[0] = "x"
	if in.ValkeySentinels[0] != "s1:26379" {
		t.Fatal("ValkeySentinels slice was not deep-copied")
	}
	// nil DeepCopy is nil.
	var nilA *AIBots
	if nilA.DeepCopy() != nil {
		t.Fatal("nil.DeepCopy must be nil")
	}
}
