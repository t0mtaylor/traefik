// test_ppt_budget.cpp — flag (0x02, 0x28) process-wide PRIMED-MODEL MEMORY CAP (ffi 13400; the shared
// contract with Rust/WASM). Codec built from source; registry = the dict / cmdict lines of
// testdata/ppt_vectors.txt (real blobs).
//
//   test_ppt_budget <ppt_vectors.txt> <src/primed-ppmd-text-dict-registry.json>
//
// First, a COLD build of PPMd id 1 (the largest single legitimate model: registry residentBytes + blob +
// the one working arena, ~361 MiB) must decode a real conformance frame byte-exact under the default cap.
//
// Hostile shape: one tiny frame per registered entry - primed PPMd (coder 0, ids 1-4), CM v1 (coder 2)
// and CM-HX (coder 4) on every CM entry - each naming an UNBUILT snapshot. Under the default cap each
// frame either builds its snapshot (then fails the zero CRC: -1) or, when its planned bytes would pass
// the cap, is refused by name with -3 BEFORE any build. Checked: the cap is never passed, at least one
// frame is refused, the refusal text, a snapshot larger than the whole cap, the model-count cap.
// It also PRINTS the measurement the default depends on: planned bytes per kind, the resident charge
// after each build (PPMd trued down to the real snapshot size) and the process peak RSS.
// The MUTANT (-DBOOM_PPT_TEST_NO_PRIMED_BUDGET) must FAIL (every frame builds).
#include "primed_ppmd_text.hpp"
#include <cstdio>
#include <string>
#include <thread>
#include <map>
#include <atomic>
#include <algorithm>
#include <chrono>
#include <sys/resource.h>
// AddressSanitizer build? (an RSS-based assertion is not a property of the code under ASan)
#if defined(__SANITIZE_ADDRESS__)
#define PPT_BUDGET_ASAN 1
#elif defined(__has_feature)
#if __has_feature(address_sanitizer)
#define PPT_BUDGET_ASAN 1
#endif
#endif
#ifndef PPT_BUDGET_ASAN
#define PPT_BUDGET_ASAN 0
#endif
#if defined(__APPLE__)
#include <mach/mach.h>
#else
#include <unistd.h>
#endif

using namespace boom::ppt;

static int fails = 0;
static void check(bool c, const std::string& what) { std::printf("%s %s\n", c ? "ok  " : "FAIL", what.c_str()); if (!c) fails++; }
static bool rf(const std::string& p, std::vector<uint8_t>& b) {
  FILE* f = std::fopen(p.c_str(), "rb");
  if (!f) return false;
  std::fseek(f, 0, SEEK_END); const long s = std::ftell(f); std::fseek(f, 0, SEEK_SET);
  b.resize(static_cast<size_t>(s));
  const bool ok = !s || std::fread(b.data(), 1, b.size(), f) == b.size();
  std::fclose(f);
  return ok;
}
static std::vector<uint8_t> compact(uint8_t sel) {  // BOOM 02 28 03 | n=100 | crc 0 | sel | 20 zero payload bytes
  std::vector<uint8_t> f = {0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x28, 0x03, 100, 0, 0, 0, 0, sel};
  f.insert(f.end(), 20, 0);
  return f;
}
static double peakMiB() {
  struct rusage ru; getrusage(RUSAGE_SELF, &ru);
#if defined(__APPLE__)
  return ru.ru_maxrss / 1048576.0;  // bytes
#else
  return ru.ru_maxrss / 1024.0;     // KiB
#endif
}
static double mib(size_t b) { return b / 1048576.0; }
// Bounded spin-wait for the eviction / admission tests: at most 60 s, so a stuck worker fails its check (and the
// binary ends) instead of hanging the CPU lane (m1-run #484). Returns whether cond became true.
template <class C> static bool waitFor(C cond) {
  const auto end = std::chrono::steady_clock::now() + std::chrono::seconds(60);
  while (!cond()) { if (std::chrono::steady_clock::now() > end) return false; std::this_thread::sleep_for(std::chrono::milliseconds(1)); }
  return true;
}
// CURRENT resident set size in bytes (not the peak): /proc/self/statm on Linux, task_info on macOS.
static size_t rssNow() {
#if defined(__APPLE__)
  mach_task_basic_info_data_t info; mach_msg_type_number_t n = MACH_TASK_BASIC_INFO_COUNT;
  if (task_info(mach_task_self(), MACH_TASK_BASIC_INFO, reinterpret_cast<task_info_t>(&info), &n) != KERN_SUCCESS) return 0;
  return static_cast<size_t>(info.resident_size);
#else
  FILE* f = std::fopen("/proc/self/statm", "r");
  if (!f) return 0;
  unsigned long sz = 0, res = 0;
  const int k = std::fscanf(f, "%lu %lu", &sz, &res);
  std::fclose(f);
  return k == 2 ? static_cast<size_t>(res) * static_cast<size_t>(sysconf(_SC_PAGESIZE)) : 0;
#endif
}
// The GENERATED planned charge (primed_budget_table.h) of (id, kind): the fleet contract C++ must charge.
static long long tableCharge(uint32_t id, uint32_t kind, unsigned long long* arena = nullptr) {
  for (const auto& c : BOOM_PRIMED_CHARGES)
    if (c.id == id && c.kind == kind) { if (arena) *arena = c.arena; return static_cast<long long>(c.bytes); }
  return -1;
}

