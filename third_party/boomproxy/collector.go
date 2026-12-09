package boomproxy

// Collector: the web-text 0x28 path's BOUNDED body collection (security review 2026-11-17, the
// same fix as nginx / Apache). The 0x28 tournament needs the whole body, and a chunked upstream
// announces no length, so an unbounded collector would hold a multi-GB response in memory and then
// encode it. The cap is enforced WHILE data arrives:
//
//   - Add appends a chunk only if the total stays <= the cap, and the buffer is never ALLOCATED
//     past it either (explicit growth, not append's rounding).
//   - The first chunk that would cross it is REFUSED (Add returns false) and the collector is
//     over cap for good. The transport then sends Prefix() unencoded, then that chunk, then every
//     later chunk as it arrives: byte-exact pass-through, counted ReasonOverCap, with no
//     tournament and no background 0x28 encode.
//   - A known Content-Length above the cap is never collected (NewCollector returns an over-cap
//     collector holding nothing).

import "errors"

// ReasonOverCap: the body crossed the collection ceiling; it went out unencoded.
const ReasonOverCap = "over-cap"

// ErrOverCap is returned by Add once the collector is over cap.
var ErrOverCap = errors.New("boomproxy: body exceeds the web-text collection cap")

// Collector collects one response body up to a hard cap.
type Collector struct {
	buf  []byte
	cap  int64
	over bool
}

// NewCollector starts a collector with a hard cap of capBytes (a resolved WebTextConfig.CollectMax;
// a cap < 1 collects nothing). contentLength is the response's Content-Length, or < 0 when unknown
// (chunked): a known length above the cap makes the collector over cap before any byte arrives,
// and a known length within it pre-sizes the buffer exactly.
func NewCollector(capBytes, contentLength int64) *Collector {
	c := &Collector{cap: capBytes}
	switch {
	case capBytes < 1 || contentLength > capBytes:
		c.over = true
	case contentLength >= 0:
		c.buf = make([]byte, 0, contentLength)
	}
	return c
}

// Add appends p if the collected total stays within the cap. It returns ErrOverCap, WITHOUT
// appending p, when p would cross it, and for every call after that.
func (c *Collector) Add(p []byte) error {
	if c.over {
		return ErrOverCap
	}
	// The room-left form, never `held+len(p) > cap`: every length a transport derives from the
	// wire must be compared this way (security review 2026-11-17, the squid chunk-size overflow).
	// 0 <= held <= cap is this type's invariant, so the subtraction cannot overflow.
	held := int64(len(c.buf))
	if int64(len(p)) > c.cap-held {
		c.over = true
		return ErrOverCap
	}
	need := held + int64(len(p)) // <= c.cap, checked above
	if need > int64(cap(c.buf)) {
		// Grow explicitly: append's own growth rounds the backing array UP (measured: 57,344 B for
		// a 50,469 B cap), so the cap would bound what is held but not what is allocated.
		grown := 2 * int64(cap(c.buf))
		if grown < need {
			grown = need
		}
		if grown > c.cap {
			grown = c.cap
		}
		nb := make([]byte, len(c.buf), grown)
		copy(nb, c.buf)
		c.buf = nb
	}
	c.buf = append(c.buf, p...)
	return nil
}

// Over reports whether the body crossed (or was announced above) the cap.
func (c *Collector) Over() bool { return c.over }

// Prefix is what was collected before the cap was crossed (the whole body when Over is false).
// Over cap, the transport sends it first, unencoded.
func (c *Collector) Prefix() []byte { return c.buf }

// Len is the number of bytes held.
func (c *Collector) Len() int64 { return int64(len(c.buf)) }
