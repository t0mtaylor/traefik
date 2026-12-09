// BOOM primed PPMd text decode - wire flag 0x28 (FLAG_PRIMED_PPMD_TEXT).
//
// Spec: docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md. A 0x28 frame carries
// web HTML/CSS/JS/XML coded by PPMd (or the CM coders, layout 2/3) against
// a PRIMED model built from a registered web dictionary. The dictionary is NEVER
// on the wire: each stream record names a dictId from the append-only registry
// src/primed-ppmd-text-dict-registry.json, whose blobs are build output of
// scripts/build-web-ppmd-dicts.mjs (permissively licensed; NOTICE ships beside
// them). Go has no PPMd of its own: it decodes through libboom_lz
// (boom_primed_text_dict_ids / _register_dict / _decode, ffi >= 11400), see
// primed_text_native.go. This file is pure Go and compiles in every build: the
// registry parse and the blob size + sha256 verification.
//
// Binding protocol (fleet-wide):
//  1. version-qualified header check (2,0x28); ffi >= 11400;
//  2. boom_primed_text_dict_ids -> the distinct non-zero dictIds the frame names;
//  3. each id: look it up in the registry (unknown -> NAMED refusal, -4 shape),
//     read <dir>/<blob>.bin, verify size + sha256 against the registry (a
//     mismatched blob is refused, never registered), register it ONCE;
//  4. probe decode (NULL buffer): the C side charges the amplification bound
//     before reporting the needed size; allocate exactly that; decode.
//
// Asset locations: $BOOM_PRIMED_TEXT_DICT_DIR / $BOOM_PRIMED_TEXT_DICT_REGISTRY,
// then the image paths /usr/local/share/boom/web-ppmd-dicts/ and
// /usr/local/share/boom/primed-ppmd-text-dict-registry.json, then the dev tree.
package boom

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// FlagPrimedText is wire flag 0x28 (primed PPMd text, version 0x02).
const FlagPrimedText = 0x28

// PrimedTextMinFFIVersion is the first libboom_lz exporting the 0x28 entry points (1.14.0).
const PrimedTextMinFFIVersion = 11400

// PrimedTextCMMinFFIVersion is the first libboom_lz expected to export
// boom_primed_text_register_cm_dict (primed-CM registry entries, record coder 2).
// Before it, a frame naming a primed-CM dictId is refused with the library's -4.
const PrimedTextCMMinFFIVersion = 11600

// PrimedTextAdmitWaitMinFFIVersion: boom_primed_text_set_admit_wait_ms + boom_primed_text_last_refusal (the
// C++ L2 libboom_lz). PLANNED number; ffi numbers are assigned at merge, so this must equal the ledger entry
// the L2 landing gets (plugins/native/ffi-version-ledger.json).
const PrimedTextAdmitWaitMinFFIVersion = 13900

// ENCODE side (2026-11-17, the Go server/proxy family). Each entry point gates on its own
// libboom_lz version and is resolved at RUNTIME (dlsym), so this binding still links against an
// older library and refuses by name instead.
const (
	// PrimedTextRegisterExMinFFIVersion: boom_primed_text_register_dict_ex, which carries the
	// registry's minLen ENCODER hint. Registering without it makes an entry compete for every
	// stream size, so the encoder would emit DIFFERENT frames from the JS reference and the C
	// servers; and a later register_dict_ex of the same id with a minLen is refused as a
	// conflict (-1), so the registration path must be the same for decode and encode.
	PrimedTextRegisterExMinFFIVersion = 12200
	// PrimedTextPrimeMinFFIVersion: boom_primed_text_prime (build the shared snapshots now).
	PrimedTextPrimeMinFFIVersion = 12100
	// PrimedTextThreadMinFFIVersion: boom_primed_text_warm_thread / _release_thread.
	PrimedTextThreadMinFFIVersion = 12400
	// PrimedTextRequestModeMinFFIVersion: boom_primed_text_encode_ex mode 2 (the pruned
	// per-request tournament).
	PrimedTextRequestModeMinFFIVersion = 12500
	// PrimedTextPrefaultMinFFIVersion: boom_primed_text_prefault.
	PrimedTextPrefaultMinFFIVersion = 12600
)

// PrimedTextType is a 0x28 web-text type (boom_primed_text_encode_ex content_type, and the
// registry type-mask bit). Values match BOOM_PPT_TYPE_* in plugins/cpp/include/boom/ppt_server_c.h.
type PrimedTextType int