int main(int argc, char** argv) {
  // LINE-buffered: m1-run #406 crashed with its last printed line 4 KiB BEHIND the crash (a file is fully
  // buffered), which pointed the diagnosis at the wrong block. A crash must be attributed to the block it hit.
  std::setvbuf(stdout, nullptr, _IOLBF, 0);
  testEvictOff() = true;  // the blocks before "IDLE-SNAPSHOT EVICTION" measure the bare cap (see primed_ppmd_text.hpp evictOn)
  if (argc < 3) { std::fprintf(stderr, "usage: test_ppt_budget <ppt_vectors.txt> <dict-registry.json> [--plan-delta]\n"); return 2; }
  const bool planDelta = argc > 3 && std::string(argv[3]) == "--plan-delta";
  const bool codersMode = argc > 3 && std::string(argv[3]) == "--coders";
  const bool rotateMode = argc > 3 && std::string(argv[3]) == "--ws-rotate";
  const bool throwMode = argc > 3 && std::string(argv[3]) == "--throw";
  const int e4Repeat = argc > 4 && std::string(argv[3]) == "--e4-repeat" ? std::atoi(argv[4]) : 0;
  const bool freshMode = argc > 3 && std::string(argv[3]) == "--fresh";
  const int e1Repeat = argc > 4 && std::string(argv[3]) == "--e1-repeat" ? std::atoi(argv[4]) : 0;
  Registry& R = Registry::get();
  // registry "residentBytes": {"1": n, ...} (a flat object of integers; scanned, not parsed)
  std::vector<uint8_t> regj;
  if (!rf(argv[2], regj)) { std::printf("FAIL %s\n", argv[2]); return 1; }
  const std::string rj(regj.begin(), regj.end());
  auto residentOf = [&](unsigned id) -> size_t {
    const size_t o = rj.find("\"residentBytes\"");
    if (o == std::string::npos) return 0;
    const size_t c = rj.find('}', o);
    const std::string key = "\"" + std::to_string(id) + "\"";
    const size_t k = rj.find(key, o);
    if (k == std::string::npos || k > c) return 0;
    return static_cast<size_t>(std::strtoull(rj.c_str() + rj.find(':', k) + 1, nullptr, 10));
  };
  std::vector<std::pair<std::string, std::string>> pos;
  FILE* L = std::fopen(argv[1], "r");
  if (!L) { std::perror(argv[1]); return 2; }
  char line[4096], path[1024];
  std::vector<uint32_t> ppmdIds, cmIds;
  while (std::fgets(line, sizeof line, L)) {
    unsigned id, a, b, mask; std::vector<uint8_t> d;
    if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5) {
      if (!rf(path, d)) { check(false, std::string("dictionary ") + path); continue; }
      const size_t hint = residentOf(id);
      if (id <= 4) check(hint > 0, "registry residentBytes for PPMd id " + std::to_string(id) + ": " + std::to_string(hint));
      if (R.add(id, d.data(), d.size(), a, b, mask, 0, hint) == OK && id <= 4) ppmdIds.push_back(id);
    } else if (std::sscanf(line, "cmdict %u %1023s %u %u", &id, path, &a, &mask) == 4) {
      if (!rf(path, d)) { check(false, std::string("dictionary ") + path); continue; }
      if (R.addCm(id, d.data(), d.size(), a, mask) == OK) cmIds.push_back(id);
    } else {
      char fa[1024], fb[1024];
      if (std::sscanf(line, "pos %1023s %1023s", fa, fb) == 2) pos.emplace_back(fa, fb);
    }
  }
  std::fclose(L);
  // ---- --e1-repeat N (m1-run #627: html_18 came out 11,564 B = the no-CM frame even with the cap LIFTED, i.e. the
  // encoder's self-check failed and it re-ran without CM). The two census files, uncapped and at the default cap, N times
  // in one process; every self-check failure prints its decode rc and refusal, every size that differs from Rust's. ----
  if (e1Repeat > 0) {
    testEvictOff() = false;
    struct CF { const char* path; size_t rust; };
    const CF files[] = {{"../../integrations/servers/nginx/benchmark/real-world-content/html_0_google_com.html", 13281},
                        {"../../integrations/servers/nginx/benchmark/real-world-content/html_18_medium_com.html", 10282}};
    int bad = 0, scFail = 0;
    for (int round = 0; round < e1Repeat; round++)
      for (const CF& cf : files)
        for (int capped = 0; capped < 2; capped++) {
          std::vector<uint8_t> in; rf(cf.path, in);
          R.setMemoryCap(capped ? static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT) : static_cast<size_t>(1) << 40);
          std::vector<uint8_t> f; uint64_t sc = 0; SelfCheckInfo why;
          std::thread t([&] {
            const uint64_t sc0 = selfCheckFailures().load();
            ColdOrders co = policyOrders(0);
            encodeBest(in.data(), in.size(), TYPE_HTML, co, {512}, f);
            sc = selfCheckFailures().load() - sc0; why = lastSelfCheck();
            releaseThread();
          });
          t.join();
          if (std::getenv("BOOM_PPT_TEST_NO_REUSE")) { releaseThread(); reclaimIdleThreads(SIZE_MAX); R.evictIdle(SIZE_MAX); }  // fresh models per frame
          const char* base = std::strrchr(cf.path, '/') + 1;
          if (sc) { scFail++; std::printf("measure E1R round %d %s %s: SELF-CHECK FAILED %llu x, last rc %d \"%s\"\n", round, base, capped ? "capped" : "uncapped", static_cast<unsigned long long>(sc), why.rc, why.why.c_str()); }
          if (f.size() != cf.rust) { bad++; std::printf("measure E1R round %d %s %s: %zu B (Rust %zu)\n", round, base, capped ? "capped" : "uncapped", f.size(), cf.rust); }
        }
    std::printf("measure E1R: %d rounds x 2 files x 2 caps: %d sizes differ from Rust, %d encodes with a self-check failure\n", e1Repeat, bad, scFail);
    check(bad == 0 && scFail == 0, "E1 repeated: every encode equals Rust and no self-check fails");
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  // ---- --fresh (lead 2026-11-24; m1-run #590): a FRESH process at the DEFAULT cap decodes tiny primed frames across
  // EVERY registered 0x28 model (PPMd 1-4, CM v1 5-8), two rounds in a row. They do not all fit, so round 2 REBUILDS
  // evicted models. A valid stream must never be refused for that: no -3. The rebuild credit starts FULL, so a fresh
  // process can rebuild; the MUTANT BOOM_PPT_TEST_CREDIT_STARTS_ZERO (mutant 24) starts it empty and must fail. The
  // compact frames carry 20 zero payload bytes: the model is made and the zero CRC fails -1, which is the expected rc. ----
  if (freshMode) {
    testEvictOff() = false;
    int bomb = 0, frames = 0; std::string why;
    std::thread t([&] {
      for (int round = 0; round < 2; round++)
        for (uint32_t id = 1; id <= 8; id++) {
          const uint8_t kind = id <= 4 ? CODER_PPMD : CODER_CM_PRIMED;
          std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((kind << 4) | id));
          Registry::lastRefusal().clear();
          const int rc = decode(fr.data(), fr.size(), o);
          frames++;
          if (rc == BOMB) { bomb++; if (why.empty()) why = Registry::lastRefusal(); }
        }
      releaseThread();
    });
    t.join();
    std::printf("measure fresh process: %d tiny frames over 8 models x 2 rounds at %.0f MiB: %d refused -3, %llu evictions, %llu rebuilds, credit left %zu B (\"%s\")\n",
                frames, mib(R.memoryCap()), bomb, static_cast<unsigned long long>(R.evictions()), static_cast<unsigned long long>(R.rebuilds()), R.rebuildCredit(), why.c_str());
    check(R.rebuilds() > 0, "fresh: round 2 really REBUILT evicted models (else the case is not exercised)");
    check(bomb == 0, "fresh: a fresh process decoding tiny frames across every model is never refused -3 (" + std::to_string(bomb) + ")");
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  // ---- --e4-repeat N (lead 2026-11-24, DETERMINISM): the E4 server worker N times in one process. A single-threaded
  // worker must emit the SAME bytes every run. Every request that differs from the uncapped reference prints whether
  // encodeBest declined, the skips / evictions / rebuilds it saw, the last refusal, and both frames' layout + record
  // coder bytes, so the source of any difference is named. ----
  if (e4Repeat > 0) {
    testEvictOff() = false;
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in, ref; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}, {}}, {"js_9_facebook_com.js", TYPE_JS, {}, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}, {}}};
    for (auto& b : bodies) rf(std::string(D) + b.name, b.in);
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    { std::thread t([&] { for (auto& b : bodies) { ColdOrders co = policyOrders(1); encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, b.ref); } releaseThread(); }); t.join(); }
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucket(1e9, 1e12);
    auto skipsNow = [&] { return R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX); };
    auto coders = [](const std::vector<uint8_t>& f) {  // layout byte + the first bytes after the varint length / crc
      std::string o = f.size() > 7 ? "layout " + std::to_string(f[6]) + " tf " + std::to_string(f[7]) : "empty";
      return o;
    };
    int bad = 0;
    for (int run = 0; run < e4Repeat; run++) {
      int same = 0;
      std::thread worker([&] {
        for (int i = 0; i < 20; i++) {
          B& b = bodies[static_cast<size_t>(i) % bodies.size()];
          std::vector<uint8_t> f; ColdOrders co = policyOrders(1);
          Registry::lastRefusal().clear();
          const uint64_t ev = R.evictions(), rb = R.rebuilds(), sk0 = skipsNow(), dec0 = R.admitTimeouts();
          const bool ok = encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
          if (f == b.ref) { same++; continue; }
          size_t at = 0; while (at < f.size() && at < b.ref.size() && f[at] == b.ref[at]) at++;
          std::printf("measure E4R run %d request %d %s: encodeBest %s, frame %zu B vs ref %zu B, first diff at byte %zu, %s vs ref %s, skips +%llu, evictions +%llu, rebuilds +%llu, admit timeouts +%llu, last refusal \"%s\"\n",
                      run, i, b.name, ok ? "ok" : "DECLINED", f.size(), b.ref.size(), at, coders(f).c_str(), coders(b.ref).c_str(),
                      static_cast<unsigned long long>(skipsNow() - sk0), static_cast<unsigned long long>(R.evictions() - ev),
                      static_cast<unsigned long long>(R.rebuilds() - rb), static_cast<unsigned long long>(R.admitTimeouts() - dec0), Registry::lastRefusal().c_str());
        }
        releaseThread();
      });
      worker.join();
      std::printf("measure E4R run %d: %d/20 byte-identical\n", run, same);
      bad += same != 20;
    }
    check(bad == 0, "E4 repeated " + std::to_string(e4Repeat) + "x: a single-threaded server worker emits the SAME bytes every run (" + std::to_string(bad) + " runs differ)");
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
  check(ppmdIds.size() == 4 && cmIds.size() == 4, "registry: PPMd ids 1-4 and 4 CM entries");
  const char* env = std::getenv("BOOM_PRIMED_MODEL_BUDGET_MIB");
  check(env || R.memoryCap() == Registry::PRIMED_MODEL_BUDGET_DEFAULT, "default cap = PRIMED_MODEL_BUDGET_DEFAULT (" + std::to_string(R.memoryCap() >> 20) + " MiB)");
  std::printf("measure baseline: peak RSS %.1f MiB\n", peakMiB());
  check(Registry::PRIMED_MODEL_BUDGET_DEFAULT == BOOM_PRIMED_MODEL_BUDGET_DEFAULT && BOOM_PRIMED_WORST_FRAME_BYTES <= BOOM_PRIMED_MODEL_BUDGET_DEFAULT,
        "default = the generated BOOM_PRIMED_MODEL_BUDGET_DEFAULT, >= the generated worst frame (" + std::to_string(BOOM_PRIMED_WORST_FRAME_BYTES) + " B)");

  // ---- PLANNED charges, machine-readable (routing serverPolicy.primedModelCapMib): one line per entry,
  // the working arena once, the all-types total, and CM-HX per CM entry (never master-primed) ----
  {
    std::vector<uint32_t> all;
    for (uint32_t id = 1; id <= 64; id++) if (R.find(id)) all.push_back(id);
    size_t total = 0, arena = 0;
    for (uint32_t id : all) {
      DictEntry* e = R.find(id);
      const bool isCm = e->coder == CODER_CM_PRIMED;
      const size_t b = isCm ? cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)
                            : (e->residentHint ? e->residentHint : static_cast<size_t>(e->memMiB) << 20) + e->bytes.size();
      if (!isCm && (static_cast<size_t>(e->memMiB) << 20) > arena) arena = static_cast<size_t>(e->memMiB) << 20;
      total += b;
      std::printf("plan entry id=%u kind=%s types=%u bytes=%zu%s\n", id, isCm ? "cm-v1" : "ppmd", e->typeMask, b,
                  !isCm && !e->residentHint ? " hint=none" : "");
    }
    std::printf("plan arena bytes=%zu\n", arena);
    std::printf("plan total entries=%zu bytes=%zu with_arena=%zu\n", all.size(), total, total + arena);
    for (uint32_t id : all) {
      DictEntry* e = R.find(id);
      if (e->coder != CODER_CM_PRIMED || e->hashBits > cm::HX_MAX_HASH_BITS) continue;
      std::printf("plan cm-hx id=%u types=%u bytes=%zu\n", id, e->typeMask, cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS));
    }
  }

  // ---- --plan-delta: every snapshot built in registry order with the cap lifted; the library's ACTUAL charge
  // (budget resident before / after each build) must equal the planned charge printed on the `plan` line ----
  if (planDelta) {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    for (uint32_t id = 1; id <= 64; id++) {
      DictEntry* e = R.find(id);
      if (!e) continue;
      const size_t before = R.resident();
      if (e->coder == CODER_CM_PRIMED) {
        const size_t plan = cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
        check(Registry::cmSnapOf(e) != nullptr, "build cm-v1 id " + std::to_string(id));
        const size_t d = R.resident() - before;
        std::printf("delta id=%u kind=cm-v1 bytes=%zu plan=%zu table=%lld\n", id, d, plan, tableCharge(id, BOOM_PRIMED_KIND_CM_V1));
        check(d == plan, "cm-v1 id " + std::to_string(id) + ": charged == planned");
        check(static_cast<long long>(plan) == tableCharge(id, BOOM_PRIMED_KIND_CM_V1), "cm-v1 id " + std::to_string(id) + ": planned == primed_budget_table.h");
      } else {
        const size_t arena = static_cast<size_t>(e->memMiB) << 20;
        const size_t plan = (e->residentHint ? e->residentHint : arena) + e->bytes.size();
        const boom_ppmd7_snap* sp = Registry::snapOf(e);
        check(sp != nullptr, "build ppmd id " + std::to_string(id));
        const bool shared = sp && ppmd7_snap_is_shared(sp);
        // the build transient (memMiB MiB) is refunded once share() freed it, kept when share failed
        // the build transient is charged RESIDENT (arenaResident(memMiB, 0)); refunded once share() freed it
        const size_t d = R.resident() - before, want = plan + (shared ? 0 : arenaResident(e->memMiB, 0));
        std::printf("delta id=%u kind=ppmd bytes=%zu plan=%zu real_used=%zu shared=%d build_transient=%zu\n", id, d, plan,
                    sp ? ppmd7_snap_used_bytes(sp) : 0, shared ? 1 : 0, arena);
        check(d == want, "ppmd id " + std::to_string(id) + ": charged == planned (registry residentBytes is the real snapshot size)");
        unsigned long long tArena = 0;
        check(static_cast<long long>(plan) == tableCharge(id, BOOM_PRIMED_KIND_PPMD, &tArena) && tArena == arena,
              "ppmd id " + std::to_string(id) + ": planned bytes and arena == primed_budget_table.h");
      }
    }
    for (uint32_t id = 1; id <= 64; id++) {
      DictEntry* e = R.find(id);
      if (!e || e->coder != CODER_CM_PRIMED || e->hashBits > cm::HX_MAX_HASH_BITS) continue;
      const size_t before = R.resident(), plan = cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
      check(Registry::hxSnapOf(e) != nullptr, "build cm-hx id " + std::to_string(id));
      const size_t d = R.resident() - before;
      std::printf("delta id=%u kind=cm-hx bytes=%zu plan=%zu table=%lld\n", id, d, plan, tableCharge(id, BOOM_PRIMED_KIND_CM_HX));
      check(d == plan, "cm-hx id " + std::to_string(id) + ": charged == planned");
      check(static_cast<long long>(plan) == tableCharge(id, BOOM_PRIMED_KIND_CM_HX), "cm-hx id " + std::to_string(id) + ": planned == primed_budget_table.h");
    }
    std::printf("delta total resident=%zu models=%u peak_rss_mib=%.1f\n", R.resident(), R.residentModels(), peakMiB());
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }

  // ---- --coders (fresh process): the PPMd-only tier. set_coders(1) BEFORE prime: prime / warm_thread build and
  // charge NO CM model, and the request encoders (policyOrders, = boom_primed_text_encode_ex) emit no CM
  // record, on a real input where CM wins by default (ppt_js_cm's js_9_facebook_com.js). The MUTANT that primes
  // CM regardless of the mask (BOOM_PPT_TEST_PRIME_IGNORES_CODERS) fails here. ----
  if (codersMode) {
    check(R.coders() == Registry::CODERS_DEFAULT && Registry::CODERS_DEFAULT == 0x07u, "default coder mask 0b00111 (PPMd + CM v1, HX off)");
    R.setCoders(1);
    R.prime(15);
    warmThread(15);
    size_t ppmdSum = 0; bool anyCm = false;
    for (uint32_t id = 1; id <= 64; id++) {
      DictEntry* e = R.find(id);
      if (!e) continue;
      if (e->coder == CODER_CM_PRIMED) anyCm |= e->cmPub.load() != nullptr || e->hxPub.load() != nullptr;
      else if (e->snapPub.load()) ppmdSum++;
    }
    check(!anyCm, "PPMd-only: prime + warm_thread built NO CM snapshot");
    check(threadCharge().cm.empty(), "PPMd-only: warm_thread made no CM workspace");
    std::printf("measure coders=1: %zu PPMd snapshots, resident %.1f MiB, %u models\n", ppmdSum, mib(R.resident()), R.residentModels());
    std::vector<uint8_t> in;
    for (const auto& pv : pos) if (pv.first.find("ppt_js_cm.boom") != std::string::npos) { rf(pv.second, in); break; }
    check(!in.empty(), "the real input of ppt_js_cm (a CM-winning JS file)");
    for (int mode = 0; mode <= 1; mode++) {
      std::vector<uint8_t> f;
      const bool ok = encodeBest(in.data(), in.size(), TYPE_JS, policyOrders(mode), {512}, f);
      const size_t h = 7 + varLen(in.size()) + 4;
      const bool noCm = ok && (f[6] == LAYOUT || (f[6] == LAYOUT_COMPACT && (f[h] >> 4) == CODER_PPMD));
      std::vector<uint8_t> back;
      check(noCm && decode(f.data(), f.size(), back) == OK && back == in,
            "PPMd-only mode " + std::to_string(mode) + ": the request encoder emits no CM record (" + std::to_string(f.size()) + " B, decodes byte-exact)");
    }
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }

  // ---- --throw (fresh process, build with BOOM_PPT_TEST_THROW_HOOKS): a reservation must never leak when the
  // charged object fails to build. N CM snapshot builds throw, then N workspace creations throw (both AFTER
  // their reservation); resident must return to the baseline each time, and a normal decode works afterwards.
  // The MUTANT without the guard (BOOM_PPT_TEST_NO_RESERVE_GUARD) leaks the workspace reservations and fails. ----
#ifdef BOOM_PPT_TEST_THROW_HOOKS
  if (throwMode) {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    DictEntry* e5 = R.find(5);
    const size_t pb = cm::Model::plannedBytes(e5->hashBits, e5->bytes.size(), cm::PRIMED_MATCH_BITS);
    const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 5));
    const size_t base = R.resident();
    const unsigned models0 = R.residentModels();
    int threw = 0;
    testThrowCmBuild() = 3;
    for (int k = 0; k < 3; k++) { try { std::vector<uint8_t> o; decode(fr.data(), fr.size(), o); } catch (const std::bad_alloc&) { threw++; } }
    check(threw == 3 && R.resident() == base && R.residentModels() == models0 && !e5->cmPub.load(),
          "3 snapshot builds that throw after their reservation leave resident at the baseline (" + std::to_string(R.resident()) + " == " + std::to_string(base) + ")");
    threw = 0;
    testThrowWorkspace() = 3;
    size_t afterSnap = 0;
    for (int k = 0; k < 3; k++) { try { std::vector<uint8_t> o; decode(fr.data(), fr.size(), o); } catch (const std::bad_alloc&) { threw++; } afterSnap = R.resident(); }
    check(threw == 3 && afterSnap == base + pb && !cm::hasWorkspace(*Registry::cmSnapOf(e5)),
          "3 workspace creations that throw after their reservation leak nothing (resident = baseline + the built snapshot only: " +
          std::to_string(afterSnap) + " == " + std::to_string(base + pb) + ")");
    std::vector<uint8_t> o;
    const int rc = decode(fr.data(), fr.size(), o);
    check(rc == ERR && cm::hasWorkspace(*Registry::cmSnapOf(e5)) && R.resident() == base + 2 * pb,
          "afterwards a normal decode works and charges exactly the snapshot + its workspace (rc " + std::to_string(rc) + ")");
    std::printf("measure throw: baseline %zu B, after snapshot throws %zu, after workspace throws %zu, after a normal decode %zu\n",
                base, base, afterSnap, R.resident());
    // a throw MID-DECODE of a real primed-CM frame (ppt_js_cm_primed, after 1,000 of its bytes): the journal rolls
    // the reused per-thread workspace back, so the NEXT decode of the same frame on the SAME thread is byte-exact.
    // The MUTANT that skips the roll-back on a throw (BOOM_PPT_TEST_NO_JOURNAL_RESET) decodes it wrong and fails.
    {
      std::vector<uint8_t> f, want;
      for (const auto& pv : pos) if (pv.first.find("ppt_js_cm_primed.boom") != std::string::npos) { rf(pv.first, f); rf(pv.second, want); break; }
      bool threwMid = false; int rc2 = -9; bool same = false, warm = false;
      std::thread t([&] {
        std::vector<uint8_t> o;
        warm = decode(f.data(), f.size(), o) == OK && o == want;  // makes this thread's workspace
        cm::testThrowMidDecode() = 1000;
        try { decode(f.data(), f.size(), o); } catch (const std::bad_alloc&) { threwMid = true; }
        cm::testThrowMidDecode() = -1;
        rc2 = decode(f.data(), f.size(), o);
        same = rc2 == OK && o == want;
        releaseThread();
      });
      t.join();
      check(!f.empty() && warm && threwMid, "a real primed-CM frame decodes, then a decode of it throws mid-stream");
      check(same, "after a throw mid-decode, the next decode on the SAME thread is byte-exact (the workspace was rolled back; rc " + std::to_string(rc2) + ")");
    }
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }
#else
  if (throwMode) { std::printf("FAIL --throw needs a BOOM_PPT_TEST_THROW_HOOKS build\n"); return 1; }
