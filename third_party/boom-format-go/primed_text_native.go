//go:build cgo && boom_native

// Primed PPMd text (flag 0x28) decode via libboom_lz (CGO). Protocol in primed_text.go.
//
// FFI error surface (boom_primed_text_decode):
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   data error / CRC mismatch, OR capacity too small (*out_len = needed)
//	rc -2   not a (2,0x28) frame of a known layout, a reserved transform bit or coder id
//	rc -3   a declared length / arena / CM work bound breached its input-tied cap
//	rc -4   the frame names a dictId that is not registered
package boom

/*
#cgo CFLAGS: -I${SRCDIR}/../../plugins/native
#cgo LDFLAGS: -L${SRCDIR}/../../plugins/native -Wl,-rpath,${SRCDIR}/../../plugins/native -lboom_lz -lstdc++
#cgo linux LDFLAGS: -ldl
#include <stddef.h>
#include "boom_lz_ffi.h"

// Primed-CM registration lands in a later libboom_lz (ffi >= 11600). Resolved at
// RUNTIME with dlsym so this binding links against a library that predates it (a
// weak undefined symbol is not portable to the macOS linker); NULL means "absent"
// and a primed-CM frame is then refused with the library's own -4.
#include <dlfcn.h>
typedef int (*boom_go_register_cm_fn)(unsigned int, const unsigned char*, int, unsigned int, unsigned int);
static boom_go_register_cm_fn boom_go_register_cm_ptr(void) {
	return (boom_go_register_cm_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_register_cm_dict");
}
static int boom_go_have_register_cm(void) { return boom_go_register_cm_ptr() != NULL; }
static int boom_go_register_cm(unsigned int id, const unsigned char* d, int n, unsigned int hb, unsigned int m) {
	boom_go_register_cm_fn f = boom_go_register_cm_ptr();
	return f ? f(id, d, n, hb, m) : -100;
}

// The ENCODE side (2026-11-17), every entry point resolved at RUNTIME for the same reason as
// register_cm: -100 = "this library does not export it" (Go gates on the version first).
typedef int (*boom_go_register_ex_fn)(unsigned int, const unsigned char*, int, unsigned int, unsigned int, unsigned int, unsigned int);
static int boom_go_register_ex(unsigned int id, const unsigned char* d, int n, unsigned int ord, unsigned int mem, unsigned int m, unsigned int minlen) {
	boom_go_register_ex_fn f = (boom_go_register_ex_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_register_dict_ex");
	return f ? f(id, d, n, ord, mem, m, minlen) : -100;
}
typedef int (*boom_go_encode_ex_fn)(const unsigned char*, int, int, int, unsigned char*, int, int*);
static int boom_go_encode_ex(const unsigned char* in, int n, int ct, int mode, unsigned char* out, int cap, int* outlen) {
	boom_go_encode_ex_fn f = (boom_go_encode_ex_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_encode_ex");
	return f ? f(in, n, ct, mode, out, cap, outlen) : -100;
}
typedef int (*boom_go_mask_fn)(unsigned int);
typedef long long (*boom_go_mask_ll_fn)(unsigned int);
typedef long long (*boom_go_void_ll_fn)(void);
static int boom_go_prime(unsigned int m) {
	boom_go_mask_fn f = (boom_go_mask_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_prime");
	return f ? f(m) : -100;
}
static int boom_go_warm_thread(unsigned int m) {
	boom_go_mask_fn f = (boom_go_mask_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_warm_thread");
	return f ? f(m) : -100;
}
static long long boom_go_release_thread(void) {
	boom_go_void_ll_fn f = (boom_go_void_ll_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_release_thread");
	return f ? f() : -100;
}
static long long boom_go_prefault(unsigned int m) {
	boom_go_mask_ll_fn f = (boom_go_mask_ll_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_prefault");
	return f ? f(m) : -100;
}

// ffi >= 13900: the decoder ADMISSION WAIT (opt-in for thread-pool clients) and the thread-local named
// reason of the last -3. The reason is THREAD-LOCAL and cleared by every entry point, so it is read in the
// SAME C call as the decode: a goroutine may move to another OS thread between two cgo calls.
typedef unsigned int (*boom_go_u_u_fn)(unsigned int);
typedef int (*boom_go_why_fn)(char*, unsigned int);
static long long boom_go_set_admit_wait(unsigned int ms) {
	boom_go_u_u_fn f = (boom_go_u_u_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_set_admit_wait_ms");
	return f ? (long long)f(ms) : -100;
}
typedef unsigned int (*boom_go_u_v_fn)(void);
static long long boom_go_admit_wait_ms(void) {
	boom_go_u_v_fn f = (boom_go_u_v_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_admit_wait_ms");
	return f ? (long long)f() : -100;
}
static int boom_go_decode_why(const unsigned char* fp, int fl, char* out, int cap, int* got, char* why, unsigned int whycap) {
	int rc = boom_primed_text_decode(fp, fl, out, cap, got);
	why[0] = 0;
	if (rc == -3) {
		boom_go_why_fn f = (boom_go_why_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_last_refusal");
		if (f) (void)f(why, whycap);
	}
	return rc;
}
// TEST HOOK (ffi >= 13900 rows): boom_primed_text_set_memory_cap, resolved at runtime. *ok = 0 when absent.
typedef unsigned long long (*boom_go_ull_ull_fn)(unsigned long long);
typedef unsigned long long (*boom_go_cap3_fn)(unsigned int, unsigned int, unsigned int, unsigned long long, unsigned int, unsigned long long);
static unsigned long long boom_go_cap3(unsigned int mask, unsigned int flags, unsigned int heavy, unsigned long long hmax, int* ok) {
	boom_go_cap3_fn f = (boom_go_cap3_fn)dlsym(RTLD_DEFAULT, "boom_primed_server_cap_bytes3");
	*ok = f != NULL;
	return f ? f(mask, flags, heavy, hmax, 0, 0) : 0;
}
typedef int (*boom_go_stats_fn)(unsigned long long*, unsigned long long*, unsigned int*);
static unsigned long long boom_go_resident(int* ok) {
	boom_go_stats_fn f = (boom_go_stats_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_budget_stats");
	unsigned long long r = 0;
	*ok = f != NULL && f(&r, NULL, NULL) == 0;
	return r;
}
static unsigned long long boom_go_set_memory_cap(unsigned long long b, int* ok) {
	boom_go_ull_ull_fn f = (boom_go_ull_ull_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_set_memory_cap");
	*ok = f != NULL;
	return f ? f(b) : 0;
}
*/
import "C"

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"unsafe"
)

