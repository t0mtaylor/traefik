// test_jpd_budget.cpp - flags 0x27 / 0x29 JOIN the process-wide primed-model memory budget (ffi 13900).
// Built WITH boom_lz_ffi.cpp (it drives the public FFI and reads boom::ppt::Registry for the charge).
//
//   test_jpd_budget all <json-dict-dir> <testdata dir>
//     1. byte-exact: the committed 0x27 / 0x29 vectors decode to their .expected (primed + cold).
//     2. every snapshot is CHARGED: per dictId (cold included) the budget's resident bytes grow by at least
//        the snapshot's real size; the sizes are printed ("measure snapshot ...").
//     3. HOSTILE 0x27 and 0x29 frames: 200,000 xorshift bytes (0x27, the byte path) and a JSON array of random
//        printable strings (0x29), primed on dictId 6. Their TRUE arena high-water (raw decode, no hook) must
//        EXCEED the admission estimate (else the vector is not load-bearing). A fresh thread is then charged at
//        least that high-water (enforced per symbol), and under a cap of resident + estimate + 1 MiB the
//        decode stops with -3 by name. The frames are written to build/jpd_hostile_{27,29}.boom (Rust port).
//   test_jpd_budget seq <json-dict-dir> <testdata dir> <ppt_vectors.txt>
//     4. under the DEFAULT cap, one process decodes a 0x27 frame, then a 0x29 frame, then ppt_html_all (0x28).
//   test_jpd_budget credit <json-dict-dir> <testdata dir>
//     6. REBUILD CREDIT: with the per-cache cap at 1 MiB (every new key evicts the previous), (a) tiny primed frames
//        rotating across dictIds 1-6 have their REbuilds refused -3 "rebuild budget" once the earned credit is spent,
//        and a real-sized frame afterwards still decodes; (b) the LEGITIMATE case: the two smallest committed real
//        0x27 frames alternating between two dictIds, refusals reported with frame sizes; (c) a refused rebuild under
//        a tight global cap evicts NOTHING (mutant BOOM_JPD_TEST_EVICT_THEN_ADMIT must fail); (d) a hostile rotation
//        concurrent with a legitimate decode HOLDING its snapshot: the legitimate decode is byte-exact and its entry
//        survives. Mutant BOOM_PPT_TEST_UNLIMITED_CREDIT must fail (a).
//   test_jpd_budget throw <json-dict-dir> <testdata dir>
//     7. a snapshot build that throws after its reservation N times leaves the budget at its baseline and the key
//        rebuildable (ReservationGuard); mutant BOOM_PPT_TEST_NO_RESERVE_GUARD must fail.
//   test_jpd_budget reclaim <json-dict-dir> <testdata dir> <ppt_vectors.txt>
//     5. RECLAIM under budget pressure: with idle 0x27 snapshots resident and a cap exactly 1 byte short,
//        (a) a NEW 0x27 dictId's own snapshot reservation, (b) a 0x28 PPMd snapshot build and (c) a 0x27
//        thread-arena reservation each succeed ONLY by reclaiming idle 0x27 entries (the mutant
//        -DBOOM_JPD_TEST_NO_RECLAIM must fail all three), and an entry IN USE is never reclaimed.
// MUTANTS (Makefile): -DBOOM_JPD_TEST_NO_CHARGE (snapshot not charged) and -DBOOM_JPD_TEST_NO_GROWTH_ENFORCE
// (the estimate trusted) must each make `all` FAIL.
#include "boom_lz_ffi.h"
#include "json_struct_ppmd.hpp"
#include "ppmd_dict_snapshot_cache.hpp"
#include <cstdio>
#include <string>
#include <chrono>
#include <thread>
#include <vector>