#endif

  // ---- --ws-rotate (fresh process): the workspace-LRU amplification finding. Tiny frames (33 B) rotate across
  // the 4 CM entries (coder 2, CM v1) and then across them as coder 4 (CM-HX): with 4 > WS_LRU_MAX every frame
  // after the first round RE-acquires a workspace. Shared snapshots (the default): each workspace is a
  // copy-on-write view, so the deep-copied table bytes per frame stay within the frame's own restore budget
  // (max(PRIMED_FLOOR, PRIMED_K x frame) = 4 MiB here; in fact 0). Unshared snapshots
  // (BOOM_CM_SNAPSHOT_RESTORE=memcpy): a re-copy would cost the full table, which the frame's budget cannot
  // pay, so every re-acquire is refused -3 by name and nothing is copied. The MUTANT that deep-copies every
  // workspace with no work charge (BOOM_PPT_TEST_WS_DEEP_COPY) fails. Prints the per-frame decode time. ----
  if (rotateMode) {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    for (uint32_t id = 5; id <= 8; id++) { Registry::cmSnapOf(R.find(id)); Registry::hxSnapOf(R.find(id)); }
    const bool shared = Registry::cmSnapOf(R.find(5))->shared();
    for (const uint8_t kind : {CODER_CM_PRIMED, CODER_HX_PRIMED}) {
      size_t copied = 0, frames = 0, inBytes = 0, held = 0, deepHeld = 0, wsCharge = 0, wsPlanned = 0; int ok1 = 0, refused = 0, other = 0; std::string why;
      std::vector<double> ms;
      std::thread t([&] {
        auto one = [&](uint32_t id, bool count) {
          std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((kind << 4) | id));
          R.lastRefusal().clear();
          const size_t c0 = cm::zbufCopiedBytes();
          const auto t0 = std::chrono::steady_clock::now();
          const int rc = decode(fr.data(), fr.size(), o);
          const double d = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
          if (!count) return;
          copied += cm::zbufCopiedBytes() - c0; frames++; inBytes += fr.size(); ms.push_back(d);
          if (rc == ERR) ok1++;  // decoded (zero CRC)
          else if (rc == BOMB) { refused++; why = R.lastRefusal(); }
          else other++;
        };
        for (uint32_t id = 5; id <= 8; id++) one(id, false);  // round 1: first acquisitions (not re-copies)
        for (int round = 0; round < 3; round++) for (uint32_t id = 5; id <= 8; id++) one(id, true);
        for (const auto& w : threadCharge().cm) { held++; deepHeld += w.deep; wsCharge += w.bytes; }
        for (uint32_t id = 5; id <= 8; id++) {
          DictEntry* e = R.find(id);
          const size_t pb = kind == CODER_HX_PRIMED ? cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)
                                                    : cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS);
          bool has = false;
          for (const auto& w : threadCharge().cm)
            has |= kind == CODER_HX_PRIMED ? w.snap == static_cast<const void*>(Registry::hxSnapOf(e)) : w.snap == static_cast<const void*>(Registry::cmSnapOf(e));
          if (has) wsPlanned += pb;
        }
        releaseThread();
      });
      t.join();
      std::sort(ms.begin(), ms.end());
      const size_t budget = frames * primedBudgetFor(33);
      std::printf("measure ws-rotate coder=%u shared=%d frames=%zu input=%zu B deep-copied=%zu B (budget %zu B) decoded=%d refused=%d other=%d held=%zu deep=%zu ws_charge=%zu decode_ms min=%.2f median=%.2f\n",
                  kind, shared ? 1 : 0, frames, inBytes, copied, budget, ok1, refused, other, held, deepHeld, wsCharge,
                  ms.empty() ? 0.0 : ms.front(), ms.empty() ? 0.0 : ms[ms.size() / 2]);
      check(copied == 0, "coder " + std::to_string(kind) + ": rotating tiny frames deep-copy NOTHING after the first acquisition per entry (" +
            std::to_string(copied) + " B; the frames' own budget would be " + std::to_string(budget) + " B)");
      check(wsCharge == wsPlanned, "coder " + std::to_string(kind) + ": every held workspace is charged its planned bytes in full, view or deep (" +
            std::to_string(wsCharge) + " == " + std::to_string(wsPlanned) + ")");
      // a deep workspace (unshared, or a view that failed at runtime) is never LRU-dropped; views are (at most 3)
      check(deepHeld ? (held == 4 && deepHeld == 4) : held == WS_LRU_MAX,
            "coder " + std::to_string(kind) + ": held " + std::to_string(held) + " workspaces, " + std::to_string(deepHeld) + " deep (deep ones kept, views LRU-capped at 3)");
      check(ok1 == static_cast<int>(frames), "coder " + std::to_string(kind) + (shared ? ": shared snapshots: every rotating frame decodes (COW view workspaces)"
                                                                                    : ": unshared: every rotating frame decodes (deep workspaces kept, never re-copied)"));
    }
    {  // a cap below the working set refuses a new workspace by name
      R.setMemoryCap(R.resident() + (static_cast<size_t>(1) << 20));
      int rc = 0; std::string why;
      std::thread u([&] { std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 5)); R.lastRefusal().clear(); rc = decode(fr.data(), fr.size(), o); why = R.lastRefusal(); releaseThread(); });
      u.join();
      check(rc == BOMB && why.find("primed-model memory cap") != std::string::npos, "a cap below the working set refuses the workspace -3 by name (" + why + ")");
    }
    std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
    return fails ? 1 : 0;
  }

  // ---- a cold id-1 build decodes a real frame under the default cap ----
  {
    bool done = false;
    for (const auto& pv : pos) {
      std::vector<uint8_t> f, want, out; std::vector<uint32_t> ids;
      if (!rf(pv.first, f) || !rf(pv.second, want) || dictIds(f.data(), f.size(), ids) != OK || ids.size() != 1 || ids[0] != 1) continue;
      const int rc = decode(f.data(), f.size(), out);
      std::printf("measure ppmd  id 1 COLD (real frame %s): resident %.1f MiB, peak RSS %.1f MiB\n", pv.first.c_str(), mib(R.resident()), peakMiB());
      check(rc == OK && out == want, "cold PPMd id-1 build under the default cap decodes " + pv.first + " byte-exact (rc " + std::to_string(rc) + ")");
      done = true;
      break;
    }
    check(done, "a conformance frame naming only PPMd id 1");
  }

  // ---- per-thread charges: a second thread's PPMd working arena is charged, refunded by release_thread
  // and at thread exit, and refused -3 when it does not fit beside another thread's ----
  {
    std::vector<uint8_t> f1, want1;
    for (const auto& pv : pos) {
      std::vector<uint8_t> f, w; std::vector<uint32_t> ids;
      if (rf(pv.first, f) && rf(pv.second, w) && dictIds(f.data(), f.size(), ids) == OK && ids.size() == 1 && ids[0] == 1) { f1 = f; want1 = w; break; }
    }
    auto dec = [&](int& rc, size_t& during) { std::vector<uint8_t> o; rc = decode(f1.data(), f1.size(), o); if (rc == OK && o != want1) rc = -99; during = R.resident(); };
    const unsigned mm = R.find(1)->memMiB;
    const size_t cap0 = R.memoryCap();
    releaseThread();  // the main thread's arena too: the threads below are the only arena holders
    const size_t r0 = R.resident();
    int rc = 0; size_t during = 0;
    std::thread a([&] { dec(rc, during); releaseThread(); });
    a.join();
    const size_t charge = during - r0;
    std::printf("measure thread arena: charged %.1f MiB (%zu B; resident estimate at the frame's length %zu B, virtual %zu B)\n",
                mib(charge), charge, arenaResident(mm, want1.size()), static_cast<size_t>(mm) << 20);
    check(rc == OK && charge >= arenaResident(mm, 0) && charge <= arenaResident(mm, want1.size()) && R.resident() == r0,
          "a second thread charges its arena at the RESIDENT estimate (" + std::to_string(charge) + " B), release_thread refunds it");
    R.setMemoryCap(r0 + charge + (static_cast<size_t>(4) << 20));  // room for exactly ONE more thread arena
    std::thread b([&] { dec(rc, during); });  // exits WITHOUT release_thread
    b.join();
    check(rc == OK && R.resident() == r0, "thread exit refunds the arena charge");
    std::atomic<int> stage{0};
    int rcC = 0, rcD = 0; size_t dC = 0, dD = 0;
    std::thread c([&] { dec(rcC, dC); stage = 1; while (stage.load() < 2) std::this_thread::yield(); releaseThread(); });
    while (stage.load() < 1) std::this_thread::yield();
    std::thread d([&] { R.lastRefusal().clear(); dec(rcD, dD); });
    d.join();
    stage = 2;
    c.join();
    check(rcC == OK && rcD == BOMB, "a third arena beside a held one is refused -3 by name (rc " + std::to_string(rcD) + ")");
    check(R.resident() == r0, "all per-thread charges refunded");
    R.setMemoryCap(cap0);

    // ---- 8 threads decoding PPMd-primed INTERACTIVE frames (5,380 B) at once, under the DEFAULT cap: each holds
    // its arena (barrier) while the others decode. Fits with the resident charge (~105 MiB each); the MUTANT
    // that charges the virtual 256 MiB (BOOM_PPT_TEST_VIRTUAL_ARENA) is refused. The charge per thread must be
    // >= the RSS each thread actually adds. ----
    {
      constexpr int T = 8;
      std::atomic<int> decoded{0}, go{0};
      int rcs[T] = {0};
      const size_t rss0 = rssNow(), q0 = R.resident();
      std::vector<std::thread> ts;
      for (int k = 0; k < T; k++)
        ts.emplace_back([&, k] { size_t mine = 0; dec(rcs[k], mine); decoded++; while (go.load() == 0) std::this_thread::yield(); releaseThread(); });
      while (decoded.load() < T) std::this_thread::yield();
      const size_t rss1 = rssNow(), q1 = R.resident();
      go = 1;
      for (auto& th : ts) th.join();
      int okN = 0;
      for (int k = 0; k < T; k++) okN += rcs[k] == OK;
      const size_t dq = q1 - q0, drss = rss1 > rss0 ? rss1 - rss0 : 0;
      std::printf("measure 8 threads PPMd id 1: charged %.1f MiB (%.1f per thread), RSS +%.1f MiB (%.1f per thread), resident %.1f of cap %.1f MiB\n",
                  mib(dq), mib(dq) / T, mib(drss), mib(drss) / T, mib(q1), mib(R.memoryCap()));
      check(okN == T, "8 concurrent PPMd-primed interactive decodes all succeed under the default cap (" + std::to_string(okN) + "/8)");
#if PPT_BUDGET_ASAN
      // ASan's shadow memory and quarantine add RSS the library never allocated (m1-run #709: +116.2 MiB per thread
      // against 104.9 MiB charged), so an RSS bound is not a property of the code under ASan. The plain gate keeps it.
      std::printf("SKIP the resident charge (%zu B) >= the RSS the 8 threads added (%zu B): AddressSanitizer build (shadow + quarantine RSS)\n", dq, drss);
#else
      check(rss0 && rss1 && drss <= dq, "the resident charge (" + std::to_string(dq) + " B) >= the RSS the 8 threads added (" + std::to_string(drss) + " B)");
#endif
      check(R.resident() == q0, "8-thread charges refunded");
    }
    { int r = 0; size_t x = 0; dec(r, x); check(r == OK, "the main thread holds its arena again for the sequence below"); }
  }

  // ---- the server cap helper for the four servers' TYPICAL configs (assumptions printed with each line) ----
  {
    struct S { const char* server; const char* how; unsigned threads; };
    const S ss[] = {{"nginx", "1 + min(pool, slots)", 3}, {"apache", "inline + encode slots (defaults)", 3},
                    {"lighttpd", "lanes + 1", 3}, {"go-proxies", "lanes (4 assumed)", 4}};
    for (const S& x : ss)
      for (const uint64_t ms : {static_cast<uint64_t>(8192), static_cast<uint64_t>(1) << 20})
        std::printf("servercap server=%s threads=%u (%s) mask=15 max_stream=%llu bytes=%llu mib=%.1f\n", x.server, x.threads, x.how,
                    static_cast<unsigned long long>(ms), static_cast<unsigned long long>(serverCapBytes(15, x.threads, ms)),
                    mib(static_cast<size_t>(serverCapBytes(15, x.threads, ms))));
    check(serverCapBytes(15, 1, 0) > serverCapBytes(1, 1, 0) && serverCapBytes(15, 2, 0) > serverCapBytes(15, 1, 0), "server cap grows with the mask and the thread count");
    // two classes: 2 heavy threads at the 16 MiB collection ceiling + 1 light (inline) thread at 64 KiB
    const uint64_t h16 = static_cast<uint64_t>(16) << 20, l64 = 65536;
    for (const S& x : ss)
      std::printf("servercap2 server=%s heavy=%u@%llu light=1@%llu mask=15 bytes=%llu mib=%.1f (single-class at the ceiling: %.1f)\n", x.server,
                  x.threads - 1, static_cast<unsigned long long>(h16), static_cast<unsigned long long>(l64),
                  static_cast<unsigned long long>(serverCapBytes2(15, x.threads - 1, h16, 1, l64)),
                  mib(static_cast<size_t>(serverCapBytes2(15, x.threads - 1, h16, 1, l64))), mib(static_cast<size_t>(serverCapBytes(15, x.threads, h16))));
    bool same = true;
    for (unsigned m : {1u, 2u, 4u, 8u, 15u}) for (unsigned n : {0u, 1u, 3u, 8u}) for (uint64_t st : {static_cast<uint64_t>(0), static_cast<uint64_t>(8192), h16})
      same &= serverCapBytes2(m, n, st, 0, 0) == serverCapBytes(m, n, st);
    check(same, "serverCapBytes2(m, n, s, 0, 0) == serverCapBytes(m, n, s) for every mask / count / stream tried");
    check(serverCapBytes2(15, 2, h16, 1, l64) < serverCapBytes(15, 3, h16), "an inline thread at 64 KiB costs less than a heavy one at the ceiling");
  }

  // ---- the hostile sequence under the default cap ----
  struct F { const char* kind; uint32_t id; uint8_t sel; size_t planned; };
  std::vector<F> seq;
  // PPMd planned = residentBytes + blob (+ its build transient during the build; this thread's arena is
  // already charged by the id-1 decode above). CM = plannedBytes for the snapshot + the same for this
  // thread's workspace copy.
  for (uint32_t id : ppmdIds) { DictEntry* e = R.find(id); if (!e->snapPub.load()) seq.push_back({"ppmd", id, static_cast<uint8_t>(id), e->residentHint + e->bytes.size()}); }
  for (uint32_t id : cmIds) { DictEntry* e = R.find(id); seq.push_back({"cm-v1", id, static_cast<uint8_t>((CODER_CM_PRIMED << 4) | id), cm::Model::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)}); }
  for (uint32_t id : cmIds) { DictEntry* e = R.find(id); seq.push_back({"cm-hx", id, static_cast<uint8_t>((CODER_HX_PRIMED << 4) | id), cm::ModelHx::plannedBytes(e->hashBits, e->bytes.size(), cm::PRIMED_MATCH_BITS)}); }
  int built = 0, refused = 0;
  for (const F& f : seq) {
    const size_t before = R.resident(), cap = R.memoryCap();
    const bool isPpmd = f.kind[0] == 'p';
    const size_t buildNeed = f.planned + (isPpmd ? arenaResident(R.find(f.id)->memMiB, 0) : 0);  // + the RESIDENT build transient
    const bool buildFits = buildNeed <= cap && before <= cap - buildNeed;
    // a CM record also needs this thread's workspace (a second plannedBytes) after its snapshot is built
    const bool fits = buildFits && (isPpmd || (2 * f.planned <= cap && before <= cap - 2 * f.planned));
    std::vector<uint8_t> out;
    const auto fr = compact(f.sel);
    R.lastRefusal().clear();
    const int rc = decode(fr.data(), fr.size(), out);
    const size_t after = R.resident();
    std::printf("measure %-5s id %u: planned %.1f MiB, resident %.1f -> %.1f MiB, rc %d, peak RSS %.1f MiB\n",
                f.kind, f.id, mib(f.planned), mib(before), mib(after), rc, peakMiB());
    if (fits) { check(rc == ERR && after > before, std::string(f.kind) + " id " + std::to_string(f.id) + ": fits the cap, built (zero CRC: -1)"); built++; }
    else {
      // snapshot built but its workspace refused: the snapshot stays (it is shared), the record is still -3
      const size_t keep = buildFits ? f.planned : 0;
      check(rc == BOMB && after == before + keep, std::string(f.kind) + " id " + std::to_string(f.id) +
            (buildFits ? ": snapshot fits, its thread workspace does not: refused -3 (snapshot kept)" : ": past the cap, refused -3 before any build"));
      check(R.lastRefusal().find("primed-model memory cap") != std::string::npos && R.lastRefusal().find("refusing by name") != std::string::npos,
            "refusal text: " + R.lastRefusal());
      refused++;
    }
    check(R.resident() <= R.memoryCap(), "resident never passes the cap");
  }
  check(built >= 1 && refused >= 1, "default cap: " + std::to_string(built) + " built, " + std::to_string(refused) + " refused");

  // ---- a snapshot larger than the whole cap; the model-count cap ----
  R.setMemoryCap(static_cast<size_t>(1) << 20);  // 1 MiB: smaller than any snapshot
  {
    std::vector<uint8_t> out;
    const auto fr = compact(static_cast<uint8_t>((CODER_HX_PRIMED << 4) | cmIds.back()));
    DictEntry* e = R.find(cmIds.back());
    if (e->hxPub.load()) { check(true, "(last CM-HX snapshot already built; larger-than-cap case covered by the sequence)"); }
    else check(decode(fr.data(), fr.size(), out) == BOMB, "a snapshot larger than the whole cap is always refused (-3)");
  }
  R.setMemoryCap(static_cast<size_t>(1) << 40);
  R.setMaxModels(R.residentModels());  // no further model may be built, whatever its size
  {
    int left = 0;
    for (const F& f : seq) {
      DictEntry* e = R.find(f.id);
      const bool isBuilt = f.kind[0] == 'p' ? e->snapPub.load() != nullptr : f.kind[3] == 'v' ? e->cmPub.load() != nullptr : e->hxPub.load() != nullptr;
      if (isBuilt) continue;
      std::vector<uint8_t> out;
      const auto fr = compact(f.sel);
      check(decode(fr.data(), fr.size(), out) == BOMB, std::string("max-models cap: ") + f.kind + " id " + std::to_string(f.id) + " refused (-3)");
      left++;
    }
    check(left >= 1, "max-models cap exercised on " + std::to_string(left) + " unbuilt snapshot(s)");
  }
  R.setMaxModels(0);  // m1-run #406: left set, every later build was refused and cmSnapOf(7)->shared() dereferenced null
  // ---- HOSTILE arena growth. The growth estimate (12 x order per byte) is an upper bound applied to attacker
  // input, so it is ENFORCED per symbol. The vector: 200,000 xorshift bytes over the full alphabet, primed
  // on PPMd id 1 (order 32), committed as pact/primed-ppmd-text-vectors/ppt_hostile_arena_growth.boom (the
  // Rust port tests the SAME bytes; this test regenerates it and checks it is identical).
  //  (1) EVIDENCE under the REAL estimate: its arena high-water stays within the estimate (m1-run #101:
  //      high-water 112.3 MB vs estimate 184.7 MB, ~22 B of growth per byte against the 384 B allowance).
  //  (2) ENFORCEMENT, made load-bearing with the test-only hook growth_per_byte = 0 (no real stream exceeds
  //      the estimate): the high-water then exceeds the up-front charge; the library must raise the charge to
  //      at least the high-water; a later small stream must not lower it; a tight cap stops the stream with
  //      -3 by name. The no-enforcement MUTANT fails here. ----
  {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    DictEntry* e1 = R.find(1);
    const boom_ppmd7_snap* s1 = Registry::snapOf(e1);
    const size_t L = 200000;
    std::vector<uint8_t> data(L);
    uint64_t x = 0x9E3779B97F4A7C15ull;
    for (size_t k = 0; k < L; k++) { x ^= x << 13; x ^= x >> 7; x ^= x << 17; data[k] = static_cast<uint8_t>(x >> 32); }
    unsigned char* po = nullptr; size_t pn = 0;
    boom_ppmd7_ws ws{nullptr, 0};
    check(s1 && ppmd7_snap_encode(s1, &ws, data.data(), L, &po, &pn, 0) == 0, "hostile vector: raw primed-PPMd encode (no hook)");
    std::vector<uint8_t> fr;
    header(fr, 0, data.data(), L);
    putVar(fr, 1); putVar(fr, pn); fr.insert(fr.end(), po, po + pn);
    ppmd7_free(po);
    if (FILE* w = std::fopen("build/ppt_hostile_arena_growth.boom", "wb")) { std::fwrite(fr.data(), 1, fr.size(), w); std::fclose(w); }
    {
      std::vector<uint8_t> committed;
      check(rf("../../pact/primed-ppmd-text-vectors/ppt_hostile_arena_growth.boom", committed) && committed == fr,
            "the committed hostile vector (pact/primed-ppmd-text-vectors/ppt_hostile_arena_growth.boom) is this generator's output");
    }
    std::vector<uint8_t> tmp(L); size_t hw = 0;
    const int rawRc = ppmd7_snap_decode_ex(s1, &ws, fr.data() + (fr.size() - pn), pn, L, tmp.data(), nullptr, nullptr, 0, &hw);
    ppmd7_ws_free(&ws);
    const size_t used0 = ppmd7_snap_used_bytes(s1);
    const size_t est = arenaResident(e1->memMiB, L);
    const double gpb = hw > used0 ? static_cast<double>(hw - used0) / L : 0.0;
    std::printf("measure hostile growth: frame %zu B, stream %zu B, restored %zu B, high-water %zu B, growth %.2f B/byte (allowance %llu), estimate %zu B\n",
                fr.size(), L, used0, hw, gpb, static_cast<unsigned long long>(BOOM_PRIMED_ARENA_RESIDENT[BOOM_PRIMED_ARENA_RESIDENT_N - 1].growth_per_byte), est);
    check(rawRc == 0 && tmp == data, "hostile vector decodes byte-exact (raw)");
    check(hw <= est, "EVIDENCE: under the real estimate the hostile stream's arena high-water stays within it");
    // (2) the test-only hook: growth_per_byte = 0, so the up-front charge is the restored base only
    testGrowthPerByte() = 0;
    const size_t est0 = arenaResident(e1->memMiB, L);
    check(hw > est0, "under the test hook (growth 0) the high-water exceeds the up-front charge (else enforcement is not exercised)");
    size_t chargeBig = 0, chargeAfterSmall = 0; int rcBig = 0, rcSmall = 0;
    std::thread t([&] {
      const size_t q0 = R.resident();
      std::vector<uint8_t> o;
      rcBig = decode(fr.data(), fr.size(), o);
      if (rcBig == OK && o != data) rcBig = -99;
      chargeBig = R.resident() - q0;
      std::vector<uint8_t> f2, w2; std::vector<uint32_t> ids;
      for (const auto& pv : pos)
        if (rf(pv.first, f2) && rf(pv.second, w2) && dictIds(f2.data(), f2.size(), ids) == OK && ids.size() == 1 && ids[0] == 1) break;
      rcSmall = decode(f2.data(), f2.size(), o);
      chargeAfterSmall = R.resident() - q0;
      releaseThread();
    });
    t.join();
    std::printf("measure hostile charge (hook growth 0): up-front %zu B, %zu B after decode (high-water %zu B), %zu B after a small stream\n",
                est0, chargeBig, hw, chargeAfterSmall);
    check(rcBig == OK && chargeBig >= hw, "enforced: the arena charge is raised to at least its true high-water");
    check(rcSmall == OK && chargeAfterSmall >= chargeBig, "high-water: a later small stream never lowers the thread's charge");
    R.setMemoryCap(R.resident() + est0 + (static_cast<size_t>(1) << 20));
    int rcCap = 0; std::string why;
    std::thread u([&] { std::vector<uint8_t> o; R.lastRefusal().clear(); rcCap = decode(fr.data(), fr.size(), o); why = R.lastRefusal(); releaseThread(); });
    u.join();
    check(rcCap == BOMB && why.find("primed-model memory cap") != std::string::npos,
          "growth past the cap mid-stream stops with -3 by name (rc " + std::to_string(rcCap) + ": " + why + ")");
    testGrowthPerByte() = -1;
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
  }

  // ---- per-thread LRU of CM workspaces (at most 3 VIEW workspaces of a thread's OWN; a DEEP one - an unshared
  // snapshot or a view that failed at runtime - is never dropped): one thread decodes primed CM frames naming ids
  // 5, 6, 7, 8, then 5 again (zero payload: the snapshot and the workspace are made, the zero CRC fails -1). The
  // held set must equal an independent simulation of the rule from the OBSERVED kinds (Ws::deep), and every held
  // workspace must be charged its planned bytes (no under-charge). m1-run #276 / #337 had the count right but
  // id 5 kept: the old expectation assumed every workspace was a view; the kinds are now printed. The MUTANT
  // without the LRU (BOOM_PPT_TEST_NO_WS_LRU) holds 4 views and fails. ----
  {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    // rebuilding a snapshot the hostile-charge block's tight cap evicted spends rebuild credit (a first build is free)
    R.earnRebuildCredit(static_cast<size_t>(1) << 40);
    bool built = true;
    for (uint32_t id = 5; id <= 8; id++) built &= Registry::cmSnapOf(R.find(id)) != nullptr;
    check(built, "CM v1 snapshots 5..8 build under a lifted cap (the LRU test needs all four)");
    if (!built) { std::printf("FAIL (%d failures)\n", fails); return 1; }
    struct Obs { uint32_t id; bool deep; };
    std::vector<std::vector<Obs>> after;   // the held set after each decode
    size_t q = 0, qAfter = 0, plannedHeld = 0;
    std::string kinds;
    std::thread t([&] {
      const size_t q0 = R.resident();
      for (uint32_t id : {5u, 6u, 7u, 8u, 5u}) {
        std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | id)); decode(fr.data(), fr.size(), o);
        std::vector<Obs> h;
        for (const auto& w : threadCharge().cm)
          for (uint32_t k = 5; k <= 8; k++) if (w.snap == static_cast<const void*>(Registry::cmSnapOf(R.find(k)))) h.push_back({k, w.deep});
        after.push_back(h);
      }
      q = R.resident() - q0;
      for (const auto& w : threadCharge().cm) plannedHeld += w.bytes;
      releaseThread();
      qAfter = R.resident() - q0;
    });
    t.join();
    // the rule, simulated from the observed kinds: before adding a NEW entry, drop the least recently used VIEW while
    // the thread holds >= WS_LRU_MAX views
    std::vector<std::pair<uint32_t, bool>> sim;  // (id, deep), in recency order (front = least recent)
    std::map<uint32_t, bool> deepOf;
    for (const auto& h : after) for (const auto& o : h) deepOf[o.id] = o.deep;
    bool match = true;
    const uint32_t seq[5] = {5, 6, 7, 8, 5};
    for (int k = 0; k < 5; k++) {
      const uint32_t id = seq[k];
      auto it = std::find_if(sim.begin(), sim.end(), [&](const std::pair<uint32_t, bool>& x) { return x.first == id; });
      if (it != sim.end()) { auto x = *it; sim.erase(it); sim.push_back(x); }
      else {
        for (;;) {
          size_t views = 0; for (const auto& x : sim) views += !x.second;
          if (views < WS_LRU_MAX) break;
          for (auto v = sim.begin(); v != sim.end(); ++v) if (!v->second) { sim.erase(v); break; }
        }
        sim.push_back({id, deepOf.count(id) ? deepOf[id] : false});
      }
      std::vector<uint32_t> a, b;
      for (const auto& o : after[k]) a.push_back(o.id);
      for (const auto& x : sim) b.push_back(x.first);
      std::sort(a.begin(), a.end()); std::sort(b.begin(), b.end());
      match &= a == b;
    }
    for (const auto& kv : deepOf) kinds += std::to_string(kv.first) + (kv.second ? ":deep " : ":view ");
    for (uint32_t id = 5; id <= 8; id++) kinds += "snap" + std::to_string(id) + (Registry::cmSnapOf(R.find(id))->shared() ? "=shared " : "=UNSHARED ");
    std::printf("measure cm workspace LRU: held after each decode 5,6,7,8,5 = %zu,%zu,%zu,%zu,%zu; kinds %s; charged %zu B = held planned %zu B\n",
                after[0].size(), after[1].size(), after[2].size(), after[3].size(), after[4].size(), kinds.c_str(), q, plannedHeld);
    size_t viewsHeld = 0; for (const auto& o : after[4]) viewsHeld += !o.deep;
    check(match, "per-thread LRU: the held set after every decode equals the rule simulated from the observed workspace kinds");
    check(viewsHeld <= WS_LRU_MAX, "per-thread LRU: at most 3 VIEW workspaces are ever held (" + std::to_string(viewsHeld) + ")");
    size_t viewsMade = 0; for (const auto& kv : deepOf) viewsMade += !kv.second;
    check(viewsMade > WS_LRU_MAX, "per-thread LRU is EXERCISED: " + std::to_string(viewsMade) + " of the 4 workspaces were views (need > " +
          std::to_string(WS_LRU_MAX) + "; run with BOOM_CM_COW_MAX_INPUT=4096, else every workspace is deep and nothing is dropped)");
    check(q == plannedHeld, "every held workspace is charged its planned bytes in full - no under-charge (" + std::to_string(q) + " == " + std::to_string(plannedHeld) + ")");
    check(qAfter == 0, "release_thread refunds every workspace charge");
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
  }

  // ---- the fleet rebuild credit: earned by primed decodes (K x frame bytes), capped, spent by rebuilds ----
  {
    const size_t cap = static_cast<size_t>(BOOM_PRIMED_REBUILD_CREDIT_CAP);
    std::vector<uint8_t> f1, w1;
    for (const auto& pv : pos) { std::vector<uint32_t> ids; if (rf(pv.first, f1) && rf(pv.second, w1) && dictIds(f1.data(), f1.size(), ids) == OK && ids.size() == 1 && ids[0] == 1) break; }
    for (int i = 0; i < 8 && R.rebuildCredit() > 0; i++) R.spendRebuild(R.rebuildCredit());  // BOUNDED: under the unlimited-credit MUTANT spendRebuild never lowers it (m1-run #484 spun 10 h 46 min)  // drain to a known 0
    std::vector<uint8_t> o;
    check(decode(f1.data(), f1.size(), o) == OK, "a primed id-1 decode");
    const size_t earned = R.rebuildCredit();
    check(earned == (f1.size() * static_cast<size_t>(BOOM_PRIMED_REBUILD_K) < cap ? f1.size() * static_cast<size_t>(BOOM_PRIMED_REBUILD_K) : cap),
          "a primed decode earns K x its frame bytes (" + std::to_string(earned) + ")");
    R.earnRebuildCredit(static_cast<size_t>(1) << 40);
    check(R.rebuildCredit() == cap, "rebuild credit is capped at BOOM_PRIMED_REBUILD_CREDIT_CAP");
    check(!R.spendRebuild(cap + 1) && R.rebuildCredit() == cap, "a rebuild costing more than the credit is refused and spends nothing");
    check(R.spendRebuild(1000) && R.rebuildCredit() == cap - 1000, "a rebuild within the credit spends exactly its cost (rebuild budget)");
    check(R.canRebuild(cap - 1000) && !R.canRebuild(cap - 999) && R.rebuildCredit() == cap - 1000, "canRebuild checks without spending");
    R.refundRebuild(1000);
    check(R.rebuildCredit() == cap, "refundRebuild (a failed build) gives the credit back, still capped");
    R.refundRebuild(5000);
    check(R.rebuildCredit() == cap, "refundRebuild never lifts the credit past the cap");
    std::printf("measure rebuild credit: earned %zu B by a %zu B primed frame (K %llu), cap %zu B\n", earned, f1.size(),
                static_cast<unsigned long long>(BOOM_PRIMED_REBUILD_K), cap);
  }

  // ---- SKIPPED candidates are COUNTED: under a cap with no room for a new thread's CM workspace, a fresh thread
  // encodes a real CM-candidate input; the frame is still valid 0x28 (decodes byte-exact) and the CM skip count
  // rises. With the cap lifted the same encode adds no skip. The MUTANT that never counts
  // (BOOM_PPT_TEST_NO_SKIP_COUNT) fails. ----
  {
    std::vector<uint8_t> in;
    for (const auto& pv : pos) if (pv.first.find("ppt_js_cm.boom") != std::string::npos) { rf(pv.second, in); break; }
    for (uint32_t id = 5; id <= 6; id++) Registry::cmSnapOf(R.find(id));  // the JS CM entries exist
    auto enc = [&](size_t cap, uint64_t& dcm, bool& decodes) {
      R.setMemoryCap(cap);
      const uint64_t c0 = R.skips(Registry::SKIP_CM);
      std::thread t([&] {
        std::vector<uint8_t> f, back;
        ColdOrders co = policyOrders(0);  // BATCH: interactive drops CM entirely above INTERACTIVE_CM_MAX (this input is 39,447 B)
        const bool ok = encodeBest(in.data(), in.size(), TYPE_JS, co, {512}, f);
        decodes = ok && decode(f.data(), f.size(), back) == OK && back == in;
        releaseThread();
      });
      t.join();
      dcm = R.skips(Registry::SKIP_CM) - c0;
    };
    uint64_t tight = 0, loose = 0; bool d1 = false, d2 = false;
    enc(R.resident() + (static_cast<size_t>(64) << 20), tight, d1);  // room for no 118 MiB workspace
    enc(static_cast<size_t>(1) << 40, loose, d2);
    std::printf("measure skips: CM candidates skipped under a tight cap %llu, under a lifted cap %llu\n",
                static_cast<unsigned long long>(tight), static_cast<unsigned long long>(loose));
    check(d1 && tight > 0, "a CM candidate the cap refused is SKIPPED and COUNTED (the frame still decodes)");
    check(d2 && loose == 0, "with room for it, the same encode skips nothing");
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
  }

  // ======== IDLE-SNAPSHOT EVICTION (2026-11-23; census m1-run #306 / #392, bench m1-run #399) ========
  // Everything above measures the bare cap with eviction switched off (testEvictOff). From here it is ON, as in
  // every shipped build. The MUTANT BOOM_PPT_TEST_NO_EVICT (make test-ppt-budget, mutant 14) must fail here.
  // A mutant that targets an EARLIER block skips this section (BOOM_PPT_TEST_SKIP_EVICTION=1, set by the Makefile
  // for those mutants only): its heavy census encodes would cost every such mutant minutes for nothing.
  if (std::getenv("BOOM_PPT_TEST_SKIP_EVICTION")) std::printf("SKIP eviction section (BOOM_PPT_TEST_SKIP_EVICTION)\n");
  else {
  testEvictOff() = false;
  // The MAIN thread ran earlier blocks (decodes, warm_thread): it still holds its arena and CM workspaces, whose
  // pins keep their snapshots resident, and only it can release them. m1-run #470: html_18_medium skipped 22
  // candidates because of them. A census process has ONE encoding thread, so the main thread holds nothing here.
  releaseThread();
  std::printf("measure eviction start: resident %.1f MiB, %u models, main thread holds nothing\n", mib(R.resident()), R.residentModels());

  // ---- (E1) SEQUENTIAL MULTI-MODEL encode at the DEFAULT cap == the uncapped encode, skipping NOTHING. The two
  // census files #399 showed skipping CM candidates at 1,088 MiB (skips 0/15/0 and 0/30/0, frames 14,205 and
  // 11,283 B) while the uncapped encode - and Rust, which has no cap yet - gave 13,281 and 10,282 B. Each file is
  // encoded first with the cap lifted (the reference; every snapshot it names stays built), then at the default
  // cap on a thread that ALSO holds earlier CM workspaces (ids 7, 8): the idle snapshots of finished candidates and
  // the thread's own idle workspaces must be released, so the frame is byte-identical and nothing is skipped. ----
  {
    struct CF { const char* path; unsigned type; size_t rust; };
    const CF files[] = {{"../../integrations/servers/nginx/benchmark/real-world-content/html_0_google_com.html", TYPE_HTML, 13281},
                        {"../../integrations/servers/nginx/benchmark/real-world-content/html_18_medium_com.html", TYPE_HTML, 10282}};
    auto skipsNow = [&] { return R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX); };
    for (const CF& cf : files) {
      std::vector<uint8_t> in;
      if (!rf(cf.path, in)) { check(false, std::string("census input ") + cf.path); continue; }
      std::vector<uint8_t> ref, got, back;
      uint64_t refSkips = 0, gotSkips = 0, ev0 = 0, ev1 = 0, held = 0, encRebuilds = 0;
      size_t peak = 0;
      R.setMemoryCap(static_cast<size_t>(1) << 40);
      {
        const uint64_t s0 = skipsNow();
        std::thread t([&] { ColdOrders co = policyOrders(0); encodeBest(in.data(), in.size(), cf.type, co, {512}, ref); releaseThread(); });
        t.join();
        refSkips = skipsNow() - s0;
      }
      R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
      std::printf("measure eviction %s: before the default-cap encode resident %.1f MiB, %u models\n", cf.path, mib(R.resident()), R.residentModels());
      {
        ev0 = R.evictions();
        const uint64_t s0 = skipsNow();
        std::thread t([&] {
          for (uint32_t id : {7u, 8u}) { std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | id)); decode(fr.data(), fr.size(), o); }
          held = threadCharge().cm.size();
          ColdOrders co = policyOrders(0);
          const uint64_t r0 = R.rebuilds();
          const uint64_t sc0 = selfCheckFailures().load();
          encodeBest(in.data(), in.size(), cf.type, co, {512}, got);
          encRebuilds = R.rebuilds() - r0;  // rebuilds INSIDE this one encode (snapshot-major prefetch: few)
          if (selfCheckFailures().load() != sc0)
            std::printf("measure eviction SELF-CHECK FAILED %llu time(s): last rc %d, \"%s\"\n",
                        static_cast<unsigned long long>(selfCheckFailures().load() - sc0), lastSelfCheck().rc, lastSelfCheck().why.c_str());
          peak = R.resident();
          releaseThread();
        });
        t.join();
        gotSkips = skipsNow() - s0;
        ev1 = R.evictions();
      }
      const char* base = std::strrchr(cf.path, '/'); base = base ? base + 1 : cf.path;
      std::printf("measure eviction %s: uncapped %zu B (skips %llu), default cap %zu B (skips %llu, evictions %llu, rebuilds inside the encode %llu, workspaces held before %llu, resident after %.1f MiB of %.1f), Rust (census) %zu B\n",
                  base, ref.size(), static_cast<unsigned long long>(refSkips), got.size(), static_cast<unsigned long long>(gotSkips),
                  static_cast<unsigned long long>(ev1 - ev0), static_cast<unsigned long long>(encRebuilds), static_cast<unsigned long long>(held), mib(peak), mib(R.memoryCap()), cf.rust);
      check(refSkips == 0 && ref.size() == cf.rust, std::string(base) + ": uncapped native == Rust's census size (" + std::to_string(ref.size()) + " B)");
      check(gotSkips == 0, std::string(base) + ": at the DEFAULT cap a sequential multi-model encode skips NOTHING (" + std::to_string(gotSkips) + ")");
      check(!got.empty() && got == ref, std::string(base) + ": its frame is byte-identical to the uncapped one (" + std::to_string(got.size()) + " vs " + std::to_string(ref.size()) + " B)");
      check(decode(got.data(), got.size(), back) == OK && back == in, std::string(base) + ": and decodes byte-exact");
      check(peak <= R.memoryCap(), std::string(base) + ": resident never passed the cap");
    }
  }

  // ---- (E2) HOSTILE: frames alternating CM ids 5 / 6 under a cap with room for ONE model + its workspace force
  // evict -> rebuild on every decode. Every REbuild spends the dictionary bytes from the fleet rebuild credit, and
  // decoding earns only K x frame bytes (33 B frames: 33 KiB each), so after the granted credit is spent the decode
  // is refused -3 by name, and the rebuilds are bounded by credit / dictionary bytes. The MUTANT with unlimited
  // credit (BOOM_PPT_TEST_UNLIMITED_CREDIT, make test-ppt-budget mutant 7) rebuilds every time and fails. ----
  {
    releaseThread();
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    R.evictIdle(SIZE_MAX);  // a known state: nothing idle resident
    DictEntry* e5 = R.find(5); DictEntry* e6 = R.find(6);
    const size_t pb = cm::Model::plannedBytes(e5->hashBits, e5->bytes.size(), cm::PRIMED_MATCH_BITS);
    const size_t pb6 = cm::Model::plannedBytes(e6->hashBits, e6->bytes.size(), cm::PRIMED_MATCH_BITS);
    const size_t one = (pb > pb6 ? pb : pb6) * 2 + (static_cast<size_t>(8) << 20);  // one snapshot + its workspace
    R.setMemoryCap(R.resident() + one);
    for (int i = 0; i < 8 && R.rebuildCredit() > 0; i++) R.spendRebuild(R.rebuildCredit());  // BOUNDED: under the unlimited-credit MUTANT spendRebuild never lowers it (m1-run #484 spun 10 h 46 min)
    const size_t dictB = e5->bytes.size() > e6->bytes.size() ? e5->bytes.size() : e6->bytes.size();
    R.refundRebuild(2 * dictB);  // granted: exactly two rebuilds of the larger dictionary
    const uint64_t rb0 = R.rebuilds(), ev0 = R.evictions();
    int okBuilt = 0, bomb = 0, named = 0, frames = 0; size_t maxRes = 0;
    std::vector<uint8_t> f5 = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 5)), f6 = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 6));
    std::thread t([&] {
      for (int i = 0; i < 40; i++) {
        const auto& fr = (i & 1) ? f6 : f5;
        std::vector<uint8_t> o;
        const int rc = decode(fr.data(), fr.size(), o);
        frames++;
        if (rc == ERR) okBuilt++;  // the model was made; the zero CRC fails -1
        else if (rc == BOMB) { bomb++; if (Registry::lastRefusal().find("primed-model rebuild budget") != std::string::npos && Registry::lastRefusal().find("refusing by name") != std::string::npos) named++; }
        if (R.resident() > maxRes) maxRes = R.resident();
      }
      releaseThread();
    });
    t.join();
    const uint64_t rebuilt = R.rebuilds() - rb0;
    const uint64_t earnedMax = static_cast<uint64_t>(frames) * f5.size() * static_cast<uint64_t>(BOOM_PRIMED_REBUILD_K);
    const uint64_t bound = 2 + earnedMax / dictB;
    std::printf("measure hostile rebuild: %d frames (5/6 alternating), %d decoded a model, %d refused -3 (%d by name), %llu rebuilds (bound %llu = 2 granted + %llu B earned / %zu B dictionary), %llu evictions, resident max %.1f MiB of %.1f\n",
                frames, okBuilt, bomb, named, static_cast<unsigned long long>(rebuilt), static_cast<unsigned long long>(bound),
                static_cast<unsigned long long>(earnedMax), dictB, static_cast<unsigned long long>(R.evictions() - ev0), mib(maxRes), mib(R.memoryCap()));
    // the rebuild bytes themselves are written for the Rust port's parity test
    { FILE* o = std::fopen("build/ppt_hostile_rebuild_5.boom", "wb"); if (o) { std::fwrite(f5.data(), 1, f5.size(), o); std::fclose(o); } }
    { FILE* o = std::fopen("build/ppt_hostile_rebuild_6.boom", "wb"); if (o) { std::fwrite(f6.data(), 1, f6.size(), o); std::fclose(o); } }
    check(rebuilt >= 1, "hostile rebuild: alternating ids DID force evict -> rebuild (" + std::to_string(rebuilt) + ")");
    check(rebuilt <= bound, "hostile rebuild: rebuilds stay inside the rebuild credit (" + std::to_string(rebuilt) + " <= " + std::to_string(bound) + ")");
    check(bomb > 0 && named == bomb, "hostile rebuild: once the credit is spent the decode is refused -3 by name (\"primed-model rebuild budget\")");
    check(maxRes <= R.memoryCap(), "hostile rebuild: resident never passed the cap");
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.refundRebuild(static_cast<size_t>(BOOM_PRIMED_REBUILD_CREDIT_CAP));  // leave the pool full for what follows
  }

  // ---- (E3) a snapshot IN USE is never evicted: a thread holding a workspace of CM id 5 pins it; with the cap
  // squeezed so another model only fits by evicting, eviction takes an idle one and never id 5. ----
  {
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    releaseThread();
    R.evictIdle(SIZE_MAX);
    const cm::Model* s5 = nullptr; bool still = false; int rc6 = 0;
    std::atomic<int> phase{0};
    R.setAdmitWaitMs(200);  // the refusal below is expected: do not wait the default 5 s for it
    std::thread holder([&] {
      PinScope busy;  // IN USE = inside a stream: an idle thread's workspace would be reclaimable (reclaimIdleThreads)
      std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 5)); decode(fr.data(), fr.size(), o);
      s5 = R.find(5)->cmPub.load();
      phase = 1;
      waitFor([&] { return phase.load() == 2; });
      still = R.find(5)->cmPub.load() == s5 && s5 && cm::hasWorkspace(*s5);
      releaseThread();
    });
    waitFor([&] { return phase.load() == 1; });
    R.setMemoryCap(R.resident() + cm::Model::plannedBytes(R.find(6)->hashBits, R.find(6)->bytes.size(), cm::PRIMED_MATCH_BITS) / 2);
    { std::thread t([&] { std::vector<uint8_t> o; const auto fr = compact(static_cast<uint8_t>((CODER_CM_PRIMED << 4) | 6)); rc6 = decode(fr.data(), fr.size(), o); releaseThread(); }); t.join(); }
    phase = 2;
    holder.join();
    check(rc6 == BOMB && still, "a pinned snapshot (a live workspace of id 5, its thread in a stream) is never evicted: id 6 is refused -3 instead (rc " + std::to_string(rc6) + ")");
    R.setAdmitWaitMs(-1);
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
  }

  // ---- (E4) SERVER-SHAPED: ONE long-lived worker thread encodes 20 alternating css / js / html bodies at the
  // DEFAULT cap, keeping its arena and CM workspaces between requests (as a server worker does). The stream-boundary
  // self-release (reclaim step 3) must free them whenever the next request needs the room: 0 skips, and every frame
  // byte-identical to the same body's uncapped encode. The MUTANT without the self-release
  // (BOOM_PPT_TEST_NO_SELF_RELEASE, make test-ppt-budget mutant 15) keeps its own workspaces pinned and must skip.
  // Also measured: the worker's per-thread working set (arena + CM workspace charges) after each request. ----
  {
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in, ref; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}, {}}, {"js_9_facebook_com.js", TYPE_JS, {}, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}, {}}};
    bool readOk = true;
    for (auto& b : bodies) readOk &= rf(std::string(D) + b.name, b.in);
    check(readOk, "E4: the six real server bodies");
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    { std::thread t([&] { for (auto& b : bodies) { ColdOrders co = policyOrders(1); encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, b.ref); } releaseThread(); }); t.join(); }
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucket(1e9, 1e12);  // E4 proves the SELF-RELEASE; the rebuild bucket is E8's
    auto skipsNow = [&] { return R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX); };
    const uint64_t s0 = skipsNow(), ev0 = R.evictions(), rb0 = R.rebuilds();
    int same = 0, reqs = 0; size_t wsMax = 0, arenaMax = 0, setMax = 0, resMax = 0;
    std::thread worker([&] {
      for (int i = 0; i < 20; i++) {
        B& b = bodies[static_cast<size_t>(i) % bodies.size()];
        std::vector<uint8_t> f; ColdOrders co = policyOrders(1);  // the server REQUEST path (interactive)
        Registry::lastRefusal().clear();
        const uint64_t ev = R.evictions(), rb = R.rebuilds(), sk0 = skipsNow();
        const uint64_t sc0 = selfCheckFailures().load();
        const bool ok = encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
        reqs++; same += f == b.ref;
        if (selfCheckFailures().load() != sc0)
          std::printf("measure E4 request %d SELF-CHECK FAILED: rc %d, \"%s\"\n", i, lastSelfCheck().rc, lastSelfCheck().why.c_str());
        if (f != b.ref)  // diagnosis (m1-run #545: 17/20 identical with 0 skips)
          std::printf("measure E4 request %d %s: encodeBest %s, frame %zu B vs uncapped %zu B (layout %d vs %d), skips +%llu, evictions +%llu, rebuilds +%llu, last refusal \"%s\"\n",
                      i, b.name, ok ? "ok" : "DECLINED", f.size(), b.ref.size(), f.size() > 6 ? f[6] : -1, b.ref.size() > 6 ? b.ref[6] : -1,
                      static_cast<unsigned long long>(skipsNow() - sk0), static_cast<unsigned long long>(R.evictions() - ev),
                      static_cast<unsigned long long>(R.rebuilds() - rb), Registry::lastRefusal().c_str());
        const ThreadCharge& t = threadCharge();
        size_t ws = 0; for (const auto& w : t.cm) ws += w.bytes;
        if (ws > wsMax) wsMax = ws;
        if (t.arena > arenaMax) arenaMax = t.arena;
        if (ws + t.arena > setMax) setMax = ws + t.arena;
        if (R.resident() > resMax) resMax = R.resident();
      }  // NOT released between requests: a server worker keeps its working memory
      releaseThread();
    });
    worker.join();
    const uint64_t sk = skipsNow() - s0;
    std::printf("measure E4 server worker: %d requests, %d byte-identical to uncapped, skips %llu, evictions %llu, rebuilds %llu; per-thread working set max %.1f MiB (arena %.1f + CM workspaces %.1f), resident max %.1f of %.1f MiB\n",
                reqs, same, static_cast<unsigned long long>(sk), static_cast<unsigned long long>(R.evictions() - ev0),
                static_cast<unsigned long long>(R.rebuilds() - rb0), mib(setMax), mib(arenaMax), mib(wsMax), mib(resMax), mib(R.memoryCap()));
    check(sk == 0, "E4: a long-lived server worker (20 alternating requests, state kept) at the DEFAULT cap skips NOTHING (" + std::to_string(sk) + ")");
    check(same == reqs, "E4: every response byte-identical to the uncapped encode (" + std::to_string(same) + "/" + std::to_string(reqs) + ")");
    check(resMax <= R.memoryCap(), "E4: resident never passed the cap");
    R.setRebuildBucket(-1, -1);
    R.setRebuildBucketEnforce(-1);
  }

  // ---- (E4b / E4c) the SERVER worker of E4 with the encoder rebuild bucket ON (production: servers run the
  // interactive policy). 20 alternating css / js / html requests, state kept.
  //  E4b, MEASUREMENT at the 1,088 MiB CLIENT default: every html / css / js model does not fit beside the workspaces,
  //      so alternating traffic rebuilds ACROSS requests and the bucket refuses some (m1-run #544: 20 skips, 17/20
  //      identical). Printed (skips, bytes lost, rebuild-ms) and recorded in the 0x28 notes; not asserted.
  //  E4c, ASSERTED at the cap the server MEMORY PLANNER computes for an nginx-shaped host (serverCapBytes3: every type,
  //      CM, 2 heavy threads at 16 MiB + 1 light at 64 KiB; nginx is ON at 4 GiB): every model fits, no cross-request
  //      rebuild, the bucket never bites: 0 skips, every frame byte-identical to the uncapped encode. ----
  {
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in, ref; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}, {}}, {"js_9_facebook_com.js", TYPE_JS, {}, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}, {}}};
    for (auto& b : bodies) rf(std::string(D) + b.name, b.in);
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    { std::thread t([&] { for (auto& b : bodies) { ColdOrders co = policyOrders(1); encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, b.ref); } releaseThread(); }); t.join(); }
    auto skipsNow = [&] { return R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX); };
    struct Out { int reqs = 0, same = 0; long long lost = 0; uint64_t skips = 0, rebuilds = 0, refusals = 0; double rms = 0, wall = 0; };
    auto serve = [&](size_t cap, Out& o) {
      R.setMemoryCap(cap);
      R.setRebuildBucket(-1, -1);  // the production rate / burst (rate 0.25, burst 3,000 ms; no env set by the Makefile)
      R.setRebuildBucketEnforce(1);  // E4b measures the ENFORCING bucket (the default is measure-only)
      const uint64_t s0 = skipsNow(), rb0 = R.rebuilds(), br0 = R.bucketRefusals();
      const double ms0 = R.encoderRebuildMs();
      const auto t0 = std::chrono::steady_clock::now();
      std::thread worker([&] {
        for (int i = 0; i < 20; i++) {
          B& b = bodies[static_cast<size_t>(i) % bodies.size()];
          std::vector<uint8_t> f; ColdOrders co = policyOrders(1);
          encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
          o.reqs++; o.same += f == b.ref;
          o.lost += static_cast<long long>(f.size()) - static_cast<long long>(b.ref.size());
        }
        releaseThread();
      });
      worker.join();
      o.wall = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
      o.skips = skipsNow() - s0; o.rebuilds = R.rebuilds() - rb0; o.refusals = R.bucketRefusals() - br0; o.rms = R.encoderRebuildMs() - ms0;
    };
    const size_t planner = static_cast<size_t>(serverCapBytes3(15, CAP_CM, 2, 16u << 20, 1, 65536));
    Out b4, c4;
    serve(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT), b4);
    serve(planner, c4);
    std::printf("measure E4b client default %.0f MiB, bucket ON: %d requests in %.0f ms, %d byte-identical, skips %llu, bytes lost %lld, rebuilds %llu (%.0f rebuild-ms), bucket refusals %llu\n",
                mib(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT)), b4.reqs, b4.wall, b4.same, static_cast<unsigned long long>(b4.skips), b4.lost,
                static_cast<unsigned long long>(b4.rebuilds), b4.rms, static_cast<unsigned long long>(b4.refusals));
    std::printf("measure E4c planner cap %.0f MiB (nginx-shaped: mask 15, CM, 2 heavy @16 MiB + 1 light @64 KiB), bucket ON: %d requests in %.0f ms, %d byte-identical, skips %llu, bytes lost %lld, rebuilds %llu (%.0f rebuild-ms), bucket refusals %llu\n",
                mib(planner), c4.reqs, c4.wall, c4.same, static_cast<unsigned long long>(c4.skips), c4.lost,
                static_cast<unsigned long long>(c4.rebuilds), c4.rms, static_cast<unsigned long long>(c4.refusals));
