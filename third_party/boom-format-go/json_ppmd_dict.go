// BOOM dict-primed PPMd large-JSON decode - wire flag 0x27 (FLAG_JSON_PPMD_DICT).
//
// Go has no native PPMd of its own; it decodes 0x27 through the shared
// libboom_lz entry point boom_json_ppmd_dict_decode (ffi >= 11100), exactly as
// it inherits BOOM Micro and Quantum via CGO. The preset dictionary is NEVER on
// the wire: the varint dictId in the frame selects a VERSIONED, append-only
// registry entry (src/json-ppmd-dict-registry.json), which ships to the image
// as an asset. We resolve the dictId to bytes HERE (pure Go, no cgo) and pass
// them to the C decoder; dictId 0 = cold (no dictionary). An UNKNOWN dictId is
// refused BY NAME - never substituted with a different dictionary (the
// fail-OPEN defect) and never a silent misread.
//
// Security: the decompression-amplification bound (declared length <=
// min(256 MiB, 1024 * payload bytes)) is charged HERE, before the output buffer
// is allocated, so a tiny frame declaring gigabytes cannot force a huge
// allocation before the C decoder's own -3 can act. The C entry point
// re-charges the identical bound.
package boom

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FlagJSONPpmdDict is wire flag 0x27 (dict-primed PPMd large JSON, version 0x02).
const FlagJSONPpmdDict = 0x27

// FormatJSONPpmdDict is the HTTP-dispatch Format for a (2,0x27) body (SniffFormat
// renders an unlisted flag as "0x%02x", so this matches it).
const FormatJSONPpmdDict Format = "0x27"

// JsonPpmdDictMinFFIVersion is the first libboom_lz ffi version that exports
// boom_json_ppmd_dict_decode (1.11.0).
const JsonPpmdDictMinFFIVersion = 11100

// Decompression-amplification bound (CLAUDE.md DECOMPRESSION-bomb rule): the
// declared output is bounded against the INPUT bytes that actually arrived,
// never the attacker-declared length, and charged BEFORE any allocation.
const (
	ppmdDictAmpHardCap = 256 * 1024 * 1024 // 256 MiB absolute ceiling
	ppmdDictAmpK       = 1024
)

// IsJSONPpmdDictFrame reports whether data is a dict-primed PPMd (version 0x02,
// flag 0x27) frame.
func IsJSONPpmdDictFrame(data []byte) bool {
	return len(data) >= 6 &&
		data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D &&
		data[4] == 0x02 && data[5] == FlagJSONPpmdDict
}