const primedTextMaxOut = 256 * 1024 * 1024

// PrimedTextAvailable reports whether flag 0x28 is decodable by this build.
func PrimedTextAvailable() bool { return NativeVersion() >= PrimedTextMinFFIVersion }

// PrimedTextCMAvailable reports whether primed-CM registry entries can be registered.
func PrimedTextCMAvailable() bool {
	return NativeVersion() >= PrimedTextCMMinFFIVersion && C.boom_go_have_register_cm() != 0
}

var (
	primedRegisteredMu sync.Mutex
	primedRegistered   = map[uint32]bool{}
)

// primedTextEnsureRegistered registers each named dictId exactly once per process.
// A primed-CM id on a library without the CM registration export is left
// unregistered on purpose: the decoder then answers -4, which is reported by name.
func primedTextEnsureRegistered(ids []uint32) error {
	primedRegisteredMu.Lock()
	defer primedRegisteredMu.Unlock()
	for _, id := range ids {
		if primedRegistered[id] {
			continue
		}
		spec, err := primedTextResolve(id)
		if err != nil {
			return err
		}
		if spec.CM && !PrimedTextCMAvailable() {
			continue
		}
		p := (*C.uchar)(unsafe.Pointer(&spec.Bytes[0]))
		var rc C.int
		switch {
		case spec.CM:
			rc = C.boom_go_register_cm(C.uint(id), p, C.int(len(spec.Bytes)), C.uint(spec.HashBits), C.uint(spec.TypeMask))
		case NativeVersion() >= PrimedTextRegisterExMinFFIVersion:
			// WITH the registry's minLen, for decode as well as encode: the library refuses a
			// re-registration of an id with a different minLen, and registering without it changes
			// what the encoder emits (see PrimedTextRegisterExMinFFIVersion).
			rc = C.boom_go_register_ex(C.uint(id), p, C.int(len(spec.Bytes)),
				C.uint(spec.Order), C.uint(spec.MemMiB), C.uint(spec.TypeMask), C.uint(spec.MinLen))
		default:
			rc = C.boom_primed_text_register_dict(C.uint(id), p, C.int(len(spec.Bytes)),
				C.uint(spec.Order), C.uint(spec.MemMiB), C.uint(spec.TypeMask))
		}
		if rc != 0 {
			return fmt.Errorf("boom: flag 0x28 libboom_lz refused to register dictId %d (rc=%d)", id, int(rc))
		}
		primedRegistered[id] = true
	}
	return nil
}

