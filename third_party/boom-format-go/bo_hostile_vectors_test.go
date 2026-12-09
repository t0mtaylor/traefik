package boom

// Binary Object hostile packed-array frames - parity with the JS + C++ fix (b97552e7).
//
// Drives every vector in pact/bo-hostile-vectors/vectors.json through both Binary Object decode
// entry points (Decode and DecodeOrdered): a `refuse` frame must return an error, quickly (a
// `_huge` frame declares 2^32-1 elements in 15 bytes and must be refused BEFORE make() allocates
// from that count); a `decode` frame must equal its `json`. Plus hand-built TABLE / COLUMNAR typed
// columns and counts whose int conversion wraps (int(2^62)*4 is negative, so the old
// `d.pos+int(length)*4 > len(d.buf)` check passed and make() panicked).

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

type boHostileVector struct {
	Name   string `json:"name"`
	Expect string `json:"expect"`
	Rule   string `json:"rule"`
	Frame  string `json:"frame"`
	JSON   string `json:"json"`
}

func loadBoHostileVectors(t *testing.T) []boHostileVector {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "pact", "bo-hostile-vectors", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var doc struct {
		Vectors []boHostileVector `json:"vectors"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	var out []boHostileVector
	skipped := map[string]int{}
	for _, v := range doc.Vectors {
		if boImplementedRules[v.Rule] {
			out = append(out, v)
		} else {
			skipped[v.Rule]++
		}
	}
	// Never silent: every rule this port skips is printed with its vector count (green-while-broken guard).
	for rule, n := range skipped {
		fmt.Fprintf(os.Stderr, "SKIPPED %s: %d vectors, not implemented in Go\n", rule, n)
	}
	return out
}

// boImplementedRules: the decoder rules Go has landed (vectors.json tags every vector with its "rule"). Every
// count is derived from the file, never a literal (a literal went stale when vectors were added and blocked the
// row). The output-budget port (wip/bo-budget-a) implements all four.
var boImplementedRules = map[string]bool{"packed-bounds": true, "budget": true, "budget-rle": true, "budget-ref": true}

var boHostileDecoders = []struct {
	name string
	fn   func([]byte) (interface{}, error)
}{
	{"Decode", Decode},
	{"DecodeOrdered", DecodeOrdered},
}

// decodeNoPanic turns a decoder panic into a test failure naming the frame (a panic would
// otherwise abort the whole package's tests).
func decodeNoPanic(t *testing.T, fn func([]byte) (interface{}, error), name string, frame []byte) (out interface{}, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: decoder PANICKED: %v", name, r)
		}
	}()
	start := time.Now()
	out, err = fn(frame)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("%s: took %v", name, d)
	}
	return out, err
}

// normalise renders a decoded value through encoding/json so it compares with a parsed `json`.
func normalise(t *testing.T, v interface{}) interface{} {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func TestBoHostileVectors(t *testing.T) {
	vs := loadBoHostileVectors(t)
	wantRefuse, wantDecode := 0, 0
	for _, v := range vs {
		if v.Expect == "refuse" {
			wantRefuse++
		} else if v.Expect == "decode" {
			wantDecode++
		}
	}
	if wantRefuse == 0 || wantDecode == 0 {
		t.Fatalf("vectors.json has %d refuse / %d decode vectors for the implemented rules", wantRefuse, wantDecode)
	}
	// Every failure is one line "FAILED vector <name> (<decoder>): <why>": ci/jenkins/bin/mutant-batch.sh
	// counts a mutant as KILLED only when a failing line names its declared vector. Failures are
	// collected (one red vector cannot hide another), and a heap watchdog turns a runaway decode
	// into such a line plus exit(1) instead of an anonymous OOM kill of the container.
	var fails []string
	for _, d := range boHostileDecoders {
		for _, v := range vs {
			frame, err := hex.DecodeString(v.Frame)
			if err != nil {
				t.Fatalf("%s: hex: %v", v.Name, err)
			}
			out, err, why := decodeIsolated(t, d.name, v.Name, frame)
			fail := func(format string, a ...interface{}) {
				fails = append(fails, fmt.Sprintf("FAILED vector %s (%s): ", v.Name, d.name)+fmt.Sprintf(format, a...))
			}
			if why != "" {
				fail("%s", why)
				continue
			}
			switch v.Expect {
			case "refuse":
				if err == nil {
					fail("hostile frame decoded; must be refused")
					continue
				}
				// the budget vectors must be refused BY NAME (the budget, or - for the > Int.MAX
				// counts - the remaining-bytes bound that precedes it), not by an incidental error
				if strings.HasPrefix(v.Name, "bo_budget_") && !errors.Is(err, ErrOutputBudget) &&
					!strings.Contains(err.Error(), "remaining byte") {
					fail("refused, but not by the output budget: %v", err)
				}
				if strings.HasSuffix(v.Name, "ref_out_of_range") && !errors.Is(err, ErrInvalidRef) && !errors.Is(err, ErrInvalidDictRef) {
					fail("not refused by name: %v", err)
				}
			case "decode":
				if err != nil {
					fail("decode failed: %v", err)
					continue
				}
				var want interface{}
				if err := json.Unmarshal([]byte(v.JSON), &want); err != nil {
					t.Fatalf("%s: want json: %v", v.Name, err)
				}
				if got := normalise(t, out); !reflect.DeepEqual(got, want) {
					fail("decoded to a different value")
				}
			default:
				fail("unknown expect %q", v.Expect)
			}
		}
	}
	if len(fails) > 0 {
		t.Errorf("%d vector decode(s) failed:\n%s", len(fails), strings.Join(fails, "\n"))
	}
}

// decodeIsolated decodes one vector in a CHILD process (this test binary re-run on
// TestBoHostileChild), then again in-process for the value. A guard switched off by a mutant can make
// the decoder ask for tens of GB in one allocation, which kills the process with a fatal "out of
// memory" that names no vector; isolating the attempt turns any crash, hang or runaway heap into a
// FAILED line naming the vector.
func decodeIsolated(t *testing.T, decoder, name string, frame []byte) (out interface{}, err error, why string) {
	t.Helper()
	// the frame goes through a temp FILE: as an env var a 5 MB vector (bo_budget_cumulative_packed_bool)
	// failed fork/exec with "argument list too long" (m1-run #327)
	tmp, err := os.CreateTemp("", "bo-hostile-frame-*.bin")
	if err != nil {
		return nil, nil, fmt.Sprintf("temp file for the isolated child: %v", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(frame); err != nil {
		tmp.Close()
		return nil, nil, fmt.Sprintf("temp file for the isolated child: %v", err)
	}
	tmp.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBoHostileChild$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), "BO_HOSTILE_CHILD_DECODER="+decoder, "BO_HOSTILE_CHILD_FRAME_FILE="+tmp.Name())
	res, cerr := cmd.CombinedOutput()
	if cerr != nil {
		tail := string(res)
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		return nil, nil, fmt.Sprintf("decode crashed in an isolated child (%v): %s", cerr, strings.ReplaceAll(tail, "\n", " | "))
	}
	for _, d := range boHostileDecoders {
		if d.name == decoder {
			start := time.Now()
			out, err = d.fn(frame)
			if el := time.Since(start); el > 5*time.Second {
				why = fmt.Sprintf("took %v", el)
			}
			return out, err, why
		}
	}
	return nil, nil, "unknown decoder " + decoder
}

// TestBoHostileChild is the isolated half of decodeIsolated; it does nothing unless run as the child.
// The child exits 0 whether the frame decodes or is refused; only a panic, a fatal runtime error,
// a heap above 1 GiB or the timeout makes it fail.
func TestBoHostileChild(t *testing.T) {
	decoder := os.Getenv("BO_HOSTILE_CHILD_DECODER")
	if decoder == "" {
		t.Skip("child process only")
	}
	frame, err := os.ReadFile(os.Getenv("BO_HOSTILE_CHILD_FRAME_FILE"))
	if err != nil {
		t.Fatalf("child frame: %v", err)
	}
	debug.SetMemoryLimit(1 << 30)
	go func() {
		var ms runtime.MemStats
		for range time.Tick(20 * time.Millisecond) {
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > 1<<30 {
				fmt.Printf("heap passed 1 GiB (%d B)\n", ms.HeapAlloc)
				os.Exit(3)
			}
		}
	}()
	for _, d := range boHostileDecoders {
		if d.name == decoder {
			_, _ = d.fn(frame)
			return
		}
	}
	t.Fatalf("unknown decoder %s", decoder)
}

func TestBoHostileTypedColumnsAndWrappingCounts(t *testing.T) {
	refuse := map[string]string{
		// COLUMNAR / TABLE with one typed column declaring 2^32-1 rows in a few bytes
		"columnar_float64_huge": "424f4f4d010073ffffffff0f01016184010203",
		"table_int32_huge":      "424f4f4d010070ffffffff0f0130016182010203",
		"columnar_int16_trunc":  "424f4f4d0100730201016181010002",
		// 0x82 count 2^62: int(count)*4 wraps negative - the old check passed, make() panicked
		"int32_count_wraps_int": "424f4f4d0100828080808080808080400101",
		// 0x84 count 2^61: count*8 wraps to 0
		"float64_count_wraps": "424f4f4d01008480808080808080802001",
		// 0x85 count 2^64-1: the result slice was allocated BEFORE the byte check
		"bool_count_max": "424f4f4d010085ffffffffffffffffff0101",
		// 0x30 string length 2^63: int(length) negative
		"string_len_wraps_int": "424f4f4d01003080808080808080808001",
	}
	for _, d := range boHostileDecoders {
		for name, h := range refuse {
			frame, _ := hex.DecodeString(h)
			if out, err := decodeNoPanic(t, d.fn, d.name+"/"+name, frame); err == nil {
				t.Fatalf("%s/%s: decoded to %v; must be refused", d.name, name, out)
			}
		}
		frame, _ := hex.DecodeString("424f4f4d010073020101618101000200")
		out, err := decodeNoPanic(t, d.fn, d.name+"/columnar_int16_exact", frame)
		if err != nil {
			t.Fatalf("%s: columnar control: %v", d.name, err)
		}
		want := []interface{}{map[string]interface{}{"a": 1.0}, map[string]interface{}{"a": 2.0}}
		if got := normalise(t, out); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: columnar control got %v", d.name, got)
		}
	}
}

func boVint(n uint64) []byte {
	var o []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n == 0 {
			return append(o, b)
		}
		o = append(o, b|0x80)
	}
}

var boHdr = []byte{0x42, 0x4f, 0x4f, 0x4d, 0x01, 0x00}

// boRLEC builds a COLUMNAR with one RLE_CONST column "a", as make-vectors.mjs builds it.
func boRLEC(rows uint64, c []byte) []byte {
	f := append(append([]byte{}, boHdr...), 0x73)
	f = append(f, boVint(rows)...)
	f = append(f, 0x01, 0x01, 0x61, 0x74)
	return append(f, c...)
}

// RLE_CONST addendum (2026-11-21; bo_budget_rle_{array,object,longstring}_const): the constant is
// copied into every row, so every copy is charged (a container by its elements + bytes, a string by
// ceil(bytes/8)); container constants are ACCEPTED because older encoders emitted them.
func TestBoBudgetRLEConst(t *testing.T) {
	packed := append([]byte{0x80}, boVint(1000)...)
	for i := 0; i < 1000; i++ {
		packed = append(packed, byte(i&0x7f))
	}
	obj := append([]byte{0x50, 0x01, 0x30, 0x01, 0x61}, packed...)
	long := append([]byte{0x30}, boVint(4000)...)
	for i := 0; i < 4000; i++ {
		long = append(long, byte(0x61+i%26))
	}
	cases := []struct {
		name, want string
		frame      []byte
	}{
		{"array_const", "RLE_CONST", boRLEC(100000, packed)},
		{"object_const", "RLE_CONST", boRLEC(100000, obj)},
		{"longstring_const", "RLE_CONST", boRLEC(100000, long)},
	}
	short := append(append([]byte{0x30}, boVint(100)...), bytes.Repeat([]byte("abcdefghij"), 10)...)
	for _, d := range boHostileDecoders {
		for _, c := range cases {
			_, err := decodeNoPanic(t, d.fn, d.name+"/"+c.name, c.frame)
			if err == nil || !errors.Is(err, ErrOutputBudget) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%s/%s: want a refusal naming %q, got %v", d.name, c.name, c.want, err)
			}
		}
		out, err := decodeNoPanic(t, d.fn, d.name+"/string_const_control", boRLEC(1000, short))
		if err != nil {
			t.Fatalf("%s: 1,000 rows x 100-byte constant: %v", d.name, err)
		}
		if got := normalise(t, out).([]interface{}); len(got) != 1000 {
			t.Fatalf("%s: rows %d", d.name, len(got))
		}
		// control: a small CONTAINER constant (3 rows x ["a"]) - what older encoders emitted - decodes
		out, err = decodeNoPanic(t, d.fn, d.name+"/container_const_control", boRLEC(3, []byte{0x40, 0x01, 0x30, 0x01, 0x61}))
		want := []interface{}{}
		for i := 0; i < 3; i++ {
			want = append(want, map[string]interface{}{"a": []interface{}{"a"}})
		}
		if err != nil || !reflect.DeepEqual(normalise(t, out), want) {
			t.Fatalf("%s: container constant x 3 rows: %v %v", d.name, out, err)
		}
	}
}

func TestBoBudgetZeroColumns(t *testing.T) {
	for _, d := range boHostileDecoders {
		for _, m := range []byte{0x70, 0x73} {
			_, err := decodeNoPanic(t, d.fn, d.name+"/zero_cols", append(append([]byte{}, boHdr...), m, 0x05, 0x00))
			if err == nil || !strings.Contains(err.Error(), "0 columns") {
				t.Fatalf("%s/%#x: want a 0-columns refusal, got %v", d.name, m, err)
			}
			out, err := decodeNoPanic(t, d.fn, d.name+"/zero_rows", append(append([]byte{}, boHdr...), m, 0x00, 0x00))
			if err != nil || len(normalise(t, out).([]interface{})) != 0 {
				t.Fatalf("%s/%#x: 0 rows: %v %v", d.name, m, out, err)
			}
		}
	}
}

// Encoder side: decode(encode(x)) stays total. 10,000 identical rows still encode as an all-RLE
// COLUMNAR (inside budgetK x bytes); 30,000 would not, so the encoder falls back to a plain ARRAY.
func TestBoBudgetEncoderFallback(t *testing.T) {
	for _, tc := range []struct {
		n      int
		marker byte
	}{{10000, TypeColumnar}, {30000, TypeArray}} {
		rows := make([]interface{}, tc.n)
		for i := range rows {
			rows[i] = map[string]interface{}{"a": 1.0, "b": "x", "c": true}
		}
		f, err := EncodeForCompression(rows)
		if err != nil {
			t.Fatalf("%d rows: %v", tc.n, err)
		}
		if f[6] != tc.marker {
			t.Fatalf("%d rows: marker %#x, want %#x (%d B)", tc.n, f[6], tc.marker, len(f))
		}
		t.Logf("%d identical rows -> marker %#x, %d B", tc.n, f[6], len(f))
		out, err := Decode(f)
		if err != nil {
			t.Fatalf("%d rows: decode: %v", tc.n, err)
		}
		if got := out.([]interface{}); len(got) != tc.n || !reflect.DeepEqual(normalise(t, got[tc.n-1]), map[string]interface{}{"a": 1.0, "b": "x", "c": true}) {
			t.Fatalf("%d rows: wrong round trip", tc.n)
		}
	}
	// rows of EMPTY objects are never TABLE/COLUMNAR (decoders refuse 0 columns)
	empties := []interface{}{map[string]interface{}{}, map[string]interface{}{}, map[string]interface{}{}}
	for _, enc := range []func(interface{}) ([]byte, error){Encode, EncodeForCompression} {
		f, err := enc(empties)
		if err != nil || f[6] != TypeArray {
			t.Fatalf("empty-object rows: %v %x", err, f)
		}
	}
	// 1,000 rows of an identical ARRAY column: never RLE_CONST (the decoder refuses container
	// constants by name, so the round-trip itself proves none was emitted)
	arrRows := []interface{}{}
	for i := 0; i < 1000; i++ {
		arrRows = append(arrRows, map[string]interface{}{"t": []interface{}{1.0, 2.0}})
	}
	f, err := EncodeForCompression(arrRows)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Decode(f)
	if err != nil {
		t.Fatalf("constant-array column: %v", err)
	}
	if !reflect.DeepEqual(normalise(t, out), normalise(t, arrRows)) {
		t.Fatalf("constant-array column: got %v", out)
	}
}

// Second addendum (0a818850): REF resolutions and per-row key copies are charged by the decoder,
// so an over-budget frame is re-encoded plain (no TABLE/COLUMNAR, no interning, no dictionary).
// Same shapes as plugins/cpp/test/bo_budget_encoder_test.cpp (~137 MB frames).
func TestBoBudgetEncoderRefAndKeyFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("137 MB frames")
	}
	s := strings.Repeat("abcdefgh", 8192) // 64 KiB
	v := make([]interface{}, 2100)
	for i := range v {
		v[i] = s
	}
	f, err := Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	if len(f) <= 2100*65536 {
		t.Fatalf("REF-heavy frame did not fall back: %d B", len(f))
	}
	out, err := Decode(f)
	if err != nil || len(out.([]interface{})) != 2100 || out.([]interface{})[2099] != s {
		t.Fatalf("plain frame round trip: %v", err)
	}
	// a small REF-heavy frame (< BoRefSafeFrame) keeps its interning
	m := make([]interface{}, 200)
	for i := range m {
		m[i] = strings.Repeat("x", 512)
	}
	if f, err := Encode(m); err != nil || len(f) >= 2000 {
		t.Fatalf("small frame: %v %d B", err, len(f))
	}
	// 2,100 rows x one 64 KiB key: TABLE and COLUMNAR fall back to a plain ARRAY
	k := strings.Repeat("k", 65536)
	rows := make([]interface{}, 2100)
	for i := range rows {
		rows[i] = map[string]interface{}{k: 1.0}
	}
	for _, enc := range []func(interface{}) ([]byte, error){Encode, EncodeForCompression} {
		f, err := enc(rows)
		if err != nil {
			t.Fatal(err)
		}
		if f[6] != TypeArray {
			t.Fatalf("long-key rows: marker %#x, want a plain ARRAY", f[6])
		}
		if out, err := Decode(f); err != nil || len(out.([]interface{})) != 2100 {
			t.Fatalf("long-key rows round trip: %v", err)
		}
	}
}
