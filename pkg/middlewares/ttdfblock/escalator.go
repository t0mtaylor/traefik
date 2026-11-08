package ttdfblock

import "net/netip"

// Escalator is the optional seam by which another middleware can push a specific resolved real
// client IP to the TTDF blocker. The wafqueue middleware can call it on a would-block/block to
// escalate an offender to the firewall tier; the same seam is deliberately left open for a
// future AI-bots detector. It is wired only where present: ttdfBlock implements it, and a caller
// that holds an Escalator reference invokes Escalate(ip, reason) from its own detection path.
//
// Escalate applies the SAME guardrails as the hot path (kill-switch + whitelist) and is
// non-blocking, so a caller on the request path pays only a constant-time channel send.
type Escalator interface {
	Escalate(ip netip.Addr, reason string)
}
