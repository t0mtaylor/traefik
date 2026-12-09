// Concurrency and signed-varint hardening tests for the flag-0x27 (dict-primed
// PPMd) binding. The decode-amplification bound and dictId resolution run in pure
// Go BEFORE any cgo, so these exercise them without needing libboom_lz present.
//
// Run with the race detector: `go test -race -run PpmdDict ./...`.
package boom

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// ppmd0x27Frame builds a (2,0x27) frame: header, dictId varint, declaredLen
// varint, then payload bytes (opaque to the pre-cgo parse path under test).
func ppmd0x27Frame(dictID, declared, payload []byte) []byte {
	f := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x27}
	f = append(f, dictID...)
	f = append(f, declared...)
	f = append(f, payload...)
	return f
}

// TestPpmdDictResolveConcurrent hammers the dictionary caches from many
// goroutines. Before the sync fix, ppmdRegistryCache and ppmdDictBytesCache were
// read/written with no lock, so `go test -race` flagged a data race and a
// concurrent map write could crash the process.
func TestPpmdDictResolveConcurrent(t *testing.T) {
	if ppmdRegistryPath() == "" {
		t.Skip("dict registry asset not reachable from this working directory")
	}
	// The known ids and the unknown one come from the registry itself (append-only), so a new
	// dictionary never breaks this test: the old hard-coded "1..4 known, 5 unknown" failed as soon
	// as dictId 5 was registered.
	reg, err := ppmdLoadRegistry()
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	maxID := 0
	for _, e := range reg.Entries {
		if e.Index > maxID {
			maxID = e.Index
		}
	}
	if maxID == 0 {
		t.Fatal("registry has no entries")
	}
	unknown := maxID + 1
	// A removed or byte-less (private) entry is refused BY NAME, exactly like an unknown id
	// (dictId 4 was removed before release, 2026-11-23); it must never resolve to empty bytes.
	refused := map[int]bool{}
	for _, e := range reg.Entries {
		if e.Removed != nil || e.BytesBase64 == "" {
			refused[e.Index] = true
		}
	}
	const goroutines = 64
	const iters = 200
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				// dictId 0 (cold), every registered index, and the first unknown id - so
				// the bytes-cache write path, the cold path and the named-refusal
				// path all run concurrently.
				id := (seed + i) % (unknown + 1) // 0..unknown
				b, err := ppmdResolveDict(id)
				switch {
				case id == 0:
					if b != nil || err != nil {
						errs <- fmt.Errorf("dictId 0 should be cold (nil,nil), got %v / %v", b, err)
						return
					}
				case id == unknown || refused[id]:
					if err == nil || b != nil {
						errs <- fmt.Errorf("unknown / removed / private dictId %d should be a named refusal, got %d bytes, err %v", id, len(b), err)
						return
					}
				default:
					if err != nil {
						errs <- fmt.Errorf("known dictId %d failed: %v", id, err)
						return
					}
					if len(b) == 0 {
						errs <- fmt.Errorf("known dictId %d resolved to empty bytes", id)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestPpmdDictParseConcurrentFixtures parses the real fixtures from many
// goroutines at once (the race the finding describes happens on the resolve path
// that ppmdDictParse drives).
func TestPpmdDictParseConcurrentFixtures(t *testing.T) {
	warmFrame, err := os.ReadFile("../../pact/conformance/fixtures/json_ppmd_dict.boom")
	if err != nil {
		t.Skipf("fixture not reachable: %v", err)
	}
	coldFrame, err := os.ReadFile("../../pact/conformance/fixtures/json_ppmd_dict_cold.boom")
	if err != nil {
		t.Skipf("fixture not reachable: %v", err)
	}
	const goroutines = 48
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if _, outLen, err := ppmdDictParse(warmFrame); err != nil || outLen != 56979 {
					errs <- fmt.Errorf("warm fixture parse: outLen=%d err=%v", outLen, err)
					return
				}
				if _, outLen, err := ppmdDictParse(coldFrame); err != nil || outLen != 56979 {
					errs <- fmt.Errorf("cold fixture parse: outLen=%d err=%v", outLen, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestPpmdDictHighBitVarintRefused pins the fixed-width defence: a declared-length
// varint with bit 63 set (10 bytes: 0x80*9, 0x01 => value 2^63) must be refused by
// the amplification bound, not narrowed into a garbage allocation. Go reads the
// varint as uint64 so 2^63 is a huge positive that trips `outLen > bound`; this is
// the regression guard that it stays that way.
func TestPpmdDictHighBitVarintRefused(t *testing.T) {
	dictID := []byte{0x00}                                                         // cold, so no registry needed
	declared := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01} // 1<<63
	frame := ppmd0x27Frame(dictID, declared, []byte{0xAA, 0xBB, 0xCC, 0xDD})
	if _, _, err := ppmdDictParse(frame); err == nil {
		t.Fatal("a declared length with bit 63 set must be refused, got nil error")
	} else if !strings.Contains(err.Error(), "decompression") {
		t.Fatalf("expected a decompression-bomb refusal, got: %v", err)
	}
}

// TestPpmdDictHighBitDictIDRefused pins that a dictId varint with bit 63 set is
// refused (Go reads it as uint64, so it trips the >0x7FFFFFFF range check) rather
// than narrowed to a negative int.
func TestPpmdDictHighBitDictIDRefused(t *testing.T) {
	dictID := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01} // 1<<63
	declared := []byte{0x04}                                                     // small, valid-looking
	frame := ppmd0x27Frame(dictID, declared, []byte{0xAA, 0xBB, 0xCC, 0xDD})
	if _, _, err := ppmdDictParse(frame); err == nil {
		t.Fatal("a dictId with bit 63 set must be refused, got nil error")
	}
}