#if PPT_BUDGET_ASAN
    // The bucket reserves each rebuild's LAST MEASURED wall time (buildMs). Under ASan a model build runs several times
    // slower (m1-run #734: one rebuild ~4.4 s against the 3,000 ms burst), so the warm-up rebuilds of the models E4b
    // left evicted overdraw the bucket and the evicted candidates are skipped (#734: 16 skips, 20/20 still
    // byte-identical; #709, same native code, 0 skips). A wall-clock budget is not a property of the code under ASan.
    // The plain gate keeps this assertion; byte-identity below is asserted in both builds.
    std::printf("SKIP E4c: a server worker at the planner's cap, bucket ON, skips NOTHING (%llu): AddressSanitizer build (wall-clock rebuild bucket)\n",
                static_cast<unsigned long long>(c4.skips));
#else
    check(c4.skips == 0, "E4c: a server worker at the planner's cap, bucket ON, skips NOTHING on 20 alternating requests (" + std::to_string(c4.skips) + ")");
#endif
    check(c4.same == c4.reqs, "E4c: every response byte-identical to the uncapped encode (" + std::to_string(c4.same) + "/" + std::to_string(c4.reqs) + ")");
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucketEnforce(-1);
  }

  // ---- (E8) HOSTILE ALTERNATION on the REQUEST path: one worker encodes 24 alternating css / js / html bodies
  // (interactive policy) at the default cap, the shape an attacker gives a proxy's upstream. Rebuilds of evicted
  // snapshots are CPU an attacker can buy, so the encoder rebuild bucket (rate 0.25 of a core, burst 3,000 ms)
  // must bound them: total rebuild-ms <= burst + rate x wall + one rebuild of debt. Every frame still decodes.
  // MUTANT 22 (BOOM_PPT_TEST_NO_REBUILD_BUCKET) rebuilds freely and must fail. ----
  {
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}}, {"js_9_facebook_com.js", TYPE_JS, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}}};
    for (auto& b : bodies) rf(std::string(D) + b.name, b.in);
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucket(0.25, 3000);
    R.setRebuildBucketEnforce(1);  // this test proves the ENFORCING bucket (the default is measure-only)
    const double ms0 = R.encoderRebuildMs(); const uint64_t ref0 = R.bucketRefusals(), rb0 = R.rebuilds();
    int ok = 0, reqs = 0; double maxBuild = 0;
    const auto t0 = std::chrono::steady_clock::now();
    std::thread worker([&] {
      for (int i = 0; i < 24; i++) {
        B& b = bodies[static_cast<size_t>(i) % bodies.size()];
        std::vector<uint8_t> f, back; ColdOrders co = policyOrders(1);
        const bool e = encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
        reqs++; ok += !e || (decode(f.data(), f.size(), back) == OK && back == b.in);  // declined is safe; emitted must decode
      }
      releaseThread();
    });
    worker.join();
    const double wall = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
    for (uint32_t id = 1; id <= 8; id++) { DictEntry* e = R.find(id); if (e) for (const auto& x : e->buildMs) if (x.load() > maxBuild) maxBuild = x.load(); }
    const double used = R.encoderRebuildMs() - ms0, bound = 3000 + 0.25 * wall + maxBuild;
    std::printf("measure E8 hostile alternation: %d requests in %.0f ms, %llu rebuilds, %.0f rebuild-ms charged (bound %.0f = burst 3000 + 0.25 x wall + one rebuild %.0f), %llu candidates refused by the bucket\n",
                reqs, wall, static_cast<unsigned long long>(R.rebuilds() - rb0), used, bound, maxBuild, static_cast<unsigned long long>(R.bucketRefusals() - ref0));
    check(ok == reqs, "E8: every emitted frame decodes byte-exact (" + std::to_string(ok) + "/" + std::to_string(reqs) + ")");
    check(used <= bound, "E8: rebuild time stays inside the encoder rebuild bucket (" + std::to_string(static_cast<long long>(used)) + " <= " + std::to_string(static_cast<long long>(bound)) + " ms)");
    R.setRebuildBucket(-1, -1);
    R.setRebuildBucketEnforce(-1);
  }

  // ---- (E5) GO-SHAPED: 16 threads decode the SAME valid PPMd-primed frame (dictId 1) at once under the DEFAULT cap
  // and, like Go's cgo threads, never call release_thread: each keeps its arena charge and stays alive until all
  // are done. 16 x ~105 MiB arenas do not fit 1,088 MiB at once, so this needs BOTH (a) the decoder ADMISSION WAIT
  // (a valid frame waits for streams in flight instead of being refused) and (b) CROSS-THREAD RECLAIM of the idle
  // threads' stranded charges. Every decode must succeed byte-exact, sharing ONE snapshot (no model built, no
  // rebuild). Go unit row (unit-rows, 2026-11-23): TestPrimedTextConcurrentDecode failed exactly this way.
  // MUTANT 16 (BOOM_PPT_TEST_NO_THREAD_RECLAIM) and MUTANT 17 (BOOM_PPT_TEST_NO_ADMIT_WAIT) must fail it. ----
  {
    std::vector<uint8_t> f1, want1;
    for (const auto& pv : pos) {
      std::vector<uint8_t> f, w; std::vector<uint32_t> ids;
      if (rf(pv.first, f) && rf(pv.second, w) && dictIds(f.data(), f.size(), ids) == OK && ids.size() == 1 && ids[0] == 1) { f1 = f; want1 = w; break; }
    }
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    { std::vector<uint8_t> o; decode(f1.data(), f1.size(), o); releaseThread(); }  // the snapshot exists (shared by all)
    R.setAdmitWaitMs(5000);  // the Go binding OPTS IN at init (the library default is 0, fail fast)
    const boom_ppmd7_snap* snap1 = R.find(1)->snapPub.load();
    constexpr int T = 16;
    std::atomic<int> done{0};
    int rcs[T] = {0};
    const unsigned m0 = R.residentModels(); const uint64_t rb0 = R.rebuilds(), w0 = R.admitWaits(), to0 = R.admitTimeouts(), rc0 = ThreadSet::get().reclaims.load();
    const auto t0 = std::chrono::steady_clock::now();
    std::vector<std::thread> ts;
    for (int k = 0; k < T; k++)
      ts.emplace_back([&, k] {
        std::vector<uint8_t> o; rcs[k] = decode(f1.data(), f1.size(), o); if (rcs[k] == OK && o != want1) rcs[k] = -99;
        done++;
        waitFor([&] { return done.load() >= T; });  // alive, charge kept (no release_thread); bounded
      });
    for (auto& th : ts) th.join();
    const double secs = std::chrono::duration<double>(std::chrono::steady_clock::now() - t0).count();
    int okN = 0; for (int k = 0; k < T; k++) okN += rcs[k] == OK;
    std::printf("measure E5 go-shaped: %d/%d concurrent decodes OK in %.2f s; admission waits %llu (timeouts %llu), idle-thread reclaims %llu, models %u -> %u, rebuilds %llu\n",
                okN, T, secs, static_cast<unsigned long long>(R.admitWaits() - w0), static_cast<unsigned long long>(R.admitTimeouts() - to0),
                static_cast<unsigned long long>(ThreadSet::get().reclaims.load() - rc0), m0, R.residentModels(), static_cast<unsigned long long>(R.rebuilds() - rb0));
    check(okN == T, "E5: 16 concurrent decodes of one valid frame ALL succeed at the default cap, threads never released (" + std::to_string(okN) + "/16)");
    // other IDLE models may be evicted to make room (m1-run #531: 4 -> 1); the id-1 snapshot itself is never rebuilt
    check(R.rebuilds() == rb0 && R.find(1)->snapPub.load() == snap1,
          "E5: the 16 decodes share ONE snapshot (the same id-1 snapshot, none rebuilt; models " + std::to_string(m0) + " -> " + std::to_string(R.residentModels()) + ")");
    R.setAdmitWaitMs(-1);
  }

  // ---- (E6) the ADMISSION WAIT's two outcomes, with the cap holding exactly ONE thread arena beside the snapshot.
  // Thread A decodes inside a stream it keeps open (busy: its arena is not reclaimable), then leaves it after
  // holdMs and stays alive (idle: reclaimable). Thread B decodes the same frame meanwhile.
  //  (a) wait 3,000 ms, A holds 300 ms: B succeeds byte-exact, WOKEN by A's stream exit (< 500 ms after it). The
  //      MUTANT that never notifies (BOOM_PPT_TEST_NO_ADMIT_NOTIFY, mutant 18) sleeps to its 1 s poll and fails.
  //  (b) wait 100 ms, A holds 1,000 ms: B returns -3 BY NAME after ~100 ms, and its output is EMPTY (never a partial
  //      or wrong output).
  // (E7) DoS bounds of the wait (security review 2026-11-23):
  //  (c) a charge that can NEVER fit (cap below one arena) is refused -3 in < 50 ms even with a 3 s wait (MUTANT 19,
  //      BOOM_PPT_TEST_WAIT_NEVER_FITS, waits it out and fails);
  //  (d) with at most N = 3 waiters, N + 1 decoders behind a held arena: exactly one is refused at once (< 50 ms),
  //      the N waiters are all admitted once the holder's stream ends (MUTANT 20, BOOM_PPT_TEST_NO_WAITER_CAP,
  //      lets all N + 1 wait and fails). ----
  {
    std::vector<uint8_t> f1, want1;
    for (const auto& pv : pos) {
      std::vector<uint8_t> f, w; std::vector<uint32_t> ids;
      if (rf(pv.first, f) && rf(pv.second, w) && dictIds(f.data(), f.size(), ids) == OK && ids.size() == 1 && ids[0] == 1) { f1 = f; want1 = w; break; }
    }
    using clk = std::chrono::steady_clock;
    auto ms = [](clk::time_point a, clk::time_point b) { return std::chrono::duration<double, std::milli>(b - a).count(); };
    const unsigned mm = R.find(1)->memMiB;
    // the cap: the snapshot (built) + exactly ONE thread arena (+4 MiB)
    auto oneArena = [&] {
      R.setMemoryCap(static_cast<size_t>(1) << 40);
      releaseThread();
      R.evictIdle(SIZE_MAX);  // only the snapshot below is resident: nothing else could be evicted to make room
      { std::thread w([&] { std::vector<uint8_t> o; decode(f1.data(), f1.size(), o); releaseThread(); }); w.join(); }
      R.setMemoryCap(R.resident() + arenaResident(mm, want1.size()) + (static_cast<size_t>(4) << 20));
    };
    // N decoders behind a holder that keeps its stream open holdMs, then stays alive idle
    struct Res { int rc = 0; std::vector<uint8_t> out; double took = 0, afterLeave = -1; std::string why; };
    auto run = [&](int holdMs, int waitMs, int n, std::vector<Res>& res) {
      oneArena();
      R.setAdmitWaitMs(waitMs);
      std::atomic<int> stage{0}; std::atomic<long long> leftNs{0};
      std::thread a([&] {
        { PinScope busy; std::vector<uint8_t> o; decode(f1.data(), f1.size(), o); stage = 1;
          std::this_thread::sleep_for(std::chrono::milliseconds(holdMs));
          leftNs = clk::now().time_since_epoch().count(); }  // stream exit: notifies the waiters
        waitFor([&] { return stage.load() >= 2; });  // alive and idle; bounded
      });
      waitFor([&] { return stage.load() >= 1; });
      res.assign(static_cast<size_t>(n), Res{});
      std::vector<std::thread> bs;
      for (int k = 0; k < n; k++)
        bs.emplace_back([&, k] {
          Res& r = res[static_cast<size_t>(k)];
          R.lastRefusal().clear();
          const auto t0 = clk::now(); r.rc = decode(f1.data(), f1.size(), r.out); const auto t1 = clk::now();
          r.took = ms(t0, t1); r.why = R.lastRefusal();
          const long long l = leftNs.load();
          if (l) r.afterLeave = ms(clk::time_point(clk::duration(l)), t1);
          releaseThread();
        });
      for (auto& t : bs) t.join();
      stage = 2; a.join();
      R.setAdmitWaitMs(-1);
      R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    };
    std::vector<Res> ra, rb, rd;
    run(300, 3000, 1, ra);
    run(1000, 100, 1, rb);
    std::printf("measure E6 admission: (a) rc %d after %.0f ms, %.0f ms after the holder's stream exit; (b) rc %d after %.0f ms, output %zu B, \"%s\"\n",
                ra[0].rc, ra[0].took, ra[0].afterLeave, rb[0].rc, rb[0].took, rb[0].out.size(), rb[0].why.c_str());
    check(ra[0].rc == OK && ra[0].out == want1, "E6 (a): a waiting decoder is admitted once the stream in flight ends, byte-exact (rc " + std::to_string(ra[0].rc) + ")");
    check(ra[0].rc == OK && ra[0].afterLeave >= 0 && ra[0].afterLeave < 500,
          "E6 (a): it is WOKEN by that stream's exit, not by a poll (" + std::to_string(static_cast<int>(ra[0].afterLeave)) + " ms after it)");
    check(rb[0].rc == BOMB && rb[0].why.find("primed-model memory cap") != std::string::npos && rb[0].why.find("refusing by name") != std::string::npos,
          "E6 (b): past its deadline the waiter returns -3 by name (rc " + std::to_string(rb[0].rc) + ")");
    check(rb[0].out.empty(), "E6 (b): and leaves NO output (never partial or wrong bytes)");
    check(rb[0].took < 900, "E6 (b): it gave up at its own deadline, not the holder's (" + std::to_string(static_cast<int>(rb[0].took)) + " ms)");
    // (c) never fits
    {
      oneArena();
      R.setMemoryCap(R.resident() + (static_cast<size_t>(1) << 20));  // below ONE arena: no stream end can ever make room
      R.setAdmitWaitMs(3000);
      int rc = 0; std::vector<uint8_t> o; double took = 0;
      std::thread t([&] { const auto t0 = clk::now(); rc = decode(f1.data(), f1.size(), o); took = ms(t0, clk::now()); releaseThread(); });
      t.join();
      R.setAdmitWaitMs(-1);
      R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
      std::printf("measure E7 never-fits: rc %d after %.1f ms (wait 3,000 ms)\n", rc, took);
      check(rc == BOMB && o.empty() && took < 50, "E7 (c): a charge that can NEVER fit is refused -3 at once, never waited for (" + std::to_string(took) + " ms)");
    }
    // (e) the LIBRARY DEFAULT is fail-fast (0): a host that never configured the wait (no setter, no env) gets -3 AT
    // ONCE on a contended decode, never a block. MUTANT 21 (-DBOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS=5000) fails it.
    {
      std::vector<Res> re;
      run(1000, -1, 1, re);  // -1 = the default (setter unset; the Makefile runs without BOOM_PRIMED_ADMIT_WAIT_MS)
      std::printf("measure E7 default: wait %u ms, contended decode rc %d after %.1f ms\n", R.admitWaitMs(), re[0].rc, re[0].took);
      check(R.admitWaitMs() == 0, "E7 (e): the library default admission wait is 0 (fail fast)");
      check(re[0].rc == BOMB && re[0].took < 50 && re[0].out.empty(),
            "E7 (e): by default a contended decode is refused -3 at once (" + std::to_string(re[0].took) + " ms), never blocked");
    }
    // (d) N + 1 waiters
    {
      R.setAdmitMaxWaiters(3);
      const uint64_t full0 = R.admitRefusedFull();
      run(1000, 3000, 4, rd);
      R.setAdmitMaxWaiters(-1);
      int quick = 0, admitted = 0;
      for (const auto& r : rd) { if (r.rc == BOMB && r.took < 50 && r.out.empty()) quick++; if (r.rc == OK && r.out == want1) admitted++; }
      std::printf("measure E7 waiters: 4 decoders, max 3 waiting: %d refused at once, %d admitted after the holder; refused-full %llu\n",
                  quick, admitted, static_cast<unsigned long long>(R.admitRefusedFull() - full0));
      check(quick == 1, "E7 (d): with at most 3 waiters, the 4th decoder is refused -3 AT ONCE (" + std::to_string(quick) + " quick refusals)");
      check(admitted == 3, "E7 (d): the 3 waiters are all admitted once the holder's stream ends (" + std::to_string(admitted) + ")");
    }
  }

  }

  // ---- (E8b) the bucket under CONCURRENCY: 4 threads alternate hostile content at once (interactive). The estimate is
  // RESERVED atomically, so N threads cannot all pass the check before any charges: total rebuild-ms <= burst +
  // rate x wall + one in-flight rebuild per thread. MUTANT 23 (BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE) overdraws. ----
  {
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}}, {"js_9_facebook_com.js", TYPE_JS, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}}};
    for (auto& b : bodies) rf(std::string(D) + b.name, b.in);
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucket(0.25, 3000);
    R.setRebuildBucketEnforce(1);  // this test proves the ENFORCING bucket (the default is measure-only)
    constexpr int T = 4;
    const double ms0 = R.encoderRebuildMs();
    const auto t0 = std::chrono::steady_clock::now();
    std::vector<std::thread> ts;
    for (int k = 0; k < T; k++)
      ts.emplace_back([&, k] {
        for (int i = 0; i < 12; i++) {
          B& b = bodies[static_cast<size_t>(i + k) % bodies.size()];
          std::vector<uint8_t> f; ColdOrders co = policyOrders(1);
          encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
        }
        releaseThread();
      });
    for (auto& t : ts) t.join();
    const double wall = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
    double maxBuild = 0;
    for (uint32_t id = 1; id <= 8; id++) { DictEntry* e = R.find(id); if (e) for (const auto& x : e->buildMs) if (x.load() > maxBuild) maxBuild = x.load(); }
    // slack ONE rebuild (the estimate error of the reservations in flight): check-then-charge overdraws by up to
    // T - 1 rebuilds every time the bucket runs low, so it passes this bound only if nothing ever raced
    const double used = R.encoderRebuildMs() - ms0, bound = 3000 + 0.25 * wall + maxBuild;
    std::printf("measure E8b concurrent alternation: %d threads in %.0f ms, %.0f rebuild-ms charged (bound %.0f = burst 3000 + 0.25 x wall + one rebuild %.0f)\n",
                T, wall, used, bound, maxBuild);
    check(used <= bound, "E8b: under concurrency the rebuild bucket is never overdrawn (" + std::to_string(static_cast<long long>(used)) + " <= " + std::to_string(static_cast<long long>(bound)) + " ms)");
    R.setRebuildBucket(-1, -1);
    R.setRebuildBucketEnforce(-1);
  }

  // ---- (E8-default) the ACTUAL DEFAULT encoder config (soft bucket + the coarse CEILING, no env, no setter) under a
  // hostile content-type alternation on 8 threads: the rebuild CPU stays inside the ceiling (burst + rate x wall + one
  // rebuild in flight). MUTANT 27 (BOOM_PPT_TEST_NO_CEILING) leaves the soft bucket unbounded and must fail. 16 threads, for
  // a duration derived from the ceiling (m1-run #627: 8 threads for 29 s never spent the 30 s burst, so m27 survived). ----
  {
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct B { const char* name; unsigned type; std::vector<uint8_t> in; };
    std::vector<B> bodies = {{"html_23_w3_org.html", TYPE_HTML, {}}, {"css_106_bestbuy_com.css", TYPE_CSS, {}}, {"js_9_facebook_com.js", TYPE_JS, {}},
                             {"html_36_soundcloud_com.html", TYPE_HTML, {}}, {"css_57_forbes_com.css", TYPE_CSS, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}}};
    for (auto& b : bodies) rf(std::string(D) + b.name, b.in);
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    R.setRebuildBucket(-1, -1); R.setRebuildBucketEnforce(-1); R.setRebuildCeiling(-1, -1);  // the shipped defaults
    // The run length is DERIVED from the configured ceiling, so it does not rot when the defaults change: T threads can
    // drive up to ~T/2 cores of rebuild (m1-run #627: 8 threads drove 2.5 cores), so a no-ceiling run exceeds
    // burst + rate x wall once wall > burst / (drive - rate). Run 4x that, and at least 60 s.
    constexpr int T = 16;
    const double drive = T / 2.0, headroom = drive > R.ceilRate() ? drive - R.ceilRate() : 1.0;
    const double runMs = std::max(60000.0, 4.0 * R.ceilBurst() / headroom);
    std::printf("measure E8-default plan: %d threads for %.0f ms (ceiling %.1f cores / %.0f ms burst, assumed drive %.1f cores)\n",
                T, runMs, R.ceilRate(), R.ceilBurst(), drive);
    const double ms0 = R.encoderRebuildMs(); const uint64_t c0 = R.ceilRefusals();
    const auto t0 = std::chrono::steady_clock::now();
    const auto deadline = t0 + std::chrono::milliseconds(static_cast<long long>(runMs));
    std::vector<std::thread> ts;
    for (int k = 0; k < T; k++)
      ts.emplace_back([&, k] {
        for (int i = 0; std::chrono::steady_clock::now() < deadline; i++) {
          B& b = bodies[static_cast<size_t>(i + k) % bodies.size()];
          std::vector<uint8_t> f; ColdOrders co = policyOrders(1);
          encodeBest(b.in.data(), b.in.size(), b.type, co, {512}, f);
        }
        releaseThread();
      });
    for (auto& t : ts) t.join();
    const double wall = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
    double maxBuild = 0;
    for (uint32_t id = 1; id <= 8; id++) { DictEntry* e = R.find(id); if (e) for (const auto& x : e->buildMs) if (x.load() > maxBuild) maxBuild = x.load(); }
    const double used = R.encoderRebuildMs() - ms0, bound = R.ceilBurst() + R.ceilRate() * wall + maxBuild;
    std::printf("measure E8-default: %d hostile threads in %.0f ms: %.0f rebuild-ms (%.2f cores), ceiling %.1f cores / %.0f ms burst -> bound %.0f; %llu ceiling refusals\n",
                T, wall, used, used / wall, R.ceilRate(), R.ceilBurst(), bound, static_cast<unsigned long long>(R.ceilRefusals() - c0));
    check(used <= bound, "E8-default: the shipped encoder config caps hostile rebuild CPU at the ceiling (" + std::to_string(static_cast<long long>(used)) + " <= " + std::to_string(static_cast<long long>(bound)) + " ms)");
  }

  // ---- (E9) CHEAP CHECKS FIRST (lead 2026-11-24): a real primed layout-1/2 frame with ONE trailing garbage byte, on a
  // COLD dictionary (its snapshot evicted), is refused -1 WITHOUT building the model (snapshot still absent, no build
  // counted). The MUTANT without the structural pre-pass (BOOM_PPT_TEST_NO_PREPASS, mutant 25) builds it first. ----
  {
    std::vector<uint8_t> fr; uint32_t id = 0;
    for (const auto& pv : pos) {
      std::vector<uint8_t> f, w; std::vector<uint32_t> ids;
      if (rf(pv.first, f) && f.size() > 7 && (f[6] == 1 || f[6] == 2) && dictIds(f.data(), f.size(), ids) == OK && ids.size() == 1 && ids[0] <= 4) { fr = f; id = ids[0]; break; }
    }
    check(!fr.empty(), "E9: a real primed PPMd layout-1/2 frame");
    if (!fr.empty()) {
      R.setMemoryCap(static_cast<size_t>(1) << 40);
      releaseThread(); reclaimIdleThreads(SIZE_MAX); R.evictIdle(SIZE_MAX);  // m1-run #612: an idle thread's pin kept it warm
      DictEntry* e = R.find(id);
      const bool cold = e->snapPub.load() == nullptr;
      std::printf("measure E9 setup: dictId %u cold %s, resident %.1f MiB\n", id, cold ? "yes" : "NO", mib(R.resident()));
      check(cold, "E9 setup: the frame's dictionary is COLD (its snapshot evicted)");
      const uint64_t rb0 = R.rebuilds(); const unsigned m0 = R.residentModels();
      fr.push_back(0x5a);  // one trailing garbage byte
      std::vector<uint8_t> o; int rc = 0;
      std::thread t([&] { rc = decode(fr.data(), fr.size(), o); releaseThread(); }); t.join();
      const bool built = e->snapPub.load() != nullptr || R.rebuilds() != rb0 || R.residentModels() != m0;
      std::printf("measure E9 trailing garbage on cold dictId %u: rc %d, model built %s\n", id, rc, built ? "YES" : "no");
      check(rc == ERR && o.empty(), "E9: a trailing-garbage frame is refused -1 with no output");
      check(!built, "E9: ... and refused BEFORE its model is built (no snapshot, no build counted)");
      R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    }
  }

  // ---- (E8c) the rebuild bucket RESERVES atomically, deterministically: with the bucket at exactly 1,000 ms (no
  // refill), a first reservation of 600 ms succeeds and a SECOND of 600 ms must be refused, since the first already
  // took its share. MUTANT 23 (BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE) only checks, so both pass (m1-run #587: the
  // concurrent E8b never raced, so it could not kill this mutant). ----
  {
    R.setRebuildBucket(0.0, 1000);  // no refill: exactly 1,000 ms
    R.setRebuildBucketEnforce(1);
    const bool first = R.reserveEncoderRebuild(600, false);
    const bool second = R.reserveEncoderRebuild(600, false);
    if (first) R.refundEncoderRebuild(600);
    if (second) R.refundEncoderRebuild(600);
    std::printf("measure E8c bucket 1000 ms: reserve 600 -> %s, reserve 600 again -> %s\n", first ? "ok" : "refused", second ? "ok" : "refused");
    check(first && !second, "E8c: the rebuild bucket reserves its estimate atomically (a second 600 ms reservation of a 1,000 ms bucket is refused)");
    R.setRebuildBucket(-1, -1);
    R.setRebuildBucketEnforce(-1);
  }

  testEvictOff() = true;  // E8b / E9 / E8c above run WITH eviction (m1-run #617: E9 sat after this line and never went cold)

  // ---- boom_primed_server_cap_bytes3 (HX only when enabled; at most 3 CM workspaces per thread) ----
  {
    auto shared = [](unsigned m, unsigned f) {
      uint64_t snaps = 0, tr = 0;
      for (const auto& c : BOOM_PRIMED_CHARGES) {
        if (!(c.type_bits & m)) continue;
        if (c.kind == BOOM_PRIMED_KIND_PPMD) { snaps += c.bytes; const uint64_t t0 = arenaResident(static_cast<unsigned>(c.arena >> 20), 0); if (t0 > tr) tr = t0; }
        else if ((c.kind == BOOM_PRIMED_KIND_CM_V1 && (f & CAP_CM)) || (c.kind == BOOM_PRIMED_KIND_CM_HX && (f & CAP_HX))) snaps += c.bytes;
      }
      return snaps + tr;
    };
    bool sharedOk = true, order = true;
    for (unsigned m : {1u, 2u, 4u, 8u, 15u}) {
      for (unsigned f : {0u, CAP_CM, CAP_CM | CAP_HX}) sharedOk &= serverCapBytes3(m, f, 0, 0, 0, 0) == shared(m, f);
      order &= serverCapBytes3(m, 0, 2, 16u << 20, 1, 65536) <= serverCapBytes3(m, CAP_CM, 2, 16u << 20, 1, 65536) &&
               serverCapBytes3(m, CAP_CM, 2, 16u << 20, 1, 65536) <= serverCapBytes3(m, CAP_CM | CAP_HX, 2, 16u << 20, 1, 65536);
    }
    check(sharedOk, "cap3(m, f, 0, 0, 0, 0) == the shared part (snapshot union of the enabled kinds + one build transient), every mask / flags");
    check(order, "cap3: PPMd-only <= CM <= CM+HX for every mask");
    check(serverCapBytes3(15, CAP_HX, 2, 16u << 20, 1, 65536) == serverCapBytes3(15, CAP_CM | CAP_HX, 2, 16u << 20, 1, 65536), "cap3: HX implies CM");
    check(serverCapBytes3(15, CAP_CM | CAP_HX, 2, 16u << 20, 1, 65536) < serverCapBytes2(15, 2, 16u << 20, 1, 65536), "cap3 (3-workspace LRU) < cap2 (every CM model per thread)");
    check(serverCapBytes3(15, CAP_CM | CAP_HX | CAP_UNSHARED, 2, 16u << 20, 1, 65536) == serverCapBytes2(15, 2, 16u << 20, 1, 65536),
          "cap3 UNSHARED (every CM workspace per thread, no LRU) == cap2");
    struct S { const char* server; unsigned heavy; unsigned light; };
    const S ss[] = {{"nginx", 2, 1}, {"apache", 2, 1}, {"lighttpd", 2, 1}, {"go-proxies", 2, 0}};
    for (const S& x : ss)
      for (unsigned f : {CAP_CM, 0u, CAP_CM | CAP_HX})
        std::printf("servercap3 server=%s heavy=%u@16MiB light=%u@64KiB mask=15 flags=%u bytes=%llu mib=%.1f shared=%llu shared_mib=%.1f\n", x.server, x.heavy, x.light, f,
                    static_cast<unsigned long long>(serverCapBytes3(15, f, x.heavy, 16u << 20, x.light, 65536)),
                    mib(static_cast<size_t>(serverCapBytes3(15, f, x.heavy, 16u << 20, x.light, 65536))),
                    static_cast<unsigned long long>(serverCapBytes3(15, f, 0, 0, 0, 0)), mib(static_cast<size_t>(serverCapBytes3(15, f, 0, 0, 0, 0))));
  }

  std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
  return fails ? 1 : 0;
}
