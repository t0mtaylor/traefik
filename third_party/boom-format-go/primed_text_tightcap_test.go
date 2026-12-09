//go:build cgo && boom_native

package boom

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// The admission wait under a cap that fits ONE decoding thread but not two. The cap is DERIVED from the library's own
// plan (boom_primed_server_cap_bytes3), never hand-picked: tight = min(1 thread + 10%, midpoint of 1 and 2 threads).
//
//	(a) one decode succeeds;
//	(b) with the opt-in wait (5000 ms) 24 concurrent decodes all succeed: they wait for each other;
//	(c) with wait 0 the concurrent decodes that do not fit fail at once with ErrPrimedTextMemoryCap and the text
//	    "primed-model memory cap" (never the bomb text), and at least one still succeeds.
//
// m1-run #614 used a fixed 160 MiB, below one decode's working set, so every decode was refused whatever the wait.
func TestPrimedTextTightCapAdmission(t *testing.T) {
	requirePrimedText(t)
	if NativeVersion() < PrimedTextAdmitWaitMinFFIVersion {
		t.Fatalf("libboom_lz ffi %d < %d: no admission wait / named refusal in this library", NativeVersion(), PrimedTextAdmitWaitMinFFIVersion)
	}
	names := []string{"ppt_css_primed", "ppt_js_cold", "ppt_html_lrd"}
	frames := map[string][]byte{}
	want := map[string]string{}
	var maxN uint64
	for _, v := range loadPrimedVectors(t) {
		for _, n := range names {
			if v.Name == n {
				f, err := os.ReadFile(filepath.Join(primedVectorsDir, n+".boom"))
				if err != nil {
					t.Fatal(err)
				}
				frames[n], want[n] = f, v.ExpectedSha256
				if uint64(v.ExpectedLength) > maxN {
					maxN = uint64(v.ExpectedLength)
				}
			}
		}
	}
	if len(frames) != len(names) {
		t.Fatalf("vectors found %d of %d", len(frames), len(names))
	}
	// warm: every snapshot built under the normal cap, so the tight cap bounds the per-thread working set only.
	// The tight cap is MEASURED, not planned: m1-run #622 used the library's plan (boom_primed_server_cap_bytes3,
	// worst-case dictionaries: 1 thread 1,475 MB, 2 threads 1,973 MB) and these small vectors never came near it, so
	// wait 0 refused nothing and the wait path was never exercised. Here: base = resident after a warm decode with
	// this thread's charge released; one = the charge ONE thread adds decoding the largest vector set; tight = base +
	// 1.1 x one, enough for one decoding thread and too small for two.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for n, f := range frames {
		if out, err := PrimedTextDecodeNative(f); err != nil || shaHex(out) != want[n] {
			t.Fatalf("warm decode of %s: %v", n, err)
		}
	}
	withThread, ok1 := primedResidentBytes()
	_, _ = PrimedTextReleaseThread()
	base, ok2 := primedResidentBytes()
	if !ok1 || !ok2 || withThread <= base {
		t.Fatalf("boom_primed_text_budget_stats: with a decoding thread %d B (%v), released %d B (%v)", withThread, ok1, base, ok2)
	}
	one := withThread - base
	tight := base + one + one/10
	planOne, _ := primedServerCapBytes3(7, 1, maxN)
	t.Logf("measured: snapshots %d B, one thread +%d B, tight %d B (library plan for 1 thread: %d B; max stream %d B)", base, one, tight, planOne, maxN)
	prevCap, ok := primedModelSetMemoryCap(tight)
	if !ok {
		t.Fatal("boom_primed_text_set_memory_cap not exported")
	}
	prevWait := primedTextSetAdmitWait(PrimedTextAdmitWaitMs)
	defer func() { primedModelSetMemoryCap(prevCap); primedTextSetAdmitWait(uint32(prevWait)) }()

	run := func() (okN int, capRefused, other []string) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			for n, f := range frames {
				wg.Add(1)
				go func(n string, f []byte) {
					defer wg.Done()
					out, err := PrimedTextDecodeNative(f)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil && shaHex(out) == want[n]:
						okN++
					case err != nil && errors.Is(err, ErrPrimedTextMemoryCap) && strings.Contains(err.Error(), "primed-model memory cap") && !strings.Contains(err.Error(), "bomb"):
						capRefused = append(capRefused, n)
					default:
						other = append(other, n+": "+func() string {
							if err != nil {
								return err.Error()
							}
							return "wrong bytes"
						}())
					}
				}(n, f)
			}
		}
		wg.Wait()
		return
	}
	// (a) one decode
	if out, err := PrimedTextDecodeNative(frames["ppt_css_primed"]); err != nil || shaHex(out) != want["ppt_css_primed"] {
		t.Fatalf("(a) one decode under the tight cap failed: %v", err)
	}
	// (b) opt-in wait: all succeed
	if okN, capR, other := run(); okN != 24 || len(capR) != 0 || len(other) != 0 {
		t.Fatalf("(b) wait %d ms: %d ok, %d memory-cap refusals, other %v", PrimedTextAdmitWaitMs, okN, len(capR), other)
	}
	// (c) no wait: refusals are named memory-cap refusals, never anything else
	primedTextSetAdmitWait(0)
	okN, capR, other := run()
	t.Logf("(c) wait 0: %d ok, %d named memory-cap refusals", okN, len(capR))
	if len(other) != 0 || okN < 1 {
		t.Fatalf("(c) wait 0: %d ok, other %v", okN, other)
	}
	if len(capR) == 0 {
		t.Fatalf("(c) wait 0: no decode was refused, so the tight cap did not create contention and (b) proved nothing about the wait")
	}
}
