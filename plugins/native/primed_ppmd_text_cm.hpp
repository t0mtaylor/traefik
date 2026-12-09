// primed_ppmd_text_cm.hpp — CM v1, the context-mixing stream coder of flag (0x02, 0x28) layout 2
// (stream record `coder` byte = 1). RESEARCH, unreleased. Spec: docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md §11.
// JS mirror (byte-identical): src/primed-ppmd-text-cm.ts.
//
// Why it exists: PPMd var.H has no long-range match model and loses to brotli-11 / zstd-19 on
// large minified JS bundles (0.3-2.6 MB). A binary context-mixing coder closes that class.
//
// Model (all FROZEN — any change is a new coder id, never a silent edit):
//   * 6 hashed contexts: orders 0,1,2,3,4,6 of the previous bytes. Each byte context owns two
//     32-byte nibble buckets (16-bit check + 15 counters for the nibble's binary tree), found in
//     a 2-way set of 2^hashBits buckets per context; replacement = lower first-node hit count.
//   * counters: u16 = 12-bit P(1) << 4 | 4-bit hit count n; rate 65536*5/(5n+8), n saturates at 15.
//   * match model: hash of the last 7 bytes -> last position (table probe delayed one byte so it
//     can be prefetched); verified length >= 7 (checked up to 64 back); predicted bit through an
//     adaptive map indexed by (quantised length, expected bit).
//   * two gated logistic mixers over 8 inputs (6 contexts, match, bias 256); weights Q14 int32
//     clamped to +-65535; mixer A selected by (partial byte c0, match-length bucket), mixer B by
//     (previous byte, bit position); their stretch outputs are averaged.
//   * two interpolating APMs (33 buckets): order-0 (c0) and order-1 (c0 | prev << 8);
//     p = (2*mix + apm0 + apm1) / 4, clamped to 1..4095.
//   * 32-bit binary arithmetic coder; the split (x2-x1)*p/4096 is computed 32-bit safe.
// ALL arithmetic is integer and fits 32 bits, so the JS port is byte-identical (no floats).
//
// DECOMPRESSION-AMPLIFICATION: workOk(L, payloadLen) bounds CPU per input byte (see WORK_K);
// the coder decodes EXACTLY L bytes (L is derived by the frame,
// never by the payload, and L <= origLen <= W). Memory is tied to L, never to an attacker byte:
// hashBits must be in [10, cmHashCap(L)] (cmHashCap <= 20 => <= 6 * 32 MiB of context tables)
// and the match table size is a pure function of L. Reading past the payload yields zero bytes;
// any corruption therefore produces a wrong (CRC-rejected) result in O(L), never a hang.
//
// CM-HX v1 (record coders 3 cold / 4 primed; docs/plans/ppt28-wire-registry.json, allocated
// 2026-11-21) is the SAME model plus three hashed contexts (token class, field column,
// previous-field delta: 9 context tables, 11 mixer inputs) and a third mixer wC selected by
// (token class, run-length bucket, bit position); d = trunc((dA + dB + dC) / 3). It is
// scripts/lib/cm-hx-proto.mjs with every option on, and the JS mirror is the `hx = true` path of
// src/primed-ppmd-text-cm.ts. Here it is a separate INSTANTIATION (ModelT<true>), so CM v1
// (ModelT<false> = Model) compiles to exactly the code it had before: no runtime branch, no extra
// state touched in its hot path. Memory: hashBits is capped at HX_MAX_HASH_BITS = 19 (hxHashCap),
// which holds the 9 tables to 9 x 16 MiB = 144 MiB (CM v1 at 20: 6 x 32 MiB = 192 MiB). Also frozen.
#ifndef BOOM_PRIMED_PPMD_TEXT_CM_HPP
#define BOOM_PRIMED_PPMD_TEXT_CM_HPP

#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <exception>
#include <memory>
#include <string>
#include <new>
#include <utility>
#include <vector>
#if defined(__linux__) || defined(__APPLE__)
#define BOOM_CM_SHARED_SNAP 1
#include <cstdio>
#include <fcntl.h>
#include <sys/mman.h>
#include <unistd.h>
#if defined(__linux__)
#include <sys/prctl.h>
#endif
#endif

