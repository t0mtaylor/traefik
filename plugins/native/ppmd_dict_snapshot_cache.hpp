// ppmd_dict_snapshot_cache.hpp - process-wide primed-model SNAPSHOT cache for the dictionary-primed
// PPMd decoders of flags 0x27 (boom_json_ppmd_dict_decode) and 0x29 (boom_json_struct_ppmd_decode).
//
// Why: both entry points used to call ppmd7_decode_primed, which re-primes the Ppmd7 model from the
// preset dictionary on EVERY frame. For registry id 1 (131,072 B) that is 44.8 ms for a 1.3 KB frame
// (Intel i7, docs/plans/JSON-LOSERS-2026-11-17.md section 5) - far over the interactive decode rule
// max(size / 3 MB/s, 5 ms). JS (src/ppmd7-model-cache.ts) and Rust (jsp.rs primed_json) already
// cache the primed model; libboom_lz, which serves the eleven FFI languages and the servers, did not.
//
// Wire-neutral by contract: ppmd7_snap_decode(snap(dict), x) == ppmd7_decode_primed(dict, x)
// (boom_ppmd7_snapshot.h). Only the time to the first symbol changes.
//
// Policy (the same as the JS cache and 0x28):
//   * key = (order, mem, dictionary bytes). The bytes are compared IN FULL on every lookup; the
//     hash only narrows the search, so a hash collision can never hand a frame the wrong model.
//     0x27 frames carry no CRC, so this exact-copy verify is the ONLY guard for 0x27 (0x29 also
//     has its CRC-32, which would refuse a wrong model with -1).
//   * LRU over snapshot bytes. The process-wide primed-model budget (below) is THE memory knob: when any
//     reservation in it is refused, idle entries here are reclaimed first (registered reclaimer). The old
//     per-cache cap - boom_ppmd_dict_cache_set_cap_mib() or $BOOM_PPT_MODEL_CACHE_MIB (default 512 MiB) - is
//     DEPRECATED since 1.37.0 but still honoured as an extra TIGHTENING-only bound: it can only evict sooner,
//     never loosen the global cap. The newest entry is never evicted, and an entry in use by another thread
//     is only unlinked; its last user frees it (shared_ptr).
//   * thread-safe: one mutex guards the index; each entry is built exactly once (std::call_once,
//     outside the index lock), so N threads that first meet the same dictionary at the same time
//     build ONE snapshot, and no thread can see a half-built entry. Restores go into the calling
//     thread's own workspace (boom::ppt::threadWs()).
//   * cold frames (a 0-byte dictionary) use the cache too, as a cold snapshot, so their arena is charged.
//
// MEMORY BUDGET (ffi 13900; lead decision 2026-11-21, the pre-release security item): 0x27 / 0x29 JOIN the
// process-wide primed-model budget of 0x28 (boom::ppt::Registry, primed_ppmd_text.hpp), with the same rules:
//   snapshot      = charged BEFORE the build at (mem + dictionary) + the build transient (the arena the
//                   dictionary primes in), then TRUED to ppmd7_snap_used_bytes() + dictionary; the transient is
//                   refunded when the snapshot moved into its shared mapping. Refused: -3 by name, nothing
//                   built. Refunded when the last user of an EVICTED entry drops it (the LRU cap above stays).
//   thread arena  = the restore into this thread's workspace, charged up front at the 0x27 / 0x29 ADMISSION
//                   estimate (the built snapshot's measured used bytes + 12 x order x stream length, capped
//                   at the arena; derived at run time, no constant table) and ENFORCED per symbol through
//                   ppmd7_snap_decode_ex / _encode_ex: past the charge the hook reserves the delta (+1 MiB) or
//                   the stream stops with -3 by name. The thread keeps its high-water charge (ThreadCharge,
//                   shared with 0x28: one workspace per thread) until boom_primed_text_release_thread().
//   The estimate is NOT a worst case (PPMd stats expansion can exceed 12 x order per symbol); the per-symbol
//   hook is what bounds memory, the estimate only sizes the up-front reservation.
#ifndef BOOM_PPMD_DICT_SNAPSHOT_CACHE_HPP
#define BOOM_PPMD_DICT_SNAPSHOT_CACHE_HPP