using namespace boom::ppt;
static int fails = 0;
static void check(bool c, const std::string& what) { std::printf("%s %s\n", c ? "ok  " : "FAIL", what.c_str()); if (!c) fails++; }
static bool rf(const std::string& p, std::vector<uint8_t>& b) {
  FILE* f = std::fopen(p.c_str(), "rb"); if (!f) return false;
  std::fseek(f, 0, SEEK_END); long s = std::ftell(f); std::fseek(f, 0, SEEK_SET);
  b.resize(static_cast<size_t>(s)); const bool ok = s == 0 || std::fread(b.data(), 1, b.size(), f) == b.size();
  std::fclose(f); return ok;
}
static std::vector<uint8_t> D[7];  // dictId -> blob (0 = cold)
static size_t dictIdOf27(const std::vector<uint8_t>& f) { return f[6]; }  // every committed vector has a 1-byte dictId
static int dec27(const std::vector<uint8_t>& f, std::vector<uint8_t>& out, size_t n) {
  const auto& d = D[dictIdOf27(f)]; out.assign(n, 0); int on = 0;
  const int r = boom_json_ppmd_dict_decode(f.data(), (int)f.size(), d.data(), (int)d.size(), (char*)out.data(), (int)n, &on);
  out.resize(r == 0 ? on : 0); return r;
}
static int dec29(const std::vector<uint8_t>& f, std::vector<uint8_t>& out, size_t n) {
  boom::jsp::Header h; if (boom::jsp::parseHeader(f.data(), f.size(), h) != 0) return -1;
  const auto& d = D[h.dictId]; out.assign(n, 0); int on = 0;
  const int r = boom_json_struct_ppmd_decode(f.data(), (int)f.size(), d.data(), (int)d.size(), (char*)out.data(), (int)n, &on);
  out.resize(r == 0 ? on : 0); return r;
}
static const unsigned ORDER = 16, MEM = 256u << 20;

static void hostile(const char* name, int flag, const std::vector<uint8_t>& data) {
  Registry& R = Registry::get();
  R.setMemoryCap(static_cast<size_t>(1) << 40);
  std::vector<uint8_t> fr(data.size() * 2 + 4096); int fn = 0;
  const int er = flag == 0x27
    ? boom_json_ppmd_dict_encode(data.data(), (int)data.size(), 6, D[6].data(), (int)D[6].size(), fr.data(), (int)fr.size(), &fn)
    : boom_json_struct_ppmd_encode(data.data(), (int)data.size(), 0x01, 6, D[6].data(), (int)D[6].size(), 0, fr.data(), (int)fr.size(), &fn);
  check(er == 0, std::string(name) + ": encode (rc " + std::to_string(er) + ")");
  if (er != 0) return;
  fr.resize(static_cast<size_t>(fn));
  std::string path = std::string("build/jpd_hostile_") + (flag == 0x27 ? "27" : "29") + ".boom";
  if (FILE* w = std::fopen(path.c_str(), "wb")) { std::fwrite(fr.data(), 1, fr.size(), w); std::fclose(w); }
  // the TRUE arena high-water of the PPMd stage, on a separate workspace with no hook
  size_t poff = 0, n = 0;
  if (flag == 0x27) { poff = 6 + 1 + (data.size() >= 16384 ? 3 : 2); n = data.size(); }
  else { boom::jsp::Header h; boom::jsp::parseHeader(fr.data(), fr.size(), h); poff = h.payloadOffset; n = h.interLen; }
  auto e = boom::ppmdcache::Cache::get().acquire(ORDER, MEM, D[6].data(), D[6].size());
  std::vector<uint8_t> tmp(n); size_t hw = 0; boom_ppmd7_ws ws{nullptr, 0};
  const int raw = e ? ppmd7_snap_decode_ex(e->snap, &ws, fr.data() + poff, fr.size() - poff, n, tmp.data(), nullptr, nullptr, 0, &hw) : -9;
  ppmd7_ws_free(&ws);
  const size_t realEst = e ? boom::ppmdcache::jpdArenaEstimate(e->snap, ORDER, MEM, n) : 0;
  const size_t base = e ? ppmd7_snap_used_bytes(e->snap) : 0;
  std::printf("measure %s: frame %zu B, PPMd stream %zu B, true arena high-water %zu B (%.1f B/byte over the snapshot), real estimate %zu B (%.1f B/byte)\n",
              name, fr.size(), n, hw, n ? double(hw > base ? hw - base : 0) / n : 0.0, realEst, n ? double(realEst - base) / n : 0.0);
  check(raw == 0, std::string(name) + ": raw PPMd decode");
  // Under the REAL estimate the hostile stream stays within it (evidence that 12 x order is an upper bound here).
  check(hw <= realEst, std::string(name) + ": under the REAL estimate the true high-water stays within it");
  // From here the TEST-ONLY hook shrinks the up-front estimate to the snapshot alone (growth 0), so every byte of
  // growth must come through the per-symbol enforcement: charged >= the true high-water, or -3 by name.
  boom::ppmdcache::jpdTestGrowthZero().store(true);
  const size_t est = boom::ppmdcache::jpdArenaEstimate(e->snap, ORDER, MEM, n);
  check(hw > est, std::string(name) + ": with the estimate shrunk (growth 0) the high-water exceeds it (the enforcement is exercised)");
  // charged at least the high-water on a fresh thread (cap lifted)
  size_t charge = 0; int rc = 0;
  std::thread t([&] {
    const size_t q0 = R.resident(); std::vector<uint8_t> o;
    rc = flag == 0x27 ? dec27(fr, o, data.size()) : dec29(fr, o, data.size());
    if (rc == 0 && o != data) rc = -99;
    charge = R.resident() - q0;
    releaseThread();
  });
  t.join();
  std::printf("measure %s charge: %zu B (high-water %zu B)\n", name, charge, hw);
  check(rc == 0 && charge >= hw, std::string(name) + ": decoded byte-exact and charged >= its true high-water (rc " + std::to_string(rc) + ")");
  // refused -3 by name when the cap cannot cover the growth past the estimate. Idle snapshots (from section 2)
  // would otherwise be RECLAIMED to pay for the growth (correct behaviour, m1-run #216: the 0x27 case then
  // decoded), so drop every idle entry first; dictId 6 stays, held by `e`.
  boom::ppmdcache::Cache::get().reclaimIdle(SIZE_MAX);
  // likewise idle 0x28 snapshots and idle threads' charges (evictable / reclaimable since 2026-11-23: m1-run #531
  // decoded instead of -3 because they paid for the growth)
  releaseThread();
  R.evictIdle(SIZE_MAX);
  R.setMemoryCap(R.resident() + est + (static_cast<size_t>(1) << 20));
  int rcCap = 0; std::string why;
  std::thread u([&] { std::vector<uint8_t> o; R.lastRefusal().clear();
                      rcCap = flag == 0x27 ? dec27(fr, o, data.size()) : dec29(fr, o, data.size());
                      why = R.lastRefusal(); releaseThread(); });
  u.join();
  check(rcCap == -3 && why.find("primed-model memory cap") != std::string::npos && why.find("0x27/0x29") != std::string::npos,
        std::string(name) + ": growth past the cap stops with -3 by name (rc " + std::to_string(rcCap) + ": " + why + ")");
  R.setMemoryCap(static_cast<size_t>(1) << 40);
  boom::ppmdcache::jpdTestGrowthZero().store(false);
}

