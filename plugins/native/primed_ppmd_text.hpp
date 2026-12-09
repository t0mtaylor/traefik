// primed_ppmd_text.hpp — BOOM wire flag (0x02, 0x28): PRIMED PPMd TEXT (web HTML/CSS/JS).
//
// Spec: docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md. JS reference: src/primed-ppmd-text.ts
// (byte-identical encoder; this header is the native decoder + encoder used by libboom_lz).
//
// Frame (all varints unsigned LEB128):
//   "BOOM" 02 28 | u8 layout(=1) | u8 transforms | varint origLen | u32le crc32(original)
//   [HTML_SPLIT: varint nseg, nseg x (varint gap, varint (len<<1 | type))]
//   stream x (HTML_SPLIT ? 3 : 1)           -- order: script, style, markup
//   stream := (L derived: origLen, or the segment-table total of that component; L==0 => no bytes)
//             [layout 2 only: u8 coder]  0 = PPMd (the layout-1 record below), 1 = CM v1, 2 = primed CM v1,
//                                        3 = CM-HX v1, 4 = primed CM-HX v1 (docs/plans/ppt28-wire-registry.json)
//             coder 0: varint dictId | (dictId==0 ? u8 order, u8 memLog2)
//             coder 1: u8 hashBits (10..cmHashCap(literal length); see primed_ppmd_text_cm.hpp)
//             coder 2: varint dictId (>= 1, a CM registry entry: hashBits fixed by the entry)
//             coder 3: u8 hashBits (10..hxHashCap(literal length), at most 19)
//             coder 4: varint dictId (>= 1, a CM registry entry with hashBits <= 19; same entries as coder 2)
//             [TOKPACK: varint nruns, nruns x (varint gap, u8 alpha, varint runLen), side bits]
//             [LRD:     varint ncopy, ncopy x (varint litGap, varint dist, varint len)]
//             varint payloadLen | payload  (PPMd var.H stream, or the CM v1 arithmetic-coded stream)
//
// Layout 1 = every record is PPMd (no coder byte). Layout 2 = every record carries a coder byte.
// The encoder writes layout 1 whenever no stream chose CM, so layout-1 frames stay byte-identical.
// An unknown coder id => -2 (refused by name, never guessed at).
//
// Transform bits: 0x01 LRD long-range dedupe, 0x02 HTML component split, 0x04 TOKPACK
// (hex/base64 runs bit-packed out of band). Any other bit set => -2 (refused, not misread).
//
// DECOMPRESSION-AMPLIFICATION: W = min(256 MiB, 1024 * frameBytes). origLen <= W is charged
// BEFORE any allocation; every derived length (segment totals, run totals, copy totals,
// literal count) is checked incrementally against the stream length L, and L against
// origLen, so NO allocation and NO loop can exceed origLen <= W. Back-references are bounded
// by the bytes already produced. Cold PPMd arenas are bounded by arenaCapFor(L, order).
#ifndef BOOM_PRIMED_PPMD_TEXT_HPP
#define BOOM_PRIMED_PPMD_TEXT_HPP

#include <cstddef>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <atomic>
#include <cstring>
#include <memory>
#include <chrono>
#include <condition_variable>
#include <mutex>
#include <thread>
#include <string>
#include <utility>
#include <algorithm>
#include <vector>

extern "C" {
#include "ppmd7/boom_ppmd7.h"
#include "ppmd7-dict/boom_ppmd7_snapshot.h"
}
#include "primed_ppmd_text_cm.hpp"
#include "primed_budget_table.h"  // GENERATED (scripts/generate-ppt28-registry.mjs): the fleet default + planned charges

