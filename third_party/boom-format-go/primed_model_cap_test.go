//go:build cgo && boom_native

package boom

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A FORCED primed-model memory-cap refusal (ffi >= 13900), proved in FRESH PROCESSES so no state of this test
// process (built snapshots, thread arenas, an earlier cap) can make it pass or fail for the wrong reason. For each of
// 0x28, 0x27 and 0x29 the parent re-executes this test binary (os.Args[0] -test.run=^TestPrimedModelCapChild$) with
// BOOM_PRIMED_MODEL_BUDGET_MIB=1, and the child (which has decoded nothing) sets the cap to 1 MiB, decodes one
// dict-primed frame and prints the result. Run twice per flag:
//   - normal: the child must report a *PrimedModelBudgetError (memory cap, not rebuild-rate) whose text names the
//     flag, rc=-3 and "primed-model memory cap", and never "bomb";
//   - MUTANT (BOOM_TEST_MUT_REFUSAL_GENERIC=1, the classifier ignores the library's reason): the child must report
//     the old decompression-bomb text, which proves the normal assertions are load-bearing.
//
// Below ffi 13900 this FAILS (the row runs the L2 library), never skips.
func TestPrimedModelMemoryCapRefusalIsNamed(t *testing.T) {
	if v := NativeVersion(); v < PrimedTextAdmitWaitMinFFIVersion {
		t.Fatalf("libboom_lz ffi %d < %d: boom_primed_text_last_refusal is required on this row", v, PrimedTextAdmitWaitMinFFIVersion)
	}
	for _, flag := range []string{"0x28", "0x27", "0x29"} {
		for _, mutant := range []bool{false, true} {
			kind, msg := runCapChild(t, flag, mutant)
			name := "flag " + flag
			if !mutant {
				if kind != "memcap" || !strings.Contains(msg, name) || !strings.Contains(msg, "rc=-3") ||
					!strings.Contains(msg, "primed-model memory cap") || strings.Contains(msg, "bomb") {
					t.Fatalf("%s: child reported kind=%s msg=%q; want a named primed-model memory cap refusal", name, kind, msg)
				}
			} else if kind != "other" || !strings.Contains(msg, name) || !strings.Contains(msg, "rc=-3") ||
				!strings.Contains(msg, "decompression bomb") {
				t.Fatalf("%s MUTANT: child reported kind=%s msg=%q; the mutant must fall back to the bomb text", name, kind, msg)
			}
		}
	}
}

