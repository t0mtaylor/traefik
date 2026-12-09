// test_ppt_loader_budget.cpp — an FFI process (libboom_lz + boom/ppt_dicts_loader.hpp, exactly as the
// CLIs and server modules register the flag-0x28 dictionaries) cold-builds PPMd id 1, the largest
// single legitimate primed model, under the DEFAULT primed-model memory cap (ffi >= 13400): the loader
// passes the registry's residentBytes (ppt_registry_c.h resident_bytes) through
// boom_primed_text_set_resident_hint, so the charge is the measured snapshot, not the whole arena.
//
//   test_ppt_loader_budget <web-ppmd-dicts dir> <ppt_vectors.txt>
//
// Decodes the first real conformance frame (pos lines of ppt_vectors.txt) that names ONLY PPMd id 1,
// byte-exact, with the cap left at its default, and reports the budget stats.
#include "boom/ppt_dicts_loader.hpp"
#include <cstdio>
#include <cstdlib>
#include <string>
#include <vector>

extern "C" int boom_ffi_version(void);
extern "C" int boom_primed_text_dict_ids(const unsigned char*, int, unsigned*, int, int*);
extern "C" int boom_primed_text_decode(const unsigned char*, int, char*, int, int*);
extern "C" int boom_primed_text_budget_stats(unsigned long long*, unsigned long long*, unsigned int*);

int main(int argc, char** argv) {
  if (argc < 3) { std::fprintf(stderr, "usage: test_ppt_loader_budget <dict dir> <ppt_vectors.txt>\n"); return 2; }
  if (std::getenv("BOOM_PRIMED_MODEL_BUDGET_MIB")) { std::printf("FAIL BOOM_PRIMED_MODEL_BUDGET_MIB is set: this test needs the DEFAULT cap\n"); return 1; }
  std::printf("ffi %d\n", boom_ffi_version());
  if (boom_ffi_version() < 13400) { std::printf("FAIL ffi < 13400\n"); return 1; }
  char rep[2048];
  const int n = boom_ppt_load_dicts(argv[1], 15, rep, sizeof rep);
  std::printf("%s\n", rep);
  int fails = 0;
  if (n != BOOM_PPT_ENTRY_COUNT) { std::printf("FAIL registered %d of %d entries\n", n, BOOM_PPT_ENTRY_COUNT); fails++; }
  FILE* L = std::fopen(argv[2], "r");
  if (!L) { std::perror(argv[2]); return 2; }
  char line[4096], fa[1024], fb[1024];
  bool done = false;
  while (!done && std::fgets(line, sizeof line, L)) {
    if (std::sscanf(line, "pos %1023s %1023s", fa, fb) != 2) continue;
    std::vector<unsigned char> f, want;
    if (!boom::ppt_loader::read_file(fa, f) || !boom::ppt_loader::read_file(fb, want)) continue;
    unsigned ids[8]; int nid = 0;
    if (boom_primed_text_dict_ids(f.data(), static_cast<int>(f.size()), ids, 8, &nid) != 0 || nid != 1 || ids[0] != 1) continue;
    std::vector<char> out(want.size() + 16);
    int ol = 0;
    const int rc = boom_primed_text_decode(f.data(), static_cast<int>(f.size()), out.data(), static_cast<int>(out.size()), &ol);
    const bool ok = rc == 0 && static_cast<size_t>(ol) == want.size() && std::memcmp(out.data(), want.data(), want.size()) == 0;
    unsigned long long res = 0, cap = 0; unsigned models = 0;
    boom_primed_text_budget_stats(&res, &cap, &models);
    std::printf("%s cold PPMd id-1 build under the default cap decodes %s byte-exact (rc %d); resident %.1f MiB of cap %.1f MiB, %u model(s)\n",
                ok ? "ok  " : "FAIL", fa, rc, res / 1048576.0, cap / 1048576.0, models);
    if (!ok || res > cap) fails++;
    done = true;
  }
  std::fclose(L);
  if (!done) { std::printf("FAIL no conformance frame names only PPMd id 1\n"); fails++; }
  // The multi-dictionary SPLIT frame (PPMd ids 3, 1, 4), in this ONE thread, under the default cap: three
  // snapshots + this thread's arena + a build transient (~817 MiB planned) must fit the generated default.
  {
    bool found = false;
    FILE* V = std::fopen(argv[2], "r");
    while (V && std::fgets(line, sizeof line, V)) {
      if (std::sscanf(line, "pos %1023s %1023s", fa, fb) != 2 || !std::strstr(fa, "ppt_html_all.boom")) continue;
      std::vector<unsigned char> f, want;
      if (!boom::ppt_loader::read_file(fa, f) || !boom::ppt_loader::read_file(fb, want)) break;
      std::vector<char> out(want.size() + 16);
      int ol = 0;
      const int rc = boom_primed_text_decode(f.data(), static_cast<int>(f.size()), out.data(), static_cast<int>(out.size()), &ol);
      const bool ok = rc == 0 && static_cast<size_t>(ol) == want.size() && std::memcmp(out.data(), want.data(), want.size()) == 0;
      unsigned long long res = 0, cap = 0; unsigned models = 0;
      boom_primed_text_budget_stats(&res, &cap, &models);
      std::printf("%s ppt_html_all (ids 3, 1, 4) decodes byte-exact in one thread under the default cap (rc %d); resident %.1f MiB of cap %.1f MiB, %u model(s)\n",
                  ok ? "ok  " : "FAIL", rc, res / 1048576.0, cap / 1048576.0, models);
      if (!ok) fails++;
      found = true;
      break;
    }
    if (V) std::fclose(V);
    if (!found) { std::printf("FAIL ppt_html_all.boom not in %s\n", argv[2]); fails++; }
  }
  std::printf("%s\n", fails ? "FAIL" : "PASS");
  return fails ? 1 : 0;
}