// PrimedTextDecodeNative decodes a primed PPMd text frame (flag 0x28) to the
// ORIGINAL bytes. Every error names "flag 0x28" and its rc.
func PrimedTextDecodeNative(frame []byte) ([]byte, error) {
	if !IsPrimedTextFrame(frame) {
		return nil, fmt.Errorf("boom: flag 0x28: not a (version 0x02, flag 0x28) primed PPMd text frame")
	}
	if v := NativeVersion(); v < PrimedTextMinFFIVersion {
		return nil, fmt.Errorf("boom: flag 0x28 (primed PPMd text) needs libboom_lz >= 1.14.0 "+
			"(boom_ffi_version() = %d); rebuild with: cd plugins/native && make", v)
	}
	if len(frame) > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x28 frame of %d bytes exceeds the FFI int range", len(frame))
	}
	fp := (*C.uchar)(unsafe.Pointer(&frame[0]))
	fl := C.int(len(frame))

	goIDs, err := primedTextFrameDictIDs(frame)
	if err != nil {
		return nil, err
	}
	if err := primedTextEnsureRegistered(goIDs); err != nil {
		return nil, err
	}

	primedTextAdmitInit()
	why := make([]byte, 256)
	wp, wc := (*C.char)(unsafe.Pointer(&why[0])), C.uint(len(why))
	var need C.int
	rc := C.boom_go_decode_why(fp, fl, nil, 0, &need, wp, wc)
	switch {
	case rc == -1 && need > 0:
	case rc == 0:
		// Only a frame declaring zero output decodes into a zero-capacity buffer;
		// no encoder emits one, so it is malformed (never an empty "success").
		return nil, fmt.Errorf("boom: flag 0x28 frame declares an empty document; malformed (probe, rc=-1)")
	default:
		return nil, primedTextErrWhy(int(rc), "probe", why)
	}
	if int(need) > primedTextMaxOut {
		return nil, primedTextErr(-3, "probe")
	}
	out := make([]byte, int(need))
	var got C.int
	rc = C.boom_go_decode_why(fp, fl, (*C.char)(unsafe.Pointer(&out[0])), need, &got, wp, wc)
	if rc != 0 {
		return nil, primedTextErrWhy(int(rc), "decode", why)
	}
	if got < 0 || got > need {
		return nil, fmt.Errorf("boom: flag 0x28 decoder reported an impossible length %d (capacity %d)", int(got), int(need))
	}
	return out[:int(got)], nil
}

// primedTextFrameDictIDs returns the distinct non-zero dictIds a 0x28 frame names.
func primedTextFrameDictIDs(frame []byte) ([]uint32, error) {
	if len(frame) == 0 || len(frame) > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x28 frame length %d out of range (rc=-1)", len(frame))
	}
	fp := (*C.uchar)(unsafe.Pointer(&frame[0]))
	fl := C.int(len(frame))
	ids := make([]C.uint, 16)
	var n C.int
	rc := C.boom_primed_text_dict_ids(fp, fl, &ids[0], C.int(len(ids)), &n)
	if rc == -1 && n > C.int(len(ids)) && n <= 4096 {
		ids = make([]C.uint, int(n))
		rc = C.boom_primed_text_dict_ids(fp, fl, &ids[0], C.int(len(ids)), &n)
	}
	if rc != 0 {
		return nil, primedTextErr(rc, "dictId scan")
	}
	goIDs := make([]uint32, int(n))
	for i := range goIDs {
		goIDs[i] = uint32(ids[i])
	}
	return goIDs, nil
}

// PrimedTextAdmitWaitMs is the decoder admission wait this binding opts into (ffi >= 13900). Go decodes run
// concurrently on a thread pool, so a decode that does not fit the primed-model memory cap beside the streams in
// flight WAITS up to this long for them to finish instead of failing -3 at once. $BOOM_PRIMED_ADMIT_WAIT_MS, when
// set, wins (the library's own env), so an operator can still choose 0 (fail fast).
const PrimedTextAdmitWaitMs = 5000

var primedTextAdmitOnce sync.Once