namespace boom { namespace ppt {

constexpr uint8_t FLAG = 0x28;
constexpr uint8_t LAYOUT = 0x01;      // every stream record is PPMd
constexpr uint8_t LAYOUT_CODER = 0x02; // every stream record starts with a coder byte
// Compact single stream (small payloads): "BOOM" 02 28 03 | varint origLen | u32 crc | u8 sel | payload.
// No transforms byte (transforms = 0), no record header, payload runs to the end of the frame.
// sel = coder << 4 | dictId: coder 1 (cold CM, dictId 0, hashBits = cmHashCap(origLen)), coder 0
// (primed PPMd, dictId 1..15) or coder 2 (primed CM, dictId 1..15); coder 3 (cold CM-HX, dictId 0,
// hashBits = hxHashCap(origLen)) or coder 4 (primed CM-HX, dictId 1..15). Cold PPMd has no compact form.
constexpr uint8_t LAYOUT_COMPACT = 0x03;
// Interactive-mode ceiling for CM coders (bytes of the WHOLE input; a SPLIT frame decodes its records
// serially). From M1: CM decode ~ setup + L / 2 MB/s (cold 4.5 KB 2.0 ms, primed 2.3 KB 0.94 ms), which
// reaches the 5 ms floor near 8.6 KB.
constexpr size_t INTERACTIVE_CM_MAX = 8192;
constexpr uint8_t CODER_PPMD = 0, CODER_CM = cm::CODER_ID, CODER_CM_PRIMED = cm::CODER_ID_PRIMED;
constexpr uint8_t CODER_HX = cm::HX_CODER_ID, CODER_HX_PRIMED = cm::HX_CODER_ID_PRIMED;
// Coder-kind predicates (one place, so decode, dictIds and the encoder can never disagree).
inline bool knownCoder(uint8_t k) { return k <= CODER_HX_PRIMED; }  // 0..4; >= 5 is unallocated: -2 by name
inline bool coldCmKind(uint8_t k) { return k == CODER_CM || k == CODER_HX; }
inline bool primedCmKind(uint8_t k) { return k == CODER_CM_PRIMED || k == CODER_HX_PRIMED; }
inline bool cmKind(uint8_t k) { return coldCmKind(k) || primedCmKind(k); }
// The record's hashBits for a cold CM kind over L literal bytes (decoder bound; the encoder uses exactly this).
inline unsigned coldCap(uint8_t k, size_t L) { return k == CODER_HX ? cm::hxHashCap(L) : cm::cmHashCap(L); }
constexpr uint8_t T_LRD = 0x01, T_SPLIT = 0x02, T_TOKPACK = 0x04, T_KNOWN = 0x07;
constexpr size_t HARD_CAP = static_cast<size_t>(256) * 1024 * 1024;
constexpr size_t AMP_K = 1024;
constexpr size_t LRD_MIN = 32;      // smallest legal copy
constexpr size_t TOK_MIN = 16;      // smallest legal packed run
constexpr unsigned MAX_MEM_LOG2 = 8; // cold arena <= 1 MiB << 8 = 256 MiB

enum : int { OK = 0, ERR = -1, NOT_THIS = -2, BOMB = -3, NO_DICT = -4 };

inline size_t budgetFor(size_t frameBytes) {
  return frameBytes > HARD_CAP / AMP_K ? HARD_CAP : frameBytes * AMP_K;
}
// Cold-stream arena ceiling: tied to the stream length, never to an attacker byte.
inline size_t arenaCapFor(size_t L, unsigned order) {
  const size_t want = (static_cast<size_t>(1) << 20) + L * static_cast<size_t>(order) * 32;
  size_t cap = static_cast<size_t>(1) << 20;
  while (cap < want && cap < HARD_CAP) cap <<= 1;
  return cap;
}
// Cold arenas are ALSO tied to the bytes that actually arrived: L is declared, so a tiny frame
// could otherwise declare a large L at order 64 and earn a 256 MiB arena. K = 65536 was set from
// the corpus: the largest legitimate arena/frame ratio among the 251 cold-PPMd winners was 28,111
// (K = 4096 would refuse 143 of them). Total decoder allocation is then <= (1024 + 65536) x frame.
constexpr size_t ARENA_K = 65536;
inline size_t arenaMaxFor(size_t frameBytes) {
  const size_t floor = static_cast<size_t>(1) << 20;
  if (frameBytes > HARD_CAP / ARENA_K) return HARD_CAP;
  const size_t v = frameBytes * ARENA_K;
  return v < floor ? floor : v;
}
// PRIMED-RESTORE work: every primed record (PPMd dictId >= 1, or primed CM) restores a
// registry snapshot (~50-120 MB of memcpy). Memory is registry-fixed, CPU is not, so each primed
// record is charged its dictionary's blob size, BEFORE the restore, against
// max(PRIMED_FLOOR, PRIMED_K x frame bytes). A frame carries at most 3 records (SPLIT), so this caps
// a tiny frame at one 4 MiB-dict restore. K = 4096 from the corpus: the worst legitimate frame
// needs 860 (distinct dicts) / 2048 (upper bound, 3 restores of its largest dict).
// A primed record must also carry >= PRIMED_MIN_PAYLOAD payload bytes (no near-free restores).
constexpr size_t PRIMED_FLOOR = static_cast<size_t>(4) << 20;  // also the largest registrable blob
constexpr size_t PRIMED_K = 4096;
constexpr size_t PRIMED_MIN_PAYLOAD = 8;
inline size_t primedBudgetFor(size_t frameBytes) {
  const size_t v = frameBytes > HARD_CAP / PRIMED_K ? HARD_CAP : frameBytes * PRIMED_K;
  return v < PRIMED_FLOOR ? PRIMED_FLOOR : v;
}
inline unsigned memLog2For(size_t L, unsigned order) {
  const size_t cap = arenaCapFor(L, order);
  unsigned k = 0;
  while ((static_cast<size_t>(1) << (20 + k)) < cap) ++k;
  return k;
}

// ---- primitives ------------------------------------------------------------
struct Crc32Table {
  uint32_t t[256];
  Crc32Table() { for (uint32_t i = 0; i < 256; i++) { uint32_t c = i; for (int k = 0; k < 8; k++) c = (c & 1) ? 0xEDB88320u ^ (c >> 1) : c >> 1; t[i] = c; } }
};
inline uint32_t crc32(const uint8_t* d, size_t n) {
  static const Crc32Table tab;  // thread-safe static init (C++11)
  const uint32_t* T = tab.t;
  uint32_t c = 0xFFFFFFFFu;
  for (size_t i = 0; i < n; i++) c = T[(c ^ d[i]) & 0xFF] ^ (c >> 8);
  return c ^ 0xFFFFFFFFu;
}
inline size_t varLen(uint64_t v) { size_t k = 1; while (v >= 0x80) { v >>= 7; k++; } return k; }
inline void putVar(std::vector<uint8_t>& o, uint64_t v) {
  while (v >= 0x80) { o.push_back(static_cast<uint8_t>(v | 0x80)); v >>= 7; }
  o.push_back(static_cast<uint8_t>(v));
}
struct Reader {
  const uint8_t* p; size_t n, i = 0; bool bad = false;
  Reader(const uint8_t* d, size_t len) : p(d), n(len) {}
  uint64_t var() {
    uint64_t v = 0; int sh = 0;
    for (;;) {
      if (i >= n || sh > 63) { bad = true; return 0; }
      const uint8_t b = p[i++];
      v |= static_cast<uint64_t>(b & 0x7F) << sh;
      if (!(b & 0x80)) return v;
      sh += 7;
    }
  }
  uint8_t u8() { if (i >= n) { bad = true; return 0; } return p[i++]; }
  uint32_t u32() { uint32_t v = 0; for (int k = 0; k < 4; k++) v |= static_cast<uint32_t>(u8()) << (8 * k); return v; }
};

// ---- TOKPACK alphabets (power-of-two => exact bit packing) ---------------------
inline int alphaBits(unsigned a) { return a < 2 ? 4 : 6; }
inline int alphaIndex(unsigned a, uint8_t c) {
  switch (a) {
    case 0: if (c >= '0' && c <= '9') return c - '0'; if (c >= 'a' && c <= 'f') return c - 'a' + 10; return -1;
    case 1: if (c >= '0' && c <= '9') return c - '0'; if (c >= 'A' && c <= 'F') return c - 'A' + 10; return -1;
    case 2: case 3:
      if (c >= 'A' && c <= 'Z') return c - 'A';
      if (c >= 'a' && c <= 'z') return c - 'a' + 26;
      if (c >= '0' && c <= '9') return c - '0' + 52;
      if (a == 2) { if (c == '+') return 62; if (c == '/') return 63; }
      else { if (c == '-') return 62; if (c == '_') return 63; }
      return -1;
  }
  return -1;
}
inline uint8_t alphaChar(unsigned a, unsigned v) {
  static const char* A[4] = {"0123456789abcdef", "0123456789ABCDEF",
                             "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
                             "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"};
  return static_cast<uint8_t>(A[a][v]);
}

// ---- RESIDENT charge of a PPMd arena (lead decision 2026-11-21, option c) -----------------------
// A PPMd arena is malloc'd at memMiB MiB but only the restored snapshot's regions and the contexts a
// stream adds are ever touched, so it is charged min(arena, resident_base + growth_per_byte x stream
// length) from the GENERATED BOOM_PRIMED_ARENA_RESIDENT[] (resident_base = the largest residentBytes
// restored into that arena size; growth_per_byte = 12 x the max order, an upper bound). Measured on
// the macbook (Go agent): each extra thread decoding PPMd id 1 adds ~108 MB of RSS against a 256 MiB
// virtual arena. An arena size the table does not list is charged in full.
#ifdef BOOM_PPT_TEST_GROWTH_HOOK
// TEST ONLY (test_ppt_budget.cpp): override growth_per_byte (-1 = the generated table). No real stream has been
// seen to exceed 12 x order (m1-run #101: a hostile stream grew ~22 B/byte against 384), so enforcement can only
// be made load-bearing in a test by shrinking the up-front estimate.
inline long long& testGrowthPerByte() { static long long g = -1; return g; }
#endif
inline size_t arenaResident(unsigned memMiB, size_t streamLen) {
  const size_t arena = static_cast<size_t>(memMiB) << 20;
#ifdef BOOM_PPT_TEST_VIRTUAL_ARENA  // TEST ONLY: the MUTANT that charges the virtual size (test_ppt_budget.cpp)
  (void)streamLen;
  return arena;
#else
  for (const auto& r : BOOM_PRIMED_ARENA_RESIDENT)
    if (r.mem_mib == memMiB) {
      size_t g = static_cast<size_t>(r.growth_per_byte);
#ifdef BOOM_PPT_TEST_GROWTH_HOOK
      if (testGrowthPerByte() >= 0) g = static_cast<size_t>(testGrowthPerByte());
#endif
      const size_t base = static_cast<size_t>(r.resident_base);
      if (streamLen && g && streamLen > (arena - (base < arena ? base : arena)) / g) return arena;
      const size_t v = base + g * streamLen;
      return v < arena ? v : arena;
    }
  return arena;
#endif
}

// The soft-mode encoder rebuild CEILING defaults (lead decision (a), 2026-11-24): a COARSE cap, 2.0 cores of rebuild with
// a 30 s burst, about 2.2x the WORST real demand measured (m1-run #617: one process encoding the whole shuffled census at
// the 1,088 MiB client default rebuilt 800,679 ms in 871 s = 0.92 core). Real traffic never reaches it (0 files larger);
// hostile content-type alternation on more threads is capped. At a server's PLANNER cap the all-types working set
// (~1,486 MiB) stays resident and real rebuild demand is near zero (E4c: 3 rebuilds in 20 alternating requests).
// The input-tied encoder credit (~40 ms per input KB, #617) replaces this coarse cap next (design note).
#ifndef BOOM_PRIMED_ENC_CEIL_RATE_DEFAULT
#define BOOM_PRIMED_ENC_CEIL_RATE_DEFAULT 2.0      // rebuild-ms per wall ms (2.0 = two cores)
#endif
#ifndef BOOM_PRIMED_ENC_CEIL_BURST_MS_DEFAULT
#define BOOM_PRIMED_ENC_CEIL_BURST_MS_DEFAULT 30000.0
#endif
// ---- dictionary registry + snapshot cache (process-wide) -----------------------
struct DictEntry {
  uint32_t id = 0; unsigned order = 0; unsigned memMiB = 0; unsigned typeMask = 0;
  size_t minLen = 0;        // ENCODER hint (never wire): compete only for streams >= minLen bytes (decode-speed rule)
  size_t residentHint = 0;  // registry "residentBytes" (measured snapshot size; 0 = unknown): the PPMd planned charge
  uint8_t coder = 0;        // 0 = PPMd entry (order, memMiB); 2 = primed-CM entry (hashBits)
  unsigned hashBits = 0;
  std::vector<uint8_t> bytes;
  // The snapshots are REFCOUNTED (2026-11-23, census m1-run #306 / #392): the entry holds one reference and every
  // user PINS one for as long as it reads the snapshot (a stream in flight: PinScope; a thread's CM workspace:
  // ThreadCharge::Ws::pin). Under memory pressure an IDLE snapshot (use_count 1: only the entry holds it) is
  // EVICTED, least recently used first (Registry::evictIdle), and rebuilt on next use. Each kind k (KIND_PPMD,
  // KIND_CM, KIND_HX) is built under km[k]; charged[k] is what its build left charged (refunded on eviction);
  // ever[k] records that it was built once, so the next build is a REbuild (fleet rebuild credit, decoder only).
  std::shared_ptr<boom_ppmd7_snap> snap;
  std::shared_ptr<cm::Model> cmSnap;  // primed CM v1 model; COPIED per stream (never mutated after build)
  // The SAME blob primed as CM-HX (coder 4): a separate snapshot (9 context tables), built only
  // when a coder-4 record or an hx encoder first needs it; never for an entry with hashBits > 19.
  std::shared_ptr<cm::ModelHx> hxSnap;
  std::mutex km[3];
  bool ever[3] = {false, false, false};
  size_t charged[3] = {0, 0, 0};
  std::atomic<double> buildMs[3] = {{0}, {0}, {0}};  // last measured build time per kind (the rebuild bucket's estimate)
  std::atomic<uint64_t> used[3] = {{0}, {0}, {0}};
  // PUBLISHED views of the three snapshots, for readers that must NOT build one (prefaultSnapshots).
  // The owning fields above are written inside call_once; a thread that did not pass through that
  // call_once has no happens-before with the write, so reading them directly is a data race (found by
  // review 2026-11-21: prefaultSnapshots read snap / cmSnap / hxSnap while another thread built them;
  // snap and cmSnap were racy BEFORE CM-HX existed). Each is stored with release only after the snapshot
  // is fully built (prime + share), and read with acquire. Ownership stays with the fields above.
  std::atomic<const boom_ppmd7_snap*> snapPub{nullptr};
  std::atomic<const cm::Model*> cmPub{nullptr};
  std::atomic<const cm::ModelHx*> hxPub{nullptr};
};
enum : int { KIND_PPMD = 0, KIND_CM = 1, KIND_HX = 2 };
// ---- PINS: a snapshot in use cannot be evicted ---------------------------------------------------
// While a PinScope is open on this thread, every snapshot the accessors return is pinned (one shared_ptr copy
// held here) until that scope closes. Scopes open per stream / per candidate, so an encoder that has finished
// scoring a candidate no longer pins its snapshot, and a split frame pins one record's model at a time. Outside
// any scope (tests, prime()) a returned pointer is not pinned and must not be held across another primed call.
inline std::vector<std::shared_ptr<const void>>& threadPins() { thread_local std::vector<std::shared_ptr<const void>> v; return v; }
inline int& pinDepth() { thread_local int d = 0; return d; }
// The OUTERMOST PinScope also marks the thread BUSY (inside a primed stream): only a thread that is NOT busy may
// have its idle per-thread charges reclaimed by another thread (reclaimIdleThreads, 2026-11-23).
inline void threadBusyEnter();
inline void threadBusyLeave();
struct PinScope {
  size_t mark;
  PinScope() : mark(threadPins().size()) { if (pinDepth()++ == 0) threadBusyEnter(); }
  ~PinScope() { threadPins().resize(mark); if (--pinDepth() == 0) threadBusyLeave(); }
  PinScope(const PinScope&) = delete;
  PinScope& operator=(const PinScope&) = delete;
};
inline void pinSnapshot(std::shared_ptr<const void> p) { if (pinDepth() > 0 && p) threadPins().push_back(std::move(p)); }
inline std::shared_ptr<const void> pinFor(const void* raw) {
  for (const auto& p : threadPins()) if (p.get() == raw) return p;
  return nullptr;
}
// Idle-snapshot eviction and the boundary release of a thread's own charges (2026-11-23) are always on in a
// shipped build. TEST ONLY: test_ppt_budget's earlier blocks measure the bare cap (refusals by name, the
// max-models cap, a third arena beside a held one) and switch it off at run time; the MUTANT
// BOOM_PPT_TEST_NO_EVICT compiles it out (the pre-2026-11-23 behaviour) and the eviction tests must fail.
#ifdef BOOM_PPT_TEST_GROWTH_HOOK
inline bool& testEvictOff() { static bool v = false; return v; }
#endif
inline bool evictOn() {
#if defined(BOOM_PPT_TEST_NO_EVICT)
  return false;
#elif defined(BOOM_PPT_TEST_GROWTH_HOOK)
  return !testEvictOff();
#else
  return true;
#endif
}
// TEST ONLY: the MUTANT BOOM_PPT_TEST_NO_SELF_RELEASE keeps idle-snapshot eviction but drops step 3, the
// stream-boundary release of the thread's OWN idle charges (E4: a long-lived server worker must still skip nothing).
inline bool selfReleaseOn() {
#ifdef BOOM_PPT_TEST_NO_SELF_RELEASE
  return false;
#else
  return evictOn();
#endif
}
// ENCODER scope: the encoder's own rebuilds are free (its input is the caller's content, and its candidate set
// is bounded); only a DECODER rebuild (a frame can name any registered id) spends the fleet rebuild credit.
inline int& encoderDepth() { thread_local int d = 0; return d; }
struct EncoderScope { EncoderScope() { ++encoderDepth(); } ~EncoderScope() { --encoderDepth(); } };
// INTERACTIVE (request-path) encode on this thread: its snapshot REbuilds are rate-limited (Registry rebuild bucket).
inline int& interactiveEncodeDepth() { thread_local int d = 0; return d; }
struct InteractiveEncodeScope {
  bool on; explicit InteractiveEncodeScope(bool o) : on(o) { if (on) ++interactiveEncodeDepth(); }
  ~InteractiveEncodeScope() { if (on) --interactiveEncodeDepth(); }
};
inline size_t releaseThread();  // below: frees this thread's arena + CM workspaces (a stream boundary only)
inline size_t reclaimIdleThreads(size_t need);  // below: frees OTHER, idle threads' arenas + CM workspaces
// TEST ONLY: BOOM_PPT_TEST_NO_THREAD_RECLAIM (mutant 16) keeps the per-thread charges of idle threads stranded.
inline bool threadReclaimOn() {
#ifdef BOOM_PPT_TEST_NO_THREAD_RECLAIM
  return false;
#else
  return evictOn();
#endif
}
#ifdef BOOM_PPT_TEST_THROW_HOOKS  // TEST ONLY (test_ppt_budget.cpp --throw): make the next N CM v1 snapshot builds throw
inline int& testThrowCmBuild() { static int n = 0; return n; }
#endif
class Registry {
 public:
  static Registry& get() { static Registry r; return r; }
  // 0 ok; -1 bad params or a CONFLICTING re-registration (same id, different bytes/params).
  // minLen is an encoder-only hint (registry "minLen"): the entry competes only for streams of at
  // least that many bytes, so a small input never pays a large snapshot restore (decode-speed rule).
  int add(uint32_t id, const uint8_t* d, size_t n, unsigned order, unsigned memMiB, unsigned typeMask, size_t minLen = 0,
          size_t residentHint = 0) {
    if (id == 0 || !d || n == 0 || n > PRIMED_FLOOR || order < 2 || order > 64 || memMiB == 0 || memMiB > 256) return ERR;
    std::lock_guard<std::mutex> g(mu_);
    for (auto& e : v_) if (e->id == id) {
      // minLen is part of the identity: re-registering with a different hint must not be silently
      // ignored (an FFI caller of the pre-12200 entry point registers minLen 0).
      return (e->order == order && e->memMiB == memMiB && e->minLen == minLen && e->bytes.size() == n &&
              !std::memcmp(e->bytes.data(), d, n)) ? OK : ERR;
    }
    auto e = std::make_unique<DictEntry>();
    e->id = id; e->order = order; e->memMiB = memMiB; e->typeMask = typeMask; e->minLen = minLen; e->bytes.assign(d, d + n);
    e->residentHint = residentHint;
    v_.push_back(std::move(e));
    return OK;
  }
  // A primed-CM entry (record coder 2). Same id space and conflict rule as PPMd entries.
  int addCm(uint32_t id, const uint8_t* d, size_t n, unsigned hashBits, unsigned typeMask) {
    if (id == 0 || !d || n == 0 || n > PRIMED_FLOOR || hashBits < cm::MIN_HASH_BITS || hashBits > cm::MAX_HASH_BITS) return ERR;
    std::lock_guard<std::mutex> g(mu_);
    for (auto& e : v_) if (e->id == id) {
      return (e->coder == CODER_CM_PRIMED && e->hashBits == hashBits && e->bytes.size() == n && !std::memcmp(e->bytes.data(), d, n)) ? OK : ERR;
    }
    auto e = std::make_unique<DictEntry>();
    e->id = id; e->coder = CODER_CM_PRIMED; e->hashBits = hashBits; e->typeMask = typeMask; e->bytes.assign(d, d + n);
    v_.push_back(std::move(e));
    return OK;
  }
  // The registry's measured "residentBytes" for a PPMd entry: its planned charge (see the memory cap).
  // -1 for an unknown / CM entry or one already built.
  int setResidentHint(uint32_t id, size_t bytes) {
    std::lock_guard<std::mutex> g(mu_);
    for (auto& e : v_) if (e->id == id) {
      if (e->coder != CODER_PPMD || e->snapPub.load()) return ERR;
      e->residentHint = bytes;
      return OK;
    }
    return ERR;
  }
  DictEntry* find(uint32_t id) {
    std::lock_guard<std::mutex> g(mu_);
    for (auto& e : v_) if (e->id == id) return e.get();
    return nullptr;
  }
  std::vector<DictEntry*> forType(unsigned typeBit, uint8_t coder = CODER_PPMD) {
    std::lock_guard<std::mutex> g(mu_);
    std::vector<DictEntry*> r;
    for (auto& e : v_) if ((e->typeMask & typeBit) && e->coder == coder) r.push_back(e.get());
    return r;
  }
  // Build every registered snapshot whose type mask intersects `typeMask` NOW, instead of on
  // first use. A server calls this in its MASTER process before fork: snapshots are immutable
  // after build (PPMd restore is a memcpy FROM the snapshot into the per-thread arena; primed CM
  // streams run on a per-thread WORKSPACE copy, made once per (thread, snapshot) and rolled back
  // by the undo journal, see cm::workspaceFor), so copy-on-write shares their pages with every
  // worker instead of each worker priming its own copy (measured 2026-11-16: one process reaches
  // ~1.8 GiB with css + js + html primed).
  // CM-HX snapshots (coder 4) are NOT built here: the encoder knob is off by default, so a server
  // would hold a second ~165 MiB model per CM entry for nothing. A decoder builds one lazily on the
  // first coder-4 record (Registry::hxSnapOf); prefaultSnapshots() then covers it.
  // Returns the number of entries whose snapshot is built after the call.
  // Which record coders the ENCODER may use, process-wide (boom_primed_text_set_coders): bit (1 << coder id),
  // 0 PPMd (always on), 1 cold CM v1, 2 primed CM v1, 3 cold CM-HX, 4 primed CM-HX. Default 0b00111 (PPMd +
  // CM v1, HX off), the coders boom_primed_text_encode_ex always used. prime() / warmThread() build CM
  // snapshots only when bit 2 is set, so a PPMd-only process (mask 1) never builds or charges a CM model.
  // Decode is NOT affected: a CM frame from elsewhere still decodes (under the memory cap).
  static constexpr unsigned CODERS_DEFAULT = 0x07u;
  unsigned coders() const { return coders_.load(); }
  unsigned setCoders(unsigned mask) { return coders_.exchange((mask | 1u) & 0x1Fu); }
  int prime(unsigned typeMask) {
    std::vector<DictEntry*> todo;
    {
      std::lock_guard<std::mutex> g(mu_);
      for (auto& e : v_) if (e->typeMask & typeMask) todo.push_back(e.get());
    }
    int n = 0;
    for (DictEntry* e : todo) {
#ifndef BOOM_PPT_TEST_PRIME_IGNORES_CODERS  // TEST ONLY: the MUTANT that primes CM regardless of the coder mask
      if (e->coder == CODER_CM_PRIMED && !((coders() >> CODER_CM_PRIMED) & 1u)) continue;  // CM primed off: never built
#endif
      if (e->coder == CODER_CM_PRIMED) { if (cmSnapOf(e)) n++; }
      else if (snapOf(e)) n++;
    }
    return n;
  }
  // ---- primed-model MEMORY BUDGET (process-wide; every snapshot kind: PPMd, CM v1, CM-HX) ----------
  // A snapshot is built lazily by the first frame that names its entry, so in an FFI CLIENT a few tiny
  // hostile frames could otherwise make the process build every registered snapshot (~117 MiB per CM
  // v1 entry, ~165 MiB per CM-HX one, plus the PPMd arenas). Each build is CHARGED BEFORE it starts:
  // a CM model by its exact planned size (cm::ModelT::plannedBytes), a PPMd snapshot by its registry
  // "residentBytes" (setResidentHint; else its whole arena) + blob, plus ONE working arena per process,
  // trued to ppmd7_snap_used_bytes() once built. A build that would pass the cap is not started: the decoder refuses the record by name with -3 (a declared LIMIT, like every bound here; never -2,
  // which means "not this format" and sends dispatchers to another decoder; never an OOM),
  // and the encoder skips that candidate - but only after idle snapshots were EVICTED (evictIdle, 2026-11-23) and,
  // at a stream boundary, this thread's own idle charges released (reserveAtBoundary). An evicted snapshot's
  // charge is refunded; it is rebuilt on next use.
  // Cap: the shared contract with Rust/WASM (spec owner, 2026-11-21). Precedence setter > env > default:
  // setMemoryCap() / boom_primed_text_set_memory_cap(), else $BOOM_PRIMED_MODEL_BUDGET_MIB (read once, at
  // first use), else PRIMED_MODEL_BUDGET_DEFAULT. setMaxModels() / boom_primed_text_set_max_models() also
  // caps the NUMBER of resident primed models (0 = no count cap). Idle snapshots are evicted LRU-first to make
  // room; only what is IN USE (pinned) is never evicted, so past the cap with everything pinned the record is
  // refused. ENCODER OUTPUT CAN THEREFORE DEPEND ON MEMORY PRESSURE (a candidate whose model cannot be made
  // resident even after eviction is skipped and counted); every frame is still decodable. A server that primes in its
  // master sets its config-sized cap BEFORE priming. Per-thread working memory IS charged too (see the
  // CHARGE FORMULA at snapOf): PPMd arenas at their resident estimate, enforced per symbol; CM workspaces in full.
  // SCOPE: only PRIMED 0x28 models are charged - registry snapshots and the working memory restored from them.
  // NOT charged: cold 0x28 PPMd records (dictId 0; bounded per frame by arenaCapFor / arenaMaxFor) and PPMd Text
  // 0x1B encode / decode / verify (boom_ppmd_text_*: its own cold arena, bounded by its own DoS cap).
  // 0x27 / 0x29 ARE charged (ffi 13900, ppmd_dict_snapshot_cache.hpp): their snapshots (primed and cold) and the
  // thread arena they restore into (this ThreadCharge, enforced per symbol), in addition to their LRU cap.
  // Default = the GENERATED worst legitimate frame in one fresh thread (distinct snapshots + a CM workspace
  // per CM record + the thread arena + one build transient), rounded up to 64 MiB: BOOM_PRIMED_MODEL_BUDGET_DEFAULT
  // in primed_budget_table.h (1088 MiB today). PROVISIONAL (lead, 2026-11-21). Never hand-set here.
  static constexpr size_t PRIMED_MODEL_BUDGET_DEFAULT = static_cast<size_t>(BOOM_PRIMED_MODEL_BUDGET_DEFAULT);
  size_t memoryCap() const { return cap_.load(); }
  size_t resident() const { return used_.load(); }
  unsigned residentModels() const { return models_.load(); }
  size_t setMemoryCap(size_t bytes) { return cap_.exchange(bytes); }
  unsigned setMaxModels(unsigned n) { return maxModels_.exchange(n); }
  // RECLAIM (ffi 13900): a refused reservation first asks the registered reclaimer (the 0x27 / 0x29 snapshot
  // cache, ppmd_dict_snapshot_cache.hpp) to free >= the shortfall of IDLE charge, then retries ONCE. The
  // reclaimer only refunds (never reserves) and takes only its own mutex; no cache path holds that mutex while
  // calling here, so the lock order Registry -> cache cannot invert. 0x28 snapshots are evicted after it (evictIdle).
  using Reclaimer = size_t (*)(size_t need);
  void setReclaimer(Reclaimer r) { reclaim_.store(r); }
  bool reserve(size_t b) {
    if (reserveOnce(b)) return true;
    Reclaimer r = reclaim_.load();
    if (r && r(shortfall(b)) > 0 && reserveOnce(b)) return true;
    if (evictIdle(shortfall(b)) > 0 && reserveOnce(b)) return true;  // then idle 0x28 snapshots (evictIdle)
    // then the idle per-thread charges of OTHER threads (a thread pool's idle workers, Go's cgo threads), which
    // also unpins their workspaces' snapshots: evict those too
    if (reclaimIdleThreads(shortfall(b)) == 0) return false;
    return reserveOnce(b) || (evictIdle(shortfall(b)) > 0 && reserveOnce(b));
  }
  // At a STREAM BOUNDARY (nothing of this thread is in flight: a snapshot build, a workspace or the thread arena
  // about to be made for the next stream / candidate), a refused charge also releases THIS thread's own charges
  // (releaseThread: its arena and CM workspaces, freed and refunded; their snapshots become idle) and retries.
  // An encoder that scored earlier candidates, or a decoder past earlier records, thus never skips / refuses for
  // memory its own finished work still held. Never called mid-stream (the arena growth hook uses reserveBytes).
  bool reserveAtBoundary(size_t b, bool model) {
    if (model ? reserve(b) : reserveBytes(b)) return true;
    if (!selfReleaseOn()) return false;
    releaseThread();
    if (model ? reserve(b) : reserveBytes(b)) return true;
    return admitWait(b, model, [&] { return model ? reserve(b) : reserveBytes(b); });
  }
  // DECODER ADMISSION WAIT (2026-11-23; Go unit row: 16 concurrent decodes of a VALID frame were refused -3).
  // A decoder whose working memory does not fit beside the streams IN FLIGHT in other threads waits for them
  // (they finish, become idle, and their charges are reclaimed) instead of refusing a valid frame, up to
  // admitWaitMs (BOOM_PRIMED_ADMIT_WAIT_MS; DEFAULT 0 = refuse at once: a thread-pool client opts in with
  // boom_primed_text_set_admit_wait_ms, e.g. 5000). A waiting decoder holds no
  // charge of its own (released above), so waiters can never wait on each other. ENCODERS never wait: a skipped
  // candidate is always safe. Past the deadline the refusal is -3 by name, as before.
  // DoS bounds (security review 2026-11-23: a wait must never turn a bomb refusal into a held thread):
  //   - a charge that can NEVER fit (b > the whole cap), or a model past a reached max-models cap, is refused AT
  //     ONCE (eviction and reclaim already ran; waiting cannot change either);
  //   - at most admitMaxWaiters() decoders wait at once (BOOM_PRIMED_ADMIT_MAX_WAITERS, default 2 x hardware
  //     threads); one more is refused AT ONCE;
  //   - a waiter holds no charge of its own (self-released above) and only the ONE snapshot pin of the record it
  //     is admitting (that snapshot is needed; earlier records' pins closed with their streams).
  // The library default is 0 (opt-in): a host that forgets to configure it never blocks. Cross-thread reclaim is
  // always on, so concurrent decodes still succeed whenever idle threads hold the room.
  template <class F> bool admitWait(size_t b, bool model, F tryAgain) {
#ifdef BOOM_PPT_TEST_NO_ADMIT_WAIT  // TEST ONLY: the MUTANT that refuses at once (mutant 17)
    (void)b; (void)model; (void)tryAgain; return false;
#else
    if (encoderDepth() > 0 || !evictOn()) return false;
    const unsigned ms = admitWaitMs();
    if (ms == 0) return false;
#ifndef BOOM_PPT_TEST_WAIT_NEVER_FITS  // TEST ONLY: the MUTANT that waits even for what can never fit (mutant 19)
    // never fits: beside the snapshot(s) THIS decode itself pins (it needs them resident), b exceeds the whole cap
    { const size_t own = pinnedChargeOfThisThread(); if (b > memoryCap() || own > memoryCap() - b) return false; }
    if (model) { const unsigned mm = maxModels_.load(); if (mm && models_.load() >= mm) return false; }
#endif
    struct Slot {
      std::atomic<unsigned>& n; bool ok;
      Slot(std::atomic<unsigned>& c, unsigned max) : n(c), ok(c.fetch_add(1) < max) {}
      ~Slot() { n.fetch_sub(1); }
    };
#ifndef BOOM_PPT_TEST_NO_WAITER_CAP  // TEST ONLY: the MUTANT with unlimited waiters (mutant 20)
    Slot slot(waiting_, admitMaxWaiters());
#else
    Slot slot(waiting_, ~0u);
#endif
    if (!slot.ok) { admitRefusedFull_++; return false; }
    const auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(ms);
    admitWaits_++;
    // Woken by notifyAdmit (every stream exit, release_thread, thread exit): a GENERATION count under admitMu_, so a
    // wake-up between a failed retry and the wait cannot be lost. The 1 s cap is only a safety net.
    std::unique_lock<std::mutex> l(admitMu_);
    uint64_t gen = admitGen_;
    for (;;) {
      l.unlock();
      const bool ok = tryAgain();
      l.lock();
      if (ok) return true;
      const auto now = std::chrono::steady_clock::now();
      if (now >= deadline) break;
      const auto until = (deadline - now > std::chrono::seconds(1)) ? now + std::chrono::seconds(1) : deadline;
      admitCv_.wait_until(l, until, [&] { return admitGen_ != gen; });
      gen = admitGen_;
    }
    admitTimeouts_++;
    return false;
#endif
  }
  unsigned admitWaitMs() const {
    const int v = admitMs_.load();
    if (v >= 0) return static_cast<unsigned>(v);
    const char* e = std::getenv("BOOM_PRIMED_ADMIT_WAIT_MS");
#ifndef BOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS
#define BOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS 0  // FAIL FAST by default (security review 2026-11-23: no fail-open); clients opt in
#endif
    return e && *e ? static_cast<unsigned>(std::strtoul(e, nullptr, 10)) : static_cast<unsigned>(BOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS);
  }
  void setAdmitWaitMs(int ms) { admitMs_.store(ms); }  // -1 = the env / default
  void notifyAdmit() {
#ifndef BOOM_PPT_TEST_NO_ADMIT_NOTIFY  // TEST ONLY: the MUTANT that never wakes a waiter (it sleeps to its poll / deadline)
    { std::lock_guard<std::mutex> g(admitMu_); ++admitGen_; }
    admitCv_.notify_all();
#endif
  }
  uint64_t admitWaits() const { return admitWaits_.load(); }
  uint64_t admitTimeouts() const { return admitTimeouts_.load(); }
  uint64_t admitRefusedFull() const { return admitRefusedFull_.load(); }
  unsigned admitMaxWaiters() const {
    const int v = admitMaxW_.load();
    if (v >= 0) return static_cast<unsigned>(v);
    const char* e = std::getenv("BOOM_PRIMED_ADMIT_MAX_WAITERS");
    if (e && *e) return static_cast<unsigned>(std::strtoul(e, nullptr, 10));
    const unsigned hw = std::thread::hardware_concurrency();
    return 2u * (hw ? hw : 4u);
  }
  void setAdmitMaxWaiters(int n) { admitMaxW_.store(n); }  // -1 = the env / default
  bool reserveOnce(size_t b) {
#ifdef BOOM_PPT_TEST_NO_PRIMED_BUDGET  // TEST ONLY: the MUTANT without the cap (test_ppt_budget.cpp)
    used_ += b; models_++; return true;
#else
    const unsigned mm = maxModels_.load();
    unsigned m = models_.load();
    for (;;) {
      if (mm && m >= mm) return false;
      if (models_.compare_exchange_weak(m, m + 1)) break;
    }
    size_t u = used_.load();
    for (;;) {
      const size_t c = cap_.load();
      if (b > c || u > c - b) { models_--; return false; }
      if (used_.compare_exchange_weak(u, u + b)) return true;
    }
#endif
  }
  void refund(size_t b, bool model = true) { used_ -= b; if (model) models_--; }
  // Bytes that are not a MODEL (per-thread working arenas, CM workspaces, the self-check's fresh copy):
  // charged against the same cap, not counted by setMaxModels.
  bool reserveBytes(size_t b) {
    if (reserveBytesOnce(b)) return true;
    Reclaimer r = reclaim_.load();
    if (r && r(shortfall(b)) > 0 && reserveBytesOnce(b)) return true;
    if (evictIdle(shortfall(b)) > 0 && reserveBytesOnce(b)) return true;
    if (reclaimIdleThreads(shortfall(b)) == 0) return false;
    return reserveBytesOnce(b) || (evictIdle(shortfall(b)) > 0 && reserveBytesOnce(b));
  }
  // Bytes over the cap a reservation of b would need freed (at least 1, so a reclaimer is asked for something).
  size_t shortfall(size_t b) const {
    const size_t c = cap_.load(), u = used_.load();
    return (u + b > c) ? u + b - c : 1;
  }
  bool reserveBytesOnce(size_t b) {
#ifdef BOOM_PPT_TEST_NO_PRIMED_BUDGET
    used_ += b; return true;
#else
    size_t u = used_.load();
    for (;;) {
      const size_t c = cap_.load();
      if (b > c || u > c - b) return false;
      if (used_.compare_exchange_weak(u, u + b)) return true;
    }
#endif
  }
  void refundBytes(size_t b) { used_ -= b; }
  // ---- the fleet REBUILD credit (one process-wide pool, shared by 0x28 and 0x27 / 0x29) ----------------------
  // Rebuilding an evicted primed model re-primes its dictionary: CPU an attacker could otherwise buy with tiny
  // frames rotating across entries. Every primed decode EARNS BOOM_PRIMED_REBUILD_K x its frame bytes, capped at
  // BOOM_PRIMED_REBUILD_CREDIT_CAP (one full rebuild of every (entry, kind)); a REbuild SPENDS the dictionary
  // bytes it primes, or the caller refuses -3 "primed-model rebuild budget" by name. A first build is free.
  // Both spend it: an evicted 0x28 snapshot rebuilt by a DECODER (Registry::acquire; the encoder's rebuilds are
  // free) and the 0x27 / 0x29 reclaimer (ppmd_dict_snapshot_cache).
  void earnRebuildCredit(size_t frameBytes) {
    const size_t cap = static_cast<size_t>(BOOM_PRIMED_REBUILD_CREDIT_CAP);
    const size_t add = frameBytes > cap / static_cast<size_t>(BOOM_PRIMED_REBUILD_K) ? cap : frameBytes * static_cast<size_t>(BOOM_PRIMED_REBUILD_K);
    size_t c = credit_.load();
    for (;;) {
      const size_t n = add > cap - (c < cap ? c : cap) ? cap : c + add;
      if (credit_.compare_exchange_weak(c, n)) break;
    }
    notifyAdmit();  // a decoder waiting for rebuild credit may now proceed
  }
  bool spendRebuild(size_t cost) {
#ifdef BOOM_PPT_TEST_UNLIMITED_CREDIT  // TEST ONLY: the MUTANT with unlimited rebuild credit
    (void)cost; return true;
#else
    size_t c = credit_.load();
    for (;;) {
      if (c < cost) return false;  // nothing spent
      if (credit_.compare_exchange_weak(c, c - cost)) return true;
    }
#endif
  }
  // Check WITHOUT spending: the caller asks BEFORE evicting anything, so a refused rebuild evicts nothing.
  bool canRebuild(size_t cost) const {
#ifdef BOOM_PPT_TEST_UNLIMITED_CREDIT
    (void)cost; return true;
#else
    return credit_.load() >= cost;
#endif
  }
  // A FAILED build gives its credit back (the caller also drops the key: a failure is not the free first build).
  void refundRebuild(size_t cost) {
    const size_t cap = static_cast<size_t>(BOOM_PRIMED_REBUILD_CREDIT_CAP);
    size_t c = credit_.load();
    for (;;) {
      const size_t n = cost > cap - (c < cap ? c : cap) ? cap : c + cost;
      if (credit_.compare_exchange_weak(c, n)) return;
    }
  }
  size_t rebuildCredit() const { return credit_.load(); }
  // ---- SKIPPED candidates: an encoder candidate whose snapshot, thread arena, growth or workspace the memory cap
  // refused is skipped (never an error), so the frame stays valid 0x28 and only grows. These process-wide counts
  // make that degrade visible: servers log them (X-Boom-Limits) and their proofs assert 0 under the configured cap.
  enum SkipKind { SKIP_PPMD = 0, SKIP_CM = 1, SKIP_HX = 2 };
  void countSkip(SkipKind k) {
#ifndef BOOM_PPT_TEST_NO_SKIP_COUNT  // TEST ONLY: the MUTANT that never counts
    skips_[k]++;
#else
    (void)k;
#endif
  }
  uint64_t skips(SkipKind k) const { return skips_[k].load(); }
  // Account bytes that are ALREADY allocated (a size known only afterwards); never refused.
  void chargeTruth(size_t b) { used_ += b; }
  static void refuse(uint32_t id, size_t bytes) { noteRefusal(id, bytes, nullptr); }
  // The text of the last memory-cap refusal on this thread (the Rust/WASM wording), for tools and tests.
  static std::string& lastRefusal() { thread_local std::string s; return s; }
  // Built once per process; the priming cost (~0.2-0.35 s per 2 MiB) is paid on first use.
  // *capped (optional) is set when the build was refused by the memory budget.
  static const boom_ppmd7_snap* snapOf(DictEntry* e, bool* capped = nullptr) {
    if (e->coder != CODER_PPMD) return nullptr;
    // CHARGE FORMULA (the contract the fleet cap is computed from; JS and Rust must match). Every working
    // arena is charged at its VIRTUAL (malloc) size; the cap is a concurrency limit (lead, 2026-11-21):
    //   PPMd snapshot   = registry residentBytes (the whole arena, memMiB MiB, without a hint) + blob, charged
    //                     BEFORE the build and TRUED to ppmd7_snap_used_bytes() + blob after it;
    //   build transient = arenaResident(memMiB, 0) (RESIDENT, see arenaResident), the arena ppmd7_snap_build
    //                     primes in: charged during the build only and
    //                     refunded once share() has moved the snapshot into its mapping and freed that arena;
    //                     KEPT charged when share() failed (the snapshot then lives in that malloc arena);
    //   thread arena    = per THREAD, arenaResident(memMiB, stream length) of the largest charge so far: reserved
    //                     at the start of each primed restore for that stream (withThreadArena), never trued
    //                     above the estimate (the touched size is not observable cheaply);
    //   CM workspace    = per (thread, CM snapshot), plannedBytes, charged when created (chargeWorkspace);
    //   self-check copy = plannedBytes, charged around each fresh decode of a primed CM stream;
    //   CM v1 / CM-HX   = cm::ModelT::plannedBytes, charged before the build.
    // Per-thread charges are refunded by releaseThread() (boom_primed_text_release_thread) and at thread exit.
    //   EVICTION      = an idle snapshot (nothing pins it) is evicted LRU-first when a charge does not fit
    //                   (evictIdle), refunding charged[k]; its next use rebuilds it (a decoder pays rebuild credit).
    // the build transient is charged RESIDENT at stream length 0 (the dictionary priming the arena)
    const size_t arena = arenaResident(e->memMiB, 0);
    const size_t bound = (e->residentHint ? e->residentHint : static_cast<size_t>(e->memMiB) << 20) + e->bytes.size();
    return acquire<boom_ppmd7_snap>(e, KIND_PPMD, e->snap, bound + arena, capped, [e, bound, arena]() -> size_t {
      boom_ppmd7_snap* raw = ppmd7_snap_build(e->order, e->memMiB << 20, e->bytes.data(), e->bytes.size());
      if (!raw) return 0;  // failed build: the caller refunds the reservation
      e->snap = std::shared_ptr<boom_ppmd7_snap>(raw, [](boom_ppmd7_snap* x) { ppmd7_snap_free(x); });
      // true the charge to what the snapshot holds; the build arena is gone once moved to the mapping
      return ppmd7_snap_used_bytes(raw) + e->bytes.size() + (ppmd7_snap_is_shared(raw) ? 0 : arena);
    }, &e->snapPub);
  }
  // Primed once per build (priming a 2 MiB dict ~1.5 s). NOT copied per stream: each thread makes
  // ONE workspace copy (~100 MiB at hashBits 19) and the undo journal rolls it back after every
  // stream (cm::workspaceFor). The encoder's self-check decodes on a FRESH model of its own
  // (cm::FreshPrimedScope) so it stays independent of the journal: a copy-on-write view of the
  // shared snapshot where the platform allows it, else a full copy.
  static const cm::Model* cmSnapOf(DictEntry* e, bool* capped = nullptr) {
    if (e->coder != CODER_CM_PRIMED) return nullptr;
    const size_t pb = cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
    return acquire<cm::Model>(e, KIND_CM, e->cmSnap, pb, capped, [e, pb]() -> size_t {
#ifdef BOOM_PPT_TEST_THROW_HOOKS
      if (testThrowCmBuild() > 0) { testThrowCmBuild()--; throw std::bad_alloc(); }
#endif
      auto m = std::make_shared<cm::Model>(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
      m->prime(e->bytes.data(), e->bytes.size());
      // Immutable from here on: its large tables move into read-only shared mappings, so the
      // self-check's fresh model is a copy-on-write view, not a ~117 MiB copy (cm::ZBuf::share;
      // best effort, BOOM_CM_SNAPSHOT_RESTORE=memcpy keeps the deep copy).
      m->share();
      e->cmSnap = std::move(m);
      return pb;
    }, &e->cmPub);
  }
  // The CM-HX snapshot of a CM entry (coder 4). nullptr for a non-CM entry or one whose hashBits
  // exceed cm::HX_MAX_HASH_BITS (the CM-HX memory cap). Shared, refcounted and evictable like cmSnapOf,
  // and charged to the same budget.
  static const cm::ModelHx* hxSnapOf(DictEntry* e, bool* capped = nullptr) {
    if (e->coder != CODER_CM_PRIMED || e->hashBits > cm::HX_MAX_HASH_BITS) return nullptr;
    const size_t pb = cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
    return acquire<cm::ModelHx>(e, KIND_HX, e->hxSnap, pb, capped, [e, pb]() -> size_t {
      auto m = std::make_shared<cm::ModelHx>(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
      m->prime(e->bytes.data(), e->bytes.size());
      m->share();
      e->hxSnap = std::move(m);
      return pb;
    }, &e->hxPub);
  }
  // ---- EVICTION of idle 0x28 snapshots (2026-11-23) -------------------------------------------------------
  // Census m1-run #306 / #392: at the 1,088 MiB default, 29 HTML files encoded LARGER natively than in Rust (0
  // differ at 8,192 MiB). One HTML encode names PPMd 1-4 and CM 5-8 across its whole and split candidates; the
  // snapshots were call_once-built and never evicted, so the idle ones of finished candidates filled the cap and
  // the later CM candidates were SKIPPED. Now a charge that does not fit first evicts IDLE snapshots - those only
  // the entry references (use_count 1: no stream in flight pins it, no thread's workspace holds it) - least
  // recently used first, until the shortfall is freed. A snapshot in use is NEVER evicted (per-entry refcount,
  // no global gate, so one busy thread cannot starve another's eviction). try_lock: a snapshot being built or
  // pinned right now is skipped, and no lock is held while reserving, so the lock order cannot invert.
  size_t evictIdle(size_t need) {
    if (!evictOn()) return 0;
    struct C { DictEntry* e; int k; uint64_t t; };
    std::vector<C> cs;
    {
      std::lock_guard<std::mutex> g(mu_);
      for (auto& e : v_) {
        if (e->snapPub.load()) cs.push_back({e.get(), KIND_PPMD, e->used[KIND_PPMD].load()});
        if (e->cmPub.load()) cs.push_back({e.get(), KIND_CM, e->used[KIND_CM].load()});
        if (e->hxPub.load()) cs.push_back({e.get(), KIND_HX, e->used[KIND_HX].load()});
      }
    }
    std::sort(cs.begin(), cs.end(), [](const C& x, const C& y) { return x.t < y.t; });
    size_t freed = 0;
    std::vector<std::shared_ptr<const void>> drop;  // destroyed AFTER every entry lock is released
    for (const C& c : cs) {
      if (freed >= need) break;
      std::unique_lock<std::mutex> g(c.e->km[c.k], std::try_to_lock);
      if (!g.owns_lock()) continue;
      std::shared_ptr<const void> held;
      if (c.k == KIND_PPMD) { if (!c.e->snap || c.e->snap.use_count() != 1) continue; held = std::move(c.e->snap); c.e->snap.reset(); c.e->snapPub.store(nullptr); }
      else if (c.k == KIND_CM) { if (!c.e->cmSnap || c.e->cmSnap.use_count() != 1) continue; held = std::move(c.e->cmSnap); c.e->cmSnap.reset(); c.e->cmPub.store(nullptr); }
      else { if (!c.e->hxSnap || c.e->hxSnap.use_count() != 1) continue; held = std::move(c.e->hxSnap); c.e->hxSnap.reset(); c.e->hxPub.store(nullptr); }
      refund(c.e->charged[c.k], true);
      freed += c.e->charged[c.k];
      c.e->charged[c.k] = 0;
      evictions_++;
      drop.push_back(std::move(held));
    }
    drop.clear();
    return freed;
  }
  // The charge of the snapshots the CALLING thread pins right now (its streams in flight need them resident).
  size_t pinnedChargeOfThisThread() {
    const auto& pins = threadPins();
    if (pins.empty()) return 0;
    std::vector<DictEntry*> es;
    { std::lock_guard<std::mutex> g(mu_); for (auto& e : v_) es.push_back(e.get()); }
    size_t sum = 0;
    for (DictEntry* e : es)
      for (int k = 0; k < 3; k++) {
        const void* p = k == KIND_PPMD ? static_cast<const void*>(e->snapPub.load()) : k == KIND_CM ? static_cast<const void*>(e->cmPub.load())
                                                                                                  : static_cast<const void*>(e->hxPub.load());
        if (!p) continue;
        bool mine = false; for (const auto& q : pins) mine |= q.get() == p;
        if (mine) { std::lock_guard<std::mutex> g(e->km[k]); sum += e->charged[k]; }
      }
    return sum;
  }
  // ENCODER REBUILD BUCKET (2026-11-23, lead decision (c); m1-run #531 adversarial alternation: rebuilds cost up to
  // 62x the response's own interactive encode). A per-process token bucket in REBUILD-MILLISECONDS for INTERACTIVE
  // (request-path) encodes only: refill rate x wall time (default 0.25 = a quarter of one core,
  // BOOM_PRIMED_ENC_REBUILD_RATE), burst 3,000 ms (BOOM_PRIMED_ENC_REBUILD_BURST_MS). A rebuild is admitted when the
  // bucket holds its ESTIMATE (the entry's last measured build time) and then charged its ACTUAL time (the bucket
  // may go into debt by at most one rebuild). Refused: the candidate is SKIPPED and counted (always safe for an
  // encoder). Batch encodes and decoders never use it; first builds are free.
  // RESERVE the estimate in ONE step under bucketMu_ (check and subtract together: N threads cannot all pass a check
  // before any of them charges - security review 2026-11-23, TOCTOU). force = the self-check: reserved, never refused.
  bool reserveEncoderRebuild(double estMs, bool force) {
#ifdef BOOM_PPT_TEST_NO_REBUILD_BUCKET  // TEST ONLY: the MUTANT without the bucket
    (void)estMs; (void)force; return true;
#else
    std::lock_guard<std::mutex> g(bucketMu_);
    refillLocked();
    const bool strict = bucketEnforcing();
    if (!force && bucket_ < estMs) {
      bucketRefusals_++;  // a WOULD-BE refusal of the real-traffic bucket (only STRICT mode refuses on it)
      if (strict) return false;
    }
    // SOFT mode (the default): the HARD CEILING bucket - K x the real demand peak - is always enforced, so hostile
    // content-type alternation cannot buy unbounded rebuild CPU (security review 2026-11-24), while real traffic never
    // reaches it (0 extra bytes on the real shuffle).
#ifndef BOOM_PPT_TEST_NO_CEILING  // TEST ONLY: the MUTANT without the ceiling (mutant 27)
    if (!strict && !force && ceil_ < estMs) { ceilRefusals_++; return false; }
#endif
#ifndef BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE  // TEST ONLY: the MUTANT restoring check-then-charge (E8b must fail)
    bucket_ -= estMs;
    ceil_ -= estMs;
#endif
    clampLocked();
    return true;
#endif
  }
  // After the build: the reservation becomes the ACTUAL time (adjusted by actual - estimate).
  void settleEncoderRebuild(double estMs, double actualMs) {
    std::lock_guard<std::mutex> g(bucketMu_);
#ifdef BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE
    (void)estMs; bucket_ -= actualMs; ceil_ -= actualMs;
#else
    bucket_ -= actualMs - estMs;
    ceil_ -= actualMs - estMs;
#endif
    clampLocked();
    encRebuildMs_ += actualMs;
  }
  // No build happened (another thread built it, refused later, failed, threw): give the reservation back.
  void refundEncoderRebuild(double estMs) {
#ifndef BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE
    std::lock_guard<std::mutex> g(bucketMu_);
    bucket_ += estMs;
    if (bucket_ > burst()) bucket_ = burst();
    ceil_ += estMs;
    if (ceil_ > ceilBurst()) ceil_ = ceilBurst();
#else
    (void)estMs;
#endif
  }
  // MEASURE-ONLY BY DEFAULT (lead decision 2026-11-24; m1-run #612: enforcing at 0.25 core / 3 s made 400 of 1,590 real
  // census files larger, +149,528 B = +3.76%). The bucket counts would-be refusals (bucketRefusals(); servers log it)
  // and never refuses, unless BOOM_PRIMED_ENC_REBUILD_ENFORCE=1 or setRebuildBucketEnforce(1). The encoder input is the
  // server's own content and the memory cap already bounds its real DoS vector; an INPUT-TIED encoder credit must show
  // 0 extra bytes on the real shuffle before it may enforce. TEST ONLY: BOOM_PPT_TEST_BUCKET_ENFORCE_DEFAULT (mutant 26)
  // enforces by default and must fail the shuffle's "0 files larger" check.
  bool bucketEnforcing() const {
    const int v = enforceSet_.load();
    if (v >= 0) return v != 0;
    const char* e = std::getenv("BOOM_PRIMED_ENC_REBUILD_ENFORCE");
    if (e && *e) return std::atoi(e) != 0;
#ifdef BOOM_PPT_TEST_BUCKET_ENFORCE_DEFAULT
    return true;
#else
    return false;
#endif
  }
  void setRebuildBucketEnforce(int v) { enforceSet_.store(v); }  // 1 enforce, 0 measure only, -1 the env / default
  void setRebuildBucket(double rate, double burstMs) {  // test / host setter; rate < 0 = the env / default
    std::lock_guard<std::mutex> g(bucketMu_); rateSet_ = rate; burstSet_ = burstMs; bucket_ = burst(); ceil_ = ceilBurst(); last_ = std::chrono::steady_clock::now();
  }
  double bucketRate() const {
    if (rateSet_ >= 0) return rateSet_;
    const char* e = std::getenv("BOOM_PRIMED_ENC_REBUILD_RATE");
    return e && *e ? std::strtod(e, nullptr) : 0.25;
  }
  double burst() const {
    if (burstSet_ >= 0) return burstSet_;
    const char* e = std::getenv("BOOM_PRIMED_ENC_REBUILD_BURST_MS");
    return e && *e ? std::strtod(e, nullptr) : 3000.0;
  }
  uint64_t bucketRefusals() const { return bucketRefusals_.load(); }
  uint64_t ceilRefusals() const { return ceilRefusals_.load(); }
  // The HARD CEILING of soft mode (BOOM_PRIMED_ENC_REBUILD_CEIL_RATE / _CEIL_BURST_MS): K = 4 x the peak rebuild demand of
  // the real shuffled census (docs/plans/PRIMED-PPMD-TEXT-0x28 "encoder rebuild ceiling"; numbers from m1-run #617).
  double ceilRate() const {
    if (ceilRateSet_ >= 0) return ceilRateSet_;
    const char* e = std::getenv("BOOM_PRIMED_ENC_REBUILD_CEIL_RATE");
    return e && *e ? std::strtod(e, nullptr) : BOOM_PRIMED_ENC_CEIL_RATE_DEFAULT;
  }
  double ceilBurst() const {
    if (ceilBurstSet_ >= 0) return ceilBurstSet_;
    const char* e = std::getenv("BOOM_PRIMED_ENC_REBUILD_CEIL_BURST_MS");
    return e && *e ? std::strtod(e, nullptr) : BOOM_PRIMED_ENC_CEIL_BURST_MS_DEFAULT;
  }
  void setRebuildCeiling(double rate, double burstMs) {  // test / host setter; < 0 = the env / default
    std::lock_guard<std::mutex> g(bucketMu_); ceilRateSet_ = rate; ceilBurstSet_ = burstMs; ceil_ = ceilBurst();
  }
  double encoderRebuildMs() { std::lock_guard<std::mutex> g(bucketMu_); return encRebuildMs_; }
  uint64_t evictions() const { return evictions_.load(); }
  uint64_t rebuilds() const { return rebuilds_.load(); }
 private:
  Registry() {
    const char* m = std::getenv("BOOM_PRIMED_MODEL_BUDGET_MIB");
    if (m && *m) cap_.store(static_cast<size_t>(std::strtoull(m, nullptr, 10)) << 20);
  }
  static void noteRefusal(uint32_t id, size_t bytes, bool* capped) {
    if (capped) *capped = true;
    lastRefusal() = "flag 0x28 dictId " + std::to_string(id) + ": its primed model needs ~" + std::to_string((bytes + (1u << 20) - 1) >> 20) +
                    " MiB, above this host's primed-model memory cap of " + std::to_string(get().memoryCap() >> 20) + " MiB; refusing by name";
  }
  // Return the snapshot of kind k, building it if absent (charged `bytes` BEFORE the build; fn() builds it into
  // `slot` and returns what stays charged, 0 = failed). Pinned when a PinScope is open. Refused (nullptr, *capped):
  //   - the memory cap, even after this thread released its own idle charges (a stream boundary: nothing of this
  //     thread is in flight here) and idle snapshots were evicted;
  //   - a DECODER REbuild (the kind was built before and evicted) without enough fleet rebuild credit: checked
  //     BEFORE anything is reserved (a refused rebuild evicts nothing), spent after the reservation, refunded if
  //     the build fails. So a frame sequence that alternates ids to force evict -> rebuild buys at most
  //     credit / dictionary bytes rebuilds, and the credit is earned only by decoding (K x frame bytes).
  template <class T, class F>
  static const T* acquire(DictEntry* e, int k, std::shared_ptr<T>& slot, size_t bytes, bool* capped, F fn, std::atomic<const T*>* pub) {
    Registry& R = get();
    bool rebuild = false;
    {
      std::lock_guard<std::mutex> g(e->km[k]);
      if (slot) { e->used[k].store(++R.tick_); pinSnapshot(slot); return slot.get(); }
      rebuild = e->ever[k];
    }
    const size_t cost = (rebuild && encoderDepth() == 0) ? e->bytes.size() : 0;
    const bool bucketed = rebuild && encoderDepth() > 0 && interactiveEncodeDepth() > 0;
    // the encoder's own self-check (a fresh decode of the finished frame) is CHARGED but never refused: refusing it
    // would only decline the frame. The estimate is RESERVED here and settled / refunded below (BucketHold).
    struct BucketHold {
      Registry& R; double est; bool live;
      ~BucketHold() { if (live) R.refundEncoderRebuild(est); }
    } hold{R, bucketed ? e->buildMs[k].load() : 0.0, false};
    if (bucketed) {
      if (!R.reserveEncoderRebuild(hold.est, cm::freshPrimedDepth() > 0)) {
        if (capped) *capped = true;  // the candidate is skipped and counted, like a memory-cap refusal
        lastRefusal() = "flag 0x28 dictId " + std::to_string(e->id) + ": rebuild-rate: rebuilding an evicted primed model would overdraw the encoder rebuild budget; candidate skipped";
        return nullptr;
      }
      hold.live = true;
    }
    // a DECODER rebuild needs fleet rebuild credit. With the opt-in admission wait (> 0) it WAITS for credit (other
    // decodes earn it) up to that wait; by default (0) it is refused at once. Named "rebuild-rate", distinct from the
    // memory cap, so a binding can tell the two -3s apart (boom_primed_text_last_refusal).
    if (cost && !R.canRebuild(cost) && !R.admitWait(0, false, [&] { return R.canRebuild(cost); })) {
      if (capped) *capped = true;
      lastRefusal() = "flag 0x28 dictId " + std::to_string(e->id) + ": rebuild-rate: rebuilding an evicted primed model (" + std::to_string(e->bytes.size()) +
                      " B dictionary) needs more primed-model rebuild budget than this process has earned; refusing by name";
      return nullptr;
    }
    if (!R.reserveAtBoundary(bytes, true)) { noteRefusal(e->id, bytes, capped); return nullptr; }
    if (cost && !R.spendRebuild(cost)) {  // a concurrent spender won the credit between the check and here
      R.refund(bytes, true);
      if (capped) *capped = true;
      lastRefusal() = "flag 0x28 dictId " + std::to_string(e->id) + ": rebuild-rate: rebuilding an evicted primed model needs more primed-model rebuild budget; refusing by name";
      return nullptr;
    }
    std::lock_guard<std::mutex> g(e->km[k]);
    if (slot) {  // another thread built it while this one reserved
      R.refund(bytes, true);
      if (cost) R.refundRebuild(cost);
      e->used[k].store(++R.tick_); pinSnapshot(slot); return slot.get();
    }
    size_t keep = 0;
    const auto t0 = std::chrono::steady_clock::now();
    try { keep = fn(); } catch (...) { slot.reset(); R.refund(bytes, true); if (cost) R.refundRebuild(cost); throw; }  // nothing charged stays behind
    const double took = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
    e->buildMs[k].store(took);
    if (hold.live && slot && keep) { R.settleEncoderRebuild(hold.est, took); hold.live = false; }  // a failed build refunds
    if (!slot || !keep) { slot.reset(); R.refund(bytes, true); if (cost) R.refundRebuild(cost); return nullptr; }
    if (keep < bytes) R.refundBytes(bytes - keep);
    else if (keep > bytes) R.chargeTruth(keep - bytes);  // a stale residentBytes hint: charge the truth
    e->charged[k] = keep;
    if (e->ever[k]) R.rebuilds_++;
    e->ever[k] = true;
    e->used[k].store(++R.tick_);
    pub->store(slot.get(), std::memory_order_release);  // published only when complete
    pinSnapshot(slot);
    return slot.get();
  }
  std::mutex mu_;
  std::vector<std::unique_ptr<DictEntry>> v_;
  std::atomic<size_t> cap_{PRIMED_MODEL_BUDGET_DEFAULT};
  std::atomic<size_t> used_{0};
  std::atomic<unsigned> models_{0}, maxModels_{0};
  std::atomic<unsigned> coders_{CODERS_DEFAULT};
  // The fleet rebuild credit starts FULL (lead decision 2026-11-24; m1-run #590: a fresh process decoding TINY / layout-3
  // frames across many dictionaries evicted and then had every rebuild refused -3 from an EMPTY pool). Full = one
  // complete rebuild of every (entry, kind), the cap; decoding then earns it back. TEST ONLY: the MUTANT
  // BOOM_PPT_TEST_CREDIT_STARTS_ZERO restores the empty start (the --fresh run must fail).
#ifdef BOOM_PPT_TEST_CREDIT_STARTS_ZERO
  std::atomic<size_t> credit_{0};
#else
  std::atomic<size_t> credit_{static_cast<size_t>(BOOM_PRIMED_REBUILD_CREDIT_CAP)};
#endif
  std::atomic<uint64_t> skips_[3]{};
  std::atomic<Reclaimer> reclaim_{nullptr};
  std::atomic<uint64_t> tick_{0}, evictions_{0}, rebuilds_{0}, admitWaits_{0}, admitTimeouts_{0};
  std::atomic<int> admitMs_{-1}, admitMaxW_{-1};
  std::atomic<unsigned> waiting_{0};
  std::atomic<uint64_t> admitRefusedFull_{0};
  // the encoder rebuild bucket (rebuild-milliseconds)
  void refillLocked() {
    const auto now = std::chrono::steady_clock::now();
    if (!bucketInit_) { bucketInit_ = true; bucket_ = burst(); ceil_ = ceilBurst(); last_ = now; return; }
    const double dt = std::chrono::duration<double, std::milli>(now - last_).count();
    last_ = now;
    bucket_ += dt * bucketRate();
    if (bucket_ > burst()) bucket_ = burst();
    ceil_ += dt * ceilRate();
    if (ceil_ > ceilBurst()) ceil_ = ceilBurst();
  }
  // Debt is bounded: neither bucket goes below -its burst (security review 2026-11-24), so a burst of in-flight
  // rebuilds cannot stall the bucket for an unbounded time afterwards.
  void clampLocked() {
    if (bucket_ < -burst()) bucket_ = -burst();
    if (ceil_ < -ceilBurst()) ceil_ = -ceilBurst();
  }
  std::mutex bucketMu_;
  bool bucketInit_ = false;
  double bucket_ = 0, rateSet_ = -1, burstSet_ = -1, encRebuildMs_ = 0;
  std::chrono::steady_clock::time_point last_{};
  std::atomic<uint64_t> bucketRefusals_{0};
  std::atomic<int> enforceSet_{-1};
  double ceil_ = 0, ceilRateSet_ = -1, ceilBurstSet_ = -1;
  std::atomic<uint64_t> ceilRefusals_{0};
  std::mutex admitMu_;
  std::condition_variable admitCv_;
  uint64_t admitGen_ = 0;  // guarded by admitMu_
};
// One reusable working arena per thread (restore = memcpy of the used regions only).
inline boom_ppmd7_ws* threadWs() {
  struct Holder { boom_ppmd7_ws ws{nullptr, 0}; ~Holder() { ppmd7_ws_free(&ws); } };
  thread_local Holder h;
  return &h.ws;
}

// ---- the ONE reservation guard (RAII) for every primed-model charge in libboom_lz ------------------------
// Construct it right AFTER a successful Registry::reserve / reserveBytes; it refunds on scope exit unless commit()
// is called once the charged object is fully built AND stored, so a throw in between (bad_alloc, an mmap failure)
// can never leak the reservation and drain the process budget (push-review finding 2026-11-21). model = true for a
// reserve() that also counted a model (refund(b, true)). Used by chargeWorkspace here and by the 0x27 / 0x29
// snapshot cache (ppmd_dict_snapshot_cache.hpp).
class ReservationGuard {
 public:
  explicit ReservationGuard(size_t bytes, bool model = false) : b_(bytes), model_(model) {
#ifdef BOOM_PPT_TEST_NO_RESERVE_GUARD  // TEST ONLY: the MUTANT without the guard (the reservation leaks on a throw)
    live_ = false;
#endif
  }
  ReservationGuard(const ReservationGuard&) = delete;
  ReservationGuard& operator=(const ReservationGuard&) = delete;
  void commit() { live_ = false; }
  ~ReservationGuard() { if (live_) { if (model_) Registry::get().refund(b_, true); else Registry::get().refundBytes(b_); } }
 private:
  size_t b_;
  bool model_;
  bool live_ = true;
};
#ifdef BOOM_PPT_TEST_THROW_HOOKS  // TEST ONLY (test_ppt_budget.cpp --throw): make the next N workspace creations throw
inline int& testThrowWorkspace() { static int n = 0; return n; }
#endif

// ---- per-thread charges against the primed-model memory cap ------------------------------------
// What this thread holds beyond the shared snapshots: its PPMd working arena (resident estimate, high-water) and
// its CM workspaces. Every charge goes through Registry::reserveBytes, i.e. it IS in budget_stats' resident;
// it persists for the life of the thread and is refunded only by releaseThread() (boom_primed_text_release_thread)
// or when the thread EXITS (~ThreadCharge). So read budget_stats on a LIVE thread: after a thread is joined its
// charge is gone (a test that joins its workers first sees only the snapshots). Long-lived server threads keep
// theirs, which is what the server cap's per-thread term sizes.
struct ThreadCharge {
  // One CM workspace this thread holds: its snapshot, charged bytes, last-use tick (the LRU) and how to drop it.
  // deep: the workspace turned out to be a deep copy (unshared snapshot, or a view that failed at runtime).
  // pin: the workspace holds its snapshot (a refcount), so an idle-snapshot eviction never frees a snapshot a
  // thread still has a workspace of (and a later snapshot can never reuse the address a workspace is keyed by).
  struct Ws { const void* snap; size_t bytes; uint64_t used; size_t (*drop)(const void*); bool deep; std::shared_ptr<const void> pin; };
  size_t arena = 0;
  uint64_t tick = 0;
  std::vector<Ws> cm;
  // CROSS-THREAD RECLAIM (2026-11-23): m guards busy and, while NOT busy, everything this thread holds, so another
  // thread may free it (reclaimIdleThreads). The owner touches its arena / workspaces only while busy (inside a
  // PinScope), or under m (releaseThread). ws / wsCm / wsHx point at this thread's own thread_local arena and
  // workspace lists (constructed first, so destroyed after this object).
  std::mutex m;
  bool busy = false;
  boom_ppmd7_ws* ws = nullptr;
  std::vector<std::pair<const cm::Model*, std::unique_ptr<cm::Model>>>* wsCm = nullptr;
  std::vector<std::pair<const cm::ModelHx*, std::unique_ptr<cm::ModelHx>>>* wsHx = nullptr;
  size_t release() {
    size_t b = arena;
    for (const auto& x : cm) b += x.bytes;
    if (b) Registry::get().refundBytes(b);
    arena = 0; cm.clear();
    return b;
  }
  // Free the memory AND the charge (the arena, every CM workspace). The owner calls it under m (releaseThread),
  // another thread only under m and while !busy (reclaimIdleThreads). Returns the charge refunded.
  size_t freeAll() {
    if (ws) ppmd7_ws_free(ws);
    if (wsCm) { wsCm->clear(); wsCm->shrink_to_fit(); }
    if (wsHx) { wsHx->clear(); wsHx->shrink_to_fit(); }
    return release();
  }
  ThreadCharge();
  ~ThreadCharge();
  ThreadCharge(const ThreadCharge&) = delete;
  ThreadCharge& operator=(const ThreadCharge&) = delete;
};
// Every live ThreadCharge (leaked on purpose: thread_locals may outlive the static destructors).
struct ThreadSet {
  std::mutex mu;
  std::vector<ThreadCharge*> v;
  std::atomic<uint64_t> reclaims{0};
  static ThreadSet& get() { static ThreadSet* s = new ThreadSet; return *s; }
};
inline ThreadCharge::ThreadCharge() {
  ws = threadWs(); wsCm = &cm::threadWorkspaces<cm::Model>(); wsHx = &cm::threadWorkspaces<cm::ModelHx>();
  ThreadSet& S = ThreadSet::get();
  std::lock_guard<std::mutex> g(S.mu);
  S.v.push_back(this);
}
inline ThreadCharge::~ThreadCharge() {
  {
    ThreadSet& S = ThreadSet::get();
    std::lock_guard<std::mutex> g(S.mu);
    S.v.erase(std::remove(S.v.begin(), S.v.end(), this), S.v.end());
  }
  { std::lock_guard<std::mutex> g(m); release(); }  // the thread_local arena / workspaces free themselves after this
  Registry::get().notifyAdmit();
}
inline ThreadCharge& threadCharge() { thread_local ThreadCharge t; return t; }
inline void threadBusyEnter() { ThreadCharge& t = threadCharge(); std::lock_guard<std::mutex> g(t.m); t.busy = true; }
inline void threadBusyLeave() {
  { ThreadCharge& t = threadCharge(); std::lock_guard<std::mutex> g(t.m); t.busy = false; }
  Registry::get().notifyAdmit();  // a waiting decoder may now reclaim this thread's charges
}
// Free the per-thread charges of OTHER threads that are not inside a primed stream (idle pool workers, Go's cgo
// threads, a server's idle workers), until `need` bytes are refunded. try_lock: a thread entering or leaving a
// stream right now is skipped. Lock order: ThreadSet::mu, then a thread's m (try only); no path holds a thread's m
// while taking ThreadSet::mu, so it cannot invert.
inline size_t reclaimIdleThreads(size_t need) {
  if (!threadReclaimOn()) return 0;
  ThreadCharge* self = &threadCharge();
  ThreadSet& S = ThreadSet::get();
  size_t freed = 0;
  std::lock_guard<std::mutex> g(S.mu);
  for (ThreadCharge* t : S.v) {
    if (freed >= need) break;
    if (t == self) continue;
    std::unique_lock<std::mutex> l(t->m, std::try_to_lock);
    if (!l.owns_lock() || t->busy) continue;
    size_t c = t->arena; for (const auto& w : t->cm) c += w.bytes;
    if (!c) continue;
    freed += t->freeAll();
    S.reclaims++;
  }
  return freed;
}
// Run fn (a primed PPMd restore of a stream of streamLen literal bytes into this thread's arena) under the
// arena's RESIDENT charge arenaResident(memMiB, streamLen): the increase over what the thread already holds
// is reserved first (refused: BOMB, nothing allocated). The thread keeps the largest charge it has needed
// (its arena keeps those pages) until releaseThread().
// The estimate is NOT trusted (growth_per_byte is an upper bound applied to attacker input, not a proof):
// fn receives a growth hook that the PPMd codec calls after EVERY symbol once the model's used arena bytes
// pass the charge (ppmd7_snap_decode_ex / _encode_ex). The hook reserves the delta (+1 MiB, so it runs at
// most once per MiB of growth) or refuses: the stream stops with -3 (BOMB) by name. So the charge is never
// exceeded by more than ONE symbol's allocation, and it only ever grows (the thread keeps its HIGH-WATER
// charge until releaseThread(); nothing lowers it).
struct ArenaGrowCtx { uint32_t id; };
inline int pptArenaGrow(void* ctx, size_t need, size_t* granted) {
  ThreadCharge& t = threadCharge();
  if (need <= t.arena) { *granted = t.arena; return 0; }
#ifdef BOOM_PPT_TEST_NO_GROWTH_ENFORCE  // TEST ONLY: the MUTANT that trusts the estimate (test_ppt_budget.cpp)
  *granted = need; return 0;
#else
  const size_t want = need + (static_cast<size_t>(1) << 20);
  if (!Registry::get().reserveBytes(want - t.arena)) { Registry::refuse(static_cast<ArenaGrowCtx*>(ctx)->id, want - t.arena); return -1; }
  t.arena = want;
  *granted = want;
  return 0;
#endif
}
template <class F> inline int withThreadArena(uint32_t id, unsigned memMiB, size_t streamLen, F fn) {
  ThreadCharge& t = threadCharge();
  Registry& R = Registry::get();
  const size_t need = arenaResident(memMiB, streamLen);
  const size_t pre = need > t.arena ? need - t.arena : 0;
  if (pre && !R.reserveBytes(pre)) {
    // a stream boundary: release this thread's own idle charges (arena + CM workspaces) and retry the full charge
    if (!selfReleaseOn()) { Registry::refuse(id, pre); return BOMB; }
    releaseThread();
    if (!R.reserveBytes(need) && !R.admitWait(need, false, [&] { return R.reserveBytes(need); })) { Registry::refuse(id, need); return BOMB; }
    t.arena = need;
  } else {
    t.arena += pre;
  }
  ArenaGrowCtx g{id};
  return fn(&g, t.arena);
}
// Per-thread LRU of CM workspaces (lead decision 2026-11-21, option b): a thread holds at most WS_LRU_MAX of its
// OWN workspace copies (CM v1 and CM-HX together; thread-local, never another thread's). A NEW workspace past
// the limit first drops the least recently used one (its charge refunded), so the per-thread term is
// arena + WS_LRU_MAX x the largest workspace. A dropped snapshot's next stream re-copies it (~10-45 ms on M1).
constexpr size_t WS_LRU_MAX = 3;  // the SPLIT maximum: a frame names at most 3 records
template <class M> inline size_t dropWorkspace(const void* snap) { return cm::releaseWorkspace(static_cast<const M*>(snap)); }
// Charge this thread's workspace copy of a primed-CM snapshot (an existing one is touched for the LRU).
// The LRU applies to VIEW workspaces only (shared snapshots, cm::workspaceFor): re-acquiring a view costs the
// per-model state and the pages the stream writes, so rotation is cheap. A DEEP workspace (the snapshot is not
// shared: BOOM_CM_SNAPSHOT_RESTORE=memcpy, Windows, a failed share) is NEVER LRU-dropped: the thread keeps one per
// CM model it uses (a finite set: entries x variants), each charged once in full, so tiny frames rotating across
// entries cannot force re-copies (commit-review finding 2026-11-21); the memory cap alone refuses, by name.
// boom_primed_server_cap_bytes3 counts every CM model per thread for that mode (BOOM_PRIMED_CAP_UNSHARED).
template <class M> inline int chargeWorkspace(uint32_t id, const M& snap, size_t planned) {
  ThreadCharge& t = threadCharge();
  const void* key = static_cast<const void*>(&snap);
  if (cm::hasWorkspace(snap)) {
    for (auto& w : t.cm) if (w.snap == key) { w.used = ++t.tick; break; }
    return OK;
  }
#ifndef BOOM_PPT_TEST_NO_WS_LRU  // TEST ONLY: the MUTANT without the per-thread LRU
  // Only VIEW workspaces are LRU-dropped. Whether a workspace is a view is what HAPPENED when it was made
  // (Ws::deep), never what was expected from snap.shared(): a view that failed at runtime (mmap error, map
  // count, address space) fell back to a deep copy, which must be kept like any deep workspace, or rotation
  // would buy repeated deep re-copies (commit-review finding 2026-11-21, fail-open).
  for (;;) {
    size_t views = 0, lru = SIZE_MAX;
    for (size_t i = 0; i < t.cm.size(); i++) {
#if defined(BOOM_PPT_TEST_WS_DEEP_COPY) || defined(BOOM_PPT_TEST_LRU_BY_EXPECTATION)
      const bool droppable = snap.shared();  // MUTANTS: deep workspaces dropped too (by expectation)
#else
      const bool droppable = !t.cm[i].deep;
#endif
      if (!droppable) continue;
      views++;
      if (lru == SIZE_MAX || t.cm[i].used < t.cm[lru].used) lru = i;
    }
    if (views < WS_LRU_MAX || lru == SIZE_MAX) break;
    t.cm[lru].drop(t.cm[lru].snap);
    Registry::get().refundBytes(t.cm[lru].bytes);
    t.cm.erase(t.cm.begin() + static_cast<long>(lru));
  }
#endif
  if (!Registry::get().reserveAtBoundary(planned, false)) { Registry::refuse(id, planned); return BOMB; }  // charged in full, view or deep
  ReservationGuard guard(planned);  // refunded unless the workspace is built AND recorded
  try {
#ifdef BOOM_PPT_TEST_THROW_HOOKS
    if (testThrowWorkspace() > 0) { testThrowWorkspace()--; throw std::bad_alloc(); }
#endif
    const size_t c0 = cm::zbufCopiedBytes();
    cm::workspaceFor(snap);  // made HERE, so its kind is observed, not assumed
    t.cm.push_back({key, planned, ++t.tick, &dropWorkspace<M>, cm::zbufCopiedBytes() != c0, pinFor(key)});
  } catch (...) {
    if (t.cm.empty() || t.cm.back().snap != key) cm::releaseWorkspace(&snap);  // no half-recorded workspace stays behind
    throw;
  }
  guard.commit();
  return OK;
}
// A transient charge (the encoder self-check's fresh snapshot copy), released on scope exit.
struct TransientCharge {
  size_t b = 0; bool ok = true;
  TransientCharge(uint32_t id, size_t bytes) : b(bytes) { ok = Registry::get().reserveAtBoundary(b, false); if (!ok) Registry::refuse(id, b); }
  ~TransientCharge() { if (ok) Registry::get().refundBytes(b); }
};

// ---- the server cap helper (boom_primed_server_cap_bytes) ---------------------------------------
// Per-PROCESS primed-model cap for a server that primes `typeMask` (TYPE_* bits) and runs up to
// `threadsPerProcess` 0x28 encodes / decodes AT ONCE in this process, for streams up to maxStreamBytes:
//   the UNION of the snapshot bytes of every model whose type_bits intersect the mask (PPMd + CM v1 +
//   CM-HX: workers build HX lazily; snapshots count even when shared copy-on-write from a master, since
//   the counters are per process and inherited across fork)
//   + one build transient (the largest arenaResident(memMiB, 0) in the mask)
//   + threadsPerProcess x (the largest arenaResident(memMiB, maxStreamBytes) in the mask + one workspace per
//     CM model in the mask, v1 and HX).
// From the GENERATED table (BOOM_PRIMED_CHARGES), so it is identical in C++, Rust and JS.
// Two thread classes (heavy = lanes / pool / background up to the collection ceiling; light = inline
// threads up to inline-max): each class pays its own arena estimate. serverCapBytes2(m, n, s, 0, 0) ==
// serverCapBytes(m, n, s).
inline uint64_t serverCapBytes2(unsigned typeMask, unsigned heavyThreads, uint64_t heavyMaxStream,
                                unsigned lightThreads, uint64_t lightMaxStream) {
  uint64_t snaps = 0, transient = 0, arenaHeavy = 0, arenaLight = 0, cmWs = 0;
  for (const auto& c : BOOM_PRIMED_CHARGES) {
    if (!(c.type_bits & typeMask)) continue;
    snaps += c.bytes;
    if (c.kind == BOOM_PRIMED_KIND_PPMD) {
      const unsigned mib = static_cast<unsigned>(c.arena >> 20);
      const uint64_t t0 = arenaResident(mib, 0);
      const uint64_t th = arenaResident(mib, static_cast<size_t>(heavyMaxStream));
      const uint64_t tl = arenaResident(mib, static_cast<size_t>(lightMaxStream));
      if (t0 > transient) transient = t0;
      if (th > arenaHeavy) arenaHeavy = th;
      if (tl > arenaLight) arenaLight = tl;
    } else {
      cmWs += c.bytes;
    }
  }
  return snaps + transient + static_cast<uint64_t>(heavyThreads) * (arenaHeavy + cmWs) +
         static_cast<uint64_t>(lightThreads) * (arenaLight + cmWs);
}
inline uint64_t serverCapBytes(unsigned typeMask, unsigned threadsPerProcess, uint64_t maxStreamBytes) {
  return serverCapBytes2(typeMask, threadsPerProcess, maxStreamBytes, 0, 0);
}

// boom_primed_server_cap_bytes3: the server cap with the CM kinds the server actually enables (lead decision
// 2026-11-21, a + b + the PPMd-only fallback). flags: CAP_CM (CM v1 coders 1 / 2), CAP_HX (CM-HX 3 / 4; implies
// CM). flags 0 = the PPMd-only figure. Per thread class: arena estimate + min(WS_LRU_MAX, enabled CM models) x
// the largest enabled workspace (the per-thread LRU). Snapshots: PPMd always, CM v1 / CM-HX only when enabled.
// cap3(m, f, 0, 0, 0, 0) == the shared part exactly (snapshot union + one build transient).
// CAP_UNSHARED: the process cannot share snapshots (Windows, BOOM_CM_SNAPSHOT_RESTORE=memcpy): deep workspaces are
// never LRU-dropped, so each thread may hold one per enabled CM model; the per-thread term counts them all.
constexpr unsigned CAP_CM = 1u, CAP_HX = 2u, CAP_UNSHARED = 4u;
inline uint64_t serverCapBytes3(unsigned typeMask, unsigned flags, unsigned heavyThreads, uint64_t heavyMaxStream,
                                unsigned lightThreads, uint64_t lightMaxStream) {
  if (flags & CAP_HX) flags |= CAP_CM;
  uint64_t snaps = 0, transient = 0, arenaHeavy = 0, arenaLight = 0, wsMax = 0, cmModels = 0, wsAll = 0;
  for (const auto& c : BOOM_PRIMED_CHARGES) {
    if (!(c.type_bits & typeMask)) continue;
    if (c.kind == BOOM_PRIMED_KIND_PPMD) {
      snaps += c.bytes;
      const unsigned mib = static_cast<unsigned>(c.arena >> 20);
      const uint64_t t0 = arenaResident(mib, 0);
      const uint64_t th = arenaResident(mib, static_cast<size_t>(heavyMaxStream));
      const uint64_t tl = arenaResident(mib, static_cast<size_t>(lightMaxStream));
      if (t0 > transient) transient = t0;
      if (th > arenaHeavy) arenaHeavy = th;
      if (tl > arenaLight) arenaLight = tl;
    } else if ((c.kind == BOOM_PRIMED_KIND_CM_V1 && (flags & CAP_CM)) || (c.kind == BOOM_PRIMED_KIND_CM_HX && (flags & CAP_HX))) {
      snaps += c.bytes;
      cmModels++;
      wsAll += c.bytes;
      if (c.bytes > wsMax) wsMax = c.bytes;
    }
  }
  const uint64_t ws = (flags & CAP_UNSHARED) ? wsAll : (cmModels < WS_LRU_MAX ? cmModels : WS_LRU_MAX) * wsMax;
  return snaps + transient + static_cast<uint64_t>(heavyThreads) * (arenaHeavy + ws) + static_cast<uint64_t>(lightThreads) * (arenaLight + ws);
}

// ---- PPMd stage --------------------------------------------------------------
// Decode `ppmd` into out[0..len). dictId 0 = cold (order, mem from the frame).
// `exact` (0x28 layout 3 / BOOM TINY): the range decoder must have read the payload to its LAST byte
// (Ppmd7z reads exactly what its encoder writes), else ERR - trailing bytes after the frame. Only primed
// PPMd records reach a compact frame (cold PPMd has no compact form), so only that path checks it.
inline int ppmdDecode(uint32_t dictId, unsigned order, unsigned memLog2,
                      const uint8_t* ppmd, size_t plen, uint8_t* out, size_t len, bool exact = false) {
  if (len == 0) return plen == 0 ? OK : ERR;
  if (dictId == 0) {
    if (exact) return ERR;  // unreachable: a compact frame cannot name cold PPMd
    unsigned char* tmp = nullptr; size_t tn = 0;
    const int r = ppmd7_decode_alloc(order, static_cast<unsigned>((static_cast<size_t>(1) << 20) << memLog2),
                                     ppmd, plen, len, &tmp, &tn, len);
    if (r != 0 || tn != len) { if (tmp) ppmd7_free(tmp); return ERR; }
    std::memcpy(out, tmp, len); ppmd7_free(tmp);
    return OK;
  }
  DictEntry* e = Registry::get().find(dictId);
  if (!e) return NO_DICT;
  bool capped = false;
  const boom_ppmd7_snap* s = Registry::snapOf(e, &capped);
  if (!s) return capped ? BOMB : ERR;  // memory cap: refused by name (-3, a limit), never an OOM
#ifdef BOOM_PPT_TEST_DIGEST
  struct PG { const boom_ppmd7_snap* s; unsigned long long d; ~PG() { if (ppmd7_snap_digest(s) != d) { std::fprintf(stderr, "PPMd SNAPSHOT MUTATED at ppmdDecode (%p)\n", static_cast<const void*>(s)); std::abort(); } } } pg{s, ppmd7_snap_digest(s)};
#endif
  return withThreadArena(dictId, e->memMiB, len, [&](ArenaGrowCtx* g, size_t granted) {
    size_t used = 0;
    const int r = ppmd7_snap_decode_ex_c(s, threadWs(), ppmd, plen, len, out, pptArenaGrow, g, granted, nullptr, &used);
    if (r == 0 && exact && used != plen) return ERR;  // trailing bytes after the frame
    return r == 0 ? OK : r == -3 ? BOMB : ERR;  // -3: the arena grew past the cap (named by the hook)
  });
}
inline bool ppmdEncode(uint32_t dictId, unsigned order, unsigned memLog2, const uint8_t* in, size_t n,
                       std::vector<uint8_t>& out, size_t maxOut, bool* capped = nullptr) {
  out.clear();
  if (n == 0) return true;
  unsigned char* o = nullptr; size_t on = 0; int r;
  if (dictId == 0) {
    r = ppmd7_encode_alloc(order, static_cast<unsigned>((static_cast<size_t>(1) << 20) << memLog2), in, n, &o, &on, maxOut);
  } else {
    DictEntry* e = Registry::get().find(dictId);
    if (!e) return false;
    bool cap = false;
    const boom_ppmd7_snap* s = Registry::snapOf(e, &cap);
    if (!s) { if (capped) *capped = cap; return false; }  // refused by the memory cap (or a failed build): skipped
    r = -1;
#ifdef BOOM_PPT_TEST_DIGEST
    struct PG { const boom_ppmd7_snap* s; unsigned long long d; ~PG() { if (ppmd7_snap_digest(s) != d) { std::fprintf(stderr, "PPMd SNAPSHOT MUTATED at ppmdEncode (%p)\n", static_cast<const void*>(s)); std::abort(); } } } pg{s, ppmd7_snap_digest(s)};
#endif
    if (withThreadArena(dictId, e->memMiB, n,
                        [&](ArenaGrowCtx* g, size_t granted) {
                          r = ppmd7_snap_encode_ex(s, threadWs(), in, n, &o, &on, maxOut, pptArenaGrow, g, granted, nullptr);
                          return OK;
                        }) != OK) { if (capped) *capped = true; return false; }  // the arena does not fit: skipped
    if (r == -3) { if (capped) *capped = true; ppmd7_free(o); return false; }  // past the cap mid-stream: skipped
  }
  if (r != 0) { if (o) ppmd7_free(o); return false; }
  out.assign(o, o + on); ppmd7_free(o);
  return true;
}

enum : unsigned { TYPE_CSS = 1, TYPE_JS = 2, TYPE_HTML = 4, TYPE_XML = 8 };  // XML = RSS / Atom / podcast feeds (encoder heuristic, never on the wire)

// ---- per-thread resources (servers) ------------------------------------------------
// A thread keeps two kinds of working memory between streams: the PPMd working arena
// (threadWs(): restored from a snapshot on every primed PPMd stream that does not take the
// copy-on-write view path, see BOOM_PPMD_COW_MAX_INPUT; it grows to the largest arena used and
// stays resident) and one CM WORKSPACE per primed-CM snapshot (cm::workspaceFor: a full copy,
// ~117 MiB at hashBits 19, made on the thread's first primed-CM stream).
//
// warmThread(mask) does NOW what the thread's first primed stream of those types would do
// lazily: builds the snapshots if needed, restores every PPMd snapshot of the mask once into the
// thread arena (by copy, so its pages are faulted in) and makes every CM workspace.
// A server calls it on the thread that will encode, before that thread takes traffic. It adds
// no memory the thread would not hold after its first stream of each type anyway.
// Returns the number of entries warmed.
inline int warmThread(unsigned typeMask) {
  Registry& R = Registry::get();
  R.prime(typeMask);
  int n = 0;
  for (const uint8_t coder : {CODER_CM_PRIMED, CODER_PPMD})
    for (DictEntry* e : R.forType(typeMask, coder)) {  // each entry once: its mask intersects typeMask
      PinScope pins;
      if (coder == CODER_CM_PRIMED) {
        if (!((R.coders() >> CODER_CM_PRIMED) & 1u)) continue;  // PPMd-only process: no CM workspace
        const cm::Model* snap = Registry::cmSnapOf(e);
        if (snap && chargeWorkspace(e->id, *snap, cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)) == OK) {
          cm::workspaceFor(*snap); n++;
        }
      } else {
        // Fill the thread arena by COPY: a 1-byte encode would take the copy-on-write view path
        // (ppmd7-dict/boom_ppmd7_snapshot.c) and leave the arena that larger streams use cold.
        const boom_ppmd7_snap* s = Registry::snapOf(e);
        if (s && withThreadArena(e->id, e->memMiB, 0,
                                 [&](ArenaGrowCtx*, size_t) { return ppmd7_snap_warm_ws(s, threadWs()) == 0 ? OK : ERR; }) == OK) n++;
      }
    }
  return n;
}
// Read-touch every BUILT snapshot of the mask (PPMd arenas and primed-CM tables) so its pages are
// mapped in the calling process WITHOUT being copied: snapshots are shared read-only mappings (or,
// where shared memory is unavailable, the master's heap inherited copy-on-write), and a forked
// worker otherwise takes one minor fault per page on the first stream that reads them. Builds
// nothing (an unbuilt snapshot is skipped). For a forking server's worker, before it takes
// traffic. Returns the pages touched.
inline size_t prefaultSnapshots(unsigned typeMask) {
  Registry& R = Registry::get();
  size_t pages = 0;
  for (const uint8_t coder : {CODER_CM_PRIMED, CODER_PPMD})
    for (DictEntry* e : R.forType(typeMask, coder)) {
      if (coder == CODER_CM_PRIMED) {
#ifndef BOOM_PPT_TEST_RACY_PREFAULT
        // acquire: a snapshot another thread is building right now is simply not visible yet (skipped)
        // a PINNED copy, taken under the kind's lock: an idle-snapshot eviction cannot free it while it is read
        std::shared_ptr<cm::Model> m; std::shared_ptr<cm::ModelHx> h;
        { std::lock_guard<std::mutex> g(e->km[KIND_CM]); m = e->cmSnap; }
        { std::lock_guard<std::mutex> g(e->km[KIND_HX]); h = e->hxSnap; }  // never built here
        if (m) pages += m->prefaultRead();
        if (h) pages += h->prefaultRead();
      } else {
        std::shared_ptr<boom_ppmd7_snap> sp;
        { std::lock_guard<std::mutex> g(e->km[KIND_PPMD]); sp = e->snap; }
        if (sp) pages += ppmd7_snap_prefault(sp.get());
      }
#else  // TEST ONLY (make test-ppt-snapshot-race, the MUTANT): the pre-2026-11-21 plain reads; TSan must report them
        if (e->cmSnap) pages += e->cmSnap->prefaultRead();
        if (e->hxSnap) pages += e->hxSnap->prefaultRead();
      }
      else if (e->snap) pages += ppmd7_snap_prefault(e->snap.get());
#endif
    }
  return pages;
}
// Free the calling thread's PPMd working arena and its CM workspaces. The next primed stream
// on the thread re-allocates (and re-faults) them. Returns the bytes released (the arena's
// allocated size plus the workspaces' tables; the RESIDENT part is at most that).
inline size_t releaseThread() {
  ThreadCharge& t = threadCharge();
  std::lock_guard<std::mutex> g(t.m);  // a reclaiming thread never frees these concurrently
  boom_ppmd7_ws* ws = threadWs();
  const size_t b = ws->cap;
  ppmd7_ws_free(ws);
  const size_t r = b + cm::releaseWorkspaces();
  t.release();  // refund this thread's arena + workspace charges
  Registry::get().notifyAdmit();
  return r;
}

// ---- HTML component split (encoder side; the decoder only reads the table) -------
struct Seg { size_t off, len; int type; };  // type 0 script body, 1 style body
inline bool ieq(const uint8_t* b, const char* pat, size_t k) {
  for (size_t j = 0; j < k; j++) { uint8_t c = b[j]; if (c >= 'A' && c <= 'Z') c = static_cast<uint8_t>(c + 32); if (c != static_cast<uint8_t>(pat[j])) return false; }
  return true;
}
inline size_t findci(const uint8_t* b, size_t n, size_t from, const char* pat) {
  const size_t k = std::strlen(pat);
  for (size_t i = from; i + k <= n; i++) if (ieq(b + i, pat, k)) return i;
  return SIZE_MAX;
}
inline std::vector<Seg> htmlSplit(const uint8_t* b, size_t n) {
  std::vector<Seg> s; size_t i = 0;
  size_t na = SIZE_MAX - 1, nc = SIZE_MAX - 1;  // cached next "<script" / "<style" (>= i)
  while (i < n) {
    if (na == SIZE_MAX - 1 || (na != SIZE_MAX && na < i)) na = findci(b, n, i, "<script");
    if (nc == SIZE_MAX - 1 || (nc != SIZE_MAX && nc < i)) nc = findci(b, n, i, "<style");
    const size_t a = na, c = nc;
    if (a == SIZE_MAX && c == SIZE_MAX) break;
    size_t t; int ty; const char* close;
    if (c == SIZE_MAX || (a != SIZE_MAX && a < c)) { t = a; ty = 0; close = "</script"; } else { t = c; ty = 1; close = "</style"; }
    const size_t tl = ty ? 6 : 7;
    const uint8_t nx = t + tl < n ? b[t + tl] : 0;
    if (!(nx == '>' || nx == ' ' || nx == '\t' || nx == '\n' || nx == '\r' || nx == '/')) { i = t + 1; continue; }
    size_t gt = t; while (gt < n && b[gt] != '>') gt++;
    if (gt >= n) break;
    const size_t bs = gt + 1, be = findci(b, n, bs, close);
    if (be == SIZE_MAX) break;
    if (be > bs) s.push_back({bs, be - bs, ty});
    i = be + 1;
  }
  return s;
}

// ---- TOKPACK run detection (encoder heuristic; NOT part of the wire contract) -----
struct Run { size_t off, len; unsigned alpha; };
inline std::vector<Run> findRuns(const uint8_t* b, size_t n) {
  std::vector<Run> r; size_t i = 0;
  auto isStd = [](uint8_t c) { return alphaIndex(2, c) >= 0; };
  auto isUrl = [](uint8_t c) { return alphaIndex(3, c) >= 0; };
  auto b64ok = [&](size_t s, size_t len) {
    if (len < 64) return false;
    size_t d = 0, u = 0, l = 0;
    for (size_t k = s; k < s + len; k++) { const uint8_t c = b[k]; if (c >= '0' && c <= '9') d++; else if (c >= 'A' && c <= 'Z') u++; else if (c >= 'a' && c <= 'z') l++; }
    return d * 16 >= len && u * 8 >= len && l * 8 >= len;
  };
  auto hexRun = [&](size_t s, unsigned a) { size_t k = s; while (k < n && alphaIndex(a, b[k]) >= 0) k++; return k - s; };
  auto hexok = [&](size_t s, size_t len) {
    if (len < 32) return false;
    size_t d = 0; for (size_t k = s; k < s + len; k++) if (b[k] >= '0' && b[k] <= '9') d++;
    return d * 8 >= len && (len - d) * 8 >= len;
  };
  while (i < n) {
    const uint8_t c = b[i];
    if (!isStd(c) && !isUrl(c)) { i++; continue; }
    size_t j = i; while (j < n && isStd(b[j])) j++;
    size_t k = i; while (k < n && isUrl(b[k])) k++;
    const size_t ls = j - i, lu = k - i;
    const bool okS = b64ok(i, ls), okU = b64ok(i, lu);
    if (okS && (ls >= lu || !okU)) { r.push_back({i, ls, 2}); i += ls; continue; }
    if (okU) { r.push_back({i, lu, 3}); i += lu; continue; }
    const size_t h0 = hexRun(i, 0);
    if (hexok(i, h0)) { r.push_back({i, h0, 0}); i += h0; continue; }
    const size_t h1 = hexRun(i, 1);
    if (hexok(i, h1)) { r.push_back({i, h1, 1}); i += h1; continue; }
    i = (j > k ? j : k);  // skip the whole non-qualifying run (keeps the scan O(n))
  }
  return r;
}

// ---- LRD parse (rzip-style long-range dedupe; encoder heuristic) ------------------
struct Copy { size_t litGap, dist, len; };
inline void lrdParse(const uint8_t* in, size_t n, size_t minlen, std::vector<uint8_t>& lit, std::vector<Copy>& cp) {
  lit.clear(); cp.clear();
  const size_t H = minlen < 32 ? minlen : 32;
  const unsigned HB = 22; const uint32_t M = (1u << HB) - 1;
  std::vector<uint32_t> tab(static_cast<size_t>(1) << HB, 0);
  auto hashAt = [&](size_t i) {
    uint32_t h = 2166136261u;
    for (size_t k = 0; k < H; k++) { h ^= in[i + k]; h *= 16777619u; }
    return ((h >> (32 - HB)) ^ (h & M)) & M;
  };
  size_t ls = 0, i = 0;
  while (i + H <= n) {
    const uint32_t h = hashAt(i);
    size_t c = tab[h]; tab[h] = static_cast<uint32_t>(i + 1);
    if (c) {
      c--;
      if (std::memcmp(in + c, in + i, H) == 0) {
        size_t len = H; while (i + len < n && in[c + len] == in[i + len]) len++;
        size_t bk = 0; while (i - bk > ls && c - bk > 0 && in[c - bk - 1] == in[i - bk - 1]) bk++;
        if (len + bk >= minlen) {
          const size_t st = i - bk;
          lit.insert(lit.end(), in + ls, in + st);
          cp.push_back({st - ls, i - c, len + bk});
          for (size_t k = i + 1; k + H <= n && k < i + len; k += 16) tab[hashAt(k)] = static_cast<uint32_t>(k + 1);
          i += len; ls = i; continue;
        }
      }
    }
    i++;
  }
  lit.insert(lit.end(), in + ls, in + n);
}

// ---- encoder -----------------------------------------------------------------
// kind CODER_PPMD: dictId 0 => cold (order, memLog2); kind CODER_CM: hashBits from the literal length.
struct Coder { uint32_t dictId; unsigned order; unsigned memLog2; uint8_t kind = CODER_PPMD; };
// A coder's identity for request-path pruning (0 = none: a real coder never maps to 0, since PPMd
// has order >= 2 or dictId >= 1 and the CM kinds are non-zero).
inline uint32_t coderKey(const Coder& c) { return (static_cast<uint32_t>(c.kind) << 28) | (c.dictId << 8) | (c.order & 0xFFu); }
// Request-path PRUNING of the interactive tournament (encoder knob, never wire): which variants
// an input of at least ColdOrders::pruneMin bytes still builds. See encodeTournament.
enum : int { PRUNE_NONE = 0, PRUNE_CASCADE = 1, PRUNE_NO_LRD = 2, PRUNE_CASCADE_NO_LRD = 3, PRUNE_TF0 = 4 };
// Encoder knobs (not wire): cold PPMd orders per content type (frozen on val) and whether the
// CM v1 coder competes. cm: 0 = off (the frozen v1 default), 1 = CM joins every stream's
// tournament when the component is >= cmMin bytes, 2 = CM only (measurement).
struct ColdOrders {
  std::vector<unsigned> css{32}, js{32}, html{32, 64}, xml{32, 64};  // xml: frozen on the rss-win TRAIN split
  int cm = 0;
  size_t cmMin = 0;
  size_t cmPrimedMax = 65536;  // primed-CM entries compete only for components below this (priming matters for small inputs)
  // CM-HX v1 (coders 3 / 4) competes wherever CM v1 does: cold next to cold CM, and primed on every CM
  // entry with hashBits <= 19, right after that entry's CM v1 candidate (mirrors PrimedPpmdTextOptions.hx).
  // OFF by default until every decoder (C++, JS, Rust/WASM) has it, so no existing output changes.
  bool hx = false;
  // Record coders allowed (bit 1 << coder id; Registry::coders() for the FFI encoders). PPMd is always allowed.
  unsigned coderMask = 0x1Fu;
  int compact = 1;             // emit layout 3 when an unsplit, untransformed frame qualifies (smaller by ~4 B)
  // Encoder MODE (never wire). 0 = batch (pre-compression: best bytes, every candidate). 1 = interactive
  // (per-request): CM coders compete only when the whole input is <= INTERACTIVE_CM_MAX, so every frame
  // meets the decode rule max(size / 3 MB/s, 5 ms) measured on M1 (spec §19-§20).
  int interactive = 0;
  // Request-path pruning (boom_primed_text_encode_ex mode 2): 0 = never; otherwise inputs of at least
  // pruneMin bytes build only the variants `prune` names (PRUNE_*). Batch and plain interactive leave
  // it 0, so their frames are unchanged.
  int prune = PRUNE_NONE;
  size_t pruneMin = 0;
  const std::vector<unsigned>& of(unsigned t) const { return t == TYPE_CSS ? css : t == TYPE_JS ? js : t == TYPE_XML ? xml : html; }
};

// Candidate score inside one stream (0x28 framed-size ranking, 2026-11-17; identical in Rust
// plugins/rust/src/ppmd/ppt_enc.rs candidate_score and JS src/primed-ppmd-text.ts pptCandidateScore).
// `framed` is true only when the stream is the frame's SINGLE record, tf == 0 and compact is on: the
// one case where the coder choice decides whether the frame compacts. There the score is the final
// frame length minus the part every candidate shares (magic, version, flag, layout, varint(n), crc):
//   compactable (PPMd / primed CM or CM-HX with dictId 1..15, or cold CM / CM-HX): 1 selector byte + payload
//   otherwise (layout 1/2): transforms byte + coder byte (layout 2, non-PPMd kind) + prefix
//                           + varint(plen) + payload
// prefix = hashBits byte (cold CM / CM-HX), else varint(dictId) [+ order + memLog2 when dictId 0].
// Without it a dictId >= 16 candidate could win on a smaller stream yet lose compactness and make the
// FRAME larger. Not framed (split / transformed / multi-record): the payload length, as before.
inline size_t candidateScore(bool framed, uint8_t kind, uint32_t dictId, size_t plen) {
#ifdef BOOM_PPT_STREAM_RANK_MUTATION
  framed = false;  // test-only mutation (make test-ppt-framed-rank): the pre-2026-11-17 stream ranking
#endif
  if (!framed) return plen;
  if (coldCmKind(kind) || (dictId >= 1 && dictId <= 15)) return 1 + plen;  // cold CM / CM-HX always compact
  const size_t coderByte = kind != CODER_PPMD ? 1 : 0;
  const size_t prefix = coldCmKind(kind) ? 1 : varLen(dictId) + (dictId == 0 ? 2 : 0);
  return 1 + coderByte + prefix + varLen(plen) + plen;
}
// The PPMd abort-early ceiling for a candidate: the LARGEST payload whose score does not exceed
// `bestScore` (ppmd7 max_out lets exactly max_out bytes through). Not linear, since varint(plen)
// grows with plen. 0 when no payload length >= 1 fits (the candidate cannot win; callers skip it).
inline size_t maxPayloadFor(bool framed, uint8_t kind, uint32_t dictId, size_t bestScore) {
  if (bestScore == 0) return 0;
  size_t p = bestScore;  // score(p) >= p + (framed ? 1 : 0), so nothing above bestScore fits
  while (p > 0 && candidateScore(framed, kind, dictId, p) > bestScore) {
    const size_t over = candidateScore(framed, kind, dictId, p) - bestScore;
    p = over < p ? p - over : 0;  // score is strictly increasing in plen with unit-or-more steps
  }
  return p;
}
// The literal stream a component becomes under (transforms, lrdMin): TOKPACK, then LRD (shared by encodeStream
// and the snapshot-major prefetch, so both score exactly the same bytes).
struct LitStream {
  std::vector<uint8_t> c1, side, lit; std::vector<Run> runs; std::vector<Copy> cps;
  const uint8_t* p = nullptr; size_t n = 0;
};
inline void buildLits(const uint8_t* C, size_t L, uint8_t tf, size_t lrdMin, LitStream& s) {
  const uint8_t* body = C; size_t bodyLen = L;
  if (tf & T_TOKPACK) {
    s.runs = findRuns(C, L);
    size_t p = 0; uint64_t acc = 0; int nb = 0;
    for (const auto& r : s.runs) {
      s.c1.insert(s.c1.end(), C + p, C + r.off);
      for (size_t k = r.off; k < r.off + r.len; k++) {
        acc = (acc << alphaBits(r.alpha)) | static_cast<unsigned>(alphaIndex(r.alpha, C[k]));
        nb += alphaBits(r.alpha);
        while (nb >= 8) { s.side.push_back(static_cast<uint8_t>(acc >> (nb - 8))); nb -= 8; }
      }
      p = r.off + r.len;
    }
    if (nb) s.side.push_back(static_cast<uint8_t>((acc << (8 - nb)) & 0xFF));
    s.c1.insert(s.c1.end(), C + p, C + L);
    body = s.c1.data(); bodyLen = s.c1.size();
  }
  s.p = body; s.n = bodyLen;
  if (tf & T_LRD) { lrdParse(body, bodyLen, lrdMin, s.lit, s.cps); s.p = s.lit.data(); s.n = s.lit.size(); }
}
// One PRIMED candidate (primed PPMd, CM v1, CM-HX) on a literal stream. 0 = encoded into tmp; 1 = the memory cap
// refused it (the caller counts the skip); 2 = any other failure (not counted). maxOut: primed PPMd only (the
// early-out against the current best; 0 = none).
inline bool isPrimedCoder(const Coder& cd) { return primedCmKind(cd.kind) || (cd.kind == CODER_PPMD && cd.dictId != 0); }
inline int primedCandidate(const Coder& cd, const uint8_t* litp, size_t litLen, size_t maxOut, std::vector<uint8_t>& tmp) {
  PinScope pins;  // the candidate's snapshot is pinned while it is scored, and idle again after
  if (cd.kind == CODER_CM_PRIMED) {
    DictEntry* e = Registry::get().find(cd.dictId);
    bool cap = false;
    const cm::Model* snap = e ? Registry::cmSnapOf(e, &cap) : nullptr;
    if (!snap) return cap ? 1 : 2;
    if (chargeWorkspace(e->id, *snap, cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)) != OK) return 1;
    cm::encodePrimed(*snap, litp, litLen, tmp);
    return 0;
  }
  if (cd.kind == CODER_HX_PRIMED) {
    DictEntry* e = Registry::get().find(cd.dictId);
    bool cap = false;
    const cm::ModelHx* snap = e ? Registry::hxSnapOf(e, &cap) : nullptr;
    if (!snap) return cap ? 1 : 2;
    if (chargeWorkspace(e->id, *snap, cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)) != OK) return 1;
    cm::encodePrimed(*snap, litp, litLen, tmp);
    return 0;
  }
  bool pcap = false;
  unsigned ml = cd.memLog2;
  if (!ppmdEncode(cd.dictId, cd.order, ml, litp, litLen, tmp, maxOut, &pcap)) return pcap ? 1 : 2;
  return 0;
}
// PER-ENCODE CANDIDATE CACHE (2026-11-23, lead decision (b)): the tournament scores the same literal stream with the
// same primed coder in several places, and in an order that alternates snapshots (whole vs split, every component,
// every variant), so under the cap one encode used to evict and rebuild the same model many times (m1-run #531:
// 12-20 evictions per census HTML file). encodeTournament now PREFETCHES every primed job it will score, grouped
// SNAPSHOT-MAJOR (each model made resident once per phase), into this cache; encodeStream reads it. The
// tournament's control flow and tie-break order are unchanged, and a cached primed PPMd result emulates the maxOut
// early-out exactly (out > maxOut fails, as the sink does), so the frames are byte-identical.
struct CandCache {
  struct R { uint32_t key; uint64_t h; size_t n; int st; std::vector<uint8_t> out; };
  std::vector<R> v;
  static uint64_t hash(const uint8_t* p, size_t n) {
    uint64_t h = 1469598103934665603ull;
    for (size_t i = 0; i < n; i++) { h ^= p[i]; h *= 1099511628211ull; }
    return h ^ (static_cast<uint64_t>(crc32(p, n)) << 32);
  }
  const R* find(uint32_t key, uint64_t h, size_t n) const {
    for (const auto& r : v) if (r.key == key && r.h == h && r.n == n) return &r;
    return nullptr;
  }
};
inline CandCache*& candCache() { thread_local CandCache* c = nullptr; return c; }
struct CandCacheScope {
  CandCache c; CandCache* prev;
  CandCacheScope() : prev(candCache()) { if (!prev) candCache() = &c; }
  ~CandCacheScope() { if (!prev) candCache() = nullptr; }
};
// Score every (literal stream, primed coder) job snapshot-major into the cache (jobs already cached are skipped).
struct PrimedJob { std::shared_ptr<LitStream> lits; std::vector<Coder> coders; };
inline void prefetchPrimed(const std::vector<PrimedJob>& jobs) {
  CandCache* cc = candCache();
  if (!cc) return;
#ifdef BOOM_PPT_TEST_NO_PREFETCH  // TEST ONLY: the MUTANT that scores candidates in tournament order (no grouping)
  (void)jobs; return;
#endif
  std::vector<uint64_t> order;  // snapshot keys (kind, dictId) in first-appearance order
  for (const auto& j : jobs) for (const auto& cd : j.coders) {
    if (!isPrimedCoder(cd)) continue;
    const uint64_t k = (static_cast<uint64_t>(cd.kind) << 32) | cd.dictId;
    if (std::find(order.begin(), order.end(), k) == order.end()) order.push_back(k);
  }
  for (uint64_t k : order)
    for (const auto& j : jobs) {
      const uint64_t h = CandCache::hash(j.lits->p, j.lits->n);
      for (const auto& cd : j.coders) {
        if (!isPrimedCoder(cd) || ((static_cast<uint64_t>(cd.kind) << 32) | cd.dictId) != k) continue;
        if (cc->find(coderKey(cd), h, j.lits->n)) continue;
        CandCache::R r{coderKey(cd), h, j.lits->n, 0, {}};
        r.st = primedCandidate(cd, j.lits->p, j.lits->n, 0, r.out);
#ifdef BOOM_PPT_TEST_POISON_CACHE  // TEST ONLY: a POISONED cache entry (what scoring freed memory produced): the
        // self-check on the finished frame must refuse it (test-ppt-drift-poison), never emit it
        if (r.st == 0 && primedCmKind(cd.kind) && r.out.size() > 16) r.out[r.out.size() / 2] ^= 0x5A;
#endif
        cc->v.push_back(std::move(r));
      }
    }
}