namespace boom { namespace ppt { namespace cm {

constexpr uint8_t CODER_ID = 1;         // cold CM v1 (record: u8 hashBits)
constexpr uint8_t CODER_ID_PRIMED = 2;  // CM v1 warmed on a registry dictionary (record: varint dictId)
constexpr uint8_t HX_CODER_ID = 3;         // cold CM-HX v1 (record: u8 hashBits, 10..hxHashCap(litLen))
constexpr uint8_t HX_CODER_ID_PRIMED = 4;  // CM-HX v1 primed on the blob of a CM registry entry (record: varint dictId)
constexpr unsigned HX_MAX_HASH_BITS = 19;  // 9 context tables: the memory cap (see the header comment)
constexpr unsigned PRIMED_MATCH_BITS = 22;
constexpr int N_CTX = 6;
constexpr int ORDERS[N_CTX] = {0, 1, 2, 3, 4, 6};
constexpr int N_IN = 8;            // 6 contexts + match + bias
constexpr int MATCH_MIN = 7;
constexpr int LIMIT = 15;
constexpr int LR_A = 4, LR_B = 4;
constexpr int APM_RATE = 7;
constexpr unsigned MIN_HASH_BITS = 10, MAX_HASH_BITS = 20;
// WORK bound (time amplification). The frame-wide output bound (origLen <= 1024 x frame) is a
// BYTES bound; CM decodes ~1 us/byte, so it also needs a per-record CPU bound. A CM record may
// declare at most WORK_K x payloadLen + WORK_SLACK literal bytes, checked BEFORE the model is
// allocated. 128 keeps CM's worst case (~128 us of CPU per hostile input byte) at or below the
// PPMd path's (1024 x ~0.15 us). The encoder never emits a CM record past it (PPMd wins instead).
constexpr size_t WORK_K = 128, WORK_SLACK = 4096;
inline bool workOk(size_t litLen, size_t plen) { return litLen <= WORK_SLACK || (litLen - WORK_SLACK) / WORK_K <= plen; }

inline unsigned ceilLog2(size_t L) { unsigned b = 0; while (b < 63 && (static_cast<size_t>(1) << b) < L) b++; return b; }
// Largest legal hashBits for a stream of L bytes (decoder bound; the encoder uses exactly this).
inline unsigned cmHashCap(size_t L) {
  const unsigned c = ceilLog2(L);
  const unsigned v = c > MIN_HASH_BITS + 1 ? c - 1 : MIN_HASH_BITS;
  return v > MAX_HASH_BITS ? MAX_HASH_BITS : v;
}
// Largest legal CM-HX hashBits for a stream of L bytes (decoder bound; the encoder uses exactly this).
inline unsigned hxHashCap(size_t L) { const unsigned v = cmHashCap(L); return v > HX_MAX_HASH_BITS ? HX_MAX_HASH_BITS : v; }
inline unsigned matchBitsFor(size_t L) {
  const unsigned v = ceilLog2(L) + 1;
  return v < 12 ? 12 : (v > 22 ? 22 : v);
}

struct Tables {
  int16_t sqT[4096];
  int16_t stT[4096];
  int32_t rate[16];
  uint16_t apmRow[33];  // the initial contents of every APM row
  // CM-HX byte classes: 0 other, 1 decimal digit, 2 hex letter a-f / A-F, 3 other letter, 4 delimiter.
  uint8_t cls[256];
  static int squashRaw(int d) {
    static const int K[33] = {1, 2, 4, 6, 10, 17, 27, 45, 74, 120, 194, 311, 488, 747, 1102, 1546, 2048,
                              2550, 2994, 3349, 3608, 3785, 3902, 3976, 4022, 4051, 4069, 4079, 4086, 4090, 4092, 4094, 4095};
    if (d > 2047) d = 2047;
    if (d < -2047) d = -2047;
    const int x = d + 2048, w = x & 127, i = x >> 7;
    return (K[i] * (128 - w) + K[i + 1] * w + 64) >> 7;
  }
  Tables() {
    for (int i = 0; i < 4096; i++) { int s = squashRaw(i - 2048); sqT[i] = static_cast<int16_t>(s < 1 ? 1 : (s > 4095 ? 4095 : s)); }
    int pi = 0;
    for (int d = -2047; d <= 2047; d++) {
      const int v = squashRaw(d);
      for (int j = pi; j <= v && j < 4096; j++) stT[j] = static_cast<int16_t>(d);
      if (v + 1 > pi) pi = v + 1;
    }
    for (int j = pi; j < 4096; j++) stT[j] = 2047;
    for (int n = 0; n < 16; n++) rate[n] = (65536 * 5) / (5 * n + 8);
    for (int j = 0; j < 33; j++) apmRow[j] = static_cast<uint16_t>(squashRaw((j - 16) * 128) * 16);
    std::memset(cls, 0, sizeof cls);
    for (int c = '0'; c <= '9'; c++) cls[c] = 1;
    for (const char* s = "abcdefABCDEF"; *s; s++) cls[static_cast<uint8_t>(*s)] = 2;
    for (int c = 'A'; c <= 'Z'; c++) if (!cls[c]) cls[c] = 3;
    for (int c = 'a'; c <= 'z'; c++) if (!cls[c]) cls[c] = 3;
    for (const char* s = ",:[]{}\"'() \n\t=;"; *s; s++) cls[static_cast<uint8_t>(*s)] = 4;
  }
};
// CM-HX run-length bucket.
inline uint32_t hxBucket(size_t n) { return n < 4 ? static_cast<uint32_t>(n) : n < 8 ? 4u : n < 16 ? 5u : n < 32 ? 6u : 7u; }
inline const Tables& tables() { static const Tables t; return t; }

// ---- shared, read-only primed snapshots + copy-on-write VIEWS (2026-11-17) -----------------
// The encoder's self-check decodes every primed-CM stream on a FRESH model (FreshPrimedScope, so
// it never shares the encoder's workspace or undo journal). That fresh model used to be a deep
// copy of the snapshot: ~117 MiB of memcpy (context tables 96 MiB at hashBits 19, match table
// 16 MiB, APM1 rows 4 MiB) per primed-CM candidate per request. Where the platform has anonymous
// shared memory (memfd on Linux, an immediately unlinked temp file elsewhere: macOS refuses MAP_PRIVATE on a
// shm_open object, see shmCreate), Model::share()
// moves a primed snapshot's three large tables into ONE read-only shared mapping each (PROT_READ,
// so a stray write to the pristine image faults instead of corrupting it), and a copy made inside
// a ViewCopyScope is a MAP_PRIVATE view of them: only the pages the stream writes are copied.
// The view starts from exactly the bytes a deep copy would hold, so results are identical by
// construction; it is still a model of its own (no workspace, no journal). Same mechanism as the
// PPMd restore in ppmd7-dict/boom_ppmd7_snapshot.c.
//   BOOM_CM_SNAPSHOT_RESTORE=memcpy  never share (every copy is a deep copy; A/B)
//   BOOM_CM_COW_MAX_INPUT=<n>        a view only for streams of at most n bytes (default below)
// Both are read when a snapshot is SHARED (in a forking server: the master, before fork - nginx
// clears a worker's environment). Windows and any platform without shared anonymous memory
// always deep-copy.
// DEFAULT, MEASURED 2026-11-17 (the self-check's fresh decode alone, real-world-content, min of 7;
// restore_bench): a view costs one 4 KiB fault per page the stream touches (9.1-23.7 k of the
// 29.9 k pages, 2-64 KiB inputs); a deep copy costs one copy of the snapshot, which is cheap when
// the heap is backed by transparent huge pages and ~3x dearer when it is not.
//   Linux arm64 (M1, Docker), THP "always": deep 9.5-18.5 ms at 2-16 KiB (2.3-2.5 k faults), view
//     18.0-44.4 ms - the view is ~2x SLOWER at every size measured, 2-64 KiB.
//   Same, THP disabled for the process: deep 28-33 ms (30.8 k faults), view 21-22 ms at 2 KiB
//     (faster), 30-34 ms at 8 KiB (equal), slower from 32 KiB.
//   macOS x86-64: deep 38.5-42.3 ms, view 38.7-41.5 ms at 2 KiB (equal).
// So the default is a view for streams of at most 4096 bytes ONLY where anonymous memory does not
// get transparent huge pages (Linux with THP not "always", or disabled for the process), and a
// deep copy everywhere else.
inline size_t defaultCowMaxInput() {
#if defined(__linux__)
  int thpAlways = 0;
  if (FILE* f = std::fopen("/sys/kernel/mm/transparent_hugepage/enabled", "r")) {
    char b[128] = {0};
    if (std::fgets(b, sizeof b, f)) thpAlways = std::strstr(b, "[always]") != nullptr;
    std::fclose(f);
  }
#ifdef PR_GET_THP_DISABLE
  if (thpAlways && prctl(PR_GET_THP_DISABLE, 0, 0, 0, 0) == 1) thpAlways = 0;
#endif
  return thpAlways ? 0 : 4096;
#else
  return 0;
#endif
}
struct SnapConfig {
  bool share = true;
  size_t cowMaxInput = 0;
  static SnapConfig& get() {
    static SnapConfig c = [] {
      SnapConfig k;
      const char* e = std::getenv("BOOM_CM_SNAPSHOT_RESTORE");
      if (e && std::strcmp(e, "memcpy") == 0) k.share = false;
      const char* m = std::getenv("BOOM_CM_COW_MAX_INPUT");
      k.cowMaxInput = (m && *m) ? static_cast<size_t>(std::strtoull(m, nullptr, 10)) : defaultCowMaxInput();
      return k;
    }();
    return c;
  }
};
inline int& viewCopyDepth() { thread_local int d = 0; return d; }
// Bytes this thread has DEEP-copied out of model tables (ZBuf copies that are not copy-on-write views). The work
// accounting of per-thread CM workspaces is tested against it (test_ppt_budget.cpp).
inline size_t& zbufCopiedBytes() { thread_local size_t n = 0; return n; }
// While alive on this thread, copying a SHARED ZBuf makes a private copy-on-write view of it.
struct ViewCopyScope {
  ViewCopyScope() { ++viewCopyDepth(); }
  ~ViewCopyScope() { --viewCopyDepth(); }
  ViewCopyScope(const ViewCopyScope&) = delete;
  ViewCopyScope& operator=(const ViewCopyScope&) = delete;
};
#ifdef BOOM_CM_SHARED_SNAP
// A new anonymous shared-memory object of `len` bytes (zero-filled, no backing pages yet), or -1.
inline int shmCreate(size_t len) {
  int fd = -1;
#if defined(__linux__)
  fd = memfd_create("boom-cm-snap", MFD_CLOEXEC);
#else
  // NOT shm_open: macOS refuses MAP_PRIVATE on a POSIX shared-memory object (mmap -> EINVAL, measured 2026-11-23,
  // macOS 12 x86-64), so every copy-on-write VIEW failed at runtime and fell back to a DEEP copy - the per-thread
  // workspace LRU could never drop one, and m1-run #406 / the LRU mutant could not be exercised on the macOS lanes.
  // An immediately unlinked temp file maps MAP_PRIVATE fine; only non-zero pages are written (sparse), and the
  // file has no name once unlinked, so nothing outlives the process.
  const char* dir = std::getenv("TMPDIR");
  std::string path = std::string(dir && *dir ? dir : "/tmp") + "/boomcm.XXXXXX";
  std::vector<char> tmpl(path.begin(), path.end()); tmpl.push_back('\0');
  fd = mkstemp(tmpl.data());
  if (fd >= 0) { unlink(tmpl.data()); (void)fcntl(fd, F_SETFD, FD_CLOEXEC); }  // nameless from here on
#endif
  if (fd < 0) return -1;
  if (ftruncate(fd, static_cast<off_t>(len)) != 0) { close(fd); return -1; }
  return fd;
}
#endif

// Zero-initialised array from calloc: the OS hands out zero pages lazily, so a large table that a
// small stream barely touches costs nothing to "initialise". Copyable (deep copy) for snapshots;
// a SHARED one copies as a copy-on-write view inside a ViewCopyScope (see above).
template <class T> class ZBuf {
 public:
  ZBuf() = default;
#ifdef BOOM_PPT_TEST_DIGEST
  const T* digestData() const { return p_; }
  size_t digestSize() const { return n_; }
#endif
  explicit ZBuf(size_t n) : n_(n), p_(static_cast<T*>(std::calloc(n ? n : 1, sizeof(T)))) { if (!p_) throw std::bad_alloc(); }
  ZBuf(const ZBuf& o) : n_(o.n_) {
#if defined(BOOM_CM_SHARED_SNAP) && !defined(BOOM_PPT_TEST_VIEW_FAIL)  // TEST ONLY: VIEW_FAIL forces the deep fallback
    if (o.fd_ >= 0 && viewCopyDepth() > 0) {
      void* v = mmap(nullptr, o.mapLen_, PROT_READ | PROT_WRITE, MAP_PRIVATE, o.fd_, 0);
      if (v != MAP_FAILED) { p_ = static_cast<T*>(v); mapLen_ = o.mapLen_; return; }
      // mapping failed (address space, limits): deep copy below
    }
#endif
    p_ = static_cast<T*>(std::malloc((o.n_ ? o.n_ : 1) * sizeof(T)));
    if (!p_) throw std::bad_alloc();
    std::memcpy(p_, o.p_, n_ * sizeof(T));
    zbufCopiedBytes() += n_ * sizeof(T);
  }
  ZBuf& operator=(const ZBuf&) = delete;
  ~ZBuf() {
#ifdef BOOM_CM_SHARED_SNAP
    if (mapLen_) { munmap(p_, mapLen_); if (fd_ >= 0) close(fd_); return; }
#endif
    std::free(p_);
  }
  T& operator[](size_t i) { return p_[i]; }
  const T& operator[](size_t i) const { return p_[i]; }
  bool shared() const { return fd_ >= 0; }
  bool isView() const { return mapLen_ != 0 && fd_ < 0; }
  // Move the contents into a read-only shared mapping (best effort: on any failure the buffer
  // keeps its malloc copy and every copy of it is a deep copy). Only for a snapshot that is never
  // written again. Pages that are still all zero are not copied, so they cost no memory.
  bool share() {
#ifdef BOOM_CM_SHARED_SNAP
    if (fd_ >= 0) return true;
    if (mapLen_ || !p_ || n_ == 0) return false;
    const long pg = sysconf(_SC_PAGESIZE);
    if (pg <= 0) return false;
    const size_t bytes = n_ * sizeof(T), len = (bytes + static_cast<size_t>(pg) - 1) / static_cast<size_t>(pg) * static_cast<size_t>(pg);
    const int fd = shmCreate(len);
    if (fd < 0) return false;
    void* m = mmap(nullptr, len, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (m == MAP_FAILED) { close(fd); return false; }
    const uint8_t* src = reinterpret_cast<const uint8_t*>(p_);
    uint8_t* dst = static_cast<uint8_t*>(m);
    for (size_t off = 0; off < bytes; off += static_cast<size_t>(pg)) {
      const size_t k = bytes - off < static_cast<size_t>(pg) ? bytes - off : static_cast<size_t>(pg);
      bool zero = true;
      for (size_t i = 0; i < k; i += sizeof(uint64_t)) {
        uint64_t w = 0;
        std::memcpy(&w, src + off + i, k - i < sizeof w ? k - i : sizeof w);
        if (w) { zero = false; break; }
      }
      if (!zero) std::memcpy(dst + off, src + off, k);
    }
    if (mprotect(m, len, PROT_READ) != 0) { munmap(m, len); close(fd); return false; }
    std::free(p_);
    p_ = static_cast<T*>(m); fd_ = fd; mapLen_ = len;
    return true;
#else
    return false;
#endif
  }
  // Read one byte per page of a SHARED buffer (and advise the kernel the range is needed): maps
  // the shared pages into this process's page tables WITHOUT copying them. Returns pages touched.
  size_t prefaultRead() const {
#ifdef BOOM_CM_SHARED_SNAP
    if (fd_ < 0) return 0;
    const long pg = sysconf(_SC_PAGESIZE);
    if (pg <= 0) return 0;
    (void)madvise(p_, mapLen_, MADV_WILLNEED);
    const volatile uint8_t* b = reinterpret_cast<const volatile uint8_t*>(p_);
    uint8_t acc = 0;
    size_t n = 0;
    for (size_t off = 0; off < mapLen_; off += static_cast<size_t>(pg), n++) acc = static_cast<uint8_t>(acc + b[off]);
    (void)acc;
    return n;
#else
    return 0;
#endif
  }
 private:
  size_t n_ = 0;
  T* p_ = nullptr;
  int fd_ = -1;        // >= 0: this buffer OWNS the shared object (the read-only snapshot image)
  size_t mapLen_ = 0;  // != 0: p_ is a mapping (the shared image when fd_ >= 0, else a private view)
};

#if (defined(__GNUC__) || defined(__clang__)) && !defined(BOOM_CM_NO_VEC)
#define BOOM_CM_VEC 1
typedef int32_t vec4 __attribute__((vector_size(16)));
inline vec4 clamp4(vec4 v, vec4 lo, vec4 hi) {
  const vec4 gt = v > hi, lt = v < lo;     // lane masks: all-ones where true
  v = (v & ~gt) | (hi & gt);
  return (v & ~lt) | (lo & lt);
}
#else
#define BOOM_CM_VEC 0
#endif

// Model shape per variant. NIN = contexts + match + bias; NW = the mixer stride, NIN rounded up to
// whole 4-lane vectors (CM v1: 8 = 8; CM-HX: 11 -> 12). A padding lane has input 0 forever, so its
// weight never moves (train adds (0 * err) >> 12 = 0) and it adds 0 to every dot product: the
// padded mixer is bit-identical to an 11-input one.
template <bool HX> struct Shape {
  static constexpr int NCTX = HX ? N_CTX + 3 : N_CTX;
  static constexpr int NIN = NCTX + 2;
  static constexpr int NW = (NIN + 3) & ~3;
  static_assert(NW % 4 == 0 && NW >= NIN, "mixer stride must be whole vectors");
};
static_assert(Shape<false>::NCTX == N_CTX && Shape<false>::NIN == N_IN && Shape<false>::NW == N_IN, "CM v1 shape is frozen");

template <bool HX>
class ModelT {
 public:
  static constexpr int NCTX = Shape<HX>::NCTX;  // context tables (CM v1 6, CM-HX 9)
  static constexpr int NIN = Shape<HX>::NIN;    // mixer inputs (CM v1 8, CM-HX 11)
  static constexpr int NW = Shape<HX>::NW;      // mixer stride (CM v1 8, CM-HX 12)
  // matchBits 0 = derived from L (cold); a primed snapshot fixes it (PRIMED_MATCH_BITS).
  ModelT(unsigned hashBits, size_t L, unsigned matchBits = 0)
      : T_(tables()), hb_(hashBits), mb_(matchBits ? matchBits : matchBitsFor(L)),
        tbl_(static_cast<size_t>(NCTX) << hb_), mtab_(static_cast<size_t>(1) << mb_), apm1_(static_cast<size_t>(65536) * 33) {
    // tbl_ starts ZEROED, not init()-ed, and that is bit-identical: an untouched bucket is only ever
    // observed through its check word (0 never equals a check, which always has bit 0 set) and its
    // replacement priority s[1] & 15 (0 either way); lookup() init()s a bucket before any counter
    // in it is read. apm1_ rows are initialised on first touch (apm1Init_), see predict().
    buf_.reserve(L + 1);
    wA_.assign(static_cast<size_t>(NW) * 1024, 1 << 12);
    wB_.assign(static_cast<size_t>(NW) * 2048, 1 << 12);
    if (HX) wC_.assign(static_cast<size_t>(NW) * 1024, 1 << 12);
    apm0_.resize(256 * 33);
    for (int c = 0; c < 256; c++) std::memcpy(&apm0_[c * 33], T_.apmRow, sizeof(T_.apmRow));
    std::memset(apm1Init_, 0, sizeof(apm1Init_));
    for (auto& m : msm_) m = 1 << 15;
    std::memset(in_, 0, sizeof(in_));
    newByte();
  }
  int p() const { return pr_; }
  // The large tables a copy owns (the NCTX context-bucket tables, the match table, the APM1 rows).
  size_t residentBytes() const {
    return (static_cast<size_t>(NCTX) << hb_) * sizeof(Bucket) + (static_cast<size_t>(1) << mb_) * sizeof(uint32_t) +
           static_cast<size_t>(65536) * 33 * sizeof(uint16_t) + buf_.capacity();
  }
  // PLANNED bytes of a model of this shape: what the primed-model memory cap charges (primed_ppmd_text.hpp),
  // known BEFORE it is built. This is the FLEET CONTRACT shared with JS and Rust (scripts/
  // generate-ppt28-registry.mjs cmBytes -> primed_budget_table.h), not this file's exact layout:
  //   (NCTX << hashBits) x 32 context tables + 2^matchBits x 4 match table + (L + 1) history
  //   + NIN x (3072 | 4096 for HX) x 4 mixer weights + APM0 256 x 33 x 2 + APM1 65536 x 33 x 2
  //   + 65536 APM1 row-init flags + 64 x 2 match SM.
  // Real C++ allocation differs by < 0.1%: the mixers use the padded stride NW (12 for HX: +16 KiB), and the
  // APM1 row flags are a bitmap (8 KiB, not 64 KiB). The contract is what every implementation charges.
  static size_t plannedBytes(unsigned hashBits, size_t L, unsigned matchBits = 0) {
    const unsigned mb = matchBits ? matchBits : matchBitsFor(L);
    return (static_cast<size_t>(NCTX) << hashBits) * 32 + (static_cast<size_t>(1) << mb) * 4 + (L + 1) +
           static_cast<size_t>(NIN) * (HX ? 4096 : 3072) * 4 + 256 * 33 * 2 + static_cast<size_t>(65536) * 33 * 2 + 65536 + 64 * 2;
  }
  ModelT(const ModelT& o) = default;  // snapshots are copied once per (thread, entry); see Workspace
  // Snapshot only, after prime(): move the large tables into read-only shared mappings (see
  // ZBuf::share). Returns true when all three are shared. Never call it on a model still in use.
  bool share() {
    if (!SnapConfig::get().share) return false;
    const bool a = tbl_.share(), b = mtab_.share(), c = apm1_.share();
    return a && b && c;
  }
  bool shared() const { return tbl_.shared() && mtab_.shared() && apm1_.shared(); }
  bool isView() const { return tbl_.isView(); }
#ifdef BOOM_PPT_TEST_DIGEST
  // TEST ONLY (diagnosis of m1-run #627 E1): a digest of EVERY piece of state a stream could change, to prove a shared
  // SNAPSHOT is never mutated by the streams that use it (byte-equal outputs can hide drift).
  uint64_t digest() const {
    uint64_t h = 1469598103934665603ull;
    auto eat = [&](const void* p, size_t n) { const uint8_t* b = static_cast<const uint8_t*>(p); for (size_t i = 0; i < n; i++) { h ^= b[i]; h *= 1099511628211ull; } };
    eat(tbl_.digestData(), tbl_.digestSize() * sizeof(Bucket));
    eat(mtab_.digestData(), mtab_.digestSize() * sizeof(uint32_t));
    eat(apm1_.digestData(), apm1_.digestSize() * sizeof(uint16_t));
    eat(buf_.data(), buf_.size());
    eat(wA_.data(), wA_.size() * 4); eat(wB_.data(), wB_.size() * 4); eat(wC_.data(), wC_.size() * 4);
    eat(apm0_.data(), apm0_.size() * 2); eat(apm1Init_, sizeof(apm1Init_)); eat(msm_, sizeof(msm_));
    eat(slot_, sizeof(slot_)); eat(h_, sizeof(h_)); eat(in_, sizeof(in_));
    const int32_t sc[] = {static_cast<int32_t>(c0_), static_cast<int32_t>(c1_), static_cast<int32_t>(mptr_), static_cast<int32_t>(pend_), bitpos_, nib_, mlen_,
                          mctx_, msetA_, msetB_, pA_, pB_, pr_, a0i_, a1i_, aw_};
    eat(sc, sizeof(sc));
    return h;
  }
#endif
  size_t prefaultRead() const { return tbl_.prefaultRead() + mtab_.prefaultRead() + apm1_.prefaultRead(); }
#ifdef BOOM_PPT_CM_TEST_HOOKS
  // TEST ONLY: make this (workspace) model differ from `snap` outside the undo journal, i.e. a
  // persistent leak of the kind the 2026-11-16 APM-journal bug produced: the lowest bit of every
  // mixer weight flipped. Small enough that the CM candidate still wins the tournament, large
  // enough that its predictions (and so its arithmetic code) differ from an independent decoder's.
  // Idempotent (derived from the snapshot).
  void testCorruptFrom(const ModelT& snap) {
    for (size_t i = 0; i < wA_.size(); i++) wA_[i] = snap.wA_[i] ^ 1;
    for (size_t i = 0; i < wB_.size(); i++) wB_[i] = snap.wB_[i] ^ 1;
    for (size_t i = 0; i < wC_.size(); i++) wC_[i] = snap.wC_[i] ^ 1;
  }
#endif

  // ---- undo journal (primed workspaces) ---------------------------------------------------
  // A Workspace decodes many streams on ONE copy of a primed snapshot: begin() starts recording
  // every change a stream makes, end() rolls the model back to the snapshot state. Cost is
  // O(state touched), not O(model size). Recording never changes what is computed.
  void journalBegin() {
    if (!jr_) jr_.reset(new Journal);
    Journal& j = *jr_;
    j.on = true;
    if (j.bdirty.empty()) { j.bdirty.assign(((static_cast<size_t>(NCTX) << hb_) + 63) / 64, 0); j.adirty.assign(65536 / 64, 0); }
    j.wA = wA_; j.wB = wB_; j.apm0 = apm0_;
    if (HX) j.wC = wC_;
    std::memcpy(j.msm, msm_, sizeof(msm_)); std::memcpy(j.apm1Init, apm1Init_, sizeof(apm1Init_));
    std::memcpy(j.slot, slot_, sizeof(slot_)); std::memcpy(j.h, h_, sizeof(h_)); std::memcpy(j.in, in_, sizeof(in_));
    j.bufLen = buf_.size();
    j.sc = {c0_, c1_, mptr_, pend_, bitpos_, nib_, mlen_, mctx_, msetA_, msetB_, pA_, pB_, pr_, a0i_, a1i_, aw_};
    if (HX) j.hx = hx_;
    // The buckets the CURRENT slots point at are updated by the stream's first bits without a
    // fresh lookup(), so journal them now.
    for (int i = 0; i < NCTX; i++) touch(slot_[i]);
    // Same for the APM1 row: the stream's FIRST update() writes apm1_[a1i_], and a1i_ was chosen
    // by the predict() that ran before the journal was on. Not journaling it leaked one APM cell
    // pair per primed stream into the snapshot workspace, so every later stream on this thread
    // coded against a model the decoder (a fresh workspace) does not have: 14 of 3,385 real
    // web-top5000 inputs emitted 0x28 frames their own decoder rejected (2026-11-16). JS clones
    // the snapshot per stream (src/primed-ppmd-text-cm.ts) and never had the leak.
    journalApmRow(static_cast<uint32_t>(a1i_ / 33));
  }
  void journalEnd() {
    Journal& j = *jr_;
    for (auto it = j.mtab.rbegin(); it != j.mtab.rend(); ++it) mtab_[it->first] = it->second;  // oldest value last
    for (const auto& b : j.buckets) { tbl_[b.first] = b.second; j.bdirty[b.first >> 6] &= ~(static_cast<uint64_t>(1) << (b.first & 63)); }
    for (size_t k = 0; k < j.apmRows.size(); k++) {
      const uint32_t r = j.apmRows[k];
      std::memcpy(&apm1_[static_cast<size_t>(r) * 33], &j.apmSaved[k * 33], 33 * sizeof(uint16_t));
      j.adirty[r >> 6] &= ~(static_cast<uint64_t>(1) << (r & 63));
    }
    wA_ = j.wA; wB_ = j.wB; apm0_ = j.apm0;
    if (HX) wC_ = j.wC;
    std::memcpy(msm_, j.msm, sizeof(msm_)); std::memcpy(apm1Init_, j.apm1Init, sizeof(apm1Init_));
    std::memcpy(slot_, j.slot, sizeof(slot_)); std::memcpy(h_, j.h, sizeof(h_)); std::memcpy(in_, j.in, sizeof(in_));
    buf_.resize(j.bufLen);
    c0_ = j.sc.c0; c1_ = j.sc.c1; mptr_ = j.sc.mptr; pend_ = j.sc.pend; bitpos_ = j.sc.bitpos; nib_ = j.sc.nib; mlen_ = j.sc.mlen;
    mctx_ = j.sc.mctx; msetA_ = j.sc.msetA; msetB_ = j.sc.msetB; pA_ = j.sc.pA; pB_ = j.sc.pB; pr_ = j.sc.pr; a0i_ = j.sc.a0i; a1i_ = j.sc.a1i; aw_ = j.sc.aw;
    if (HX) hx_ = j.hx;
    j.buckets.clear(); j.mtab.clear(); j.apmRows.clear(); j.apmSaved.clear();
    j.on = false;
  }
  // Prime: run the model over `d` exactly as if it had been coded (no output). A primed model is
  // then COPIED per stream (it is copyable: all state is values and indices, no pointers).
  void prime(const uint8_t* d, size_t n) { for (size_t i = 0; i < n; i++) for (int b = 7; b >= 0; b--) update((d[i] >> b) & 1); }

  void update(int bit) {
    for (int i = 0; i < NCTX; i++) {
      uint16_t& c = tbl_[slot_[i]].s[nib_];
      int n = c & 15, p = c >> 4;
      p += (((bit ? 4095 : 0) - p) * T_.rate[n]) >> 16;
      if (n < LIMIT) n++;
      c = static_cast<uint16_t>((p << 4) | n);
    }
    if (mlen_ > 0) { int m = msm_[mctx_]; m += ((bit << 16) - m) >> 6; msm_[mctx_] = static_cast<uint16_t>(m); }
    train(&wA_[static_cast<size_t>(msetA_) * NW], ((bit << 12) - pA_) * LR_A);
    train(&wB_[static_cast<size_t>(msetB_) * NW], ((bit << 12) - pB_) * LR_B);
    if (HX) train(&wC_[static_cast<size_t>(hx_.msetC) * NW], ((bit << 12) - hx_.pC) * LR_C);
    apmUpd(&apm0_[a0i_], bit);
    apmUpd(&apm1_[a1i_], bit);

    c0_ = (c0_ << 1) | static_cast<uint32_t>(bit);
    bitpos_++;
    if (mlen_ > 0 && (((buf_[mptr_] >> (8 - bitpos_)) & 1) != bit)) mlen_ = 0;
    if (bitpos_ == 8) {
      const uint8_t c = static_cast<uint8_t>(c0_);
      buf_.push_back(c);
      c1_ = c;
      if (HX) byteState(c);
      newByte();
      return;
    }
    nib_ = (nib_ << 1) | bit;
    if (bitpos_ == 4) {
      const uint32_t add = (c0_ & 0xffu) * 0x9E3779B1u + 0x51ED27u;
      uint32_t hh[NCTX];
      for (int i = 0; i < NCTX; i++) { hh[i] = h_[i] + add; prefetch(i, hh[i]); }
      for (int i = 0; i < NCTX; i++) slot_[i] = lookup(i, hh[i]);
      nib_ = 1;
    }
    predict();
  }

 private:
  struct Bucket { uint16_t s[16]; void init() { s[0] = 0; for (int i = 1; i < 16; i++) s[i] = static_cast<uint16_t>(2048 << 4); } };
  static constexpr int LR_C = 4;
  // CM-HX token-run / field state (updated per byte from already-coded bytes only) and the third
  // mixer's selector and output. Present but never read in CM v1.
  struct HxState {
    uint32_t runCls = 0, runStart = 0, fieldDelim = 0;
    size_t runLen = 0, fieldOff = 0, fieldStart = 0, prevFieldStart = 0, prevFieldLen = 0;
    int msetC = 0, pC = 2048;
  };

  // The mixer runs as NW/4 x 4-lane integer vectors (NEON on arm64, SSE on x86) where the compiler
  // supports vector extensions. BIT-IDENTICAL to the scalar loop: every product and every partial
  // sum is bounded below 2^31 (|in| <= 2047, |w| <= 65535, |err| <= 4095*4, NIN <= 11:
  // 11 x 2047 x 65535 < 1.48e9), so int32 addition never overflows and is associative; >> is the
  // same arithmetic shift; the clamps are exact selects.
  inline void train(int32_t* w, int err) {
#if BOOM_CM_VEC
    const vec4 e = {err, err, err, err}, hi = {65535, 65535, 65535, 65535}, lo = -hi;
    for (int k = 0; k < NW; k += 4) {
      vec4 x, wv;
      std::memcpy(&x, in_ + k, 16); std::memcpy(&wv, w + k, 16);
      vec4 v = wv + ((x * e) >> 12);
      v = clamp4(v, lo, hi);
      std::memcpy(w + k, &v, 16);
    }
#else
    for (int i = 0; i < NW; i++) {
      const int v = w[i] + ((in_[i] * err) >> 12);
      w[i] = v > 65535 ? 65535 : (v < -65535 ? -65535 : v);
    }
#endif
  }
  inline void apmUpd(uint16_t* t, int bit) {
    const int g = (bit << 16) + (bit << APM_RATE) - bit - bit;
    t[0] = static_cast<uint16_t>(t[0] + (((g - t[0]) * (64 - aw_)) >> (APM_RATE + 6)));
    t[1] = static_cast<uint16_t>(t[1] + (((g - t[1]) * aw_) >> (APM_RATE + 6)));
  }
  static inline uint32_t hmix(uint32_t a, uint32_t b) { const uint32_t h = (a * 0x9E3779B1u) ^ (b * 0x85EBCA77u); return h ^ (h >> 15); }
  inline void prefetch(int ci, uint32_t h) {
#if defined(__GNUC__) || defined(__clang__)
    __builtin_prefetch(&tbl_[(static_cast<size_t>(ci) << hb_) + ((h >> 4) & ((1u << hb_) - 1) & ~1u)]);
#else
    (void)ci; (void)h;
#endif
  }
  // Returns a bucket INDEX (not a pointer), so a Model is safely copyable (primed snapshots).
  // Journal a bucket before anything in it can change (found buckets get their counters
  // updated; a replaced bucket is re-initialised right here).
  inline void touch(size_t i) {
    if (!jr_ || !jr_->on) return;
    Journal& j = *jr_;
    uint64_t& w = j.bdirty[i >> 6];
    const uint64_t m = static_cast<uint64_t>(1) << (i & 63);
    if (w & m) return;
    j.buckets.emplace_back(static_cast<uint32_t>(i), tbl_[i]);  // save FIRST: a throw here leaves no dirty bit
    w |= m;                                                     // without its saved copy (exception safety)
  }
  // Journal an APM1 row once per stream, before anything in it can change.
  inline void journalApmRow(uint32_t row) {
    if (!jr_ || !jr_->on || ((jr_->adirty[row >> 6] >> (row & 63)) & 1u)) return;
    // Exception safety: the saved cells first, then the row, then the dirty bit, so a throw (bad_alloc) at any
    // step leaves the journal consistent (no row without its 33 saved cells, no dirty bit without a saved row).
    jr_->apmSaved.insert(jr_->apmSaved.end(), &apm1_[static_cast<size_t>(row) * 33], &apm1_[static_cast<size_t>(row) * 33] + 33);
    try { jr_->apmRows.push_back(row); } catch (...) { jr_->apmSaved.resize(jr_->apmSaved.size() - 33); throw; }
    jr_->adirty[row >> 6] |= static_cast<uint64_t>(1) << (row & 63);
  }
  uint32_t lookup(int ci, uint32_t h) {
    const size_t base = static_cast<size_t>(ci) << hb_;
    const uint32_t idx = (h >> 4) & ((1u << hb_) - 1);
    const uint16_t chk = static_cast<uint16_t>((h & 0xffffu) | 1u);
    const size_t ia = base + idx, ib = base + (idx ^ 1u);
    Bucket* a = &tbl_[ia];
    if (a->s[0] == chk) { touch(ia); return static_cast<uint32_t>(ia); }
    Bucket* b = &tbl_[ib];
    if (b->s[0] == chk) { touch(ib); return static_cast<uint32_t>(ib); }
    const bool useA = (a->s[1] & 15) <= (b->s[1] & 15);
    Bucket* r = useA ? a : b;
    touch(useA ? ia : ib);
    r->init();
    r->s[0] = chk;
    return static_cast<uint32_t>(useA ? ia : ib);
  }
  // CM-HX: token run and field state after byte c (already appended at buf_[n - 1]).
  inline void byteState(uint8_t c) {
    HxState& s = hx_;
    const size_t n = buf_.size();
    const uint8_t k = T_.cls[c];
    // decimal digits and hex letters both extend a "hex-ish" run; the run class records whether a-f appeared
    if (k == 1 || k == 2) {
      if (s.runLen == 0) { s.runStart = n >= 2 ? buf_[n - 2] : 0u; s.runCls = 1; }
      if (k == 2) s.runCls = 2;
      s.runLen++;
    } else if (k == 3 && s.runLen > 0 && s.runCls) { s.runCls = 3; s.runLen++; }  // base36-ish: letters inside a digit run
    else { s.runLen = 0; s.runCls = 0; }
    if (k == 4) { s.prevFieldStart = s.fieldStart; s.prevFieldLen = n - 1 - s.fieldStart; s.fieldStart = n; s.fieldOff = 0; s.fieldDelim = c; }
    else s.fieldOff++;
  }
  void newByte() {
    bitpos_ = 0; c0_ = 1; nib_ = 1;
    const size_t n = buf_.size();
    uint32_t h = 0; int k = 0;
    for (int i = 0; i < N_CTX; i++) {
      for (; k < ORDERS[i]; k++) h = hmix(h, (static_cast<size_t>(k) < n ? buf_[n - 1 - k] : 0u) + 256u * static_cast<uint32_t>(k + 1));
      h_[i] = hmix(h, static_cast<uint32_t>(i + 1) * 0x3C6EF372u);
    }
    if (HX) {
      const HxState& s = hx_;
      const uint32_t off = s.fieldOff > 31 ? 31u : static_cast<uint32_t>(s.fieldOff);
      const uint32_t rl = static_cast<uint32_t>(s.runLen & 7);
      h_[N_CTX] = hmix(hmix(0x7f4a7c15u, s.runCls * 64u + hxBucket(s.runLen) * 8u + rl), s.runStart + 256u * (n > 0 ? T_.cls[buf_[n - 1]] : 0u));
      h_[N_CTX + 1] = hmix(hmix(0x2545f491u, off), s.fieldDelim + 256u * s.runCls);
      const uint32_t pb = s.fieldOff < s.prevFieldLen ? buf_[s.prevFieldStart + s.fieldOff] : 0u;
      h_[N_CTX + 2] = hmix(hmix(0x4f1bbcdcu, pb), off + 32u * s.runCls);
    }
    for (int i = 0; i < NCTX; i++) prefetch(i, h_[i]);
    for (int i = 0; i < NCTX; i++) slot_[i] = lookup(i, h_[i]);
    // match model: the probe for position n uses the hash computed at n-1 (prefetched then).
    if (mlen_ > 0) { mptr_++; if (mlen_ < 65535) mlen_++; }
    if (n >= static_cast<size_t>(MATCH_MIN) + 1) {
      const uint32_t cand = mtab_[pend_];
      if (jr_ && jr_->on) jr_->mtab.emplace_back(pend_, cand);
      mtab_[pend_] = static_cast<uint32_t>(n - 1);
      if (mlen_ == 0 && cand > 0) {
        const uint32_t c1 = cand + 1;
        int L = 0;
        while (L < 64 && static_cast<uint32_t>(L) < c1 && buf_[c1 - 1 - L] == buf_[n - 1 - L]) L++;
        if (L >= MATCH_MIN) { mptr_ = c1; mlen_ = L; }
      }
    }
    if (n >= static_cast<size_t>(MATCH_MIN)) {
      uint32_t mh = 0;
      for (int j = 1; j <= MATCH_MIN; j++) mh = mh * 0x2D2D2D2Du + buf_[n - j] + 1u;
      pend_ = (mh ^ (mh >> 13)) & ((1u << mb_) - 1);
#if defined(__GNUC__) || defined(__clang__)
      __builtin_prefetch(&mtab_[pend_]);
#endif
    }
    predict();
  }
  void predict() {
    for (int i = 0; i < NCTX; i++) { const uint16_t c = tbl_[slot_[i]].s[nib_]; in_[i] = (c & 15) ? T_.stT[c >> 4] : 0; }
    int lb = 0;
    if (mlen_ > 0) {
      const int eb = (buf_[mptr_] >> (7 - bitpos_)) & 1;
      const int L = mlen_;
      const int lq = L < 16 ? L : (L < 32 ? 16 + ((L - 16) >> 2) : (L < 64 ? 20 + ((L - 32) >> 3) : 24 + (L >= 128) + (L >= 256) + (L >= 512)));
      mctx_ = lq * 2 + eb;
      int pm = msm_[mctx_] >> 4;
      pm = pm < 1 ? 1 : (pm > 4095 ? 4095 : pm);
      in_[NCTX] = T_.stT[pm];
      lb = 1 + (L >= 16) + (L >= 32);
    } else {
      in_[NCTX] = 0;
    }
    in_[NCTX + 1] = 256;
    msetA_ = static_cast<int>(c0_ & 0xffu) + 256 * lb;
    msetB_ = static_cast<int>(c1_ << 3) + bitpos_;
    const int dA = dot(&wA_[static_cast<size_t>(msetA_) * NW]) >> 14;
    const int dB = dot(&wB_[static_cast<size_t>(msetB_) * NW]) >> 14;
    pA_ = sq(dA);
    pB_ = sq(dB);
    int d;
    if (HX) {
      HxState& s = hx_;
      s.msetC = static_cast<int>(((s.runCls * 8u + hxBucket(s.runLen)) * 8u + static_cast<uint32_t>(bitpos_)) & 1023u);
      const int dC = dot(&wC_[static_cast<size_t>(s.msetC) * NW]) >> 14;
      s.pC = sq(dC);
      d = (dA + dB + dC) / 3;  // C++ division truncates toward zero, as Math.trunc in the JS mirror
    } else {
      d = (dA + dB) >> 1;
    }
    d = d > 2047 ? 2047 : (d < -2047 ? -2047 : d);
    const int pm = sq(d);
    const int pos = (d + 2048) * 32, lo = pos >> 12;
    aw_ = (pos >> 6) & 63;
    a0i_ = static_cast<int>(c0_ & 0xffu) * 33 + lo;
    const uint32_t row1 = (c0_ & 0xffu) | (c1_ << 8);
    journalApmRow(row1);
    if (!((apm1Init_[row1 >> 6] >> (row1 & 63)) & 1u)) {  // first touch of this APM row
      std::memcpy(&apm1_[static_cast<size_t>(row1) * 33], T_.apmRow, sizeof(T_.apmRow));
      apm1Init_[row1 >> 6] |= static_cast<uint64_t>(1) << (row1 & 63);
    }
    a1i_ = static_cast<int>(row1) * 33 + lo;
    const int p0 = (apm0_[a0i_] * (64 - aw_) + apm0_[a0i_ + 1] * aw_) >> 10;
    const int p1 = (apm1_[a1i_] * (64 - aw_) + apm1_[a1i_ + 1] * aw_) >> 10;
    const int pf = (pm * 2 + p0 + p1) >> 2;
    pr_ = pf < 1 ? 1 : (pf > 4095 ? 4095 : pf);
  }
  inline int dot(const int32_t* w) const {
#if BOOM_CM_VEC
    vec4 p = {0, 0, 0, 0};
    for (int k = 0; k < NW; k += 4) {
      vec4 x, wv;
      std::memcpy(&x, in_ + k, 16); std::memcpy(&wv, w + k, 16);
      p += x * wv;
    }
    return p[0] + p[1] + p[2] + p[3];
#else
    int s = 0; for (int i = 0; i < NW; i++) s += in_[i] * w[i]; return s;
#endif
  }
  inline int sq(int d) const { d = d > 2047 ? 2047 : (d < -2047 ? -2047 : d); return T_.sqT[d + 2048]; }

  struct Journal {
    bool on = false;
    std::vector<uint64_t> bdirty, adirty;
    std::vector<std::pair<uint32_t, Bucket>> buckets;
    std::vector<std::pair<uint32_t, uint32_t>> mtab;
    std::vector<uint32_t> apmRows;
    std::vector<uint16_t> apmSaved;
    std::vector<int32_t> wA, wB, wC;
    std::vector<uint16_t> apm0;
    uint16_t msm[64];
    uint64_t apm1Init[65536 / 64];
    uint32_t slot[NCTX], h[NCTX];
    int32_t in[NW];
    size_t bufLen = 0;
    struct { uint32_t c0, c1, mptr, pend; int bitpos, nib, mlen, mctx, msetA, msetB, pA, pB, pr, a0i, a1i, aw; } sc;
    HxState hx;
  };
  // Owned journal; a copied Model never inherits one (snapshots are copied without journals).
  struct JournalPtr {
    std::unique_ptr<Journal> p;
    JournalPtr() = default;
    JournalPtr(const JournalPtr&) {}
    JournalPtr& operator=(const JournalPtr&) = delete;
    Journal* operator->() const { return p.get(); }
    Journal& operator*() const { return *p; }
    explicit operator bool() const { return static_cast<bool>(p); }
    void reset(Journal* j) { p.reset(j); }
  };

  const Tables& T_;
  unsigned hb_, mb_;
  ZBuf<Bucket> tbl_;
  ZBuf<uint32_t> mtab_;
  std::vector<uint8_t> buf_;
  std::vector<int32_t> wA_, wB_, wC_;  // wC_: CM-HX third mixer (empty for CM v1)
  std::vector<uint16_t> apm0_;
  ZBuf<uint16_t> apm1_;
  uint64_t apm1Init_[65536 / 64];
  uint16_t msm_[64];
  uint32_t slot_[NCTX] = {};  // bucket indices into tbl_ (max 9 << 19 / 6 << 20 buckets)
  uint32_t h_[NCTX] = {};
  int32_t in_[NW];            // in_[NIN..NW) is padding and stays 0
  uint32_t c0_ = 1, c1_ = 0, mptr_ = 0, pend_ = 0;
  int bitpos_ = 0, nib_ = 1, mlen_ = 0, mctx_ = 0;
  int msetA_ = 0, msetB_ = 0, pA_ = 2048, pB_ = 2048, pr_ = 2048;
  int a0i_ = 0, a1i_ = 0, aw_ = 0;
  HxState hx_;
  JournalPtr jr_;
};
using Model = ModelT<false>;   // CM v1 (coders 1 / 2)
using ModelHx = ModelT<true>;  // CM-HX v1 (coders 3 / 4)

inline uint32_t split(uint32_t x1, uint32_t x2, int p) {
  const uint32_t r = x2 - x1;
  return x1 + (r >> 12) * static_cast<uint32_t>(p) + (((r & 0xfffu) * static_cast<uint32_t>(p)) >> 12);
}

// Shortest flush. The decoder reads zeros past the payload, so it is enough to emit the top k bytes
// of the smallest k-byte-aligned value v with x1 <= v <= x2 (k = 0..4; k = 4 gives v = x1). The
// decoder's x then equals v exactly, inside the final interval. Encoder-only: any v in [x1, x2]
// decodes identically, so frames flushed with all 4 bytes of x1 stay valid.
inline void flush(uint32_t x1, uint32_t x2, std::vector<uint8_t>& out) {
  for (int k = 0; k <= 4; k++) {
    const unsigned sh = 32 - 8 * static_cast<unsigned>(k);
    const uint64_t unit = static_cast<uint64_t>(1) << sh;
    const uint64_t v = (static_cast<uint64_t>(x1) + unit - 1) / unit * unit;
    if (v > x2) continue;
    for (int j = 0; j < k; j++) out.push_back(static_cast<uint8_t>(v >> (24 - 8 * j)));
    return;
  }
}
// Code n bytes with model `m` (cold or a primed copy). Empty input => empty payload.
template <class M> inline void encodeWith(M& m, const uint8_t* d, size_t n, std::vector<uint8_t>& out) {
  out.clear();
  if (n == 0) return;
  out.reserve(n / 3 + 16);
  uint32_t x1 = 0, x2 = 0xffffffffu;
  for (size_t i = 0; i < n; i++)
    for (int b = 7; b >= 0; b--) {
      const int bit = (d[i] >> b) & 1;
      const uint32_t xm = split(x1, x2, m.p());
      if (bit) x2 = xm; else x1 = xm + 1;
      while (((x1 ^ x2) & 0xff000000u) == 0) { out.push_back(static_cast<uint8_t>(x2 >> 24)); x1 <<= 8; x2 = (x2 << 8) | 255u; }
      m.update(bit);
    }
  flush(x1, x2, out);
}
#ifdef BOOM_PPT_TEST_THROW_HOOKS  // TEST ONLY: throw after this many decoded bytes of the next primed-CM stream
inline long long& testThrowMidDecode() { static long long n = -1; return n; }
#endif
// Decode exactly L bytes with model `m`. Reading past the payload yields zeros, so a corrupt
// payload decodes to wrong bytes in O(L) and the frame CRC rejects it.
// `exact` (optional; 0x28 layout 3 and BOOM TINY, lead decision 2026-11-21): set true only when the
// payload is EXACTLY what encodeWith emits for the decoded stream - the S bytes the coder shifted out
// followed by the shortest flush of the final interval - so no byte was appended, dropped or changed
// after the last one the coder needs. The encoder always emits the shortest flush, so every frame it
// writes passes; a frame flushed some other legal way (e.g. all 4 bytes of x1) decodes the same bytes
// but is refused by an exact-consume caller.
template <class M> inline void decodeWith(M& m, const uint8_t* p, size_t plen, uint8_t* out, size_t L, bool* exact = nullptr) {
  uint32_t x1 = 0, x2 = 0xffffffffu, x = 0;
  size_t ip = 0, shifts = 0;
  for (int k = 0; k < 4; k++) x = (x << 8) | (ip < plen ? p[ip++] : 0u);
  for (size_t i = 0; i < L; i++) {
    int c = 0;
    for (int b = 0; b < 8; b++) {
      const uint32_t xm = split(x1, x2, m.p());
      const int bit = x <= xm;
      if (bit) x2 = xm; else x1 = xm + 1;
      while (((x1 ^ x2) & 0xff000000u) == 0) { x1 <<= 8; x2 = (x2 << 8) | 255u; x = (x << 8) | (ip < plen ? p[ip++] : 0u); shifts++; }
      m.update(bit);
      c = (c << 1) | bit;
    }
    out[i] = static_cast<uint8_t>(c);
#ifdef BOOM_PPT_TEST_THROW_HOOKS
    if (testThrowMidDecode() >= 0 && static_cast<long long>(i) == testThrowMidDecode()) { testThrowMidDecode() = -1; throw std::bad_alloc(); }
#endif
  }
  if (exact) {
    std::vector<uint8_t> f;
    flush(x1, x2, f);
    *exact = shifts <= plen && plen - shifts == f.size() && (f.empty() || std::memcmp(p + shifts, f.data(), f.size()) == 0);
  }
}
// Primed streams run on a per-thread WORKSPACE: one copy of the snapshot per (thread, snapshot),
// made on first use and rolled back after every stream by the undo journal. A stream therefore
// costs O(state it touches) instead of a full ~100 MB snapshot copy. The workspace holds that copy
// resident per thread; servers must budget for it. CM v1 and CM-HX keep separate workspace lists
// (a CM-HX workspace is ~9/6 the context tables of a CM v1 one at the same hashBits).
template <class M> inline std::vector<std::pair<const M*, std::unique_ptr<M>>>& threadWorkspaces() {
  thread_local std::vector<std::pair<const M*, std::unique_ptr<M>>> ws;
  return ws;
}
// A workspace of a SHARED snapshot is a copy-on-write VIEW (MAP_PRIVATE over its read-only mapping): making one
// costs the small per-model state (mixers, history buffer ~ the dictionary, journal), never the 100+ MiB of
// tables, and the stream pays only for the pages it writes; dropping it is an munmap. So the per-thread LRU
// (primed_ppmd_text.hpp) cannot be cycled into ~120-170 MB of memcpy per tiny frame (commit-review finding,
// 2026-11-21). Without a shared snapshot (BOOM_CM_SNAPSHOT_RESTORE=memcpy, Windows, a failed share) it is a deep
// copy, which the caller never LRU-drops (one per CM model the thread uses, charged once in full).
template <class M> inline M& workspaceFor(const M& snap) {
  auto& ws = threadWorkspaces<M>();
  for (auto& w : ws) if (w.first == &snap) return *w.second;
#ifndef BOOM_PPT_TEST_WS_DEEP_COPY  // TEST ONLY: the MUTANT that always deep-copies a workspace
  if (snap.shared()) {
    ViewCopyScope v;
    ws.emplace_back(&snap, std::unique_ptr<M>(new M(snap)));
    return *ws.back().second;
  }
#endif
  ws.emplace_back(&snap, std::unique_ptr<M>(new M(snap)));
  return *ws.back().second;
}
// Does this thread already hold a workspace copy of `snap`? (the caller charges a NEW one to the memory cap)
template <class M> inline bool hasWorkspace(const M& snap) {
  for (auto& w : threadWorkspaces<M>()) if (w.first == &snap) return true;
  return false;
}
// Drop this thread's workspace copy of ONE snapshot (the per-thread LRU in primed_ppmd_text.hpp). Returns its
// resident bytes, 0 if the thread had none.
template <class M> inline size_t releaseWorkspace(const M* snap) {
  auto& ws = threadWorkspaces<M>();
  for (size_t i = 0; i < ws.size(); i++)
    if (ws[i].first == snap) { const size_t b = ws[i].second->residentBytes(); ws.erase(ws.begin() + static_cast<long>(i)); return b; }
  return 0;
}
template <class M> inline size_t releaseWorkspacesOf() {
  auto& ws = threadWorkspaces<M>();
  size_t b = 0;
  for (auto& w : ws) b += w.second->residentBytes();
  ws.clear();
  ws.shrink_to_fit();
  return b;
}
// Free every workspace this thread holds, CM v1 and CM-HX (the next primed stream on the thread
// copies its snapshot again). Returns the approximate bytes released. Never call it while a stream
// on this thread is in flight (the encoder and decoder are synchronous, so between calls is safe).
inline size_t releaseWorkspaces() { return releaseWorkspacesOf<Model>() + releaseWorkspacesOf<ModelHx>(); }
// Begin on entry, roll back on EVERY exit path, a throw mid-stream included: the reused per-thread workspace is
// back at the snapshot state before the next stream on this thread (the shared snapshot itself is never
// written: it is read-only, PROT_READ when shared). journalEnd() does not allocate (same-size assignments,
// shrinking resize), so it cannot throw from this destructor.
template <class M> struct JournalScopeT {
  M& m;
  explicit JournalScopeT(M& mm) : m(mm) { m.journalBegin(); }
  ~JournalScopeT() {
#ifdef BOOM_PPT_TEST_NO_JOURNAL_RESET  // TEST ONLY: the MUTANT that skips the roll-back when a stream throws
    if (std::uncaught_exceptions() > 0) return;
#endif
    m.journalEnd();
  }
};
using JournalScope = JournalScopeT<Model>;
#ifdef BOOM_PPT_CM_TEST_HOOKS
// TEST ONLY (test_ppt_restore_mutation.cpp): corrupt the ENCODER's workspace before each primed
// stream; and, as a NEGATIVE CONTROL, let the self-check decode on that same workspace instead of
// an independent model (what a non-independent verifier would do).
inline int& testCorruptWorkspace() { static int v = 0; return v; }
inline int& testVerifyOnWorkspace() { static int v = 0; return v; }
inline int& testCorruptions() { static int v = 0; return v; }
#endif
#ifdef BOOM_PPT_TEST_DIGEST
// TEST ONLY: the shared snapshot's digest before and after a stream that used it; a change is THE bug (abort, named).
template <class M> struct SnapGuard {
  const M& s; uint64_t d; const char* site;
  SnapGuard(const M& snap, const char* where) : s(snap), d(snap.digest()), site(where) {}
  ~SnapGuard() {
    const uint64_t d2 = s.digest();
    if (d2 != d) { std::fprintf(stderr, "SNAPSHOT MUTATED at %s: %p digest %016llx -> %016llx\n", site, static_cast<const void*>(&s),
                                static_cast<unsigned long long>(d), static_cast<unsigned long long>(d2)); std::abort(); }
  }
};
#endif
template <class M> inline void encodePrimed(const M& snap, const uint8_t* d, size_t n, std::vector<uint8_t>& out) {
#ifdef BOOM_PPT_TEST_DIGEST
  SnapGuard<M> guard(snap, "encodePrimed");
#endif
  M& m = workspaceFor(snap);
#ifdef BOOM_PPT_CM_TEST_HOOKS
  if (testCorruptWorkspace()) { m.testCorruptFrom(snap); testCorruptions()++; }
#endif
  JournalScopeT<M> g(m); encodeWith(m, d, n, out);
}
// Verification mode (the encoder's self-check, see primed_ppmd_text.hpp encodeBest): while a
// FreshPrimedScope is alive on this thread, primed streams decode on a FRESH copy of the snapshot
// instead of the journaled workspace. That is what a decoder in another process does, and it keeps
// the check independent of the undo journal it guards. The fresh model is a copy-on-write VIEW of
// a shared snapshot (O(pages the stream writes)) when the snapshot is shared and the stream is at
// most BOOM_CM_COW_MAX_INPUT bytes, else a deep copy (O(snapshot), ~117 MiB at hashBits 19 for
// CM v1, ~165 MiB for CM-HX).
inline int& freshPrimedDepth() { thread_local int d = 0; return d; }
struct FreshPrimedScope {
  FreshPrimedScope() { ++freshPrimedDepth(); }
  ~FreshPrimedScope() { --freshPrimedDepth(); }
  FreshPrimedScope(const FreshPrimedScope&) = delete;
  FreshPrimedScope& operator=(const FreshPrimedScope&) = delete;
};
template <class M> inline void decodePrimed(const M& snap, const uint8_t* p, size_t plen, uint8_t* out, size_t L, bool* exact = nullptr) {
#ifdef BOOM_PPT_TEST_DIGEST
  SnapGuard<M> guard(snap, freshPrimedDepth() > 0 ? "decodePrimed (self-check, fresh copy)" : "decodePrimed (workspace)");
#endif
#ifdef BOOM_PPT_CM_TEST_HOOKS
  if (freshPrimedDepth() > 0 && !testVerifyOnWorkspace()) {
#else
  if (freshPrimedDepth() > 0) {
#endif
    if (snap.shared() && L <= SnapConfig::get().cowMaxInput) {
      std::unique_ptr<M> m;
      { ViewCopyScope v; m.reset(new M(snap)); }
      decodeWith(*m, p, plen, out, L, exact);
    } else {
      M m(snap);
      decodeWith(m, p, plen, out, L, exact);
    }
    return;
  }
  M& m = workspaceFor(snap); JournalScopeT<M> g(m); decodeWith(m, p, plen, out, L, exact);
}

// Cold CM v1.
inline void encode(const uint8_t* d, size_t n, unsigned hashBits, std::vector<uint8_t>& out) {
  out.clear();
  if (n == 0) return;
  Model m(hashBits, n);
  encodeWith(m, d, n, out);
}
// Returns false only for an illegal hashBits (caller maps to -3/-1).
inline bool decode(const uint8_t* p, size_t plen, unsigned hashBits, uint8_t* out, size_t L, bool* exact = nullptr) {
  if (L == 0) { if (exact) *exact = plen == 0; return plen == 0; }
  if (hashBits < MIN_HASH_BITS || hashBits > cmHashCap(L)) return false;
  Model m(hashBits, L);
  decodeWith(m, p, plen, out, L, exact);
  return true;
}
// Cold CM-HX v1 (coder 3): hashBits in [10, hxHashCap(L)].
inline void encodeHx(const uint8_t* d, size_t n, unsigned hashBits, std::vector<uint8_t>& out) {
  out.clear();
  if (n == 0) return;
  ModelHx m(hashBits, n);
  encodeWith(m, d, n, out);
}
inline bool decodeHx(const uint8_t* p, size_t plen, unsigned hashBits, uint8_t* out, size_t L, bool* exact = nullptr) {
  if (L == 0) { if (exact) *exact = plen == 0; return plen == 0; }
  if (hashBits < MIN_HASH_BITS || hashBits > hxHashCap(L)) return false;
  ModelHx m(hashBits, L);
  decodeWith(m, p, plen, out, L, exact);
  return true;
}

}}}  // namespace boom::ppt::cm

#endif  // BOOM_PRIMED_PPMD_TEXT_CM_HPP