const (
	PrimedTextCSS  PrimedTextType = 1
	PrimedTextJS   PrimedTextType = 2
	PrimedTextHTML PrimedTextType = 4
	PrimedTextXML  PrimedTextType = 8
	// PrimedTextAllTypes is every type bit (prime / warm / prefault masks).
	PrimedTextAllTypes uint32 = 1 | 2 | 4 | 8
)

// PrimedTextMode is an ENCODER mode (never on the wire). Values match BOOM_PPT_MODE_*.
type PrimedTextMode int

const (
	// PrimedTextModeBatch: best bytes, the CM coders at any size (build pipelines, cache fill).
	PrimedTextModeBatch PrimedTextMode = 0
	// PrimedTextModeInteractive: CM coders only for inputs <= 8 KiB.
	PrimedTextModeInteractive PrimedTextMode = 1
	// PrimedTextModeRequest: interactive on the per-REQUEST path (ffi >= 12500): a body of at
	// least the routing table's prune threshold runs the pruned "cascade" tournament.
	PrimedTextModeRequest PrimedTextMode = 2
)

// FormatPrimedText is the HTTP-dispatch Format for a (2,0x28) body (SniffFormat
// renders an unlisted flag as "0x%02x").
const FormatPrimedText Format = "0x28"

// ErrPrimedTextUnknownDict marks a frame that names a dictId this decoder does not
// hold (the library's rc -4, or a registry miss found by the binding first).
var ErrPrimedTextUnknownDict = errors.New("boom: flag 0x28 names an unregistered dictId")

// IsPrimedTextFrame reports whether data is a (version 0x02, flag 0x28) frame.
func IsPrimedTextFrame(data []byte) bool {
	return len(data) >= 6 &&
		data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D &&
		data[4] == 0x02 && data[5] == FlagPrimedText
}

type primedTextBlob struct {
	Name   string `json:"name"`
	Size   int    `json:"size"`
	Sha256 string `json:"sha256"`
}

type primedTextEntry struct {
	ID       uint32   `json:"id"`
	Blob     string   `json:"blob"`
	Order    uint32   `json:"order"`
	MemMiB   uint32   `json:"memMiB"`
	Types    []string `json:"types"`
	Coder    string   `json:"coder"`
	HashBits uint32   `json:"hashBits"`
	// MinLen is the ENCODER hint (never wire): the entry competes only for streams of at
	// least this many bytes. 0 = none.
	MinLen uint32 `json:"minLen"`
}

type primedTextRegistry struct {
	Blobs   []primedTextBlob  `json:"blobs"`
	Entries []primedTextEntry `json:"entries"`
}

// primedTextTypeMask maps registry type names to the library's type bits.
func primedTextTypeMask(types []string) (uint32, error) {
	var m uint32
	for _, t := range types {
		switch t {
		case "css":
			m |= 1
		case "js":
			m |= 2
		case "html":
			m |= 4
		case "xml":
			m |= 8
		default:
			return 0, fmt.Errorf("boom: flag 0x28 registry names unknown content type %q", t)
		}
	}
	return m, nil
}

var (
	primedRegOnce sync.Once
	primedReg     *primedTextRegistry
	primedRegErr  error
)