// Build one stream record for component C under (transforms, lrdMin) with the BEST coder in `coders`.
// `out` is the record WITHOUT the layout-2 coder byte; `kind` reports the winning coder.
// `cost` reports the primed-restore charge of the winning coder (its blob size; 0 for cold).
inline bool encodeStream(const uint8_t* C, size_t L, uint8_t tf, size_t lrdMin, const std::vector<Coder>& coders,
                         std::vector<uint8_t>& out, uint8_t& kind, size_t& cost, uint32_t* wonKey = nullptr,
                         bool framed = false) {
  out.clear(); kind = CODER_PPMD; cost = 0;
  if (wonKey) *wonKey = 0;
  if (L == 0) return true;  // empty component: no record (its length is derived, never sent)
  LitStream ls; buildLits(C, L, tf, lrdMin, ls);
  const std::vector<Run>& runs = ls.runs; const std::vector<uint8_t>& side = ls.side; const std::vector<Copy>& cps = ls.cps;
  const uint8_t* litp = ls.p; const size_t litLen = ls.n;
  CandCache* cc = candCache();
  const uint64_t lh = cc ? CandCache::hash(litp, litLen) : 0;
  // best coder for the literal stream
  std::vector<uint8_t> best, tmp; const Coder* bc = nullptr; unsigned bestMl = 0; size_t bestScore = 0;
  for (const auto& cd : coders) {
    if (isPrimedCoder(cd)) {
      // primed PPMd aborts as soon as it would score above the incumbent (framed-rank: the largest payload whose
      // score is <= bestScore); a cached result emulates that ceiling exactly (out > maxOut fails, as the sink does)
      size_t maxOut = 0;
      if (cd.kind == CODER_PPMD && bc) { maxOut = maxPayloadFor(framed, cd.kind, cd.dictId, bestScore); if (maxOut == 0) continue; }
      const CandCache::R* hit = cc ? cc->find(coderKey(cd), lh, litLen) : nullptr;
      int st;
      if (hit) {
        st = hit->st;
        if (st == 0) { tmp = hit->out; if (maxOut && tmp.size() > maxOut) st = 2; }  // the sink's early-out, exactly
      } else {
        st = primedCandidate(cd, litp, litLen, maxOut, tmp);
      }
      if (st == 1) Registry::get().countSkip(cd.kind == CODER_CM_PRIMED ? Registry::SKIP_CM : cd.kind == CODER_HX_PRIMED ? Registry::SKIP_HX : Registry::SKIP_PPMD);
      if (st != 0) continue;  // capped (counted) or failed: skipped
    } else if (cd.kind == CODER_CM) {
      cm::encode(litp, litLen, cm::cmHashCap(litLen), tmp);
    } else if (cd.kind == CODER_HX) {
      cm::encodeHx(litp, litLen, cm::hxHashCap(litLen), tmp);
    }
    if (cmKind(cd.kind) && !cm::workOk(litLen, tmp.size())) continue;  // never emit a record our decoder would refuse
    unsigned ml = cd.memLog2;
    if (cd.kind == CODER_PPMD) {
      if (cd.dictId == 0) {  // cold PPMd (primed PPMd was scored above, through the cache)
        // Abort as soon as the FIRST encode (before the cold-arena step-down) would score above the
        // incumbent: maxOut = the largest payload whose score is <= bestScore.
        size_t maxOut = 0;
        if (bc) { maxOut = maxPayloadFor(framed, cd.kind, cd.dictId, bestScore); if (maxOut == 0) continue; }
        if (!ppmdEncode(cd.dictId, cd.order, ml, litp, litLen, tmp, maxOut)) continue;
      }
      if (bc && candidateScore(framed, cd.kind, cd.dictId, tmp.size()) > bestScore) continue;
      // cold arena must fit arenaMaxFor(frame bytes); the payload alone is a conservative stand-in
      bool ok = true;
      while (ok && cd.dictId == 0 && ml > 0 && ((static_cast<size_t>(1) << 20) << ml) > arenaMaxFor(tmp.size())) {
        --ml;
        ok = ppmdEncode(cd.dictId, cd.order, ml, litp, litLen, tmp, 0);
      }
      if (!ok || (cd.dictId == 0 && ((static_cast<size_t>(1) << 20) << ml) > arenaMaxFor(tmp.size()))) continue;
    }
    const bool primed = primedCmKind(cd.kind) || (cd.kind == CODER_PPMD && cd.dictId != 0);
    if (primed && litLen > 0 && tmp.size() < PRIMED_MIN_PAYLOAD) continue;  // the decoder refuses near-free restores
    const size_t sc = candidateScore(framed, cd.kind, cd.dictId, tmp.size());
    if (!bc || sc < bestScore) { best.swap(tmp); bc = &cd; bestMl = ml; bestScore = sc; }
  }
  if (!bc) return false;
  kind = bc->kind;
  if (wonKey) *wonKey = coderKey(*bc);
  if (primedCmKind(bc->kind) || (bc->kind == CODER_PPMD && bc->dictId != 0)) {
    DictEntry* e = Registry::get().find(bc->dictId);
    cost = e ? e->bytes.size() : 0;
  }
  if (coldCmKind(bc->kind)) {
    out.push_back(static_cast<uint8_t>(coldCap(bc->kind, litLen)));
  } else if (primedCmKind(bc->kind)) {
    putVar(out, bc->dictId);
  } else {
    putVar(out, bc->dictId);
    if (bc->dictId == 0) { out.push_back(static_cast<uint8_t>(bc->order)); out.push_back(static_cast<uint8_t>(bestMl)); }
  }
  if (tf & T_TOKPACK) {
    putVar(out, runs.size());
    size_t p = 0;
    for (const auto& r : runs) { putVar(out, r.off - p); out.push_back(static_cast<uint8_t>(r.alpha)); putVar(out, r.len); p = r.off + r.len; }
    out.insert(out.end(), side.begin(), side.end());
  }
  if (tf & T_LRD) {
    putVar(out, cps.size());
    for (const auto& c : cps) { putVar(out, c.litGap); putVar(out, c.dist); putVar(out, c.len); }
  }
  putVar(out, best.size());
  out.insert(out.end(), best.begin(), best.end());
  return true;
}

