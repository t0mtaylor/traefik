// test_ppt_drift.cpp - DRIFT REPRO (lead 2026-11-24, top priority; m1-run #638: E1 encodes differ from Rust and a CM
// self-check decode failed rc -1 in a long-lived process). Standalone: it uses only APIs that exist BEFORE the L2
// landing too, so scripts/run-drift-bisect.sh can build it at the shipped tip and at abd59978^ / abd59978.
//   (E) ENCODER: the two census HTML files, batch (CM on), cap lifted, 10 rounds in ONE process. Every frame must equal
//       the round-0 frame of the same file and decode back byte-exact.
//   (D) DECODER: every committed cross-implementation vector (ppt_vectors.txt "pos" lines, CM ones included) decoded
//       20 rounds in ONE process, each output compared to its source bytes. A drifting shared model would make VALID
//       frames from other encoders fail in long-lived clients / servers.
//   usage: test_ppt_drift <ppt_vectors.txt> <dict-registry.json>
#include "primed_ppmd_text.hpp"
#include <cstdio>
#include <cstdlib>
#include <cstring>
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
  std::setvbuf(stdout, nullptr, _IOLBF, 0);
  if (argc < 3) { std::fprintf(stderr, "usage: test_ppt_drift <ppt_vectors.txt> <dict-registry.json>\n"); return 2; }
  Registry& R = Registry::get();
  std::vector<uint8_t> regj; if (!rf(argv[2], regj)) return 2;
  const std::string rj(regj.begin(), regj.end());
  auto residentOf = [&](unsigned id) -> size_t {
    const size_t o = rj.find("\"residentBytes\""); if (o == std::string::npos) return 0;
    const size_t c = rj.find('}', o); const std::string key = "\"" + std::to_string(id) + "\"";
    const size_t k = rj.find(key, o); if (k == std::string::npos || k > c) return 0;
    return static_cast<size_t>(std::strtoull(rj.c_str() + rj.find(':', k) + 1, nullptr, 10));
  };
  std::vector<std::pair<std::string, std::string>> pos;
  FILE* L = std::fopen(argv[1], "r"); if (!L) return 2;
  char line[4096], path[1024];
  while (std::fgets(line, sizeof line, L)) {
    unsigned id, a, b, mask; std::vector<uint8_t> d;
    if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5) { if (rf(path, d)) R.add(id, d.data(), d.size(), a, b, mask, 0, residentOf(id)); }
    else if (std::sscanf(line, "cmdict %u %1023s %u %u", &id, path, &a, &mask) == 4) { if (rf(path, d)) R.addCm(id, d.data(), d.size(), a, mask); }
    else { char fa[1024], fb[1024]; if (std::sscanf(line, "pos %1023s %1023s", fa, fb) == 2) pos.emplace_back(fa, fb); }
  }
  std::fclose(L);
  R.setMemoryCap(static_cast<size_t>(1) << 40);  // memory is not the question here
  int encBad = 0, encWrong = 0, decBad = 0;
  // (E) encoder. Orders are built field by field (no policyOrders(): the shipped 05632c55 has none): BATCH, CM v1 on, HX
  // off - the same orders at every REF. A NEW THREAD per encode, as E1R (#638) did. DRIFT = a frame that differs from the
  // round-0 frame of the same file, or a failed round-trip. The Rust census size is printed for reference only.
  struct CF { const char* path; size_t rust; };
  const CF files[] = {{"../../integrations/servers/nginx/benchmark/real-world-content/html_0_google_com.html", 13281},
                      {"../../integrations/servers/nginx/benchmark/real-world-content/html_18_medium_com.html", 10282}};
  std::vector<uint8_t> first[2];
  const char* re = std::getenv("DRIFT_ROUNDS");  // default 10
  const int rounds = re && std::atoi(re) > 0 ? std::atoi(re) : 10;
  for (int round = 0; round < rounds; round++)
    for (int k = 0; k < 2; k++) {
      const CF& cf = files[k];
      std::vector<uint8_t> in, f, back; rf(cf.path, in);
      bool ok = false;
#ifdef PPT_DRIFT_L2  // the L2 registry counters around each encode (Makefile test-ppt-drift; old REFs have none)
      const uint64_t s0 = R.skips(Registry::SKIP_PPMD), s1 = R.skips(Registry::SKIP_CM), s2 = R.skips(Registry::SKIP_HX);
      const uint64_t ev0 = R.evictions(), rb0 = R.rebuilds(), sc0 = selfCheckFailures().load();
      std::string why, ref;
#endif
      std::thread te([&] {
        ColdOrders co;
        co.cm = 1;
        co.interactive = 0;
        ok = encodeBest(in.data(), in.size(), TYPE_HTML, co, {512}, f);
#ifdef PPT_DRIFT_L2
        why = lastSelfCheck().why; ref = Registry::lastRefusal();
#endif
      });
      te.join();
#ifdef PPT_DRIFT_L2
      std::printf("drift E counters round %d file %d: %zu B; skips ppmd %llu cm %llu hx %llu; evictions %llu; rebuilds %llu; self-check failures %llu%s%s%s%s\n",
                  round, k, f.size(), static_cast<unsigned long long>(R.skips(Registry::SKIP_PPMD) - s0),
                  static_cast<unsigned long long>(R.skips(Registry::SKIP_CM) - s1), static_cast<unsigned long long>(R.skips(Registry::SKIP_HX) - s2),
                  static_cast<unsigned long long>(R.evictions() - ev0), static_cast<unsigned long long>(R.rebuilds() - rb0),
                  static_cast<unsigned long long>(selfCheckFailures().load() - sc0), ref.empty() ? "" : "; last refusal: ", ref.c_str(),
                  why.empty() ? "" : "; self-check: ", why.c_str());
#endif
      const bool rt = ok && decode(f.data(), f.size(), back) == OK && back == in;
      const char* base = std::strrchr(cf.path, '/') + 1;
      if (round == 0) { first[k] = f; std::printf("drift E round 0 %s: %zu B (Rust census %zu)\n", base, f.size(), cf.rust); }
      if (!rt) { encWrong++; std::printf("drift E round %d %s: encode ok %d, round-trip FAILED\n", round, base, ok); }
      if (f != first[k]) { encBad++; std::printf("drift E round %d %s: %zu B, differs from round 0 (%zu B)\n", round, base, f.size(), first[k].size()); }
    }
  // (D) decoder
  std::thread td([&] {
    for (int round = 0; round < 20; round++)
      for (const auto& pv : pos) {
        std::vector<uint8_t> fr, want, out;
        if (!rf(pv.first, fr) || !rf(pv.second, want)) continue;
        const int rc = decode(fr.data(), fr.size(), out);
        if (rc != OK || out != want) { decBad++; std::printf("drift D round %d %s: rc %d, %s\n", round, pv.first.c_str(), rc, rc == OK ? "WRONG BYTES" : "refused"); }
      }
  });
  td.join();
  std::printf("drift: encoder %d frames differ from round 0, %d round-trip failures (%d encodes); decoder %d failures (%zu vectors x 20 rounds)\n",
              encBad, encWrong, 2 * rounds, decBad, pos.size());
  bool pass = encBad == 0 && encWrong == 0 && decBad == 0;
#if defined(BOOM_PPT_TEST_POISON_CACHE) && defined(PPT_DRIFT_L2)
  // POISON mode: every primed-CM cache entry is corrupted. Frames may differ from round 0 (the self-check falls back
  // to a frame without CM), but every one must still round-trip, and the poisoned entries must have REACHED the
  // self-check and been refused (a check that never fired proves nothing).
  const uint64_t refused = selfCheckFailures().load();
  std::printf("drift poison: %llu self-check refusals, %d round-trip failures\n", static_cast<unsigned long long>(refused), encWrong);
  pass = encWrong == 0 && decBad == 0 && refused > 0;
#endif
  std::printf("%s\n", pass ? "PASS: no drift" : "FAIL: drift");
  return pass ? 0 : 1;
}