#include "ppmd7-dict/boom_ppmd7_snapshot.h"
#include "primed_ppmd_text.hpp"  // boom::ppt::threadWs()

#include <atomic>
#include <chrono>
#include <thread>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <list>
#include <memory>
#include <mutex>
#include <new>
#include <vector>

namespace boom { namespace ppmdcache {

struct Entry {
  unsigned order = 0, mem = 0;
  uint64_t hash = 0;
  std::vector<uint8_t> dict;        // the exact bytes this snapshot was primed on
  boom_ppmd7_snap* snap = nullptr;  // immutable once built
  size_t bytes = 0;                 // resident cost (dictionary copy + snapshot arena regions)
  size_t charged = 0;               // what this entry holds against the primed-model budget (refunded at free)
  bool capped = false;              // the build was refused by the primed-model budget (memory or rebuild credit)
  std::once_flag built;
  std::atomic<bool> done{false};    // the once-flag has run (built, refused or failed): no admission needed any more
  ~Entry() {
    if (snap) ppmd7_snap_free(snap);
    if (charged) boom::ppt::Registry::get().refund(charged);
  }
};

struct Stats { uint64_t hits = 0, misses = 0, evictions = 0, bytes = 0, entries = 0; };

// FNV-1a over the dictionary. BOOM_PPMD_CACHE_TEST_CONST_HASH forces every key to collide, so the
// test can prove that the full-bytes verify (not the hash) decides which snapshot a frame gets.
inline uint64_t keyHash(const uint8_t* d, size_t n, unsigned order, unsigned mem) {
#ifdef BOOM_PPMD_CACHE_TEST_CONST_HASH
  (void)d; (void)n; (void)order; (void)mem; return 42;
#else
  uint64_t h = 1469598103934665603ull ^ order ^ (static_cast<uint64_t>(mem) << 8) ^ (static_cast<uint64_t>(n) << 32);
  for (size_t i = 0; i < n; ++i) { h ^= d[i]; h *= 1099511628211ull; }
  return h;
#endif
}

class Cache {
 public:
  static Cache& get() { static Cache c; return c; }