inline void header(std::vector<uint8_t>& f, uint8_t tf, const uint8_t* in, size_t n) {
  const uint8_t h[6] = {0x42, 0x4F, 0x4F, 0x4D, 0x02, FLAG};
  f.assign(h, h + 6); f.push_back(LAYOUT); f.push_back(tf);
  putVar(f, n);
  const uint32_t c = crc32(in, n);
  for (int k = 0; k < 4; k++) f.push_back(static_cast<uint8_t>(c >> (8 * k)));
}

// ColdOrders of the FFI request encoders (boom_primed_text_encode_ex modes 0-2) under the process-wide coder
// mask: CM v1 / CM-HX compete only where their bits are set.
inline ColdOrders policyOrders(int mode) {
  ColdOrders co;
  const unsigned m = Registry::get().coders();
  co.coderMask = m;
  co.cm = (m & ((1u << CODER_CM) | (1u << CODER_CM_PRIMED) | (1u << CODER_HX) | (1u << CODER_HX_PRIMED))) ? 1 : 0;
  co.hx = (m & ((1u << CODER_HX) | (1u << CODER_HX_PRIMED))) != 0;
  co.interactive = mode != 0;
  return co;
}

// Coders for a component: the registry dicts for that type + cold at the given orders.
inline std::vector<Coder> codersFor(unsigned typeBit, size_t L, const ColdOrders& cold) {
  std::vector<Coder> v;
  if (cold.cm != 2) {
    for (auto* e : Registry::get().forType(typeBit)) if (L >= e->minLen) v.push_back({e->id, e->order, 0});
    for (unsigned o : cold.of(typeBit)) v.push_back({0, o, memLog2For(L, o)});
  }
  if (cold.cm == 2 || (cold.cm == 1 && L >= cold.cmMin)) {
    v.push_back({0, 0, 0, CODER_CM});
    if (cold.hx) v.push_back({0, 0, 0, CODER_HX});
  }
  if (cold.cm != 0 && L < cold.cmPrimedMax)
    for (auto* e : Registry::get().forType(typeBit, CODER_CM_PRIMED)) {
      v.push_back({e->id, 0, 0, CODER_CM_PRIMED});
      if (cold.hx && e->hashBits <= cm::HX_MAX_HASH_BITS) v.push_back({e->id, 0, 0, CODER_HX_PRIMED});
    }
  if ((cold.coderMask & 0x1Fu) != 0x1Fu) {  // the process-wide coder mask (boom_primed_text_set_coders)
    std::vector<Coder> f;
    for (const auto& c : v) if (c.kind == CODER_PPMD || ((cold.coderMask >> c.kind) & 1u)) f.push_back(c);
    v.swap(f);
  }
  return v;
}

