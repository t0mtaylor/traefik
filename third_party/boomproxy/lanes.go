package boomproxy

// LanePool: the web-text encode LANES, the Go family's concurrency AND memory semaphore.
//
// libboom_lz keeps 0x28 working memory PER OS THREAD (~734 MiB for one warmed CSS lane, measured
// by the Go binding test 2026-11-17), and boom_primed_text_warm_thread / _release_thread act on
// the CALLING thread. A Go request goroutine may run on any OS thread, and a cgo call can make the
// runtime start more, so 0x28 encodes from request goroutines would warm an unbounded number of
// threads. Every encode therefore runs on one of EncodeSlots lane goroutines, each pinned to its OS
// thread with runtime.LockOSThread for life: the lane count IS the memory budget.
//
// HOW THE SEMAPHORE WORKS: a job is handed to a lane over an UNBUFFERED channel, so the hand-off
// succeeds only when a lane is idle and receiving. A request waits at most BusyWait for that and
// then gets ErrLanesBusy, served the counted `busy` fallback. Other requests are never blocked.
//
// INLINE VS POOLED (differs from nginx, deliberately): nginx encodes bodies <= InlineMax on the
// worker itself, so the event loop never stalls on a long encode. Go has no event loop to protect,
// and an encode off the lanes would warm an arbitrary thread. So in Go, InlineMax picks a lane
// PRIORITY: an idle lane takes a waiting small body (<= InlineMax) before a large one, so small
// encodes never queue behind multi-second ones.
//
// After a job whose body is at least ReleaseSize, the lane releases its arena
// (boom_primed_text_release_thread), as nginx / Apache do.

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	boom "github.com/t0mtaylor/boom-format-go"
)

// ReasonBusy: no encode lane became free within BusyWait; the body went out as the fallback.
const ReasonBusy = "busy"

// ErrLanesBusy is returned by Run when no lane took the job within the busy wait.
var ErrLanesBusy = errors.New("boomproxy: every web-text encode lane is busy")

// ErrLanesClosed is returned by Run after Close.
var ErrLanesClosed = errors.New("boomproxy: the web-text encode lanes are closed")

// LaneHooks are the per-thread operations a lane performs; the defaults call libboom_lz. Tests
// replace them to observe the pool without the native library.
type LaneHooks struct {
	Warm    func() error          // once per lane, on its pinned thread, before any job
	Release func() (int64, error) // after a job of at least ReleaseSize, on that thread
}

// NativeLaneHooks warms every 0x28 type on the lane's thread and releases its arena. On a library
// older than ffi 12400 warm/release return a named error, which the pool counts and ignores (an
// unwarmed lane still encodes correctly; it is only slower on its first job).
func NativeLaneHooks() LaneHooks {
	return LaneHooks{
		Warm: func() error {
			_, err := boom.PrimedTextWarmThread(boom.PrimedTextAllTypes)
			return err
		},
		Release: boom.PrimedTextReleaseThread,
	}
}

type laneJob struct {
	size int64
	fn   func()
	done chan struct{}
}

// LaneStats counts what the pool did.
type LaneStats struct {
	Jobs, Busy, Releases, WarmErrors, ReleaseErrors int64
	ReleasedBytes                                   int64
}

// LanePool is safe for concurrent use.
type LanePool struct {
	small, large chan *laneJob
	quit         chan struct{}
	wg           sync.WaitGroup
	closeOnce    sync.Once
	inlineMax    int64
	releaseSize  int64
	busyWait     time.Duration
	hooks        LaneHooks

	jobs, busy, releases, warmErr, relErr, released atomic.Int64
}

// NewLanePool starts cfg.EncodeSlots lanes (cfg must be Resolve()d). It returns when every lane
// has warmed, so no request pays a warm-up.
func NewLanePool(cfg WebTextConfig, hooks LaneHooks) *LanePool {
	p := &LanePool{
		small: make(chan *laneJob), large: make(chan *laneJob), quit: make(chan struct{}),
		inlineMax: cfg.InlineMax, releaseSize: cfg.ReleaseSize, busyWait: cfg.BusyWait, hooks: hooks,
	}
	n := cfg.EncodeSlots
	if n < 1 {
		n = 1 // an unresolved config; Resolve() never yields < 1
	}
	var ready sync.WaitGroup
	ready.Add(n)
	p.wg.Add(n)
	for i := 0; i < n; i++ {
		go p.lane(&ready)
	}
	ready.Wait()
	return p
}

func (p *LanePool) lane(ready *sync.WaitGroup) {
	defer p.wg.Done()
	runtime.LockOSThread() // for life: warm, every job and every release run on THIS thread
	defer runtime.UnlockOSThread()
	if p.hooks.Warm != nil {
		if err := p.hooks.Warm(); err != nil {
			p.warmErr.Add(1)
		}
	}
	ready.Done()
	for {
		var j *laneJob
		select { // a waiting small body first
		case j = <-p.small:
		default:
			select {
			case j = <-p.small:
			case j = <-p.large:
			case <-p.quit:
				p.releaseNow()
				return
			}
		}
		j.fn()
		p.jobs.Add(1)
		if p.releaseSize > 0 && j.size >= p.releaseSize {
			p.releaseNow()
		}
		close(j.done)
	}
}

func (p *LanePool) releaseNow() {
	if p.hooks.Release == nil {
		return
	}
	n, err := p.hooks.Release()
	if err != nil {
		p.relErr.Add(1)
		return
	}
	p.releases.Add(1)
	p.released.Add(n)
}

// Run executes fn on an encode lane and returns when it has finished. size is the body's length:
// it picks the lane priority (<= InlineMax first) and whether the lane releases its arena
// afterwards. If no lane takes the job within the busy wait, fn never runs and Run returns
// ErrLanesBusy. The encode itself is not timed out; its cost is bounded by SyncMax.
func (p *LanePool) Run(size int64, fn func()) error {
	j := &laneJob{size: size, fn: fn, done: make(chan struct{})}
	ch := p.large
	if size <= p.inlineMax {
		ch = p.small
	}
	select {
	case <-p.quit:
		return ErrLanesClosed
	default:
	}
	if p.busyWait <= 0 {
		select {
		case ch <- j:
		default:
			p.busy.Add(1)
			return ErrLanesBusy
		}
	} else {
		t := time.NewTimer(p.busyWait)
		select {
		case ch <- j:
			t.Stop()
		case <-t.C:
			p.busy.Add(1)
			return ErrLanesBusy
		case <-p.quit:
			t.Stop()
			return ErrLanesClosed
		}
	}
	<-j.done
	return nil
}

// Close stops the lanes after their current job; each releases its arena on the way out.
func (p *LanePool) Close() {
	p.closeOnce.Do(func() { close(p.quit) })
	p.wg.Wait()
}

// Stats reports what the pool did.
func (p *LanePool) Stats() LaneStats {
	return LaneStats{
		Jobs: p.jobs.Load(), Busy: p.busy.Load(), Releases: p.releases.Load(),
		WarmErrors: p.warmErr.Load(), ReleaseErrors: p.relErr.Load(), ReleasedBytes: p.released.Load(),
	}
}