func primedTextAdmitInit() {
	primedTextAdmitOnce.Do(func() {
		if primedTextNoAdmitWait || NativeVersion() < PrimedTextAdmitWaitMinFFIVersion {
			return
		}
		if _, set := os.LookupEnv("BOOM_PRIMED_ADMIT_WAIT_MS"); set {
			return
		}
		_ = C.boom_go_set_admit_wait(C.uint(PrimedTextAdmitWaitMs))
	})
}

// primedTextAdmitWaitEffective is the library's effective admission wait in ms (-100 = not exported).
func primedTextAdmitWaitEffective() int { return int(C.boom_go_admit_wait_ms()) }

// ErrPrimedTextMemoryCap marks a -3 that is the host's primed-model MEMORY CAP (or rebuild budget), not a hostile
// frame: the frame may be fine and a later retry may succeed. errors.Is(err, ErrPrimedTextMemoryCap). The budget is
// ONE process-wide cap shared by flags 0x28, 0x27 and 0x29, so a refusal of any of the three matches it.
var ErrPrimedTextMemoryCap = fmt.Errorf("boom: refused by the primed-model memory budget")

// ErrPrimedModelRebuildRate narrows ErrPrimedTextMemoryCap to the REBUILD-RATE case (the decoder's earned credit for
// rebuilding an evicted primed model is spent). A memory-cap refusal matches ErrPrimedTextMemoryCap only; a
// rebuild-rate refusal matches both (it was ErrPrimedTextMemoryCap before this split).
var ErrPrimedModelRebuildRate = fmt.Errorf("boom: refused by the primed-model rebuild-rate budget")

// PrimedModelBudgetError is a -3 that libboom_lz (ffi >= 13900) named as the primed-model memory cap or the rebuild
// budget, for flag 0x28, 0x27 or 0x29. errors.As(err, &e) gives the flag, the stage and the library's text.
type PrimedModelBudgetError struct {
	Flag        string // "flag 0x28" / "flag 0x27" / "flag 0x29"
	RebuildRate bool   // true: rebuild budget; false: memory cap
	Reason      string // the library's text (boom_primed_text_last_refusal)
	Stage       string
}

func (e *PrimedModelBudgetError) Error() string {
	what := "primed-model memory cap"
	if e.RebuildRate {
		what = "primed-model rebuild-rate budget"
	}
	return fmt.Sprintf("boom: %s refused by the %s: %s (%s, rc=-3)", e.Flag, what, e.Reason, e.Stage)
}

func (e *PrimedModelBudgetError) Is(target error) bool {
	return target == ErrPrimedTextMemoryCap || (e.RebuildRate && target == ErrPrimedModelRebuildRate)
}

// primedModelBudgetErr classifies the named reason of a -3 (ffi >= 13900). It returns nil when the code is not -3,
// the library predates the reason, or the reason is empty (a frame-declared limit): the caller then keeps its
// decompression-amplification text unchanged.
//
// MUTANT (test only): BOOM_TEST_MUT_REFUSAL_GENERIC=1 ignores the library's reason, so every -3 is the old bomb
// text again; TestPrimedModelMemoryCapRefusalIsNamed runs its child with it and requires the bomb text.
func primedModelBudgetErr(flag string, rc int, stage string, why []byte) error {
	if rc != -3 || NativeVersion() < PrimedTextAdmitWaitMinFFIVersion || os.Getenv("BOOM_TEST_MUT_REFUSAL_GENERIC") == "1" {
		return nil
	}
	w := string(why)
	if i := strings.IndexByte(w, 0); i >= 0 {
		w = w[:i]
	}
	switch {
	case strings.Contains(w, "primed-model memory cap"):
		return &PrimedModelBudgetError{Flag: flag, Reason: w, Stage: stage}
	case strings.Contains(w, "rebuild budget"):
		return &PrimedModelBudgetError{Flag: flag, RebuildRate: true, Reason: w, Stage: stage}
	}
	return nil
}

// primedTextErrWhy is primedTextErr with the library's named reason of a -3 (ffi >= 13900): a memory-cap or
// rebuild-budget refusal is reported as such, never as a decompression bomb.
func primedTextErrWhy(rc int, stage string, why []byte) error {
	if err := primedModelBudgetErr("flag 0x28", rc, stage, why); err != nil {
		return err
	}
	return primedTextErr(C.int(rc), stage)
}