// Encode with explicit transforms. `typeBit` picks the dict candidates for unsplit input;
// with T_SPLIT the components use JS / CSS / HTML candidates respectively.
// pin[slot] (optional, 0 = none): restrict component `slot` (split: 0 script, 1 style, 2 markup;
// unsplit: 0) to the coder with that coderKey. won[slot] (optional) receives each winner's key.
inline std::vector<Coder> pinned(std::vector<Coder> v, uint32_t key) {
  if (!key) return v;
  std::vector<Coder> r;
  for (const auto& c : v) if (coderKey(c) == key) r.push_back(c);
  return r.empty() ? v : r;
}
inline bool encodeWith(const uint8_t* in, size_t n, uint8_t tf, size_t lrdMin, unsigned typeBit,
                       const ColdOrders& coldOrdersIn, std::vector<uint8_t>& frame,
                       const uint32_t* pin = nullptr, uint32_t* won = nullptr) {
  ColdOrders coldOrders = coldOrdersIn;
  if (coldOrders.interactive && n > INTERACTIVE_CM_MAX) coldOrders.cm = 0;  // interactive: no CM above the ceiling
  if (n == 0 || (tf & ~T_KNOWN)) return false;
  header(frame, tf, in, n);
  std::vector<uint8_t> rec;
  // Records are collected first: the layout byte (and so each record's prefix) depends on
  // whether ANY stream chose CM.
  std::vector<std::vector<uint8_t>> recs; std::vector<uint8_t> kinds; uint8_t kind = CODER_PPMD;
  size_t cost = 0, primedCost = 0;
  if (tf & T_SPLIT) {
    const auto segs = htmlSplit(in, n);
    std::vector<uint8_t> comp[3];
    putVar(frame, segs.size());
    size_t p = 0;
    for (const auto& s : segs) {
      putVar(frame, s.off - p); putVar(frame, (static_cast<uint64_t>(s.len) << 1) | static_cast<unsigned>(s.type));
      comp[2].insert(comp[2].end(), in + p, in + s.off);
      comp[s.type].insert(comp[s.type].end(), in + s.off, in + s.off + s.len);
      p = s.off + s.len;
    }
    comp[2].insert(comp[2].end(), in + p, in + n);
    const unsigned tb[3] = {TYPE_JS, TYPE_CSS, TYPE_HTML};
    for (int k = 0; k < 3; k++) {
      if (comp[k].empty()) continue;  // empty component: no record
      if (!encodeStream(comp[k].data(), comp[k].size(), tf, lrdMin, pinned(codersFor(tb[k], comp[k].size(), coldOrders), pin ? pin[k] : 0),
                        rec, kind, cost, won ? &won[k] : nullptr)) return false;
      recs.push_back(rec); kinds.push_back(kind); primedCost += cost;
    }
  } else {
    if (!encodeStream(in, n, tf, lrdMin, pinned(codersFor(typeBit, n, coldOrders), pin ? pin[0] : 0), rec, kind, cost,
                      won ? &won[0] : nullptr, coldOrders.compact && tf == 0)) return false;
    recs.push_back(rec); kinds.push_back(kind); primedCost += cost;
  }
  bool anyCm = false;
  for (uint8_t k : kinds) anyCm |= k != CODER_PPMD;
  frame[6] = anyCm ? LAYOUT_CODER : LAYOUT;
  for (size_t k = 0; k < recs.size(); k++) {
    if (anyCm) frame.push_back(kinds[k]);
    frame.insert(frame.end(), recs[k].begin(), recs[k].end());
  }
  // Never emit a frame our own decoder would refuse: the amplification bound is part of the
  // wire definition, so a ratio above AMP_K (e.g. a repeat-padded stress page) is unencodable.
  // ...and never one whose primed restores exceed its own restore budget (an unsplit frame has one
  // record and always fits PRIMED_FLOOR, so the tournament always keeps a legal candidate).
  if (budgetFor(frame.size()) < n || primedCost > primedBudgetFor(frame.size())) return false;
  if (coldOrders.compact && tf == 0 && recs.size() == 1) {
    // Re-frame the single record compactly when its coder qualifies (see LAYOUT_COMPACT).
    Reader rr(recs[0].data(), recs[0].size());
    uint32_t id = 0; bool ok = true;
    if (coldCmKind(kinds[0])) { ok = rr.u8() == coldCap(kinds[0], n); }  // compact cold CM implies the cap
    else { id = static_cast<uint32_t>(rr.var()); ok = id >= 1 && id <= 15; }
    const uint64_t plen = rr.var();
    if (ok && !rr.bad && plen == rr.n - rr.i) {
      std::vector<uint8_t> c = {0x42, 0x4F, 0x4F, 0x4D, 0x02, FLAG, LAYOUT_COMPACT};
      putVar(c, n);
      for (int k = 0; k < 4; k++) c.push_back(frame[8 + varLen(n) + k]);  // the same crc32 (LE)
      c.push_back(static_cast<uint8_t>((kinds[0] << 4) | id));
      c.insert(c.end(), recs[0].begin() + rr.i, recs[0].end());
      if (budgetFor(c.size()) >= n && primedCost <= primedBudgetFor(c.size())) frame.swap(c);
    }
  }
  return true;
}

