// Flag 0x27 / 0x29 refusal of a dictId this build cannot resolve to its REAL
// bytes: removed before release (dictId 4, PII), private without bytes, or
// unknown (dictId 99). Pure Go (no cgo): the resolver runs BEFORE any decode,
// so the default `go test ./...` pass proves it. A substituted (empty / cold)
// dictionary is a silent misread risk: 0x27 carries no CRC.
//
// Run: go test -count=1 -run 'PpmdDictRefuse' .
package boom

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func ppmdRefuseRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "pact", "conformance", "fixtures", name))
	if err != nil {
		t.Fatalf("read committed vector %s: %v", name, err)
	}
	return b
}

// ppmdRefuseRequireRegistry fails (never skips): the registry is a shipped asset.
func ppmdRefuseRequireRegistry(t *testing.T) {
	t.Helper()
	if _, err := ppmdLoadRegistry(); err != nil {
		t.Fatalf("0x27 registry not loadable from %q: %v", ppmdRegistryPath(), err)
	}
}

// ppmdRefuseAssert checks a refusal: no dictionary bytes, a *PpmdDictUnavailableError
// with code -4 and the named dictId, and every word in want.
func ppmdRefuseAssert(t *testing.T, what string, dict []byte, err error, id int, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: dictId %d was NOT refused (dict %d bytes) - a substituted dictionary is a silent misread", what, id, len(dict))
	}
	if dict != nil {
		t.Fatalf("%s: refusal returned %d dictionary bytes as well as an error", what, len(dict))
	}
	var ue *PpmdDictUnavailableError
	if !errors.As(err, &ue) || ue.Code != PpmdDictUnavailableCode || ue.DictID != id {
		t.Fatalf("%s: want *PpmdDictUnavailableError{DictID:%d, Code:-4}, got %T %v", what, id, err, err)
	}
	msg := err.Error()
	for _, w := range append([]string{"dictId " + strconv.Itoa(id)}, want...) {
		if !strings.Contains(msg, w) {
			t.Fatalf("%s: message lacks %q: %q", what, w, msg)
		}
	}
}

// TestPpmdDictRefuseVector0x27 drives the committed (2,0x27) vectors through the
// frame parser that JSONPpmdDictDecodeNative calls before any cgo.
func TestPpmdDictRefuseVector0x27(t *testing.T) {
	ppmdRefuseRequireRegistry(t)
	dict, outLen, err := ppmdDictParse(ppmdRefuseRead(t, "json_ppmd_dict_removed_id4.boom"))
	ppmdRefuseAssert(t, "json_ppmd_dict_removed_id4", dict, err, 4, "removed before release", "2026-11-23")
	if outLen != 0 {
		t.Fatalf("removed_id4: refusal reported an output length %d", outLen)
	}
	dict, outLen, err = ppmdDictParse(ppmdRefuseRead(t, "json_ppmd_dict_unknown_id99.boom"))
	ppmdRefuseAssert(t, "json_ppmd_dict_unknown_id99", dict, err, 99, "unknown")
	if outLen != 0 {
		t.Fatalf("unknown_id99: refusal reported an output length %d", outLen)
	}
}

// TestPpmdDictRefuseVector0x29 resolves the dictId of the committed (2,0x29)
// vectors (frame offset 8, after the layout and transform bytes) with the same
// resolver JSONStructPpmdDecodeNative uses, and checks the 0x29 re-wrap keeps it.
func TestPpmdDictRefuseVector0x29(t *testing.T) {
	ppmdRefuseRequireRegistry(t)
	for _, c := range []struct {
		name string
		id   int
		want []string
	}{
		{"json_struct_ppmd_removed_id4.boom", 4, []string{"removed before release", "2026-11-23"}},
		{"json_struct_ppmd_unknown_id99.boom", 99, []string{"unknown"}},
	} {
		frame := ppmdRefuseRead(t, c.name)
		if !IsJSONStructPpmdFrame(frame) || len(frame) < 9 {
			t.Fatalf("%s: not a (2,0x29) frame", c.name)
		}
		id, _, err := ppmdReadVarint(frame, 8)
		if err != nil || int(id) != c.id {
			t.Fatalf("%s: dictId at offset 8 = %d (%v), want %d", c.name, id, err, c.id)
		}
		dict, err := ppmdResolveDict(int(id))
		ppmdRefuseAssert(t, c.name, dict, err, c.id, c.want...)
		wrapped := jsonStructPpmdWrapDictErr(err) // the exact re-wrap the native 0x29 path applies
		ppmdRefuseAssert(t, c.name+" (0x29 wrap)", nil, wrapped, c.id, append([]string{"flag 0x29"}, c.want...)...)
	}
}

// TestPpmdDictRefuseByteless injects registries: a byte-less REMOVED entry, a
// byte-less PRIVATE entry, and an entry whose bytes decode to nothing. None may
// resolve to an empty (cold) dictionary.
func TestPpmdDictRefuseByteless(t *testing.T) {
	reg := &ppmdDictRegistry{}
	if err := json.Unmarshal([]byte(`{"entries":[
		{"index":1,"name":"real","bytesBase64":"QUJD"},
		{"index":2,"name":"gone","private":true,"removed":{"date":"2026-11-23","reason":"pre-release removal, PII: test"}},
		{"index":3,"name":"priv","private":true},
		{"index":5,"name":"empty","bytesBase64":"","private":false}
	]}`), reg); err != nil {
		t.Fatal(err)
	}
	if b, err := ppmdResolveEntry(reg, 1); err != nil || string(b) != "ABC" {
		t.Fatalf("a real entry must resolve: %q %v", b, err)
	}
	b, err := ppmdResolveEntry(reg, 2)
	ppmdRefuseAssert(t, "byte-less removed entry", b, err, 2, "removed before release", "2026-11-23", "pre-release removal, PII")
	b, err = ppmdResolveEntry(reg, 3)
	ppmdRefuseAssert(t, "byte-less private entry", b, err, 3, "is a private dictionary, not in this build")
	b, err = ppmdResolveEntry(reg, 5)
	ppmdRefuseAssert(t, "empty-bytes entry", b, err, 5, "is a private dictionary, not in this build")
	b, err = ppmdResolveEntry(reg, 99)
	ppmdRefuseAssert(t, "unregistered id", b, err, 99, "unknown")
}
