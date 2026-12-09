// bench_ppt_evict_conc.cpp - MEASUREMENT (not a test): N threads encode real census HTML files AT ONCE under the
// default primed-model cap (1,088 MiB), batch policy (policyOrders(0)). Reports the candidate skips and how many
// frames differ from the uncapped size (the Rust census size), for N = 2, 4, 8. Built twice by
// `make bench-ppt-evict-conc`: with idle-snapshot eviction (shipped) and with BOOM_PPT_TEST_NO_EVICT (the
// pre-2026-11-23 behaviour, "before"). Lead requirement 2026-11-23: if skips stay > 0 under load, the per-entry
// refcount is what decides it (a snapshot in use is never evicted), not a global gate.
//   usage: bench_ppt_evict_conc <ppt_vectors.txt> <dict-registry.json> <label> <N>
//          bench_ppt_evict_conc <ppt_vectors.txt> <dict-registry.json> <label> adv <policy 0|1>
// adv (lead follow-up 2026-11-23, CPU amplification): one thread encodes real css / js / html bodies in an
// ALTERNATING sequence at the default cap, the shape an attacker gives a proxy's upstream. Per model: the cold
// (re)build time in ms. Per response: its encode ms, the rebuilds it triggered, and the ratio to the same
// body's steady-state encode (models resident, no rebuild). Decision rule: if one response can cost > 10x its
// own encode in rebuilds, the encoder gets a per-process rebuild budget (fallback: skip the candidate).
#include "primed_ppmd_text.hpp"
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <cstdio>
#include <string>
#include <thread>
#include <vector>
using namespace boom::ppt;
static bool rf(const std::string& p, std::vector<uint8_t>& o) {
  FILE* f = std::fopen(p.c_str(), "rb"); if (!f) return false;
  o.clear(); uint8_t b[65536]; size_t n;
  while ((n = std::fread(b, 1, sizeof b, f)) > 0) o.insert(o.end(), b, b + n);
  std::fclose(f); return true;
}
int main(int argc, char** argv) {
  if (argc < 5) { std::fprintf(stderr, "usage: bench_ppt_evict_conc <ppt_vectors.txt> <dict-registry.json> <label> <N>\n"); return 2; }
  const unsigned N = static_cast<unsigned>(std::strtoul(argv[4], nullptr, 10));
  Registry& R = Registry::get();
  std::vector<uint8_t> regj; if (!rf(argv[2], regj)) return 2;
  const std::string rj(regj.begin(), regj.end());
  auto residentOf = [&](unsigned id) -> size_t {
    const size_t o = rj.find("\"residentBytes\""); if (o == std::string::npos) return 0;
    const size_t c = rj.find('}', o); const std::string key = "\"" + std::to_string(id) + "\"";
    const size_t k = rj.find(key, o); if (k == std::string::npos || k > c) return 0;
    return static_cast<size_t>(std::strtoull(rj.c_str() + rj.find(':', k) + 1, nullptr, 10));
  };
  FILE* L = std::fopen(argv[1], "r"); if (!L) return 2;
  char line[4096], path[1024];
  while (std::fgets(line, sizeof line, L)) {
    unsigned id, a, b, mask; std::vector<uint8_t> d;
    if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5) { if (rf(path, d)) R.add(id, d.data(), d.size(), a, b, mask, 0, residentOf(id)); }
    else if (std::sscanf(line, "cmdict %u %1023s %u %u", &id, path, &a, &mask) == 4) { if (rf(path, d)) R.addCm(id, d.data(), d.size(), a, mask); }
  }
  std::fclose(L);
  if (std::string(argv[4]) == "adv") {
    using clk = std::chrono::steady_clock;
    auto ms = [](clk::time_point a) { return std::chrono::duration<double, std::milli>(clk::now() - a).count(); };
    const int policy = argc > 5 ? std::atoi(argv[5]) : 1;
    // cold (re)build time per model, cap lifted
    R.setMemoryCap(static_cast<size_t>(1) << 40);
    for (uint32_t id = 1; id <= 8; id++) {
      DictEntry* e = R.find(id); if (!e) continue;
      R.evictIdle(SIZE_MAX);
      auto t = clk::now();
      const bool ok = e->coder == CODER_CM_PRIMED ? Registry::cmSnapOf(e) != nullptr : Registry::snapOf(e) != nullptr;
      std::printf("rebuildms\tlabel=%s\tid=%u\tkind=%s\tok=%d\tms=%.1f\n", argv[3], id, e->coder == CODER_CM_PRIMED ? "cm-v1" : "ppmd", ok, ms(t));
      if (e->coder == CODER_CM_PRIMED) {
        R.evictIdle(SIZE_MAX); t = clk::now();
        const bool okh = Registry::hxSnapOf(e) != nullptr;
        std::printf("rebuildms\tlabel=%s\tid=%u\tkind=cm-hx\tok=%d\tms=%.1f\n", argv[3], id, okh, ms(t));
      }
    }
    const char* D = "../../integrations/servers/nginx/benchmark/real-world-content/";
    struct In { std::string name; unsigned type; std::vector<uint8_t> b; double steady = 0; };
    std::vector<In> seq = {{"css_106_bestbuy_com.css", TYPE_CSS, {}}, {"js_9_facebook_com.js", TYPE_JS, {}}, {"html_23_w3_org.html", TYPE_HTML, {}},
                           {"css_57_forbes_com.css", TYPE_CSS, {}}, {"js_475_wayfair_com.js", TYPE_JS, {}}, {"html_36_soundcloud_com.html", TYPE_HTML, {}}};
    for (auto& x : seq) if (!rf(std::string(D) + x.name, x.b)) { std::printf("FAIL read %s\n", x.name.c_str()); return 1; }
    // steady state: models resident (cap lifted), the second of two encodes of the same body
    for (auto& x : seq) {
      std::vector<uint8_t> f; ColdOrders co = policyOrders(policy);
      encodeBest(x.b.data(), x.b.size(), x.type, co, {512}, f);
      auto t = clk::now(); encodeBest(x.b.data(), x.b.size(), x.type, co, {512}, f); x.steady = ms(t);
    }
    R.setMemoryCap(static_cast<size_t>(Registry::PRIMED_MODEL_BUDGET_DEFAULT));
    double worst = 0, sumAdv = 0, sumSteady = 0; uint64_t totalRb = 0;
    for (int round = 0; round < 4; round++)
      for (auto& x : seq) {
        const uint64_t rb0 = R.rebuilds(), ev0 = R.evictions();
        std::vector<uint8_t> f; ColdOrders co = policyOrders(policy);
        auto t = clk::now(); const bool ok = encodeBest(x.b.data(), x.b.size(), x.type, co, {512}, f); const double m = ms(t);
        const double ratio = x.steady > 0 ? m / x.steady : 0;
        if (round > 0 && ratio > worst) worst = ratio;  // round 0 includes first builds after the cap drop
        if (round > 0) { sumAdv += m; sumSteady += x.steady; totalRb += R.rebuilds() - rb0; }
        std::printf("adv\tlabel=%s\tpolicy=%d\tround=%d\tfile=%s\tbytes=%zu\tok=%d\tframe=%zu\tms=%.1f\tsteady_ms=%.1f\tratio=%.2f\trebuilds=%llu\tevictions=%llu\n",
                    argv[3], policy, round, x.name.c_str(), x.b.size(), ok, f.size(), m, x.steady, ratio,
                    static_cast<unsigned long long>(R.rebuilds() - rb0), static_cast<unsigned long long>(R.evictions() - ev0));
      }
    std::printf("advsum\tlabel=%s\tpolicy=%d\tworst_ratio=%.2f\tmean_ratio=%.2f\trebuilds_rounds1to3=%llu\tskips=%llu/%llu/%llu\n", argv[3], policy, worst,
                sumSteady > 0 ? sumAdv / sumSteady : 0, static_cast<unsigned long long>(totalRb),
                static_cast<unsigned long long>(R.skips(Registry::SKIP_PPMD)), static_cast<unsigned long long>(R.skips(Registry::SKIP_CM)),
                static_cast<unsigned long long>(R.skips(Registry::SKIP_HX)));
    return 0;
  }
  struct CF { const char* path; size_t rust; };
  const CF files[] = {{"../../integrations/servers/nginx/benchmark/real-world-content/html_0_google_com.html", 13281},
                      {"../../integrations/servers/nginx/benchmark/real-world-content/html_18_medium_com.html", 10282}};
  std::vector<std::vector<uint8_t>> ins;
  for (const CF& f : files) { std::vector<uint8_t> v; if (!rf(f.path, v)) { std::printf("FAIL read %s\n", f.path); return 1; } ins.push_back(v); }
  std::vector<unsigned> differ(N, 0), failed(N, 0);
  const auto t0 = std::chrono::steady_clock::now();
  std::vector<std::thread> ts;
  for (unsigned i = 0; i < N; i++)
    ts.emplace_back([&, i] {
      for (size_t k = 0; k < ins.size(); k++) {
        const size_t j = (k + i) % ins.size();  // threads start on different files
        std::vector<uint8_t> f;
        ColdOrders co = policyOrders(0);
        if (!encodeBest(ins[j].data(), ins[j].size(), TYPE_HTML, co, {512}, f)) { failed[i]++; continue; }
        if (f.size() != files[j].rust) differ[i]++;
      }
    });
  for (auto& t : ts) t.join();
  const double secs = std::chrono::duration<double>(std::chrono::steady_clock::now() - t0).count();
  unsigned d = 0, fl = 0; for (unsigned i = 0; i < N; i++) { d += differ[i]; fl += failed[i]; }
  std::printf("evictconc\tlabel=%s\tN=%u\tencodes=%zu\tdiffer=%u\tfailed=%u\tskips=%llu/%llu/%llu\tevictions=%llu\trebuilds=%llu\tcap_mib=%.0f\tsecs=%.1f\n",
              argv[3], N, static_cast<size_t>(N) * ins.size(), d, fl,
              static_cast<unsigned long long>(R.skips(Registry::SKIP_PPMD)), static_cast<unsigned long long>(R.skips(Registry::SKIP_CM)),
              static_cast<unsigned long long>(R.skips(Registry::SKIP_HX)), static_cast<unsigned long long>(R.evictions()),
              static_cast<unsigned long long>(R.rebuilds()), R.memoryCap() / 1048576.0, secs);
  return 0;
}