// The primed jobs encodeWith(in, n, tf, lrdMin, typeBit, coldOrders, pin) will score: one per component with a
// primed coder (the same components, coders and literal bytes encodeWith / encodeStream build).
inline void variantJobs(const uint8_t* in, size_t n, uint8_t tf, size_t lrdMin, unsigned typeBit, const ColdOrders& coIn,
                        const uint32_t* pin, std::vector<PrimedJob>& jobs) {
  ColdOrders co = coIn;
  if (co.interactive && n > INTERACTIVE_CM_MAX) co.cm = 0;  // as encodeWith
  if (n == 0 || (tf & ~T_KNOWN)) return;
  auto add = [&](const uint8_t* c, size_t len, unsigned tb, int slot) {
    if (len == 0) return;
    PrimedJob j; j.coders = pinned(codersFor(tb, len, co), pin ? pin[slot] : 0);
    bool any = false; for (const auto& cd : j.coders) any |= isPrimedCoder(cd);
    if (!any) return;
    j.lits = std::make_shared<LitStream>(); buildLits(c, len, tf, lrdMin, *j.lits);
#ifndef BOOM_PPT_TEST_LITS_BORROW  // TEST ONLY: the MUTANT that keeps the borrowed pointer (heap-use-after-free)
    // OWN the bytes. With no TOKPACK and no LRD, buildLits leaves p pointing at the caller's component: for a SPLIT
    // variant that is comp[k] below, a vector local to this function, freed before prefetchPrimed scores the job.
    // Scoring freed memory cached an encoding of whatever bytes the heap held then under the hash of the true
    // ones: 0x28 batch frames drifted (13,281 -> 13,306 / 14,347 B on html_0) and some failed their own self-check
    // (m1-run #638 / #649 / #652; the shipped 05632c55 predates the prefetch, 746e77ef).
    if (j.lits->p == c) { j.lits->c1.assign(c, c + len); j.lits->p = j.lits->c1.data(); }
#endif
    jobs.push_back(std::move(j));
  };
  if (tf & T_SPLIT) {
    const auto segs = htmlSplit(in, n);
    std::vector<uint8_t> comp[3];
    size_t p = 0;
    for (const auto& sg : segs) {
      comp[2].insert(comp[2].end(), in + p, in + sg.off);
      comp[sg.type].insert(comp[sg.type].end(), in + sg.off, in + sg.off + sg.len);
      p = sg.off + sg.len;
    }
    comp[2].insert(comp[2].end(), in + p, in + n);
    const unsigned tb[3] = {TYPE_JS, TYPE_CSS, TYPE_HTML};
    for (int k = 0; k < 3; k++) add(comp[k].data(), comp[k].size(), tb[k], k);
  } else {
    add(in, n, typeBit, 0);
  }
}