func primedTextFirstExisting(env string, candidates ...string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

func primedTextRegistryPath() string {
	return primedTextFirstExisting("BOOM_PRIMED_TEXT_DICT_REGISTRY",
		"/usr/local/share/boom/primed-ppmd-text-dict-registry.json",
		filepath.Join("src", "primed-ppmd-text-dict-registry.json"),
		filepath.Join("..", "..", "src", "primed-ppmd-text-dict-registry.json"))
}

func primedTextDictDir() string {
	return primedTextFirstExisting("BOOM_PRIMED_TEXT_DICT_DIR",
		"/usr/local/share/boom/web-ppmd-dicts",
		filepath.Join("plugins", "native", "build", "web-ppmd-dicts"),
		filepath.Join("..", "native", "build", "web-ppmd-dicts"))
}

func primedTextLoadRegistry() (*primedTextRegistry, error) {
	primedRegOnce.Do(func() {
		p := primedTextRegistryPath()
		if p == "" {
			primedRegErr = errors.New("boom: flag 0x28 dictionary registry " +
				"(primed-ppmd-text-dict-registry.json / $BOOM_PRIMED_TEXT_DICT_REGISTRY) is not available; refusing")
			return
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			primedRegErr = fmt.Errorf("boom: flag 0x28 cannot read dictionary registry %s: %v", p, err)
			return
		}
		r := &primedTextRegistry{}
		if err := json.Unmarshal(raw, r); err != nil {
			primedRegErr = fmt.Errorf("boom: flag 0x28 malformed dictionary registry %s: %v", p, err)
			return
		}
		sum := sha256.Sum256(raw)
		primedRegSHA = hex.EncodeToString(sum[:])
		primedReg = r
	})
	return primedReg, primedRegErr
}

// primedRegSHA is the sha256 of the exact registry bytes primedTextLoadRegistry parsed.
var primedRegSHA string

// PrimedTextRegistrySHA256 is the sha256 (hex) of the flag 0x28 dictionary registry THIS process
// loaded: the bytes it parsed, not a re-read file. An encode-once cache keys on it (as nginx does,
// with the ffi version) so a dictionary update can never serve a frame built against the old set.
func PrimedTextRegistrySHA256() (string, error) {
	if _, err := primedTextLoadRegistry(); err != nil {
		return "", err
	}
	return primedRegSHA, nil
}

// primedTextDictSpec is one registry entry resolved to VERIFIED blob bytes.
type primedTextDictSpec struct {
	ID       uint32
	Bytes    []byte
	CM       bool
	Order    uint32
	MemMiB   uint32
	HashBits uint32
	TypeMask uint32
	MinLen   uint32
}

// primedTextResolve looks dictID up in the registry and returns its verified
// blob. An unknown id wraps ErrPrimedTextUnknownDict; a missing or mismatched
// blob is a named refusal (never registered, never substituted).
func primedTextResolve(dictID uint32) (*primedTextDictSpec, error) {
	reg, err := primedTextLoadRegistry()
	if err != nil {
		return nil, err
	}
	var e *primedTextEntry
	for i := range reg.Entries {
		if reg.Entries[i].ID == dictID {
			e = &reg.Entries[i]
			break
		}
	}
	if e == nil {
		return nil, fmt.Errorf("%w: dictId %d is not in the registry (%d entries); refusing rather than substituting (rc=-4)",
			ErrPrimedTextUnknownDict, dictID, len(reg.Entries))
	}
	var b *primedTextBlob
	for i := range reg.Blobs {
		if reg.Blobs[i].Name == e.Blob {
			b = &reg.Blobs[i]
			break
		}
	}
	if b == nil {
		return nil, fmt.Errorf("boom: flag 0x28 registry entry %d names blob %q that the registry does not describe", dictID, e.Blob)
	}
	dir := primedTextDictDir()
	if dir == "" {
		return nil, fmt.Errorf("boom: flag 0x28 dictId %d needs web dictionary %q but no dictionary directory "+
			"($BOOM_PRIMED_TEXT_DICT_DIR, /usr/local/share/boom/web-ppmd-dicts) exists; refusing", dictID, e.Blob)
	}
	path := filepath.Join(dir, e.Blob+".bin")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("boom: flag 0x28 dictId %d needs web dictionary %s: %v; refusing", dictID, path, err)
	}
	sum := sha256.Sum256(data)
	if len(data) != b.Size || hex.EncodeToString(sum[:]) != b.Sha256 {
		return nil, fmt.Errorf("boom: flag 0x28 web dictionary %s fails its registry pin (size %d want %d, sha256 %s want %s); "+
			"refusing - rebuild with scripts/build-web-ppmd-dicts.mjs", path, len(data), b.Size, hex.EncodeToString(sum[:]), b.Sha256)
	}
	mask, err := primedTextTypeMask(e.Types)
	if err != nil {
		return nil, err
	}
	return &primedTextDictSpec{ID: e.ID, Bytes: data, CM: e.Coder == "cm", Order: e.Order,
		MemMiB: e.MemMiB, HashBits: e.HashBits, TypeMask: mask, MinLen: e.MinLen}, nil
}

// primedTextRegistryIDs returns every registry dictId whose types intersect typeMask. An
// ENCODER must register all of them before its first stream: unlike decode, which registers only
// the ids a frame names, the encode tournament chooses among every entry for the type.
func primedTextRegistryIDs(typeMask uint32) ([]uint32, error) {
	reg, err := primedTextLoadRegistry()
	if err != nil {
		return nil, err
	}
	var ids []uint32
	for _, e := range reg.Entries {
		m, err := primedTextTypeMask(e.Types)
		if err != nil {
			return nil, err
		}
		if m&typeMask != 0 {
			ids = append(ids, e.ID)
		}
	}
	return ids, nil
}
