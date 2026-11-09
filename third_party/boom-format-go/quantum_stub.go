//go:build !boom_quantum

// Package boom - Quantum decode stub (default build).
//
// The default build of this package contains NO Quantum sources at all, so
// that the public snapshot can ship without them. Decoding a Quantum-wrapped
// document (flags 0x25 / 0x26) returns ErrQuantumUnavailable instead of
// silently returning wrong data.
//
// Rebuild with `-tags boom_quantum` (private tree only, where the quantum/
// subpackage is present) to enable it. See quantum_enabled.go for the full
// rationale; the Rust crate uses the equivalent opt-in overlay manifest
// (plugins/rust/quantum/Cargo.toml, `--features quantum`).
package boom

// quantumBuiltIn reports whether Quantum decode support was compiled in.
const quantumBuiltIn = false

// quantumDecompress always fails in the default build. ErrQuantumUnavailable
// is declared in boom.go so it exists in BOTH build configurations.
func quantumDecompress(_ []byte) ([]byte, error) {
	return nil, ErrQuantumUnavailable
}
