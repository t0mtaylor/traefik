package boomproxy

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func laneCfg(slots int, busy time.Duration, inlineMax, release int64) WebTextConfig {
	return WebTextConfig{EncodeSlots: slots, BusyWait: busy, InlineMax: inlineMax, ReleaseSize: release}
}

func TestLanesBoundConcurrencyToTheSlots(t *testing.T) {
	var warmed atomic.Int64
	p := NewLanePool(laneCfg(2, 10*time.Second, 100, 0), LaneHooks{Warm: func() error { warmed.Add(1); return nil }})
	defer p.Close()
	if warmed.Load() != 2 {
		t.Fatalf("NewLanePool returned with %d of 2 lanes warmed", warmed.Load())
	}
	var cur, peak atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := p.Run(1000, func() {
				n := cur.Add(1)
				for {
					old := peak.Load()
					if n <= old || peak.CompareAndSwap(old, n) {
						break
					}
				}
				time.Sleep(10 * time.Millisecond)
				cur.Add(-1)
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() > 2 || p.Stats().Jobs != 20 {
		t.Fatalf("peak concurrency %d (slots 2), %d jobs", peak.Load(), p.Stats().Jobs)
	}
}

func TestLanesBusyAfterTheWaitAndNeverRuns(t *testing.T) {
	for _, wait := range []time.Duration{0, 50 * time.Millisecond} {
		p := NewLanePool(laneCfg(1, wait, 100, 0), LaneHooks{})
		hold, held := make(chan struct{}), make(chan struct{})
		go func() { _ = p.Run(1, func() { close(held); <-hold }) }()
		<-held
		var ran atomic.Bool
		t0 := time.Now()
		res := make(chan error, 1)
		go func() { res <- p.Run(1, func() { ran.Store(true) }) }()
		var err error
		select { // a pool that queues instead of refusing would block here forever
		case err = <-res:
		case <-time.After(wait + 2*time.Second):
			t.Fatalf("wait %v: Run did not return: the lanes queued the job instead of refusing it", wait)
		}
		took := time.Since(t0)
		if !errors.Is(err, ErrLanesBusy) || ran.Load() {
			t.Fatalf("wait %v: Run = %v, ran %v (want ErrLanesBusy, not run)", wait, err, ran.Load())
		}
		if took < wait || took > wait+time.Second {
			t.Fatalf("wait %v: busy after %v", wait, took)
		}
		close(hold)
		if p.Stats().Busy != 1 {
			t.Fatalf("busy count %d", p.Stats().Busy)
		}
		p.Close()
		if err := p.Run(1, func() {}); !errors.Is(err, ErrLanesClosed) {
			t.Fatalf("after Close: %v", err)
		}
	}
}

func TestLanesPreferSmallBodies(t *testing.T) {
	// Repeated: with both jobs waiting, a lane WITHOUT the priority picks one at random, so a single
	// round would pass half the time; 20 rounds leave it a 1-in-a-million chance.
	for round := 0; round < 20; round++ {
		lanesPreferSmallRound(t)
	}
}

func lanesPreferSmallRound(t *testing.T) {
	p := NewLanePool(laneCfg(1, 10*time.Second, 100, 0), LaneHooks{})
	defer p.Close()
	hold, held := make(chan struct{}), make(chan struct{})
	go func() { _ = p.Run(1, func() { close(held); <-hold }) }()
	<-held
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	for _, j := range []struct {
		name string
		size int64
	}{{"large", 1 << 20}, {"small", 50}} {
		j := j
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.Run(j.size, func() { mu.Lock(); order = append(order, j.name); mu.Unlock() })
		}()
		time.Sleep(15 * time.Millisecond) // the large job is waiting FIRST
	}
	close(hold)
	wg.Wait()
	if len(order) != 2 || order[0] != "small" {
		t.Fatalf("order %v: an idle lane must take the waiting small body before the large one", order)
	}
}

func TestLanesReleaseAfterLargeJobsAndOnClose(t *testing.T) {
	var released atomic.Int64
	p := NewLanePool(laneCfg(1, time.Second, 100, 1000), LaneHooks{Release: func() (int64, error) {
		released.Add(1)
		return 4096, nil
	}})
	_ = p.Run(999, func() {})
	if released.Load() != 0 {
		t.Fatal("a body below ReleaseSize must not release")
	}
	_ = p.Run(1000, func() {})
	if released.Load() != 1 || p.Stats().ReleasedBytes != 4096 {
		t.Fatalf("a body at ReleaseSize releases once: %d releases, %d B", released.Load(), p.Stats().ReleasedBytes)
	}
	p.Close()
	if released.Load() != 2 {
		t.Fatal("Close releases each lane's arena")
	}
	q := NewLanePool(laneCfg(1, time.Second, 100, 0), LaneHooks{Release: func() (int64, error) {
		t.Fatal("ReleaseSize 0 = never release after a job")
		return 0, nil
	}})
	_ = q.Run(1<<30, func() {})
	q.hooks.Release = nil
	q.Close()
}