// Tournament: every (split, tokpack, lrdMin) combination x every coder per component;
// keeps the smallest frame. Each candidate is a COMPLETE frame; the caller decides whether
// it beats the incumbent (min() routing, never a regression). Returns false if none built.
struct Best { size_t size = 0; uint8_t tf = 0; size_t lrdMin = 0; std::vector<std::pair<std::string, size_t>> all; };
inline bool encodeTournament(const uint8_t* in, size_t n, unsigned typeBit, const ColdOrders& coldOrders,
                             const std::vector<size_t>& lrdMins, std::vector<uint8_t>& frame, Best* info) {
  // lrdMins: LRD thresholds tried (encoder knob). The fleet default {512} was frozen on the
  // validation split (docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md).
  //
  // Request-path PRUNING (coldOrders.prune, inputs >= coldOrders.pruneMin only). A variant family is
  // the unsplit or the SPLIT tournament; its BASE variant is the one without TOKPACK / LRD.
  //   PRUNE_TF0             only tf = 0 (unsplit, untransformed), every coder
  //   PRUNE_NO_LRD          every variant without LRD, every coder
  //   PRUNE_CASCADE         each family's base variant with every coder, then the family's other
  //                         variants with ONLY the coder that won each component of the base
  //   PRUNE_CASCADE_NO_LRD  PRUNE_CASCADE without the LRD variants
  // The loop order already builds a family's base variant first (tp = 0, li = 0).
  EncoderScope enc;  // the encoder's own snapshot rebuilds are free (only a decoder rebuild spends credit)
  bool have = false; std::vector<uint8_t> f;
  const bool anyRuns = !findRuns(in, n).empty();
  std::vector<uint8_t> scratchLit; std::vector<Copy> scratchCp;
  const int pr = (coldOrders.prune != PRUNE_NONE && coldOrders.pruneMin && n >= coldOrders.pruneMin) ? coldOrders.prune : PRUNE_NONE;
  const bool cascade = pr == PRUNE_CASCADE || pr == PRUNE_CASCADE_NO_LRD;
  uint32_t fam[2][3] = {{0, 0, 0}, {0, 0, 0}};  // per family: the base variant's winning coder per component
  // SNAPSHOT-MAJOR PREFETCH (CandCache): phase A scores every variant that runs with all its coders (every variant;
  // under a cascade only each family's base), grouped by snapshot; phase B (cascade) scores each family's other
  // variants with the coder its base chose, once that base has run. Same jobs, same bytes, fewer rebuilds.
  CandCacheScope candScope;
  InteractiveEncodeScope interactiveScope(coldOrders.interactive != 0);
  auto runsVariant = [&](int split, int tp, size_t li, size_t& m) {
    if (pr == PRUNE_TF0 && (split || tp || li)) return false;
    if ((pr == PRUNE_NO_LRD || pr == PRUNE_CASCADE_NO_LRD) && li) return false;
    m = li ? lrdMins[li - 1] : 0;
    if (m) { lrdParse(in, n, m, scratchLit, scratchCp); if (scratchCp.empty()) return false; }
    return true;
  };
  auto tfOf = [](int split, int tp, size_t m) { return static_cast<uint8_t>((split ? T_SPLIT : 0) | (tp ? T_TOKPACK : 0) | (m ? T_LRD : 0)); };
  {
    std::vector<PrimedJob> jobs;
    for (int split = 0; split < ((typeBit & TYPE_HTML) ? 2 : 1); split++)
      for (int tp = 0; tp < (anyRuns ? 2 : 1); tp++)
        for (size_t li = 0; li <= lrdMins.size(); li++) {
          size_t m = 0;
          if ((cascade && (tp || li)) || !runsVariant(split, tp, li, m)) continue;
          variantJobs(in, n, tfOf(split, tp, m), m ? m : LRD_MIN, typeBit, coldOrders, nullptr, jobs);
        }
    prefetchPrimed(jobs);
  }
  bool phaseB[2] = {false, false};
  for (int split = 0; split < ((typeBit & TYPE_HTML) ? 2 : 1); split++)
    for (int tp = 0; tp < (anyRuns ? 2 : 1); tp++)
      for (size_t li = 0; li <= lrdMins.size(); li++) {
        if (pr == PRUNE_TF0 && (split || tp || li)) continue;
        if ((pr == PRUNE_NO_LRD || pr == PRUNE_CASCADE_NO_LRD) && li) continue;
        const size_t m = li ? lrdMins[li - 1] : 0;
        if (m) { lrdParse(in, n, m, scratchLit, scratchCp); if (scratchCp.empty()) continue; }
        const uint8_t tf = static_cast<uint8_t>((split ? T_SPLIT : 0) | (tp ? T_TOKPACK : 0) | (m ? T_LRD : 0));
        const bool base = !tp && !li;
        if (cascade && !base && !phaseB[split]) {  // phase B: this family's base has run, so fam[split] is known
          phaseB[split] = true;
          std::vector<PrimedJob> jobs;
          for (int tp2 = 0; tp2 < (anyRuns ? 2 : 1); tp2++)
            for (size_t li2 = 0; li2 <= lrdMins.size(); li2++) {
              size_t m2 = 0;
              if ((!tp2 && !li2) || !runsVariant(split, tp2, li2, m2)) continue;
              variantJobs(in, n, tfOf(split, tp2, m2), m2 ? m2 : LRD_MIN, typeBit, coldOrders, fam[split], jobs);
            }
          prefetchPrimed(jobs);
          if (m) lrdParse(in, n, m, scratchLit, scratchCp);  // runsVariant reused the scratch buffers
        }
        if (!encodeWith(in, n, tf, m ? m : LRD_MIN, typeBit, coldOrders, f,
                        cascade && !base ? fam[split] : nullptr, cascade && base ? fam[split] : nullptr)) continue;
        if (info) info->all.emplace_back(std::to_string(tf) + "/" + std::to_string(m), f.size());
        if (!have || f.size() < frame.size()) { frame.swap(f); have = true; if (info) { info->size = frame.size(); info->tf = tf; info->lrdMin = m; } }
      }
  return have;
}

inline int decode(const uint8_t* f, size_t n, std::vector<uint8_t>& out);

// The encoder's self-check: decode a finished frame as an independent decoder would (primed CM
// streams on a FRESH snapshot copy, see cm::FreshPrimedScope) and compare it with the input.
// Why the LAST self-check on this thread failed (diagnosis: a failed self-check makes encodeBest re-run without CM,
// so an encode can differ with no candidate skipped). rc = the decode's return code (or -100 for a byte mismatch);
// why = the refusal text at that moment. selfCheckFailures() counts them process-wide.
struct SelfCheckInfo { int rc = OK; std::string why; };
inline SelfCheckInfo& lastSelfCheck() { thread_local SelfCheckInfo i; return i; }
inline std::atomic<uint64_t>& selfCheckFailures() { static std::atomic<uint64_t> n{0}; return n; }
inline int dictIds(const uint8_t* f, size_t n, std::vector<uint32_t>& ids);  // defined below; named in a self-check failure
inline bool roundTrips(const std::vector<uint8_t>& frame, const uint8_t* in, size_t n) {
  cm::FreshPrimedScope fresh;
  std::vector<uint8_t> back;
  const int rc = decode(frame.data(), frame.size(), back);
  const bool ok = rc == OK && back.size() == n && std::memcmp(back.data(), in, n) == 0;
  if (!ok) {
    lastSelfCheck().rc = rc == OK ? -100 : rc;
    lastSelfCheck().why = Registry::lastRefusal();
    if (rc == OK) {  // a WRONG decode: name the first differing byte, the frame's layout / transforms and its dictionaries
      size_t at = 0; while (at < n && at < back.size() && back[at] == in[at]) at++;
      std::vector<uint32_t> ids; dictIds(frame.data(), frame.size(), ids);
      std::string d; for (uint32_t x : ids) d += std::to_string(x) + " ";
      lastSelfCheck().why += "WRONG BYTES at offset " + std::to_string(at) + " of " + std::to_string(n) + "; layout " + std::to_string(frame[6]) +
                             " tf " + std::to_string(frame.size() > 7 ? frame[7] : 0) + " dictIds " + d;
    }
    selfCheckFailures()++;
  }
  return ok;
}

// Encode with the full tournament, and NEVER emit a frame that does not decode back to the
// input. A frame with a CM record (layout 2, or a compact CM selector) is decoded before it is
// returned; if it fails, the tournament re-runs with CM off (PPMd only: the same wire format,
// layout 1, no CM record). 2026-11-16: an undo-journal leak in the primed CM workspace made 14 of
// 3,385 real web-top5000 inputs emit frames their own decoder rejected. A frame that passes the
// check is returned untouched, so output is byte-identical whenever CM was already correct.
inline bool encodeBest(const uint8_t* in, size_t n, unsigned typeBit, const ColdOrders& coldOrders,
                       const std::vector<size_t>& lrdMins, std::vector<uint8_t>& frame, Best* info = nullptr) {
  EncoderScope enc;  // includes the self-check decode below
  InteractiveEncodeScope interactive(coldOrders.interactive != 0);  // its self-check rebuilds are charged to the bucket
  if (!encodeTournament(in, n, typeBit, coldOrders, lrdMins, frame, info)) return false;
  // EVERY frame is decoded before it is returned (2026-11-17). Until then a layout-1 frame
  // (PPMd records only) skipped the check, so a broken primed-PPMd RESTORE would have shipped
  // silently; the copy-on-write restore (ppmd7-dict/boom_ppmd7_snapshot.c) made that the path
  // to guard. A PPMd-only frame that fails is DECLINED (the caller falls back to its other
  // engines); a CM frame that fails re-runs the tournament with CM off, as before.
  if (roundTrips(frame, in, n)) return true;
  if (frame[6] == LAYOUT) { frame.clear(); return false; }  // layout 1 = PPMd records only
  ColdOrders noCm = coldOrders;
  noCm.cm = 0;
  if (info) *info = Best{};
  return encodeTournament(in, n, typeBit, noCm, lrdMins, frame, info) && roundTrips(frame, in, n);
}