// primedModelSetMemoryCap sets the process-wide primed-model memory cap (boom_primed_text_set_memory_cap) and returns
// the previous one; ok is false when the library does not export it. TESTS use it to force a cap refusal and must
// restore the previous cap.
func primedModelSetMemoryCap(bytes uint64) (prev uint64, ok bool) {
	var have C.int
	prev = uint64(C.boom_go_set_memory_cap(C.ulonglong(bytes), &have))
	return prev, have != 0
}

// primedTextSetAdmitWait sets the decoder admission wait (ms) and returns the previous effective value (-100 = not
// exported). TESTS use it to keep a forced refusal from waiting.
// primedServerCapBytes3 is the library's own planned primed-model cap (ffi >= 13800) for `heavy` threads decoding
// streams of up to heavyMax bytes of the types in mask, CM v1 enabled (flags 1). Tests derive a tight cap from it so the
// figure follows the dictionaries instead of a hand-picked number.
func primedServerCapBytes3(mask, heavy uint32, heavyMax uint64) (uint64, bool) {
	var ok C.int
	v := C.boom_go_cap3(C.uint(mask), 1, C.uint(heavy), C.ulonglong(heavyMax), &ok)
	return uint64(v), ok != 0
}

// primedResidentBytes is the primed-model memory currently charged (boom_primed_text_budget_stats).
func primedResidentBytes() (uint64, bool) {
	var ok C.int
	v := C.boom_go_resident(&ok)
	return uint64(v), ok != 0
}

func primedTextSetAdmitWait(ms uint32) int64 { return int64(C.boom_go_set_admit_wait(C.uint(ms))) }

func primedTextErr(rc C.int, stage string) error {
	switch rc {
	case -1:
		return fmt.Errorf("boom: flag 0x28 corrupt frame / CRC mismatch / data error (%s, rc=-1)", stage)
	case -2:
		return fmt.Errorf("boom: flag 0x28: not a known (2,0x28) layout, or a reserved transform bit / coder id (%s, rc=-2)", stage)
	case -3:
		return fmt.Errorf("boom: flag 0x28 declared length, arena or CM work exceeds the decompression-amplification "+
			"bound; refusing a decompression bomb (%s, rc=-3)", stage)
	case -4:
		return fmt.Errorf("%w: the frame names a dictId libboom_lz has not registered "+
			"(unknown id, or a primed-CM entry this library cannot register before ffi %d) (%s, rc=-4)",
			ErrPrimedTextUnknownDict, PrimedTextCMMinFFIVersion, stage)
	default:
		return fmt.Errorf("boom: flag 0x28 decode failed (%s, rc=%d)", stage, int(rc))
	}
}

// ─── ENCODE side (2026-11-17, the Go server/proxy family) ────────────────────────────────────
//
// THREADING: libboom_lz keeps 0x28 working memory PER OS THREAD (~117 MiB per primed-CM
// dictionary). Goroutines migrate between threads, so a server must run these encodes only on a
// small fixed set of goroutines pinned with runtime.LockOSThread, call PrimedTextWarmThread on each
// before it takes traffic, and PrimedTextReleaseThread after a large encode. Encoding on arbitrary
// goroutines makes every runtime thread grow its own copy.

// ErrPrimedTextDeclined: the encoder produced no frame smaller than the body (the store guard).
// The caller sends a fallback encoding; the body is not at fault.
var ErrPrimedTextDeclined = fmt.Errorf("boom: flag 0x28 encoder declined: no frame smaller than the body")

func primedTextNeed(min int, what string) error {
	if v := NativeVersion(); v < min {
		return fmt.Errorf("boom: flag 0x28 %s needs libboom_lz ffi >= %d (boom_ffi_version() = %d); "+
			"rebuild with: cd plugins/native && make", what, min, v)
	}
	return nil
}

// PrimedTextRegisterForEncode registers every registry entry whose types intersect typeMask, each
// verified against its registry pin. Call it once at server start, before PrimedTextPrime.
func PrimedTextRegisterForEncode(typeMask uint32) error {
	if err := primedTextNeed(PrimedTextRegisterExMinFFIVersion, "encode registration (register_dict_ex)"); err != nil {
		return err
	}
	ids, err := primedTextRegistryIDs(typeMask)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return fmt.Errorf("boom: flag 0x28 registry has no entry for type mask 0x%x", typeMask)
	}
	return primedTextEnsureRegistered(ids)
}

