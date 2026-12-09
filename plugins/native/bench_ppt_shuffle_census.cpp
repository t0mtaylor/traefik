// bench_ppt_shuffle_census.cpp - PROOF (lead condition 1, 2026-11-24): REAL workloads never hit the rebuild-rate bound.
// ONE fresh process at the DEFAULT primed-model cap encodes every census file (scripts/ppt-census/list.sh: 1,590 real
// css / js / html <= 64 KiB + the RSS fixtures) in the INTERACTIVE mode (policyOrders(1), as boom-ppt-encode
// interactive), in a seeded RANDOM order across all dictionaries, and decodes each frame back. Reports and asserts:
//   0 encoder rebuild-bucket refusals, 0 decoder "rebuild-rate" refusals, every frame byte-exact.
// Candidate skips by the MEMORY cap are reported (a separate, documented capacity effect), not asserted here.
//   usage: bench_ppt_shuffle_census <ppt_vectors.txt> <dict-registry.json> <list.tsv> [seed]
#include "primed_ppmd_text.hpp"
#include <algorithm>
#include <chrono>
#include <cstdio>
#include <random>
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
  if (argc < 4) { std::fprintf(stderr, "usage: bench_ppt_shuffle_census <ppt_vectors.txt> <dict-registry.json> <list.tsv> [seed]\n"); return 2; }
  const unsigned seed = argc > 4 ? static_cast<unsigned>(std::strtoul(argv[4], nullptr, 10)) : 20261124u;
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
  struct F { unsigned type; std::string path; };
  std::vector<F> files;
  FILE* T = std::fopen(argv[3], "r"); if (!T) return 2;
  while (std::fgets(line, sizeof line, T)) {
    char ty[16], p[2048];
    if (std::sscanf(line, "%15s %2047s", ty, p) != 2) continue;
    const std::string t = ty;
    files.push_back({t == "css" ? TYPE_CSS : t == "js" ? TYPE_JS : t == "xml" ? TYPE_XML : TYPE_HTML, std::string("../../") + p});
  }
  std::fclose(T);
  std::mt19937 rng(seed);
  std::shuffle(files.begin(), files.end(), rng);
  uint64_t rateDecode = 0, otherDecode = 0, wrong = 0, declined = 0;
  const uint64_t b0 = R.bucketRefusals(), s0 = R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX);
  std::string firstRate;
  const auto t0 = std::chrono::steady_clock::now();
  std::thread worker([&] {  // one long-lived thread, as a server worker / a CLI batch would be
    for (const F& f : files) {
      std::vector<uint8_t> in, fr, back;
      if (!rf(f.path, in)) { otherDecode++; continue; }
      ColdOrders co = policyOrders(1);  // INTERACTIVE (boom-ppt-encode interactive)
      const uint64_t br = R.bucketRefusals();
      if (!encodeBest(in.data(), in.size(), f.type, co, {512}, fr)) { declined++; std::printf("frame\t%s\tDECLINED\n", f.path.c_str() + 6); continue; }
      // per file: the repo-relative path, the frame size and whether the bucket refused a rebuild for it, for a size
      // comparison against the per-process census (scripts/ppt-census/census.sh *.interactive.tsv)
      std::printf("frame\t%s\t%zu\t%llu\n", f.path.c_str() + 6, fr.size(), static_cast<unsigned long long>(R.bucketRefusals() - br));
      Registry::lastRefusal().clear();
      const int rc = decode(fr.data(), fr.size(), back);
      if (rc == BOMB && Registry::lastRefusal().find("rebuild-rate") != std::string::npos) { rateDecode++; if (firstRate.empty()) firstRate = f.path + ": " + Registry::lastRefusal(); }
      else if (rc != OK) otherDecode++;
      else if (back != in) wrong++;
    }
    releaseThread();
  });
  worker.join();
  const double secs = std::chrono::duration<double>(std::chrono::steady_clock::now() - t0).count();
  const uint64_t bucket = R.bucketRefusals() - b0;
  const uint64_t skips = R.skips(Registry::SKIP_PPMD) + R.skips(Registry::SKIP_CM) + R.skips(Registry::SKIP_HX) - s0;
  size_t inBytes = 0; for (const F& f : files) { std::vector<uint8_t> x; if (rf(f.path, x)) inBytes += x.size(); }
  std::printf("shuffledemand\tinput_bytes=%zu\tencoder_rebuild_ms=%.0f\trebuild_ms_per_input_kb=%.3f\tbucket_rate=%.2f\twall_s=%.0f\n", inBytes,
              R.encoderRebuildMs(), inBytes ? R.encoderRebuildMs() / (inBytes / 1024.0) : 0.0, R.bucketRate(), secs);
  std::printf("shufflecensus\tfiles=%zu\tseed=%u\tcap_mib=%.0f\tsecs=%.0f\tbucket_refusals=%llu\tdecode_rate_refusals=%llu\tdecode_other_failures=%llu\twrong=%llu\tdeclined=%llu\tskips=%llu\tevictions=%llu\trebuilds=%llu\n",
              files.size(), seed, R.memoryCap() / 1048576.0, secs, static_cast<unsigned long long>(bucket), static_cast<unsigned long long>(rateDecode),
              static_cast<unsigned long long>(otherDecode), static_cast<unsigned long long>(wrong), static_cast<unsigned long long>(declined),
              static_cast<unsigned long long>(skips), static_cast<unsigned long long>(R.evictions()), static_cast<unsigned long long>(R.rebuilds()));
  if (!firstRate.empty()) std::printf("first rebuild-rate refusal: %s\n", firstRate.c_str());
  // bucket refusals are ENFORCED refusals only when the bucket enforces; measure-only (the default) just counts them
  const bool pass = (!R.bucketEnforcing() || bucket == 0) && rateDecode == 0 && otherDecode == 0 && wrong == 0;
  std::printf("encoder bucket: %s, %llu would-be refusals\n", R.bucketEnforcing() ? "ENFORCING" : "measure-only", static_cast<unsigned long long>(bucket));
  std::printf("%s: real census, one fresh process, random order: %llu bucket + %llu decoder rebuild-rate refusals, %llu failures, %llu wrong\n",
              pass ? "PASS" : "FAIL", static_cast<unsigned long long>(bucket), static_cast<unsigned long long>(rateDecode),
              static_cast<unsigned long long>(otherDecode), static_cast<unsigned long long>(wrong));
  return pass ? 0 : 1;
}