// ---- decoder -----------------------------------------------------------------
// Decode one stream record of declared length L into out[0..L). `W` is not needed here:
// the caller has already bounded L <= origLen <= W.
// parseOnly: validate this record's STRUCTURE (header, tables, lengths, bounds) and skip its payload, without building
// or touching any model: decodeFrame's pre-pass, so a frame with trailing garbage (or any structural fault in a later
// record) is refused before a single snapshot build (lead 2026-11-24: a corrupt frame must not buy a ~1.3 s build).
inline int decodeStream(Reader& r, uint8_t layout, uint8_t tf, size_t L, uint8_t* out, size_t& primedLeft,
                        size_t minPayload = PRIMED_MIN_PAYLOAD, bool parseOnly = false) {  // minPayload: 8 B enveloped, TINY_MIN_PAYLOAD inside TINY
  PinScope pins;  // the record's snapshot is pinned while it decodes (a split frame pins one record at a time)
  uint8_t kind; unsigned cmBits = 0; uint32_t dictId = 0;
  if (layout == LAYOUT_COMPACT) {
    const uint8_t sel = r.u8();
    if (r.bad) return ERR;
    kind = static_cast<uint8_t>(sel >> 4);
    const unsigned low = sel & 15u;
    if (!knownCoder(kind)) return NOT_THIS;                                          // reserved coder: by name
    if (coldCmKind(kind)) { if (low) return ERR; cmBits = coldCap(kind, L); }        // hashBits implied by L
    else { if (low == 0) return ERR; dictId = low; }                                 // cold PPMd has no compact form
  } else {
    kind = layout == LAYOUT_CODER ? r.u8() : CODER_PPMD;
    if (r.bad) return ERR;
    if (!knownCoder(kind)) return NOT_THIS;  // reserved coder id: refuse by name
    if (coldCmKind(kind)) { cmBits = r.u8(); if (r.bad) return ERR; if (cmBits < cm::MIN_HASH_BITS) return ERR; }
    dictId = coldCmKind(kind) ? 0 : static_cast<uint32_t>(r.var());
  }
  if (primedCmKind(kind)) {
    if (r.bad || dictId == 0) return ERR;
    DictEntry* e = Registry::get().find(dictId);
    if (!e || e->coder != CODER_CM_PRIMED) return NO_DICT;  // named refusal: no primed-CM entry with that id
  }
  // Primed record: resolve its entry (named refusal if absent) and charge the restore BEFORE it happens.
  const bool primed = primedCmKind(kind) || (kind == CODER_PPMD && dictId != 0);
  DictEntry* pe = nullptr;
  if (primed) {
    if (r.bad) return ERR;
    pe = Registry::get().find(dictId);
    if (!pe || pe->coder != (primedCmKind(kind) ? CODER_CM_PRIMED : CODER_PPMD)) return NO_DICT;
    if (pe->bytes.size() > primedLeft) return BOMB;
    primedLeft -= pe->bytes.size();
  }
  unsigned order = 0, memLog2 = 0;
  if (kind == CODER_PPMD && dictId == 0) {
    order = r.u8(); memLog2 = r.u8();
    if (r.bad) return ERR;
    if (order < 2 || order > 64 || memLog2 > MAX_MEM_LOG2) return ERR;
    const size_t arena = (static_cast<size_t>(1) << 20) << memLog2;
    if (arena > arenaCapFor(L, order) || arena > arenaMaxFor(r.n)) return BOMB;  // tied to L AND to the frame bytes
  }
  if (r.bad) return ERR;
  // TOKPACK table
  struct R { size_t gap, len; unsigned alpha; };
  std::vector<R> runs; size_t sumRun = 0, sumGap = 0; uint64_t bits = 0; const uint8_t* side = nullptr;
  if (tf & T_TOKPACK) {
    const uint64_t nr = r.var();
    // Every count is bounded by the INPUT left as well as by the declared length, before any
    // reserve: a run costs >= 3 bytes (gap, alphabet, length), so a tiny frame cannot declare
    // millions of runs and force a huge table allocation.
    if (r.bad || nr > L / TOK_MIN || nr > (r.n - r.i) / 3) return ERR;
    runs.reserve(static_cast<size_t>(nr));
    for (uint64_t k = 0; k < nr; k++) {
      const uint64_t g = r.var(); const unsigned a = r.u8(); const uint64_t len = r.var();
      if (r.bad || a > 3 || len < TOK_MIN) return ERR;
      if (g > L - sumRun - sumGap || len > L - sumRun - sumGap - g) return ERR;  // never past L
      sumGap += static_cast<size_t>(g); sumRun += static_cast<size_t>(len);
      bits += len * static_cast<uint64_t>(alphaBits(a));
      runs.push_back({static_cast<size_t>(g), static_cast<size_t>(len), a});
    }
    const size_t sideLen = static_cast<size_t>((bits + 7) / 8);
    if (sideLen > r.n - r.i) return ERR;
    side = r.p + r.i; r.i += sideLen;
  }
  const size_t c1Len = L - sumRun;
  // LRD table
  std::vector<Copy> cps; size_t sumCopy = 0, sumLit = 0;
  if (tf & T_LRD) {
    const uint64_t nc = r.var();
    if (r.bad || nc > c1Len / LRD_MIN || nc > (r.n - r.i) / 3) return ERR;  // a copy costs >= 3 bytes
    cps.reserve(static_cast<size_t>(nc));
    for (uint64_t k = 0; k < nc; k++) {
      const uint64_t g = r.var(), d = r.var(), len = r.var();
      if (r.bad || len < LRD_MIN || d == 0) return ERR;
      if (g > c1Len - sumCopy - sumLit || len > c1Len - sumCopy - sumLit - g) return ERR;
      if (d > sumLit + g + sumCopy) return ERR;  // back-reference only into bytes already produced
      sumLit += static_cast<size_t>(g); sumCopy += static_cast<size_t>(len);
      cps.push_back({static_cast<size_t>(g), static_cast<size_t>(d), static_cast<size_t>(len)});
    }
  }
  const size_t litLen = c1Len - sumCopy;
  // CM memory is tied to the literal length (never to an attacker byte): charged before any allocation.
  if (coldCmKind(kind) && cmBits > coldCap(kind, litLen)) return BOMB;
  // A CM-HX primed record cannot name an entry whose model exceeds the CM-HX memory cap.
  if (kind == CODER_HX_PRIMED && pe->hashBits > cm::HX_MAX_HASH_BITS) return BOMB;
  const uint64_t plen = layout == LAYOUT_COMPACT ? static_cast<uint64_t>(r.n - r.i) : r.var();  // compact: to the end
  if (r.bad || plen > r.n - r.i) return ERR;
#ifndef BOOM_PPT_TEST_NO_HX_WORK_BOUND
  if (cmKind(kind) && !cm::workOk(litLen, static_cast<size_t>(plen))) return BOMB;
#else  // TEST ONLY (make test-ppt-cmhx, the MUTANT): coder 3 loses its CPU bound; the work-bomb vectors must fail
  if (cmKind(kind) && kind != CODER_HX && !cm::workOk(litLen, static_cast<size_t>(plen))) return BOMB;
#endif  // CPU bound, before the model exists
  if (primed && litLen > 0 && plen < minPayload) return BOMB;  // no near-free snapshot restores (TINY: 1 B, restore still charged)
  const uint8_t* ppmd = r.p + r.i; r.i += static_cast<size_t>(plen);
  if (parseOnly) return OK;  // structure valid; nothing built, nothing decoded
  // literals -> (LRD) -> c1 -> (TOKPACK) -> out. Buffers are all <= L.
  const bool needC1 = (tf & T_TOKPACK) && sumRun > 0;
  std::vector<uint8_t> c1buf; uint8_t* c1 = out;
  if (needC1) { c1buf.resize(c1Len); c1 = c1buf.data(); }
  std::vector<uint8_t> litbuf; uint8_t* lit = c1;
  if ((tf & T_LRD) && !cps.empty()) { litbuf.resize(litLen); lit = litbuf.data(); }
  int rc;
  // Lead decision 2026-11-21: a layout-3 (compact) record - and so every BOOM TINY record - must end at
  // the frame's last byte: the coder consumes the payload exactly, else ERR ("trailing bytes after
  // frame"). Layouts 1 / 2 keep their old behaviour (existing frames are not changed here).
  const bool exact = layout == LAYOUT_COMPACT;
  bool ex = true;
  bool* exP = exact ? &ex : nullptr;
  if (kind == CODER_CM) rc = cm::decode(ppmd, static_cast<size_t>(plen), cmBits, lit, litLen, exP) ? OK : ERR;
  else if (kind == CODER_HX) rc = cm::decodeHx(ppmd, static_cast<size_t>(plen), cmBits, lit, litLen, exP) ? OK : ERR;
  else if (primedCmKind(kind)) {
    if (litLen == 0) rc = plen == 0 ? OK : ERR;
    else if (kind == CODER_CM_PRIMED) {
      bool capped = false;
      const cm::Model* snap = Registry::cmSnapOf(pe, &capped);
      if (!snap) return capped ? BOMB : ERR;  // memory cap: refused by name (-3), never an OOM
      const size_t pb = cm::Model::plannedBytes(pe->hashBits, pe->bytes.size(), cm::PRIMED_MATCH_BITS);
      if (cm::freshPrimedDepth() > 0) {  // the self-check's fresh copy, charged for the call
        TransientCharge t(pe->id, pb);
        if (!t.ok) return BOMB;
        cm::decodePrimed(*snap, ppmd, static_cast<size_t>(plen), lit, litLen, exP);
      } else {
        if (chargeWorkspace(pe->id, *snap, pb) != OK) return BOMB;
        cm::decodePrimed(*snap, ppmd, static_cast<size_t>(plen), lit, litLen, exP);  // memory fixed by the registry entry
      }
      rc = OK;
    } else {
      bool capped = false;
      const cm::ModelHx* snap = Registry::hxSnapOf(pe, &capped);
      if (!snap) return capped ? BOMB : ERR;  // memory cap: refused by name (-3), never an OOM
      const size_t pb = cm::ModelHx::plannedBytes(pe->hashBits, pe->bytes.size(), cm::PRIMED_MATCH_BITS);
      if (cm::freshPrimedDepth() > 0) {
        TransientCharge t(pe->id, pb);
        if (!t.ok) return BOMB;
        cm::decodePrimed(*snap, ppmd, static_cast<size_t>(plen), lit, litLen, exP);
      } else {
        if (chargeWorkspace(pe->id, *snap, pb) != OK) return BOMB;
        cm::decodePrimed(*snap, ppmd, static_cast<size_t>(plen), lit, litLen, exP);  // memory fixed by the entry (hashBits <= 19)
      }
      rc = OK;
    }
  }
  else rc = ppmdDecode(dictId, order, memLog2, ppmd, static_cast<size_t>(plen), lit, litLen, exact);
  if (rc != OK) return rc;
  if (exact && !ex) return ERR;  // CM: trailing (or otherwise non-canonical) bytes after the frame
  if (lit != c1) {
    size_t op = 0, lp = 0;
    for (const auto& c : cps) {
      std::memcpy(c1 + op, lit + lp, c.litGap); op += c.litGap; lp += c.litGap;
      for (size_t k = 0; k < c.len; k++, op++) c1[op] = c1[op - c.dist];
    }
    std::memcpy(c1 + op, lit + lp, litLen - lp);
  }
  if (needC1) {
    size_t op = 0, ip = 0; uint64_t bitpos = 0;
    for (const auto& ru : runs) {
      std::memcpy(out + op, c1 + ip, ru.gap); op += ru.gap; ip += ru.gap;
      const int w = alphaBits(ru.alpha);
      for (size_t k = 0; k < ru.len; k++) {
        unsigned v = 0;
        for (int b = 0; b < w; b++, bitpos++) v = (v << 1) | ((side[bitpos >> 3] >> (7 - (bitpos & 7))) & 1u);
        out[op++] = alphaChar(ru.alpha, v);
      }
    }
    std::memcpy(out + op, c1 + ip, c1Len - ip);
    // canonical padding: the bits after the last symbol must be zero
    for (; bitpos & 7; bitpos++) if ((side[bitpos >> 3] >> (7 - (bitpos & 7))) & 1u) return ERR;
  }
  return OK;
}

struct Header { uint8_t layout = LAYOUT; uint8_t tf = 0; uint64_t origLen = 0; uint32_t crc = 0; size_t pos = 0; };
inline int parseHeader(const uint8_t* f, size_t n, Header& h) {
  if (n < 8 || f[0] != 0x42 || f[1] != 0x4F || f[2] != 0x4F || f[3] != 0x4D || f[4] != 0x02 || f[5] != FLAG) return NOT_THIS;
  if (f[6] != LAYOUT && f[6] != LAYOUT_CODER && f[6] != LAYOUT_COMPACT) return NOT_THIS;  // a future layout is never guessed at
  h.layout = f[6];
  h.tf = h.layout == LAYOUT_COMPACT ? 0 : f[7];  // compact frames have no transforms byte
  if (h.tf & ~T_KNOWN) return NOT_THIS;  // reserved transform bit: refuse, never misread
  Reader r(f, n); r.i = h.layout == LAYOUT_COMPACT ? 7 : 8;
  h.origLen = r.var(); h.crc = r.u32();
  if (r.bad || h.origLen == 0) return ERR;
  h.pos = r.i;
  return OK;
}

// Full decode. out receives exactly origLen bytes.
inline int decodeFrame(const uint8_t* f, size_t n, std::vector<uint8_t>& out);
// A failed decode (any rc != OK, -3 after an admission wait included) leaves `out` EMPTY: never partial output.
inline int decode(const uint8_t* f, size_t n, std::vector<uint8_t>& out) {
  const int rc = decodeFrame(f, n, out);
  if (rc != OK) out.clear();
  return rc;
}
inline int decodeWalk(const uint8_t* f, size_t n, std::vector<uint8_t>& out, bool parseOnly);
// CHEAP CHECKS FIRST (lead 2026-11-24): a structure-only pre-pass over every record (header, tables, payload
// lengths, the restore budget, trailing bytes) runs BEFORE any snapshot is built or reserved, so a corrupt or
// hostile frame is refused without buying a model build. The CRC is over the OUTPUT, so it stays after the decode;
// a compact layout-3 frame's payload runs to the end, so its trailing bytes are only visible to the range decoder.
inline int decodeFrame(const uint8_t* f, size_t n, std::vector<uint8_t>& out) {
#ifndef BOOM_PPT_TEST_NO_PREPASS  // TEST ONLY: the MUTANT without the structural pre-pass
  { const int rc = decodeWalk(f, n, out, true); if (rc != OK) return rc; }
#endif
  return decodeWalk(f, n, out, false);
}
inline int decodeWalk(const uint8_t* f, size_t n, std::vector<uint8_t>& out, bool parseOnly) {
  Header h; int rc = parseHeader(f, n, h);
  if (rc != OK) return rc;
  const size_t W = budgetFor(n);
  if (h.origLen > W) return BOMB;                              // charged BEFORE allocation
  const size_t N = static_cast<size_t>(h.origLen);
  Reader r(f, n); r.i = h.pos;
  size_t primedLeft = primedBudgetFor(n);  // restore work, charged per primed record
  if (!parseOnly) out.assign(N, 0);
  if (h.tf & T_SPLIT) {
    const uint64_t ns = r.var();
    // bounded by the input left (a segment costs >= 2 varint bytes), never only by the declared N
    if (r.bad || ns > N || ns > (r.n - r.i) / 2) return ERR;
    struct S { size_t gap, len; int type; };
    std::vector<S> segs; segs.reserve(static_cast<size_t>(ns));
    size_t tot = 0, L[3] = {0, 0, 0};
    for (uint64_t k = 0; k < ns; k++) {
      const uint64_t g = r.var(), lt = r.var();
      if (r.bad) return ERR;
      const uint64_t len = lt >> 1; const int ty = static_cast<int>(lt & 1);
      if (len == 0 || g > N - tot || len > N - tot - g) return ERR;   // never past origLen
      tot += static_cast<size_t>(g + len); L[2] += static_cast<size_t>(g); L[ty] += static_cast<size_t>(len);
      segs.push_back({static_cast<size_t>(g), static_cast<size_t>(len), ty});
    }
    L[2] += N - tot;
    std::vector<uint8_t> comp[3];
    for (int k = 0; k < 3; k++) {
      if (!parseOnly) comp[k].resize(L[k]);
      if (L[k] && (rc = decodeStream(r, h.layout, h.tf, L[k], parseOnly ? nullptr : comp[k].data(), primedLeft, PRIMED_MIN_PAYLOAD, parseOnly)) != OK) return rc;
    }
    if (parseOnly) return r.i != n ? ERR : OK;                 // trailing garbage: refused before any build
    size_t op = 0, pi[3] = {0, 0, 0};
    for (const auto& s : segs) {
      std::memcpy(out.data() + op, comp[2].data() + pi[2], s.gap); op += s.gap; pi[2] += s.gap;
      std::memcpy(out.data() + op, comp[s.type].data() + pi[s.type], s.len); op += s.len; pi[s.type] += s.len;
    }
    std::memcpy(out.data() + op, comp[2].data() + pi[2], L[2] - pi[2]);
  } else {
    if ((rc = decodeStream(r, h.layout, h.tf, N, parseOnly ? nullptr : out.data(), primedLeft, PRIMED_MIN_PAYLOAD, parseOnly)) != OK) return rc;
    if (parseOnly) return r.i != n ? ERR : OK;
  }
  if (r.i != n) return ERR;                                    // trailing garbage
  if (primedLeft != primedBudgetFor(n)) Registry::get().earnRebuildCredit(n);  // a primed 0x28 decode earns rebuild credit
  if (crc32(out.data(), N) != h.crc) return ERR;
  return OK;
}

// The primed-payload floor inside a BOOM TINY frame (docs/plans/TINY-FRAME-2026-11-21.md section 5
// rule 6): 1 B, so only the empty payload is ruled out. The restore is still charged (rule 5).
constexpr size_t TINY_MIN_PAYLOAD = 1;

// Decode the ONE record of a TINY 0x28 frame (markers 0xA1 / 0xA2; the framing, the canonical
// length and the CRC belong to tiny_frame.hpp). f[selAt] is the layout-3 sel byte and the payload
// runs to the end of the frame, exactly as in a layout-3 record. `n` (1..8192) was bounded by the
// caller. Mirrors JS primedPpmdTextDecodeTinyRecord: compact layout, tf 0, the restore charged
// against primedBudgetFor(frame bytes), the TINY 1 B primed floor. Writes exactly n bytes on OK.
inline int decodeTinyRecord(const uint8_t* f, size_t frameLen, size_t selAt, size_t n, std::vector<uint8_t>& out) {
  if (n < 1 || selAt >= frameLen) return ERR;
  Reader r(f, frameLen); r.i = selAt;
  size_t primedLeft = primedBudgetFor(frameLen);
  out.assign(n, 0);
  const int rc = decodeStream(r, LAYOUT_COMPACT, 0, n, out.data(), primedLeft, TINY_MIN_PAYLOAD);
  if (rc != OK) { out.clear(); return rc; }
  if (r.bad || r.i != frameLen) { out.clear(); return ERR; }  // compact: the payload runs to the end
  return OK;
}

// Collect the distinct non-zero dictIds a frame references (so a binding can load them).
inline int dictIds(const uint8_t* f, size_t n, std::vector<uint32_t>& ids) {
  ids.clear();
  Header h; int rc = parseHeader(f, n, h);
  if (rc != OK) return rc;
  Reader r(f, n); r.i = h.pos;
  int ns = 1; uint64_t Ls[3] = {h.origLen, 0, 0};
  if (h.tf & T_SPLIT) {
    const uint64_t k = r.var(); if (r.bad || k > n) return ERR;
    uint64_t tot = 0; Ls[0] = 0;
    for (uint64_t i = 0; i < k; i++) { const uint64_t g = r.var(), lt = r.var(); Ls[2] += g; Ls[lt & 1] += lt >> 1; tot += g + (lt >> 1); }
    if (r.bad || tot > h.origLen) return ERR;
    Ls[2] += h.origLen - tot;
    ns = 3;
  }
  if (h.layout == LAYOUT_COMPACT) {
    const uint8_t sel = r.u8(); if (r.bad) return ERR;
    const uint8_t kind = static_cast<uint8_t>(sel >> 4);
    if (!knownCoder(kind)) return NOT_THIS;
    if ((sel & 15u) && !coldCmKind(kind)) ids.push_back(sel & 15u);
    return OK;
  }
  for (int s = 0; s < ns; s++) {
    if (Ls[s] == 0) continue;
    const uint8_t kind = h.layout == LAYOUT_CODER ? r.u8() : CODER_PPMD;
    if (r.bad) return ERR;
    if (!knownCoder(kind)) return NOT_THIS;
    const uint32_t id = coldCmKind(kind) ? 0 : static_cast<uint32_t>(r.var()); if (r.bad) return ERR;
    if (id) { bool have = false; for (auto x : ids) have |= x == id; if (!have) ids.push_back(id); }
    // skip the rest of the stream record
    if (coldCmKind(kind)) r.u8();
    else if (kind == CODER_PPMD && id == 0) { r.u8(); r.u8(); }
    if (h.tf & T_TOKPACK) {
      const uint64_t nr = r.var(); uint64_t bits = 0;
      if (r.bad || nr > n) return ERR;
      for (uint64_t k = 0; k < nr; k++) { r.var(); const unsigned a = r.u8(); bits += r.var() * static_cast<uint64_t>(alphaBits(a & 3)); }
      const uint64_t sl = (bits + 7) / 8; if (r.bad || sl > r.n - r.i) return ERR; r.i += static_cast<size_t>(sl);
    }
    if (h.tf & T_LRD) { const uint64_t nc = r.var(); if (r.bad || nc > n) return ERR; for (uint64_t k = 0; k < nc; k++) { r.var(); r.var(); r.var(); } }
    const uint64_t pl = r.var(); if (r.bad || pl > r.n - r.i) return ERR; r.i += static_cast<size_t>(pl);
  }
  return OK;
}

}}  // namespace boom::ppt

#endif  // BOOM_PRIMED_PPMD_TEXT_HPP