// PrimedTextEncodeNative encodes body as a 0x28 frame of content type ct in encoder mode mode. The
// output buffer is the size of the body: a frame that does not fit would lose to the store guard
// anyway, so that case returns ErrPrimedTextDeclined. The dictionaries must be registered
// (PrimedTextRegisterForEncode). Run it on a warmed, LockOSThread'd encode lane.
func PrimedTextEncodeNative(body []byte, ct PrimedTextType, mode PrimedTextMode) ([]byte, error) {
	minV := PrimedTextRegisterExMinFFIVersion
	if mode == PrimedTextModeRequest {
		minV = PrimedTextRequestModeMinFFIVersion
	}
	if err := primedTextNeed(minV, fmt.Sprintf("encode (mode %d)", int(mode))); err != nil {
		return nil, err
	}
	switch ct {
	case PrimedTextCSS, PrimedTextJS, PrimedTextHTML, PrimedTextXML:
	default:
		return nil, fmt.Errorf("boom: flag 0x28 encode: unknown content type %d", int(ct))
	}
	if mode < PrimedTextModeBatch || mode > PrimedTextModeRequest {
		return nil, fmt.Errorf("boom: flag 0x28 encode: unknown mode %d", int(mode))
	}
	if len(body) == 0 || len(body) > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x28 encode: body length %d out of range", len(body))
	}
	out := make([]byte, len(body))
	var got C.int
	rc := C.boom_go_encode_ex((*C.uchar)(unsafe.Pointer(&body[0])), C.int(len(body)), C.int(ct), C.int(mode),
		(*C.uchar)(unsafe.Pointer(&out[0])), C.int(len(out)), &got)
	switch {
	case rc == 0 && got > 0 && int(got) < len(body):
		return out[:int(got)], nil
	case rc == 0, rc == -1:
		// -1 with a needed size > capacity: the frame is not smaller than the body.
		return nil, ErrPrimedTextDeclined
	case rc == -100:
		return nil, fmt.Errorf("boom: flag 0x28 encode: this libboom_lz does not export boom_primed_text_encode_ex")
	default:
		return nil, fmt.Errorf("boom: flag 0x28 encode failed (rc=%d)", int(rc))
	}
}

// PrimedTextPrime builds the registered 0x28 snapshots for typeMask now (shared, read-only; a
// forking server calls it in the parent). Returns the number built.
func PrimedTextPrime(typeMask uint32) (int, error) {
	if err := primedTextNeed(PrimedTextPrimeMinFFIVersion, "prime"); err != nil {
		return 0, err
	}
	n := int(C.boom_go_prime(C.uint(typeMask)))
	if n < 0 {
		return 0, fmt.Errorf("boom: flag 0x28 prime failed (rc=%d)", n)
	}
	return n, nil
}

// PrimedTextWarmThread builds the CALLING OS thread's 0x28 working memory for typeMask now. Call
// it on a runtime.LockOSThread'd encode lane before the lane takes traffic. Returns entries warmed.
func PrimedTextWarmThread(typeMask uint32) (int, error) {
	if err := primedTextNeed(PrimedTextThreadMinFFIVersion, "warm_thread"); err != nil {
		return 0, err
	}
	n := int(C.boom_go_warm_thread(C.uint(typeMask)))
	if n < 0 {
		return 0, fmt.Errorf("boom: flag 0x28 warm_thread failed (rc=%d)", n)
	}
	return n, nil
}

// PrimedTextReleaseThread frees the CALLING OS thread's 0x28 working memory (after a large
// encode). Returns the bytes released.
func PrimedTextReleaseThread() (int64, error) {
	if err := primedTextNeed(PrimedTextThreadMinFFIVersion, "release_thread"); err != nil {
		return 0, err
	}
	n := int64(C.boom_go_release_thread())
	if n < 0 {
		return 0, fmt.Errorf("boom: flag 0x28 release_thread failed (rc=%d)", n)
	}
	return n, nil
}

// PrimedTextPrefault read-touches the built 0x28 snapshots for typeMask (maps their pages without
// copying them). Returns the pages touched.
func PrimedTextPrefault(typeMask uint32) (int64, error) {
	if err := primedTextNeed(PrimedTextPrefaultMinFFIVersion, "prefault"); err != nil {
		return 0, err
	}
	n := int64(C.boom_go_prefault(C.uint(typeMask)))
	if n < 0 {
		return 0, fmt.Errorf("boom: flag 0x28 prefault failed (rc=%d)", n)
	}
	return n, nil
}