  // The snapshot for (order, mem, dict), built on first use. nullptr on allocation failure (the
  // decoder then returns -1, as ppmd7_decode_primed does when it cannot allocate) or when the
  // primed-model budget refused the build (*capped = true: the caller returns -3 by name).
  std::shared_ptr<Entry> acquire(unsigned order, unsigned mem, const uint8_t* d, size_t n, bool* capped = nullptr) {
    const uint64_t h = keyHash(d, n, order, mem);
    std::shared_ptr<Entry> e;
    {
      std::lock_guard<std::mutex> g(mu_);
      for (auto it = lru_.begin(); it != lru_.end(); ++it) {
        const Entry& c = **it;
        if (c.hash == h && c.order == order && c.mem == mem && c.dict.size() == n &&
#ifndef BOOM_PPMD_CACHE_TEST_SKIP_VERIFY  // MUTANT for test_ppmd_dict_cache: the test must then FAIL
            (n == 0 || std::memcmp(c.dict.data(), d, n) == 0) &&
#endif
            true) {
          e = *it; lru_.splice(lru_.begin(), lru_, it); ++stats_.hits; break;
        }
      }
      if (!e) {
        e = std::make_shared<Entry>();
        e->order = order; e->mem = mem; e->hash = h; e->dict.assign(d, d + n);
        lru_.push_front(e); ++stats_.misses;
      }
    }
    // ADMISSION OUTSIDE THE ONCE-FLAG (security review 2026-11-24): the credit check and the memory reservation may
    // WAIT (the opt-in admission wait, bounded by BOOM_PRIMED_ADMIT_MAX_WAITERS). Waiting inside call_once would park
    // every other thread decoding the same key on the flag, uncounted by the waiter cap. So a thread that may have to
    // build admits itself HERE, and hands its reservation into the flag; inside it only non-waiting calls run. A
    // thread whose reservation the flag did not use (another thread built the entry) refunds it afterwards.
    boom::ppt::Registry& R = boom::ppt::Registry::get();
    const size_t bound = static_cast<size_t>(mem) + e->dict.size();
    const size_t transient = static_cast<size_t>(mem);
    size_t cost = 0;
    bool held = false;  // this thread holds a reservation of bound + transient (handed into the flag)
#ifndef BOOM_JPD_TEST_WAIT_IN_ONCE
    if (!e->done.load(std::memory_order_acquire)) {
      bool rebuild;
      rebuild = wasBuilt(h, order, mem, n);  // takes mu_ itself
      cost = rebuild ? n : 0;
      // REBUILD CREDIT (fleet rule, ffi 13900): the FIRST build of a key is free; a REbuild (built before, since
      // evicted) costs its dictionary bytes from the process-wide pool every primed decode earns into. CHECKED before
      // anything is reserved, so a refused rebuild reserves nothing, triggers no reclaim and evicts nothing.
#ifdef BOOM_JPD_TEST_EVICT_THEN_ADMIT  // MUTANT for test_jpd_budget: reserve (and so reclaim) BEFORE the credit check
      { if (R.reserveBytes(static_cast<size_t>(mem))) R.refundBytes(static_cast<size_t>(mem)); }
#endif
      if (cost && !R.canRebuild(cost) && !R.admitWait(0, false, [&] { return R.canRebuild(cost); })) {
        if (capped) *capped = true;
        R.lastRefusal() = "flag 0x27/0x29: rebuild-rate: rebuilding an evicted dict-primed model (" + std::to_string(n) +
                          " B dictionary) needs more primed-model rebuild budget than this process has earned; refusing by name";
        return nullptr;
      }
#ifndef BOOM_JPD_TEST_NO_CHARGE  // MUTANT for test_jpd_budget: the 0x27/0x29 snapshot is not charged
      // a STREAM BOUNDARY (the stream has not started): a refusal first releases this thread's own idle charges (its
      // 0x28 workspaces pin their snapshots; m1-run #590), then retries, then (opt-in) waits - all OUTSIDE the flag
      if (!R.reserveAtBoundary(bound + transient, /*model=*/true)) {
        if (capped) *capped = true;
        R.lastRefusal() = "flag 0x27/0x29: the dict-primed model needs ~" + std::to_string((bound + transient + (1u << 20) - 1) >> 20) +
                          " MiB, above this host's primed-model memory cap of " + std::to_string(R.memoryCap() >> 20) + " MiB; refusing by name";
        return nullptr;
      }
      held = true;
#endif
    }
#endif  // BOOM_JPD_TEST_WAIT_IN_ONCE
    bool used = false;  // the flag consumed this thread's reservation
    std::call_once(e->built, [&] {
#ifdef BOOM_JPD_TEST_WAIT_IN_ONCE  // TEST ONLY: the MUTANT that admits (and WAITS) INSIDE the once-flag (pre-review shape)
      if (!held && !R.reserveAtBoundary(bound + transient, true)) {
        e->capped = true;
        R.lastRefusal() = "flag 0x27/0x29: the dict-primed model needs more memory; primed-model memory cap; refusing by name";
        e->done.store(true, std::memory_order_release);
        return;
      }
      held = true;
#endif
#ifndef BOOM_JPD_TEST_NO_CHARGE
      if (!held) {  // this thread raced past the admission (the entry looked built); NON-waiting reserve only
        if (!R.reserve(bound + transient)) {
          e->capped = true;
          R.lastRefusal() = "flag 0x27/0x29: the dict-primed model needs ~" + std::to_string((bound + transient + (1u << 20) - 1) >> 20) +
                            " MiB, above this host's primed-model memory cap of " + std::to_string(R.memoryCap() >> 20) + " MiB; refusing by name";
          e->done.store(true, std::memory_order_release);
          return;
        }
        held = true;
      }
      used = true;  // from here the reservation belongs to the build (the guard refunds it on failure)
      boom::ppt::ReservationGuard guard(bound + transient, /*model=*/true);
#endif
      if (cost && !R.spendRebuild(cost)) {  // a concurrent spender won the credit between the check and here
        e->capped = true;
        R.lastRefusal() = "flag 0x27/0x29: rebuild-rate: rebuilding an evicted dict-primed model needs more primed-model rebuild budget; refusing by name";
        e->done.store(true, std::memory_order_release);
        return;  // the guard refunds the reservation
      }
      struct CreditBack { size_t c; bool live = true; ~CreditBack() { if (live && c) boom::ppt::Registry::get().refundRebuild(c); } } credit{cost};
#ifdef BOOM_JPD_TEST_THROW_HOOKS  // TEST ONLY: make the next N snapshot builds throw after their reservation
      if (testThrowBuild() > 0) { --testThrowBuild(); throw std::bad_alloc(); }
#endif
#ifdef BOOM_JPD_TEST_THROW_HOOKS  // TEST ONLY: the next N builds FAIL by returning normally (snap null), slowly, so
      // other threads are parked on the flag while it fails (the "once" test)
      if (testFailBuild().load() > 0) {
        --testFailBuild();
        std::this_thread::sleep_for(std::chrono::milliseconds(200));
        e->bytes = e->dict.size();
        e->done.store(true, std::memory_order_release);
        return;  // the guard refunds the reservation, credit refunds the rebuild cost; the key is unlinked below
      }
#endif
      e->snap = ppmd7_snap_build(order, mem, e->dict.data(), e->dict.size());
      e->bytes = e->dict.size() + (e->snap ? ppmd7_snap_used_bytes(e->snap) : 0);
      // a FAILED build returns normally, so the flag is DONE: e->snap stays null, done is set, and every caller (this
      // one and those parked on the flag) sees snap == nullptr and gets nullptr; the key is unlinked below, so the next
      // call makes a NEW entry. No caller ever reads a half-built entry (snap is set only when complete).
      if (!e->snap) { e->done.store(true, std::memory_order_release); return; }  // guard + credit refund
#ifndef BOOM_JPD_TEST_NO_CHARGE
      {
        size_t charged = bound + transient;
        const size_t keep = e->bytes + (ppmd7_snap_is_shared(e->snap) ? 0 : transient);  // the transient stays if not moved
        if (keep < charged) R.refundBytes(charged - keep);
        else if (keep > charged) R.chargeTruth(keep - charged);
        e->charged = keep;  // owned by the entry from here (refunded by ~Entry)
        guard.commit();
      }
#endif
      credit.live = false;
      {
        std::lock_guard<std::mutex> g(mu_);
        markBuilt(h, order, mem, n);
        total_ += e->bytes;
        evictLocked(e.get());
      }
      e->done.store(true, std::memory_order_release);
    });
#ifndef BOOM_JPD_TEST_NO_CHARGE
    if (held && !used) R.refund(bound + transient, true);  // another thread built it: this admission is returned
#endif
    if (capped) *capped = e->capped;
    if (e->snap) return e;
    {  // a failed build (allocation) must not poison the key: unlink it so the next call retries
      std::lock_guard<std::mutex> g(mu_);
      for (auto it = lru_.begin(); it != lru_.end(); ++it) if (*it == e) { total_ -= e->bytes; lru_.erase(it); break; }
    }
    return nullptr;
  }

#ifdef BOOM_JPD_TEST_THROW_HOOKS
  static int& testThrowBuild() { static int n = 0; return n; }
  static std::atomic<int>& testFailBuild() { static std::atomic<int> n{0}; return n; }
#endif
  // The budget's reclaimer: unlink IDLE entries (held by the index alone), least recently used first, until
  // >= need bytes of charge are freed (the refund runs in ~Entry, before Registry retries). Never reserves.
  size_t reclaimIdle(size_t need) {
    std::vector<std::shared_ptr<Entry>> drop;   // destroyed AFTER the index mutex is released
    size_t freed = 0;
    {
      std::lock_guard<std::mutex> g(mu_);
      for (auto it = lru_.end(); it != lru_.begin() && freed < need;) {
        --it;
        if (it->use_count() != 1 || !(*it)->charged) continue;  // in use by a thread, or nothing to refund
        freed += (*it)->charged; total_ -= (*it)->bytes; ++stats_.evictions;
        drop.push_back(std::move(*it)); it = lru_.erase(it);
      }
    }
    return freed;
  }
  void setCapMiB(size_t mib) { std::lock_guard<std::mutex> g(mu_); cap_ = mib << 20; evictLocked(nullptr); }
  Stats stats() {
    std::lock_guard<std::mutex> g(mu_);
    Stats s = stats_; s.bytes = total_; s.entries = lru_.size(); return s;
  }
  // Drop every entry not in use (tests; a server reconfiguring its cap).
  void clear() {
    std::lock_guard<std::mutex> g(mu_);
    for (auto& e : lru_) total_ -= e->bytes;
    lru_.clear();
    built_.clear();  // a reconfigured cache starts over: its next builds are first builds (as Rust clear_primed_cache)
  }

