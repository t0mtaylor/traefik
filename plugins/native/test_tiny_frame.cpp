// test_tiny_frame.cpp - BOOM TINY frame (markers 0xA1-0xA4) through the PUBLIC FFI of libboom_lz:
// every vector in pact/tiny-vectors/MANIFEST.txt (JS reference output, make-tiny-vectors.mjs)
// decodes byte-exact or is refused with exactly its stated code, writing nothing.
//
//   test_tiny_frame <repo root> <web-ppmd-dicts dir> <json-ppmd-dicts dir>
//
// The 0x28 dictionaries are registered exactly as the CLIs and server modules do it
// (boom/ppt_dicts_loader.hpp). A 0x27 frame's dictId is read with boom_tiny_info and resolved from
// <json-ppmd-dicts dir>/id<N>.bin (written by `make test-tiny-frame` from
// src/json-ppmd-dict-registry.json); an id with no file is handed in as "no dictionary", which the
// library must refuse -4. Missing dictionaries are a FAILURE, never a skip.
// Built with -DBOOM_TINY_MUTATION_NO_CANONICAL (rule 3 off) the run must FAIL (load-bearing check).
#include "boom_lz_ffi.h"
#include "boom/ppt_dicts_loader.hpp"

extern "C" int boom_primed_text_decode(const unsigned char*, int, char*, int, int*);
#include <cstdio>
#include <cstring>
#include <string>
#include <vector>

int main(int argc, char** argv) {
  if (argc != 4) { std::fprintf(stderr, "usage: test_tiny_frame <repo root> <web-ppmd-dicts dir> <json-ppmd-dicts dir>\n"); return 2; }
  const std::string root = argv[1], jdir = argv[3];
  int fails = 0, pos = 0, neg = 0;
  std::printf("ffi %d\n", boom_ffi_version());
  if (boom_ffi_version() < 13700) { std::printf("FAIL ffi < 13700 (no TINY decode)\n"); return 1; }
  char rep[2048];
  const int nreg = boom_ppt_load_dicts(argv[2], 15, rep, sizeof rep);
  std::printf("%s\n", rep);
  if (nreg != BOOM_PPT_ENTRY_COUNT) { std::printf("FAIL registered %d of %d 0x28 entries\n", nreg, BOOM_PPT_ENTRY_COUNT); fails++; }
  FILE* L = std::fopen((root + "/pact/tiny-vectors/MANIFEST.txt").c_str(), "r");
  if (!L) { std::perror("MANIFEST.txt"); return 2; }
  char line[4096], name[512], fr[1024], ex[1024], did[64];
  int rcWant;
  while (std::fgets(line, sizeof line, L)) {
    if (std::sscanf(line, "%d %511s %1023s %1023s %63s", &rcWant, name, fr, ex, did) != 5) continue;
    std::vector<unsigned char> f, want, dict;
    if (!boom::ppt_loader::read_file(root + "/" + fr, f)) { std::printf("FAIL %s: cannot read %s\n", name, fr); fails++; continue; }
    if (rcWant == 0 && !boom::ppt_loader::read_file(root + "/" + ex, want)) { std::printf("FAIL %s: cannot read %s\n", name, ex); fails++; continue; }
    // A frame starting 'B' is an enveloped 0x28 frame (the layout-3 trailing-bytes vectors).
    const bool env = !f.empty() && f[0] == 0x42;
    int fam = 0, n = 0; unsigned id = 0;
    const int ri = env ? 0 : boom_tiny_info(f.data(), static_cast<int>(f.size()), &fam, &id, &n);
    if (env) { fam = 0x28; n = static_cast<int>(want.size()); }
    if (ri == 0 && fam == 0x27 && id != 0) {
      const std::string p = jdir + "/id" + std::to_string(id) + ".bin";
      if (!boom::ppt_loader::read_file(p, dict) && std::strcmp(did, "-") != 0) {
        std::printf("FAIL %s: 0x27 dictionary %u missing (%s)\n", name, id, p.c_str()); fails++; continue;
      }
    }
    if (rcWant == 0 && (ri != 0 || static_cast<size_t>(n) != want.size())) {
      std::printf("FAIL %s: boom_tiny_info rc=%d n=%d (want 0, %zu)\n", name, ri, n, want.size()); fails++; continue;
    }
    // capacity probe: one byte short must be -1 with the needed size, and write nothing
    if (rcWant == 0 && !want.empty()) {
      std::vector<char> small(want.size() - 1, 0x5A); int need = 0;
      const int rc = env ? boom_primed_text_decode(f.data(), static_cast<int>(f.size()), small.data(), static_cast<int>(small.size()), &need)
                         : boom_tiny_decode(f.data(), static_cast<int>(f.size()), dict.empty() ? nullptr : dict.data(),
                                            static_cast<int>(dict.size()), small.data(), static_cast<int>(small.size()), &need);
      if (rc != -1 || static_cast<size_t>(need) != want.size()) { std::printf("FAIL %s: short buffer rc=%d need=%d\n", name, rc, need); fails++; }
    }
    std::vector<char> out(want.size() > 8192 ? want.size() + 16 : 8192 + 16, 0x5A); int on = -7;
    const int rc = env ? boom_primed_text_decode(f.data(), static_cast<int>(f.size()), out.data(), static_cast<int>(out.size()), &on)
                       : boom_tiny_decode(f.data(), static_cast<int>(f.size()), dict.empty() ? nullptr : dict.data(),
                                          static_cast<int>(dict.size()), out.data(), static_cast<int>(out.size()), &on);
    if (rc != rcWant) {
      char why[512] = {0};
      if (boom_ffi_version() >= 13900) boom_primed_text_last_refusal(why, sizeof why);  // the named reason of a -3
      std::printf("FAIL %s: rc=%d want %d (%s)\n", name, rc, rcWant, why[0] ? why : "no named refusal");
      fails++; continue;
    }
    if (rcWant == 0) {
      pos++;
      if (static_cast<size_t>(on) != want.size() || std::memcmp(out.data(), want.data(), want.size()) != 0) {
        std::printf("FAIL %s: decoded %d B, not byte-exact against %s\n", name, on, ex); fails++;
      }
    } else {
      neg++;
      if (on != 0) { std::printf("FAIL %s: refused %d but *out_len=%d\n", name, rc, on); fails++; }
      if (out[0] != 0x5A) { std::printf("FAIL %s: refused but wrote output\n", name); fails++; }
    }
  }
  std::fclose(L);
  if (pos < 13 || neg < 32) { std::printf("FAIL only %d positive / %d hostile vectors ran\n", pos, neg); fails++; }
  std::printf("%s: %d positive byte-exact, %d hostile refused with their code, %d failure(s)\n",
              fails ? "FAIL" : "PASS", pos, neg, fails);
  return fails ? 1 : 0;
}
