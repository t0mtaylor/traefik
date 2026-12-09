package boomrouting

// The per-request (requestPath) and cache-fill (cacheFill) engine knobs, generated into
// table_generated.go by scripts/generate-routing-table.mjs.
//
//   - the PruneMode values equal routing_c.h's BOOM_PPT_PRUNE_* (what libboom_lz static_asserts),
//     read from the C header itself rather than restated here;
//   - every knob equals src/routing/routing-table.json;
//   - Validate() refuses each bad value the JS validator and the C generator refuse.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestPruneModesMatchRoutingCHeader(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "plugins/cpp/include/boom/routing_c.h"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^#define BOOM_PPT_PRUNE_([A-Z0-9_]+) (\d+)$`)
	found := re.FindAllStringSubmatch(string(src), -1)
	if len(found) == 0 {
		t.Fatal("routing_c.h defines no BOOM_PPT_PRUNE_* (the header moved or changed shape)")
	}
	if len(found) != len(pruneModeNames) {
		t.Fatalf("routing_c.h has %d prune modes, Go has %d", len(found), len(pruneModeNames))
	}
	for _, m := range found {
		v, _ := strconv.Atoi(m[2])
		name, ok := pruneModeNames[PruneMode(v)]
		if !ok {
			t.Fatalf("BOOM_PPT_PRUNE_%s = %d has no Go PruneMode", m[1], v)
		}
		if want := strings.ReplaceAll(strings.ToLower(m[1]), "_", "-"); name != want {
			t.Fatalf("value %d: Go names it %q, routing_c.h %q", v, name, want)
		}
	}
	// The named constants, pinned: the codec's numbers are a contract with libboom_lz.
	for c, v := range map[PruneMode]int{PruneCascade: 1, PruneNoLRD: 2, PruneCascadeNoLRD: 3, PruneTF0: 4} {
		if int(c) != v {
			t.Fatalf("%s = %d, the codec says %d", c, int(c), v)
		}
	}
}

func TestEngineKnobsMatchJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "src/routing/routing-table.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Engines map[string]struct {
			RequestPath *struct {
				PruneMinBytes int64  `json:"pruneMinBytes"`
				Prune         string `json:"prune"`
			} `json:"requestPath"`
			CacheFill *struct {
				DecodeBytesPerSec int64   `json:"decodeBytesPerSec"`
				DecodeFloorMs     float64 `json:"decodeFloorMs"`
				Margin            float64 `json:"margin"`
				DecodeReps        int     `json:"decodeReps"`
			} `json:"cacheFill"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	seenRP, seenCF := 0, 0
	for id, js := range table.Engines {
		spec, ok := engineSpecs[Engine(id)]
		if !ok {
			t.Fatalf("engine %q is not in the generated table", id)
		}
		switch {
		case js.RequestPath == nil && spec.RequestPath != nil, js.RequestPath != nil && spec.RequestPath == nil:
			t.Fatalf("%s: requestPath presence differs from the JSON", id)
		case js.RequestPath != nil:
			seenRP++
			if spec.RequestPath.PruneMinBytes != js.RequestPath.PruneMinBytes || spec.RequestPath.Prune.String() != js.RequestPath.Prune {
				t.Fatalf("%s: requestPath %+v, JSON %+v", id, *spec.RequestPath, *js.RequestPath)
			}
		}
		switch {
		case js.CacheFill == nil && spec.CacheFill != nil, js.CacheFill != nil && spec.CacheFill == nil:
			t.Fatalf("%s: cacheFill presence differs from the JSON", id)
		case js.CacheFill != nil:
			seenCF++
			if *spec.CacheFill != (CacheFill{js.CacheFill.DecodeBytesPerSec, js.CacheFill.DecodeFloorMs, js.CacheFill.Margin, js.CacheFill.DecodeReps}) {
				t.Fatalf("%s: cacheFill %+v, JSON %+v", id, *spec.CacheFill, *js.CacheFill)
			}
		}
	}
	if seenRP == 0 || seenCF == 0 {
		t.Fatalf("the JSON has %d requestPath and %d cacheFill engines: this test proves nothing", seenRP, seenCF)
	}
}

func TestValidateRefusesBadEngineKnobs(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("the shipped table must validate: %v", err)
	}
	rpEngine, cfEngine := Ppt28_interactive, Ppt28_batch
	cases := []struct {
		name   string
		engine Engine
		mutate func(*EngineSpec)
		want   string
	}{
		{"pruneMinBytes 0", rpEngine, func(s *EngineSpec) { s.RequestPath = &RequestPath{0, PruneCascade} }, "pruneMinBytes"},
		{"unknown prune mode", rpEngine, func(s *EngineSpec) { s.RequestPath = &RequestPath{10240, 9} }, "prune 9"},
		{"rate 0", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.DecodeBytesPerSec = 0; s.CacheFill = &c }, "decodeBytesPerSec"},
		{"floor 0", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.DecodeFloorMs = 0; s.CacheFill = &c }, "decodeFloorMs"},
		{"margin 0", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.Margin = 0; s.CacheFill = &c }, "margin"},
		{"margin > 1", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.Margin = 1.01; s.CacheFill = &c }, "margin"},
		{"reps 0", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.DecodeReps = 0; s.CacheFill = &c }, "decodeReps"},
		{"reps 17", cfEngine, func(s *EngineSpec) { c := *s.CacheFill; c.DecodeReps = 17; s.CacheFill = &c }, "decodeReps"},
		{"cacheFill outside batch", cfEngine, func(s *EngineSpec) { s.Profiles = []Profile{ProfileInteractive} }, "batch profile"},
	}
	for _, c := range cases {
		orig := engineSpecs[c.engine]
		mut := orig
		c.mutate(&mut)
		engineSpecs[c.engine] = mut
		err := Validate()
		engineSpecs[c.engine] = orig
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: Validate() = %v, want an error naming %q", c.name, err, c.want)
		}
	}
	if err := Validate(); err != nil {
		t.Fatalf("table not restored: %v", err)
	}
}

func TestCacheFillDecision(t *testing.T) {
	cf := *engineSpecs[Ppt28_batch].CacheFill // 3,000,000 B/s, 5 ms floor, margin 0.9
	// below the floor: 1,000 B -> 0.333 ms, so the 5 ms floor x 0.9 = 4.5 ms
	if got := cf.DecodeBudgetMs(1000); got != 4.5 {
		t.Fatalf("budget(1000) = %v, want 4.5", got)
	}
	// 3 MB -> 1,000 ms x 0.9 = 900 ms
	if got := cf.DecodeBudgetMs(3_000_000); got != 900 {
		t.Fatalf("budget(3e6) = %v, want 900", got)
	}
	if !cf.PrefersBatch(3_000_000, 99, 100, 900) {
		t.Fatal("smaller and exactly on budget: store B")
	}
	if cf.PrefersBatch(3_000_000, 99, 100, 900.001) {
		t.Fatal("over the decode budget: store R")
	}
	if cf.PrefersBatch(3_000_000, 100, 100, 1) {
		t.Fatal("not smaller: store R")
	}
}
