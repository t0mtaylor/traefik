//go:build boom_quantum

// Package boom - Quantum decode support (build tag `boom_quantum`).
//
// This file is the ONLY place in the public Go package that references the
// `quantum` subpackage. It is compiled in exclusively when the caller opts in:
//
//	go build -tags boom_quantum ./...
//	go test  -tags boom_quantum ./...
//
// Why: the Quantum ENCODER source (quantum/compress.go, bwt.go, jsonh.go,
// dict.go, ...) must never be published. The public snapshot repo
// (github.com/t0mtaylor/boom-format-go) ships this package WITHOUT the
// quantum/ directory, so the default build must not import it. With the tag
// off, quantum_stub.go supplies the same signature and the whole quantum/
// directory can simply be deleted from the snapshot with no build breakage.
//
// This mirrors the Rust crate, where Quantum is an opt-in overlay manifest
// (plugins/rust/quantum/Cargo.toml, `--features quantum`) rather than a
// dependency of the published crate, for the same reason.
package boom

import "github.com/t0mtaylor/boom-format-go/quantum"

// quantumBuiltIn reports whether Quantum decode support was compiled in.
const quantumBuiltIn = true

// quantumDecompress decompresses a Quantum payload (the bytes following the
// 6-byte BOOM header of a flag 0x25 / 0x26 document).
func quantumDecompress(payload []byte) ([]byte, error) {
	return quantum.Decompress(payload)
}