// ppmdReadVarint reads an unsigned LEB128 varint from data at pos, returning the
// value and the position just past it.
func ppmdReadVarint(data []byte, pos int) (uint64, int, error) {
	var value uint64
	var shift uint
	p := pos
	for {
		if p >= len(data) {
			return 0, p, errors.New("boom: flag 0x27 truncated varint")
		}
		b := data[p]
		p++
		value |= uint64(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
		if shift > 63 {
			return 0, p, errors.New("boom: flag 0x27 varint overflow")
		}
	}
	return value, p, nil
}

// ppmdDictRegistry is the parsed append-only dictionary registry.
type ppmdDictRegistry struct {
	Entries []ppmdDictEntry `json:"entries"`
}

// ppmdDictEntry is one registry entry. A PRIVATE entry may ship without its
// bytes (a public build keeps the index but not the bytes), and an entry
// REMOVED before release (e.g. it carried personal data) keeps only its index
// and dictIdHash, so a frame that names it is refused BY NAME.
type ppmdDictEntry struct {
	Index       int    `json:"index"`
	Name        string `json:"name"`
	BytesBase64 string `json:"bytesBase64"`
	Private     bool   `json:"private"`
	Removed     *struct {
		Date   string `json:"date"`
		Reason string `json:"reason"`
	} `json:"removed"`
}

// PpmdDictUnavailableCode is the code the JS / Rust / Python 0x27 / 0x29
// decoders use for a dictionary this decoder does not hold (-4).
const PpmdDictUnavailableCode = -4

// PpmdDictUnavailableError is the refusal for a 0x27 / 0x29 dictId that this
// build cannot resolve to its REAL bytes: unknown, private-without-bytes, or
// removed before release. It is returned BEFORE any decode. Never an empty
// (cold) dictionary in its place: 0x27 carries no CRC, so a substituted
// dictionary would decode to WRONG bytes with no error.
type PpmdDictUnavailableError struct {
	DictID int
	Code   int // always PpmdDictUnavailableCode
	msg    string
}

func (e *PpmdDictUnavailableError) Error() string { return e.msg }

func ppmdDictUnavailable(dictID int, format string, args ...interface{}) error {
	return &PpmdDictUnavailableError{DictID: dictID, Code: PpmdDictUnavailableCode, msg: fmt.Sprintf(format, args...)}
}

// The append-only registry is parsed exactly once (sync.Once) into an immutable
// *ppmdDictRegistry, so concurrent decodes read it without a lock. The per-dictId
// decoded-bytes cache is a plain map, so every read and write of it is guarded by
// ppmdDictBytesMu. Before this, both were read/written unsynchronised and two
// concurrent decodes could fault the process (data race / concurrent map write).
var (
	ppmdRegistryOnce  sync.Once
	ppmdRegistryCache *ppmdDictRegistry
	ppmdRegistryErr   error

	ppmdDictBytesMu    sync.RWMutex
	ppmdDictBytesCache = map[int][]byte{}
)

// ppmdLoadRegistry parses the append-only dictionary registry exactly once. The
// parsed value is immutable thereafter. A load failure is memoised too: the
// registry is a static shipped asset, so a miss is a configuration fault rather
// than a transient condition, and re-reading it on every decode would be wasteful.
func ppmdLoadRegistry() (*ppmdDictRegistry, error) {
	ppmdRegistryOnce.Do(func() {
		path := ppmdRegistryPath()
		if path == "" {
			ppmdRegistryErr = errors.New(
				"boom: flag 0x27 preset-dictionary registry asset " +
					"(json_ppmd_dict_registry.json / $BOOM_PPMD_DICT_REGISTRY) is not available; refusing")
			return
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			ppmdRegistryErr = fmt.Errorf("boom: flag 0x27 cannot read dictionary registry %s: %v", path, err)
			return
		}
		reg := &ppmdDictRegistry{}
		if err := json.Unmarshal(raw, reg); err != nil {
			ppmdRegistryErr = fmt.Errorf("boom: flag 0x27 malformed dictionary registry %s: %v", path, err)
			return
		}
		ppmdRegistryCache = reg
	})
	return ppmdRegistryCache, ppmdRegistryErr
}

// ppmdRegistryPath resolves the registry asset, in order: $BOOM_PPMD_DICT_REGISTRY,
// an asset beside the executable, the working directory, then the dev source path.
func ppmdRegistryPath() string {
	if env := os.Getenv("BOOM_PPMD_DICT_REGISTRY"); env != "" {
		return env
	}
	const asset = "json_ppmd_dict_registry.json"
	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), asset))
	}
	candidates = append(candidates,
		asset,
		filepath.Join("src", "json-ppmd-dict-registry.json"),
		// dev fallback from plugins/go to the JS source of truth.
		filepath.Join("..", "..", "src", "json-ppmd-dict-registry.json"),
	)
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// ppmdResolveDict maps a dictId to its preset bytes. dictId 0 = cold (empty); an
// unknown dictId is refused BY NAME rather than substituted or misread.
func ppmdResolveDict(dictID int) ([]byte, error) {
	if dictID == 0 {
		return nil, nil
	}
	// Fast path: the per-dictId bytes cache, under a read lock so concurrent
	// decodes of the same dictId cannot race on the map.
	ppmdDictBytesMu.RLock()
	hit, ok := ppmdDictBytesCache[dictID]
	ppmdDictBytesMu.RUnlock()
	if ok {
		return hit, nil
	}
	reg, err := ppmdLoadRegistry()
	if err != nil {
		return nil, fmt.Errorf(
			"boom: flag 0x27 names dictId %d but the preset-dictionary registry could not be loaded: %v",
			dictID, err)
	}
	b, err := ppmdResolveEntry(reg, dictID)
	if err != nil {
		return nil, err
	}
	// Idempotent: two goroutines may decode the same entry and both store
	// identical bytes, but the map write itself is serialised.
	ppmdDictBytesMu.Lock()
	ppmdDictBytesCache[dictID] = b
	ppmdDictBytesMu.Unlock()
	return b, nil
}