 private:
  static size_t reclaimHook(size_t need) {
#ifdef BOOM_JPD_TEST_NO_RECLAIM  // MUTANT for test_jpd_budget: idle snapshots are never reclaimed
    (void)need; return 0;
#else
    return get().reclaimIdle(need);
#endif
  }
  Cache() {
    boom::ppt::Registry::get().setReclaimer(&Cache::reclaimHook);
    const char* v = std::getenv("BOOM_PPT_MODEL_CACHE_MIB");
    const long mib = v ? std::strtol(v, nullptr, 10) : 512;
    cap_ = static_cast<size_t>(mib > 0 ? mib : 512) << 20;
  }
  // Evict least-recently-used entries until the total fits the cap; never `keep` (the newest) and never an entry
  // IN USE by a caller (use_count > 1): evicting one would only unlink it, so its next user would REBUILD a model
  // that is still alive (and charged) - the rebuild-credit rule's "never evict an entry in use" (2026-11-21).
  void evictLocked(const Entry* keep) {
    // ...and never the LAST entry (the newest is always kept, also when called with keep == nullptr by setCapMiB).
    for (auto it = lru_.end(); total_ > cap_ && lru_.size() > 1 && it != lru_.begin();) {
      --it;
      if (it->get() == keep || it->use_count() > 1) continue;
      total_ -= (*it)->bytes;
      it = lru_.erase(it);
      ++stats_.evictions;
    }
  }
  // Keys built at least once in this process (the rebuild-credit rule: the first build is free). Keyed by the
  // dictionary hash + size + order + mem; a hash collision could only make a rebuild look like a first build.
  bool wasBuilt(uint64_t h, unsigned order, unsigned mem, size_t n) {
    std::lock_guard<std::mutex> g(mu_);
    for (const auto& k : built_) if (k.h == h && k.order == order && k.mem == mem && k.n == n) return true;
    return false;
  }
  void markBuilt(uint64_t h, unsigned order, unsigned mem, size_t n) {  // called with mu_ held
    for (const auto& k : built_) if (k.h == h && k.order == order && k.mem == mem && k.n == n) return;
    built_.push_back({h, order, mem, n});
  }
  struct BuiltKey { uint64_t h; unsigned order, mem; size_t n; };
  std::vector<BuiltKey> built_;
  std::mutex mu_;
  std::list<std::shared_ptr<Entry>> lru_;  // front = most recently used
  size_t total_ = 0, cap_ = static_cast<size_t>(512) << 20;
  Stats stats_;
};

// ---- the per-thread arena charge (the 0x28 ThreadCharge, shared: one workspace per thread) ----------
// The admission estimate: the restored snapshot's used bytes + 12 x order x stream length, capped at the arena.
// Measured on Jenkins m1-run #158 (hostile 200 KB streams on dictId 6): the true growth is ~25 B/byte (0x27) and
// ~18 B/byte (0x29) against 192 here, so the estimate is a generous upper bound and the per-symbol hook does not
// fire on real streams. TEST ONLY: BOOM_JPD_TEST_ESTIMATE_HOOK lets test_jpd_budget shrink it (growth 0) to
// prove that the enforcement behind it charges the true high-water or refuses -3.
#ifdef BOOM_JPD_TEST_ESTIMATE_HOOK
inline std::atomic<bool>& jpdTestGrowthZero() { static std::atomic<bool> b{false}; return b; }
#endif
inline size_t jpdArenaEstimate(const boom_ppmd7_snap* s, unsigned order, unsigned mem, size_t streamLen) {
#ifdef BOOM_JPD_TEST_ESTIMATE_HOOK
  if (jpdTestGrowthZero().load()) return ppmd7_snap_used_bytes(s);
#endif
  const size_t arena = static_cast<size_t>(mem), base = ppmd7_snap_used_bytes(s), g = static_cast<size_t>(12) * order;
  if (base >= arena || (streamLen && streamLen > (arena - base) / g)) return arena;
  return base + g * streamLen;
}
inline void jpdRefuse(size_t bytes) {
  boom::ppt::Registry& R = boom::ppt::Registry::get();
  R.lastRefusal() = "flag 0x27/0x29: the dict-primed PPMd working arena needs ~" + std::to_string((bytes + (1u << 20) - 1) >> 20) +
                    " MiB more, above this host's primed-model memory cap of " + std::to_string(R.memoryCap() >> 20) + " MiB; refusing by name";
}
// The growth hook (the pptArenaGrow rule, with the 0x27/0x29 refusal text): past the charge, reserve the
// delta + 1 MiB, or stop the stream (-3).
inline int jpdArenaGrow(void*, size_t need, size_t* granted) {
  boom::ppt::ThreadCharge& t = boom::ppt::threadCharge();
  if (need <= t.arena) { *granted = t.arena; return 0; }
#ifdef BOOM_JPD_TEST_NO_GROWTH_ENFORCE  // MUTANT for test_jpd_budget: the estimate trusted
  *granted = need; return 0;
#else
  const size_t want = need + (static_cast<size_t>(1) << 20);
  if (!boom::ppt::Registry::get().reserveBytes(want - t.arena)) { jpdRefuse(want - t.arena); return -1; }
  t.arena = want;
  *granted = want;
  return 0;
#endif
}
// Run fn(granted) under this thread's arena charge for a stream of streamLen bytes: the increase over what
// the thread already holds is reserved first (refused: -3, nothing restored).
template <class F> inline int withJpdArena(const boom_ppmd7_snap* s, unsigned order, unsigned mem, size_t streamLen, F fn) {
  boom::ppt::PinScope busy;  // the thread is BUSY while it uses its arena: no other thread may reclaim it (2026-11-23)
  boom::ppt::ThreadCharge& t = boom::ppt::threadCharge();
  const size_t need = jpdArenaEstimate(s, order, mem, streamLen);
  const size_t pre = need > t.arena ? need - t.arena : 0;
  boom::ppt::Registry& R = boom::ppt::Registry::get();
  if (pre && !R.reserveBytes(pre)) {
    // a stream boundary, as withThreadArena: release this thread's own idle charges (arena + 0x28 workspaces),
    // retry the full charge, and (a decoder that opted in) wait for streams in flight
    if (!boom::ppt::selfReleaseOn()) { jpdRefuse(pre); return -3; }
    boom::ppt::releaseThread();
    if (!R.reserveBytes(need) && !R.admitWait(need, false, [&] { return R.reserveBytes(need); })) { jpdRefuse(need); return -3; }
    t.arena = need;
  } else {
    t.arena += pre;
  }
  return fn(t.arena);
}

// Decode `in` (a primed PPMd payload) to exactly out_length bytes against `dict` (0 bytes = cold), through
// the cache and the budget. The caller has ALREADY charged out_length against the frame's amplification
// budget (both entry points do so before calling). Returns 0 ok, -1 data error / allocation failure,
// -3 refused by the primed-model memory cap (the snapshot or the arena), by name.
// `consumed` (optional): the payload bytes the range decoder read (an exact-consume caller - the BOOM TINY 0x27
// record, a 0x27 frame - refuses *consumed != in_len as trailing bytes).
inline int decodePrimed(unsigned order, unsigned mem, const uint8_t* dict, size_t dict_len,
                        const uint8_t* in, size_t in_len, size_t out_length, std::vector<uint8_t>& out,
                        size_t* consumed = nullptr) {
  bool capped = false;
#ifdef BOOM_JPD_TEST_RESERVE_BEFORE_HOLD  // MUTANT for test_jpd_budget (d): reserve the arena BEFORE holding the entry
  {
    std::shared_ptr<Entry> p = Cache::get().acquire(order, mem, dict, dict_len);
    if (p) {
      const size_t need = jpdArenaEstimate(p->snap, order, mem, out_length);
      p.reset();  // NOT held while reserving: the reclaimer may now evict the very snapshot this decode needs
      boom::ppt::ThreadCharge& t = boom::ppt::threadCharge();
      if (need > t.arena) { if (!boom::ppt::Registry::get().reserveBytes(need - t.arena)) return -3; t.arena = need; }
    }
  }
#endif
  // Every 0x27 / 0x29 decode EARNS rebuild credit (K x its payload bytes, capped) into the fleet pool, as primed
  // 0x28 decodes do; encoders never earn.
  if (dict_len) boom::ppt::Registry::get().earnRebuildCredit(in_len);
  // The entry is acquired and HELD (use_count >= 2) BEFORE the thread arena is reserved below, so a reclaim that
  // reservation triggers can never evict the snapshot this decode is about to use.
  std::shared_ptr<Entry> e = Cache::get().acquire(order, mem, dict, dict_len, &capped);
  if (!e) return capped ? -3 : -1;
  out.resize(out_length);
  return withJpdArena(e->snap, order, mem, out_length, [&](size_t granted) {
    const int r = ppmd7_snap_decode_ex_c(e->snap, boom::ppt::threadWs(), in, in_len, out_length, out.data(),
                                         jpdArenaGrow, nullptr, granted, nullptr, consumed);
    return r == 0 ? 0 : r == -3 ? -3 : -1;
  });
}

// Encode `in` against `dict` (0 bytes = cold) through the same cached snapshot, charged and enforced as the
// decode (byte-identical to ppmd7_encode_primed by the snapshot contract). Returns 0 ok, -1 error, -3 refused
// by the primed-model memory cap (an encoder candidate refused here is skipped by the tournaments).
inline int encodePrimed(unsigned order, unsigned mem, const uint8_t* dict, size_t dict_len,
                        const uint8_t* in, size_t in_len, std::vector<uint8_t>& payload) {
  bool capped = false;
  std::shared_ptr<Entry> e = Cache::get().acquire(order, mem, dict, dict_len, &capped);
  if (!e) return capped ? -3 : -1;
  unsigned char* o = nullptr; size_t on = 0;
  const int r = withJpdArena(e->snap, order, mem, in_len, [&](size_t granted) {
    const int q = ppmd7_snap_encode_ex(e->snap, boom::ppt::threadWs(), in, in_len, &o, &on, 0, jpdArenaGrow, nullptr, granted, nullptr);
    return q == 0 ? 0 : q == -3 ? -3 : -1;
  });
  if (r != 0) { if (o) ppmd7_free(o); return r; }
  try { payload.assign(o, o + on); } catch (...) { ppmd7_free(o); return -1; }
  ppmd7_free(o);
  return 0;
}

}}  // namespace boom::ppmdcache

#endif  // BOOM_PPMD_DICT_SNAPSHOT_CACHE_HPP
