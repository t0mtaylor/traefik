package boomcodec

import (
	"testing"

	boom "github.com/t0mtaylor/boom-format/plugins/go/boom"
)

func TestWireEnabledFlag(t *testing.T) {
	cases := map[string]bool{
		"":      false,
		"0":     false,
		"off":   false,
		"false": false,
		"1":     true,
		"on":    true,
		"TRUE":  true,
		"Yes":   true,
		" on ":  true,
	}
	for v, want := range cases {
		t.Setenv("BOOM_WIRE", v)
		if got := WireEnabled(); got != want {
			t.Fatalf("WireEnabled with BOOM_WIRE=%q = %v, want %v", v, got, want)
		}
	}
}

// MarshalWire must accept a struct (which boom.Encode alone cannot), normalise it via json tags,
// and honour the flag: JSON when off, BOOM when on. UnmarshalWire reads either back into a struct.
func TestMarshalWireStructFlagGated(t *testing.T) {
	type hb struct {
		Node string `json:"node"`
		N    int64  `json:"n"`
		OK   bool   `json:"ok"`
	}
	in := hb{Node: "mx03", N: 42, OK: true}

	// Off ⇒ JSON.
	t.Setenv("BOOM_WIRE", "")
	jb, err := MarshalWire(in)
	if err != nil {
		t.Fatalf("MarshalWire off: %v", err)
	}
	if boom.IsValidBoom(jb) {
		t.Fatal("off must be JSON")
	}
	var back hb
	if err := UnmarshalWire(jb, &back); err != nil || back != in {
		t.Fatalf("read-both JSON: err=%v got=%+v want=%+v", err, back, in)
	}

	// On ⇒ BOOM.
	t.Setenv("BOOM_WIRE", "1")
	bb, err := MarshalWire(in)
	if err != nil {
		t.Fatalf("MarshalWire on: %v", err)
	}
	if !boom.IsValidBoom(bb) {
		t.Fatal("on must be BOOM")
	}
	var back2 hb
	if err := UnmarshalWire(bb, &back2); err != nil || back2 != in {
		t.Fatalf("read-both BOOM: err=%v got=%+v want=%+v", err, back2, in)
	}
}