// ppmdResolveEntry maps a non-zero dictId to its REAL preset bytes in reg, or
// refuses it BY NAME with a *PpmdDictUnavailableError (code -4). It is pure (no
// cache, no file I/O), so a test can inject a registry. Order: removed, then
// byte-less (private), then unknown - the same as JS resolveDict.
func ppmdResolveEntry(reg *ppmdDictRegistry, dictID int) ([]byte, error) {
	for i := range reg.Entries {
		e := &reg.Entries[i]
		if e.Index != dictID {
			continue
		}
		if e.Removed != nil {
			reason := e.Removed.Reason
			if k := strings.IndexByte(reason, ':'); k >= 0 {
				reason = reason[:k]
			}
			return nil, ppmdDictUnavailable(dictID,
				"boom: flag 0x27 dictId %d was removed before release (%s: %s). "+
					"Refusing - never decoded cold, never substituted (rc=-4)",
				dictID, e.Removed.Date, reason)
		}
		if e.BytesBase64 == "" {
			return nil, ppmdDictUnavailable(dictID,
				"boom: flag 0x27 dictId %d is a private dictionary, not in this build (public builds do not "+
					"ship its bytes). Refusing - never decoded cold, never substituted (rc=-4)",
				dictID)
		}
		b, err := base64.StdEncoding.DecodeString(e.BytesBase64)
		if err != nil {
			return nil, fmt.Errorf("boom: flag 0x27 dictId %d has malformed base64: %v", dictID, err)
		}
		if len(b) == 0 {
			// Defence in depth: never hand the decoder an empty dictionary for a non-zero dictId.
			return nil, ppmdDictUnavailable(dictID,
				"boom: flag 0x27 dictId %d is a private dictionary, not in this build (its bytes are empty). "+
					"Refusing - never decoded cold, never substituted (rc=-4)",
				dictID)
		}
		return b, nil
	}
	return nil, ppmdDictUnavailable(dictID,
		"boom: flag 0x27 names unknown dictId %d - this decoder does not hold that preset "+
			"dictionary (append-only registry has %d entries); refusing rather than substituting or misreading (rc=-4)",
		dictID, len(reg.Entries))
}

// ppmdDictParse validates a (2,0x27) frame, reads the two varints, charges the
// amplification bound against the payload bytes received, and resolves the dict.
// It returns the resolved dict bytes and the declared output length.
func ppmdDictParse(frame []byte) (dict []byte, outLen int, err error) {
	if !IsJSONPpmdDictFrame(frame) {
		return nil, 0, errors.New("boom: not a (version 0x02, flag 0x27) dict-primed PPMd frame")
	}
	dictID64, p, err := ppmdReadVarint(frame, 6)
	if err != nil {
		return nil, 0, err
	}
	outLen64, p2, err := ppmdReadVarint(frame, p)
	if err != nil {
		return nil, 0, err
	}
	// A declared output of 0 is MALFORMED - no encoder emits it.
	if outLen64 == 0 {
		return nil, 0, errors.New("boom: flag 0x27 declared output length 0 is malformed")
	}
	payloadLen := len(frame) - p2
	if payloadLen < 0 {
		payloadLen = 0
	}
	// Input-tied amplification bound, charged BEFORE allocating the output buffer.
	bound := uint64(ppmdDictAmpHardCap)
	if scaled := uint64(payloadLen) * ppmdDictAmpK; scaled < bound {
		bound = scaled
	}
	if outLen64 > bound || outLen64 > 0x7FFFFFFF {
		return nil, 0, fmt.Errorf(
			"boom: flag 0x27 declared output %d exceeds the decompression-amplification bound %d "+
				"(min(%d, %d * %d payload bytes)); refusing a decompression bomb",
			outLen64, bound, ppmdDictAmpHardCap, ppmdDictAmpK, payloadLen)
	}
	if dictID64 > 0x7FFFFFFF {
		return nil, 0, errors.New("boom: flag 0x27 dictId out of range")
	}
	dict, err = ppmdResolveDict(int(dictID64))
	if err != nil {
		return nil, 0, err
	}
	return dict, int(outLen64), nil
}