int main(int argc, char** argv) {
  if (argc < 4) { std::fprintf(stderr, "usage: test_jpd_budget all|seq <json-dict-dir> <testdata> [ppt_vectors.txt]\n"); return 2; }
  const std::string mode = argv[1], dd = argv[2], td = argv[3];
  for (int i = 1; i <= 6; i++) check(rf(dd + "/id" + std::to_string(i) + ".bin", D[i]) && !D[i].empty(), "dictionary id " + std::to_string(i));
  Registry& R = Registry::get();
  if (mode == "throw") {
#ifdef BOOM_JPD_TEST_THROW_HOOKS
    auto& C = boom::ppmdcache::Cache::get();
    C.clear();
    const size_t base = R.resident();
    boom::ppmdcache::Cache::testThrowBuild() = 3;
    int threw = 0;
    for (int k = 0; k < 3; k++) { try { C.acquire(ORDER, MEM, D[3].data(), D[3].size()); } catch (const std::bad_alloc&) { threw++; } }
    check(threw == 3, "throw: 3 builds threw after their reservation (" + std::to_string(threw) + ")");
    check(R.resident() == base, "throw: the budget is back at its baseline (" + std::to_string(R.resident()) + " vs " + std::to_string(base) + ")");
    auto ok = C.acquire(ORDER, MEM, D[3].data(), D[3].size());
    check(ok && ok->snap, "throw: the key is still buildable afterwards");
#else
    check(false, "built without BOOM_JPD_TEST_THROW_HOOKS");
#endif
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  // ---- once (security review 2026-11-24): M = 8 threads decode the SAME 0x27 key while the budget is held 4 MiB short
  // of its build. The admission (and its opt-in wait) runs OUTSIDE the once-flag, so at most BOOM_PRIMED_ADMIT_MAX_WAITERS
  // (3 here) wait and the other 5 are refused -3 AT ONCE; none returns data from a half-built entry, and once the holder
  // releases, the key decodes byte-exact. The MUTANT BOOM_JPD_TEST_WAIT_IN_ONCE admits inside the flag: one thread waits
  // there and the other 7 park on the flag, uncounted, so none is refused at once. ----
  if (mode == "once") {
    auto& C = boom::ppmdcache::Cache::get();
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    C.clear(); releaseThread(); R.evictIdle(SIZE_MAX);
    const char* src = "{\"@context\":\"https://schema.org\",\"@type\":\"Organization\",\"name\":\"once\"}";
    std::vector<uint8_t> fr(256); int fn = 0;
    check(boom_json_ppmd_dict_encode((const unsigned char*)src, (int)std::strlen(src), 3, D[3].data(), (int)D[3].size(), fr.data(), (int)fr.size(), &fn) == 0,
          "once: a real dictId-3 frame");
    fr.resize(static_cast<size_t>(fn));
    C.clear(); releaseThread(); R.evictIdle(SIZE_MAX);  // the key is NOT built: every decoder below needs the build
    const size_t need = static_cast<size_t>(MEM) + D[3].size() + static_cast<size_t>(MEM);
    R.setMemoryCap(R.resident() + need + (static_cast<size_t>(4) << 20));
    check(R.reserveBytes(static_cast<size_t>(8) << 20), "once: a holder takes 8 MiB (not reclaimable): the build is 4 MiB short");
    R.setAdmitWaitMs(1500); R.setAdmitMaxWaiters(3);
    constexpr int M = 8;
    int rc[M]; double took[M]; std::string why[M];
    std::vector<std::thread> ts;
    for (int k = 0; k < M; k++)
      ts.emplace_back([&, k] {
        std::vector<uint8_t> o;
        const auto t0 = std::chrono::steady_clock::now();
        rc[k] = dec27(fr, o, std::strlen(src));
        took[k] = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
        why[k] = R.lastRefusal();
        releaseThread();
      });
    for (auto& t : ts) t.join();
    R.refundBytes(static_cast<size_t>(8) << 20);
    R.setAdmitWaitMs(-1); R.setAdmitMaxWaiters(-1);
    int quick = 0, waited = 0, ok = 0;
    for (int k = 0; k < M; k++) { if (rc[k] == -3 && took[k] < 50) quick++; else if (rc[k] == -3) waited++; else if (rc[k] == 0) ok++; }
    std::printf("measure once: %d decoders on one key, max 3 waiting: %d refused at once, %d waited then refused, %d decoded\n", M, quick, waited, ok);
    for (int k = 0; k < M; k++) std::printf("measure once thread %d: rc %d after %.1f ms (%s)\n", k, rc[k], took[k], why[k].c_str());
    check(quick >= M - 3, "once: the decoders past the waiter cap are refused -3 AT ONCE (" + std::to_string(quick) + " >= " + std::to_string(M - 3) + ")");
    check(waited <= 3, "once: at most BOOM_PRIMED_ADMIT_MAX_WAITERS decoders waited (" + std::to_string(waited) + ")");
    check(ok == 0, "once: no decode returned data while the build could not be admitted (no half-built entry)");
    std::vector<uint8_t> back;
    const int rcF = dec27(fr, back, std::strlen(src));
    check(rcF == 0 && back.size() == std::strlen(src) && std::memcmp(back.data(), src, back.size()) == 0, "once: after the holder releases, the key decodes byte-exact");
    // (f) a FAILED build (returns normally with snap == nullptr, 200 ms slow) while 8 threads wait on the SAME key: every
    // thread returns an error (-1 / -3) with no output, none dereferences the half-built entry (run under ASan / TSan by
    // make test-jpd-once-sanitize), and once builds succeed again the key decodes. (Lead 2026-11-24.)
#ifdef BOOM_JPD_TEST_THROW_HOOKS
    {
      C.clear(); releaseThread(); R.evictIdle(SIZE_MAX);
      R.setMemoryCap(static_cast<size_t>(1) << 40);
      boom::ppmdcache::Cache::testFailBuild().store(1000);  // every build fails while the threads run
      int frc[M]; size_t fout[M];
      std::vector<std::thread> fs;
      for (int k = 0; k < M; k++)
        fs.emplace_back([&, k] { std::vector<uint8_t> o; frc[k] = dec27(fr, o, std::strlen(src)); fout[k] = o.size(); releaseThread(); });
      for (auto& t : fs) t.join();
      boom::ppmdcache::Cache::testFailBuild().store(0);
      int errs = 0; for (int k = 0; k < M; k++) errs += (frc[k] == -1 || frc[k] == -3) && fout[k] == 0;
      std::printf("measure once failed build: %d / %d threads returned an error with no output\n", errs, M);
      check(errs == M, "once (f): a failed build with 8 threads on the key: every thread returns -1 / -3, no output, no crash");
      std::vector<uint8_t> b2;
      check(dec27(fr, b2, std::strlen(src)) == 0 && b2.size() == std::strlen(src) && std::memcmp(b2.data(), src, b2.size()) == 0,
            "once (f): after the failures the key builds and decodes byte-exact");
    }
#endif
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  if (mode == "credit") {
    auto& C = boom::ppmdcache::Cache::get();
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    // tiny primed frames, one per dictId 1-6 (real JSON idiom, payload >= the 8 B floor)
    std::vector<std::vector<uint8_t>> tiny(7);
    const char* src = "{\"@context\":\"https://schema.org\",\"@type\":\"Organization\",\"name\":\"x\"}";
    for (int i = 1; i <= 6; i++) {
      std::vector<uint8_t> fr(256); int fn = 0;
      check(boom_json_ppmd_dict_encode((const unsigned char*)src, (int)std::strlen(src), i, D[i].data(), (int)D[i].size(), fr.data(), (int)fr.size(), &fn) == 0,
            "tiny frame for dictId " + std::to_string(i));
      fr.resize(static_cast<size_t>(fn)); tiny[i] = fr;
    }
    const size_t srcLen = std::strlen(src);
    // (a) rotation under the per-cache cap of 1 MiB: every new key evicts the previous one
    C.clear(); boom_ppmd_dict_cache_set_cap_mib(1);
    // the fleet credit starts FULL in a fresh process (2026-11-24); this bound is about what the frames EARN, so start
    // from an empty pool (one spend: the unlimited-credit mutant never lowers it, so no loop)
    R.spendRebuild(R.rebuildCredit());
    int ok = 0, refusedRebuild = 0, other = 0;
    for (int round = 0; round < 20; round++)
      for (int i = 1; i <= 6; i++) {
        std::vector<uint8_t> o; R.lastRefusal().clear();
        const int rc = dec27(tiny[i], o, srcLen);
        if (rc == 0) ok++;
        else if (rc == -3 && R.lastRefusal().find("rebuild budget") != std::string::npos) refusedRebuild++;
        else other++;
      }
    std::printf("measure credit rotation: %d decoded, %d rebuilds refused, %d other; tiny frames %zu-%zu B; credit now %zu B\n",
                ok, refusedRebuild, other, tiny[1].size(), tiny[6].size(), R.rebuildCredit());
    check(refusedRebuild > 0 && other == 0, "(a) tiny rotating frames: rebuilds are refused -3 by name once the credit is spent");
    {
      std::vector<uint8_t> f, x, o;
      check(rf(td + "/json_ppmd_dict.boom", f) && rf(td + "/json_ppmd_dict.expected", x), "real vector json_ppmd_dict");
      int rc = dec27(f, o, x.size());  // a real-sized frame earns ~1024 x 3 KB and rebuilds dictId 1
      if (rc == -3) rc = dec27(f, o, x.size());  // its own decode earned the credit the first attempt lacked
      check(rc == 0 && o == x, "(a) a real-sized frame afterwards still decodes (rc " + std::to_string(rc) + ")");
    }
    // (b) the LEGITIMATE case: the two smallest committed real 0x27 frames, alternating between dictIds 6 and 1
    {
      std::vector<uint8_t> fa, xa, fb, xb, o;
      rf(td + "/json_ppmd_dict_bom.boom", fa); rf(td + "/json_ppmd_dict_bom.expected", xa);
      rf(td + "/json_ppmd_dict.boom", fb); rf(td + "/json_ppmd_dict.expected", xb);
      C.clear();
      int okA = 0, okB = 0, refA = 0, refB = 0;
      for (int k = 0; k < 20; k++) {
        if (dec27(fa, o, xa.size()) == 0 && o == xa) okA++; else refA++;
        if (dec27(fb, o, xb.size()) == 0 && o == xb) okB++; else refB++;
      }
      std::printf("measure legitimate alternation (cap 1 MiB, every switch evicts): dictId 6 frame %zu B: %d ok / %d refused; dictId 1 frame %zu B: %d ok / %d refused\n",
                  fa.size(), okA, refA, fb.size(), okB, refB);
      check(refA + refB == 0, "(b) the legitimate alternation of the smallest real 0x27 frames is never refused");
    }
    boom_ppmd_dict_cache_set_cap_mib(512);
    // (c) a refused rebuild evicts NOTHING: drain the credit with rotation, then try a rebuild under a global cap
    // that would need a reclaim; the idle entries must survive.
    {
      C.clear(); boom_ppmd_dict_cache_set_cap_mib(1);
      for (int round = 0; round < 3; round++) for (int i = 1; i <= 6; i++) { std::vector<uint8_t> o; dec27(tiny[i], o, srcLen); }
      C.acquire(ORDER, MEM, nullptr, 0);   // a cold entry (free) evicts the rest under the 1 MiB cap and stays IDLE
      boom_ppmd_dict_cache_set_cap_mib(512);
      R.spendRebuild(R.rebuildCredit());   // drain the pool, so dictId 5's rebuild below is refused for credit
      unsigned long long h0, m0, e0, b0, n0; boom_ppmd_dict_cache_stats(&h0, &m0, &e0, &b0, &n0);
      R.setMemoryCap(R.resident() + 1);   // any reservation would need a reclaim
      std::vector<uint8_t> o; R.lastRefusal().clear();
      const int rc = dec27(tiny[5], o, srcLen);  // dictId 5: built before, evicted -> a REbuild without credit
      unsigned long long h1, m1, e1, b1, n1; boom_ppmd_dict_cache_stats(&h1, &m1, &e1, &b1, &n1);
      std::printf("measure refused rebuild: rc %d (%s), evictions %llu -> %llu, credit %zu B\n", rc, R.lastRefusal().c_str(), e0, e1, R.rebuildCredit());
      check(rc == -3 && e1 == e0, "(c) a rebuild refused for credit evicts nothing (evictions unchanged)");
      R.setMemoryCap(static_cast<size_t>(1) << 40);
    }
    // (d) hostile rotation concurrent with a legitimate decode that HOLDS its snapshot
    {
      C.clear();
      std::vector<uint8_t> fa, xa; rf(td + "/json_ppmd_dict_bom.boom", fa); rf(td + "/json_ppmd_dict_bom.expected", xa);
      auto held = C.acquire(ORDER, MEM, D[6].data(), D[6].size());
      boom_ppmd_dict_cache_set_cap_mib(1);
      std::atomic<bool> stop{false};
      std::thread hostileT([&] { while (!stop.load()) for (int i = 1; i <= 5; i++) { std::vector<uint8_t> o; dec27(tiny[i], o, srcLen); } releaseThread(); });
      int good = 0;
      for (int k = 0; k < 20; k++) { std::vector<uint8_t> o; if (dec27(fa, o, xa.size()) == 0 && o == xa) good++; }
      stop.store(true); hostileT.join();
      check(good == 20, "(d) the legitimate decode stays byte-exact during a hostile rotation (" + std::to_string(good) + "/20)");
      check(held && held->snap && C.acquire(ORDER, MEM, D[6].data(), D[6].size()).get() == held.get(), "(d) the snapshot it holds is never evicted");
      boom_ppmd_dict_cache_set_cap_mib(512);
    }
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  if (mode == "reclaim") {
    if (argc < 5) { std::fprintf(stderr, "reclaim needs ppt_vectors.txt\n"); return 2; }
    FILE* L = std::fopen(argv[4], "r"); char line[4096], path[1024];
    while (L && std::fgets(line, sizeof line, L)) {
      unsigned id, a, b, mask; std::vector<uint8_t> d;
      if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5 && rf(path, d)) R.add(id, d.data(), d.size(), a, b, mask, 0, 0);
    }
    if (L) std::fclose(L);
    auto& C = boom::ppmdcache::Cache::get();
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    auto fill = [&](int from, int to) { for (int i = from; i <= to; i++) C.acquire(ORDER, MEM, D[i].data(), D[i].size()); };
    // (a) a new 0x27 dictId's own reservation: ids 1-5 idle, the cap 1 byte short of id 6's up-front charge
    C.clear(); fill(1, 5);
    const size_t need6 = static_cast<size_t>(MEM) + D[6].size() + static_cast<size_t>(MEM);
    R.setMemoryCap(R.resident() + need6 - 1);
    bool capped = false;
    auto e6 = C.acquire(ORDER, MEM, D[6].data(), D[6].size(), &capped);
    check(e6 && !capped, "(a) a new 0x27 dictId's own reservation succeeds by reclaiming idle 0x27 entries");
    e6.reset();
    // (b) a 0x28 PPMd build: ids 1-6 idle, the cap 1 byte short of the build's up-front charge
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    C.clear(); fill(0, 6);
    DictEntry* p1 = R.find(1);
    check(p1 != nullptr, "0x28 PPMd id 1 registered");
    if (p1) {
      const size_t need28 = (p1->residentHint ? p1->residentHint : static_cast<size_t>(p1->memMiB) << 20) + p1->bytes.size() + arenaResident(p1->memMiB, 0);
      R.setMemoryCap(R.resident() + need28 - 1);
      bool c28 = false;
      check(Registry::snapOf(p1, &c28) != nullptr && !c28, "(b) a 0x28 snapshot build succeeds by reclaiming idle 0x27 entries");
    }
    // (c) a 0x27 thread-arena reservation; the entry being decoded is IN USE and must survive the reclaim
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    C.clear(); fill(1, 6);
    std::vector<uint8_t> f, x, o;
    check(rf(td + "/json_ppmd_dict_bom.boom", f) && rf(td + "/json_ppmd_dict_bom.expected", x), "bom vector");
    auto held = C.acquire(ORDER, MEM, D[6].data(), D[6].size());  // the frame's dict (6), held IN USE
    const size_t est = held ? boom::ppmdcache::jpdArenaEstimate(held->snap, ORDER, MEM, x.size()) : 0;
    int rc = 0;
    std::thread t([&] {
      R.setMemoryCap(R.resident() + est - 1);
      rc = dec27(f, o, x.size());
      releaseThread();
    });
    t.join();
    check(rc == 0 && o == x, "(c) a 0x27 thread-arena reservation succeeds by reclaiming idle entries (rc " + std::to_string(rc) + ")");
    check(held && C.acquire(ORDER, MEM, D[6].data(), D[6].size()).get() == held.get(), "(c) the entry in use was not reclaimed (still the cached snapshot)");
    held.reset();
    // (d) the decode HOLDS its cached snapshot BEFORE reserving the thread arena, so the reclaim that reservation
    // triggers can never evict the snapshot this same decode needs. Load-bearing set-up: dictId 6 is the ONLY
    // idle entry and the cap is 1 byte short of the arena, so the only way to "succeed" would be to evict the
    // snapshot in use. Correct: refused -3 by name, the snapshot NOT evicted and NOT rebuilt.
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    C.clear();
    // 0x28 idle snapshots are evictable since 2026-11-23 (Registry::evictIdle): (b) left PPMd id 1 idle, which
    // m1-run #470 showed paying for the arena. Evict them first so dictId 6 really is the ONLY idle entry.
    R.evictIdle(SIZE_MAX);
    int rc1 = -9; std::thread w([&] { rc1 = dec27(f, o, x.size()); releaseThread(); }); w.join();   // builds dictId 6, then idle
    unsigned long long h0, m0, e0, b0, n0;
    boom_ppmd_dict_cache_stats(&h0, &m0, &e0, &b0, &n0);
    auto peek = C.acquire(ORDER, MEM, D[6].data(), D[6].size());
    const size_t est6 = peek ? boom::ppmdcache::jpdArenaEstimate(peek->snap, ORDER, MEM, x.size()) : 0;
    peek.reset();
    boom_ppmd_dict_cache_stats(&h0, &m0, &e0, &b0, &n0);
    int rc2 = -9; std::string why2;
    std::thread v([&] { R.setMemoryCap(R.resident() + est6 - 1); R.lastRefusal().clear(); rc2 = dec27(f, o, x.size()); why2 = R.lastRefusal(); releaseThread(); });
    v.join();
    unsigned long long h1, m1, e1, b1, n1;
    boom_ppmd_dict_cache_stats(&h1, &m1, &e1, &b1, &n1);
    check(rc1 == 0, "(d) first decode builds the snapshot");
    check(rc2 == -3 && why2.find("primed-model memory cap") != std::string::npos, "(d) the arena 1 byte short is refused -3 by name, not paid for by evicting the snapshot in use (rc " + std::to_string(rc2) + ")");
    check(m1 == m0 && e1 == e0, "(d) the snapshot in use was neither evicted nor rebuilt (misses " + std::to_string(m0) + " -> " + std::to_string(m1) + ", evictions " + std::to_string(e0) + " -> " + std::to_string(e1) + ")");
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    int rc3 = -9; std::thread z([&] { rc3 = dec27(f, o, x.size()); releaseThread(); }); z.join();
    unsigned long long h2, m2, e2, b2, n2;
    boom_ppmd_dict_cache_stats(&h2, &m2, &e2, &b2, &n2);
    check(rc3 == 0 && o == x && m2 == m0, "(d) and the next decode reuses it (no rebuild)");
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  if (mode == "seq") {
    if (argc < 5) { std::fprintf(stderr, "seq needs ppt_vectors.txt\n"); return 2; }
    check(R.memoryCap() == Registry::PRIMED_MODEL_BUDGET_DEFAULT, "default cap (" + std::to_string(R.memoryCap() >> 20) + " MiB)");
    // the 0x28 registry, as test_ppt_budget registers it
    FILE* L = std::fopen(argv[4], "r"); char line[4096], path[1024]; std::string html, htmlExp;
    while (L && std::fgets(line, sizeof line, L)) {
      unsigned id, a, b, mask; std::vector<uint8_t> d; char fa[1024], fb[1024];
      if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5 && rf(path, d)) R.add(id, d.data(), d.size(), a, b, mask, 0, 0);
      else if (std::sscanf(line, "cmdict %u %1023s %u %u", &id, path, &a, &mask) == 4 && rf(path, d)) R.addCm(id, d.data(), d.size(), a, mask);
      else if (std::sscanf(line, "pos %1023s %1023s", fa, fb) == 2 && std::string(fa).find("ppt_html_all") != std::string::npos) { html = fa; htmlExp = fb; }
    }
    if (L) std::fclose(L);
    std::vector<uint8_t> f, x, o;
    check(rf(td + "/json_ppmd_dict_bom.boom", f) && rf(td + "/json_ppmd_dict_bom.expected", x) && dec27(f, o, x.size()) == 0 && o == x, "seq: 0x27 frame under the default cap");
    check(rf(td + "/json_struct_ppmd_dict.boom", f) && rf(td + "/json_struct_ppmd_dict.expected", x) && dec29(f, o, x.size()) == 0 && o == x, "seq: 0x29 frame under the default cap");
    check(!html.empty() && rf(html, f) && rf(htmlExp, x) && decode(f.data(), f.size(), o) == OK && o == x, "seq: then ppt_html_all (0x28) under the default cap");
    std::printf("measure seq: resident %zu B of cap %zu B\n", R.resident(), R.memoryCap());
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  // 1. byte-exact committed vectors
  for (const char* n : {"json_ppmd_dict_bom", "json_ppmd_dict_latin1", "json_ppmd_dict_primed_floor_ok", "json_ppmd_dict_cold_tiny"}) {
    std::vector<uint8_t> f, x, o;
    check(rf(td + "/" + n + ".boom", f) && rf(td + "/" + n + ".expected", x) && dec27(f, o, x.size()) == 0 && o == x, std::string("byte-exact ") + n);
  }
  for (const char* n : {"json_struct_ppmd_dict", "json_struct_ppmd_primed_floor_ok", "json_struct_ppmd_cold_tiny"}) {
    std::vector<uint8_t> f, x, o;
    check(rf(td + "/" + n + ".boom", f) && rf(td + "/" + n + ".expected", x) && dec29(f, o, x.size()) == 0 && o == x, std::string("byte-exact ") + n);
  }
  // 2. every snapshot (cold + ids 1-6) is charged at least its real size
  boom_ppmd_dict_cache_clear();
  size_t total = 0;
  for (int i = 0; i <= 6; i++) {
    const size_t q0 = R.resident();
    auto e = boom::ppmdcache::Cache::get().acquire(ORDER, MEM, D[i].data(), D[i].size());
    const size_t got = R.resident() - q0;
    total += got;
    std::printf("measure snapshot dictId %d (%zu B dict): charged %zu B, snapshot %zu B\n", i, D[i].size(), got, e ? e->bytes : 0);
    check(e && got >= e->bytes && got > 0, "snapshot dictId " + std::to_string(i) + " is charged at least its real size");
  }
  std::printf("measure snapshots total: %zu B (%.1f MiB) for cold + ids 1-6\n", total, total / 1048576.0);
  // 3. hostile frames
  const size_t L = 200000;
  std::vector<uint8_t> raw(L);
  uint64_t x = 0x9E3779B97F4A7C15ull;
  for (size_t k = 0; k < L; k++) { x ^= x << 13; x ^= x >> 7; x ^= x << 17; raw[k] = static_cast<uint8_t>(x >> 32); }
  hostile("hostile 0x27", 0x27, raw);
  std::vector<uint8_t> js = {'['};
  for (size_t k = 0; js.size() < L; k++) {
    if (k) js.push_back(',');
    js.push_back('"');
    for (int c = 0; c < 64; c++) { x ^= x << 13; x ^= x >> 7; x ^= x << 17; uint8_t ch = static_cast<uint8_t>(0x23 + (x >> 32) % 0x39); if (ch == '\\') ch = '#'; js.push_back(ch); }
    js.push_back('"');
  }
  js.push_back(']');
  hostile("hostile 0x29", 0x29, js);
  std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
  return fails ? 1 : 0;
}