// runCapChild re-executes this test binary as a fresh process running only TestPrimedModelCapChild and returns the
// KIND / MSG lines it printed.
func runCapChild(t *testing.T, flag string, mutant bool) (kind, msg string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrimedModelCapChild$", "-test.count=1", "-test.v")
	env := []string{}
	for _, kv := range os.Environ() { // the parent's mutant / cap / wait settings must not leak in
		if strings.HasPrefix(kv, "BOOM_TEST_MUT_REFUSAL_GENERIC=") || strings.HasPrefix(kv, "BOOM_PRIMED_MODEL_BUDGET_MIB=") ||
			strings.HasPrefix(kv, "BOOM_PRIMED_ADMIT_WAIT_MS=") || strings.HasPrefix(kv, capChildEnv+"=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, capChildEnv+"="+flag, "BOOM_PRIMED_MODEL_BUDGET_MIB=1", "BOOM_PRIMED_ADMIT_WAIT_MS=0")
	if mutant {
		env = append(env, "BOOM_TEST_MUT_REFUSAL_GENERIC=1")
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("flag %s child (mutant=%v) failed: %v\n%s", flag, mutant, err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "CAPCHILD-KIND="); ok {
			kind = v
		} else if v, ok := strings.CutPrefix(line, "CAPCHILD-MSG="); ok {
			msg = v
		}
	}
	if kind == "" {
		t.Fatalf("flag %s child (mutant=%v) printed no result:\n%s", flag, mutant, out)
	}
	return kind, msg
}

const capChildEnv = "BOOM_TEST_CAP_CHILD"

// TestPrimedModelCapChild is the CHILD of TestPrimedModelMemoryCapRefusalIsNamed; it does nothing unless
// BOOM_TEST_CAP_CHILD names a flag. It reports its result on stdout and exits 0; the parent judges it.
func TestPrimedModelCapChild(t *testing.T) {
	flag := os.Getenv(capChildEnv)
	if flag == "" {
		t.Skip("helper: runs only as the child process of TestPrimedModelMemoryCapRefusalIsNamed")
	}
	var file string
	var decode func([]byte) ([]byte, error)
	switch flag {
	case "0x28":
		file, decode = filepath.Join(primedVectorsDir, "ppt_css_primed.boom"), PrimedTextDecodeNative
	case "0x27":
		file, decode = filepath.Join(structPpmdFixtures, "json_ppmd_dict.boom"), JSONPpmdDictDecodeNative
	case "0x29":
		file, decode = filepath.Join(structPpmdFixtures, "json_struct_ppmd_dict.boom"), JSONStructPpmdDecodeNative
	default:
		t.Fatalf("unknown %s=%q", capChildEnv, flag)
	}
	frame, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if _, ok := primedModelSetMemoryCap(1 << 20); !ok { // env already says 1 MiB; the setter wins anyway
		t.Fatalf("boom_primed_text_set_memory_cap not exported")
	}
	out, err := decode(frame)
	kind := "other"
	var be *PrimedModelBudgetError
	switch {
	case err == nil:
		kind = fmt.Sprintf("ok(%d bytes)", len(out))
	case errors.As(err, &be) && be.RebuildRate:
		kind = "rebuild"
	case errors.As(err, &be) && errors.Is(err, ErrPrimedTextMemoryCap):
		kind = "memcap"
	}
	msg := ""
	if err != nil {
		msg = strings.ReplaceAll(err.Error(), "\n", " ")
	}
	fmt.Printf("\nCAPCHILD-KIND=%s\nCAPCHILD-MSG=%s\n", kind, msg)
}

// The classifier per flag: memory cap / rebuild-rate / empty reason (the caller keeps its bomb text) / non -3.
func TestPrimedModelBudgetErrClassifies(t *testing.T) {
	if NativeVersion() < PrimedTextAdmitWaitMinFFIVersion {
		t.Fatalf("libboom_lz ffi %d < %d: the classifier is version-gated and this row needs the L2 library", NativeVersion(), PrimedTextAdmitWaitMinFFIVersion)
	}
	for _, flag := range []string{"flag 0x27", "flag 0x29"} {
		mc := primedModelBudgetErr(flag, -3, "decode", []byte("flag 0x27/0x29: ... above this host's primed-model memory cap of 1 MiB; refusing by name\x00"))
		if mc == nil || !errors.Is(mc, ErrPrimedTextMemoryCap) || errors.Is(mc, ErrPrimedModelRebuildRate) ||
			!strings.Contains(mc.Error(), flag) || !strings.Contains(mc.Error(), "primed-model memory cap") {
			t.Fatalf("%s memory cap: %v", flag, mc)
		}
		rb := primedModelBudgetErr(flag, -3, "decode", []byte("flag 0x27/0x29: rebuilding an evicted dict-primed model needs more primed-model rebuild budget; refusing by name\x00"))
		if rb == nil || !errors.Is(rb, ErrPrimedModelRebuildRate) || !strings.Contains(rb.Error(), "rebuild-rate") || !strings.Contains(rb.Error(), "rc=-3") {
			t.Fatalf("%s rebuild budget: %v", flag, rb)
		}
		if e := primedModelBudgetErr(flag, -3, "decode", []byte{0}); e != nil {
			t.Fatalf("%s: an empty reason must keep the amplification text, got %v", flag, e)
		}
		if e := primedModelBudgetErr(flag, -1, "decode", []byte("primed-model memory cap\x00")); e != nil {
			t.Fatalf("%s: a non -3 code is never a budget refusal, got %v", flag, e)
		}
	}
	if !strings.Contains(jsonStructPpmdRefusal("decode", []byte{0}).Error(), "decompression-amplification") {
		t.Fatalf("0x29 empty reason lost the amplification text")
	}
}
