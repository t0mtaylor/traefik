// test_ppmd_dict_cache.cpp - the 0x27/0x29 primed-model snapshot cache (ppmd_dict_snapshot_cache.hpp,
// ffi 12700), through the PUBLIC FFI only. REAL inputs and the REAL registry dictionaries.
//
//   test_ppmd_dict_cache <dict1.bin> <dict2.bin> ... -- <file.json>...
//
// 1. byte-exact: every (file, dictionary) frame, 0x27 and 0x29, decodes to the input; the second
//    decode of the same dictionary is a cache HIT; misses == distinct dictionaries.
// 2. concurrency: after clear(), 8 threads decode frames of ONE dictionary at the same moment;
//    every output is exact and the cache built exactly ONE snapshot (misses == 1).
// 3. exact-copy verify: two DIFFERENT dictionaries of the SAME length, alternated. Built with
//    -DBOOM_PPMD_CACHE_TEST_CONST_HASH every key collides, so only the full-bytes compare keeps
//    them apart. Built additionally with -DBOOM_PPMD_CACHE_TEST_SKIP_VERIFY (the MUTANT) this test
//    must FAIL: the 0x29 frame is refused by its CRC (-1) and the 0x27 output is wrong.
// 4. cap: set_cap_mib(1) evicts down to the newest entry, and decoding still works.
// 5. timing + RSS (informational): cold (snapshot built) vs warm decode of the first file, and peak RSS.
#include "boom_lz_ffi.h"
#include <atomic>
#include <chrono>
#include <cstdio>
#include <cstring>
#include <string>
#include <sys/resource.h>
#include <thread>
#include <vector>

static std::vector<unsigned char> rd(const char* p) {
  std::vector<unsigned char> b; FILE* f = std::fopen(p, "rb"); if (!f) { std::perror(p); std::exit(2); }
  std::fseek(f, 0, SEEK_END); long n = std::ftell(f); std::fseek(f, 0, SEEK_SET); b.resize(static_cast<size_t>(n));
  if (n && std::fread(b.data(), 1, b.size(), f) != b.size()) std::exit(2); std::fclose(f); return b;
}
static int fails = 0;
#define CHECK(c, ...) do { if (!(c)) { ++fails; std::printf("FAIL %s:%d ", __FILE__, __LINE__); std::printf(__VA_ARGS__); std::printf("\n"); } } while (0)
struct Frame { std::vector<unsigned char> f; int flag; };
static Frame enc(const std::vector<unsigned char>& in, unsigned id, const std::vector<unsigned char>& d, int flag) {
  std::vector<unsigned char> out(boom_json_struct_ppmd_max_size(static_cast<int>(in.size())) + 64); int n = 0;
  int r = flag == 0x27 ? boom_json_ppmd_dict_encode(in.data(), (int)in.size(), id, d.data(), (int)d.size(), out.data(), (int)out.size(), &n)
                       : boom_json_struct_ppmd_encode(in.data(), (int)in.size(), 0x01, id, d.data(), (int)d.size(), 0, out.data(), (int)out.size(), &n);
  if (r != 0) return {{}, flag};
  out.resize(static_cast<size_t>(n)); return {out, flag};
}
static int dec(const Frame& fr, const std::vector<unsigned char>& d, std::vector<char>& out) {
  int n = 0;
  int r = fr.flag == 0x27 ? boom_json_ppmd_dict_decode(fr.f.data(), (int)fr.f.size(), d.data(), (int)d.size(), out.data(), (int)out.size(), &n)
                          : boom_json_struct_ppmd_decode(fr.f.data(), (int)fr.f.size(), d.data(), (int)d.size(), out.data(), (int)out.size(), &n);
  if (r == 0) out.resize(static_cast<size_t>(n));
  return r;
}
static bool same(const std::vector<char>& a, const std::vector<unsigned char>& b) { return a.size() == b.size() && !std::memcmp(a.data(), b.data(), b.size()); }
static unsigned long long misses() { unsigned long long m = 0; boom_ppmd_dict_cache_stats(nullptr, &m, nullptr, nullptr, nullptr); return m; }
static unsigned long long hits() { unsigned long long h = 0; boom_ppmd_dict_cache_stats(&h, nullptr, nullptr, nullptr, nullptr); return h; }
static double ms(std::chrono::steady_clock::time_point a) { return std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - a).count(); }

int main(int argc, char** argv) {
  std::vector<std::vector<unsigned char>> dicts, files; int i = 1;
  for (; i < argc && std::strcmp(argv[i], "--"); ++i) dicts.push_back(rd(argv[i]));
  for (++i; i < argc; ++i) files.push_back(rd(argv[i]));
  if (dicts.size() < 2 || files.empty()) { std::fprintf(stderr, "usage: %s dict... -- file...\n", argv[0]); return 2; }
  std::printf("ffi %d, %zu dictionaries, %zu files\n", boom_ffi_version(), dicts.size(), files.size());
  CHECK(boom_ffi_version() >= 12700, "ffi %d < 12700", boom_ffi_version());

  // 1. byte-exact + hit accounting
  boom_ppmd_dict_cache_clear();
  const unsigned long long m0 = misses();
  size_t frames = 0;
  for (size_t f = 0; f < files.size(); ++f) for (size_t k = 0; k < dicts.size(); ++k) for (int flag : {0x27, 0x29}) {
    Frame fr = enc(files[f], static_cast<unsigned>(k + 1), dicts[k], flag);
    if (fr.f.empty()) continue;
    for (int rep = 0; rep < 2; ++rep) {
      std::vector<char> out(files[f].size()); const int r = dec(fr, dicts[k], out);
      CHECK(r == 0 && same(out, files[f]), "file %zu dict %zu flag 0x%x rep %d rc %d", f, k + 1, flag, rep, r);
    }
    ++frames;
  }
  CHECK(misses() - m0 == dicts.size(), "misses %llu != %zu dictionaries", misses() - m0, dicts.size());
  std::printf("1. %zu frames x 2 decodes byte-exact; misses %llu, hits %llu\n", frames, misses() - m0, hits());

  // 2. concurrency: 8 threads, one dictionary, same instant
  boom_ppmd_dict_cache_clear();
  const unsigned long long m1 = misses();
  Frame cf = enc(files[0], 1, dicts[0], 0x29);
  std::atomic<int> go{0}, bad{0}; std::vector<std::thread> th;
  for (int t = 0; t < 8; ++t) th.emplace_back([&] { while (!go.load()) {} for (int rep = 0; rep < 4; ++rep) {
    std::vector<char> out(files[0].size()); if (dec(cf, dicts[0], out) != 0 || !same(out, files[0])) bad++; } });
  go = 1; for (auto& t : th) t.join();
  CHECK(bad == 0, "%d concurrent decodes wrong", bad.load());
  CHECK(misses() - m1 == 1, "concurrent first use built %llu snapshots, want 1", misses() - m1);
  std::printf("2. 8 threads x 4 decodes, one dictionary: wrong %d, snapshots built %llu\n", bad.load(), misses() - m1);

  // 3. two different dictionaries of the same length, alternated
  size_t L = dicts[0].size(); for (auto& d : dicts) L = std::min(L, d.size());
  std::vector<unsigned char> a(dicts[0].begin(), dicts[0].begin() + L), b(dicts[1].begin(), dicts[1].begin() + L);
  CHECK(a != b, "the two truncated dictionaries are identical");
  boom_ppmd_dict_cache_clear();
  int wrong = 0;
  for (int flag : {0x29, 0x27}) {
    Frame fa = enc(files[0], 1, a, flag), fb = enc(files[0], 2, b, flag);
    for (int rep = 0; rep < 3; ++rep) for (int which = 0; which < 2; ++which) {
      std::vector<char> out(files[0].size()); const int r = dec(which ? fb : fa, which ? b : a, out);
      if (r != 0 || !same(out, files[0])) { ++wrong; std::printf("   flag 0x%x dict %c rc %d%s\n", flag, which ? 'b' : 'a', r, r == 0 ? " (WRONG BYTES)" : ""); }
    }
  }
  CHECK(wrong == 0, "same-length different dictionaries: %d decodes wrong (the exact-copy verify is not load-bearing?)", wrong);
  std::printf("3. same-length different dictionaries alternated: wrong %d\n", wrong);

  // 4. cap
  boom_ppmd_dict_cache_clear();
  for (size_t k = 0; k < dicts.size(); ++k) { Frame fr = enc(files[0], (unsigned)k + 1, dicts[k], 0x27); std::vector<char> o(files[0].size()); dec(fr, dicts[k], o); }
  unsigned long long e0 = 0, n0 = 0; boom_ppmd_dict_cache_stats(nullptr, nullptr, &e0, nullptr, &n0);
  CHECK(boom_ppmd_dict_cache_set_cap_mib(1) == 0, "set_cap_mib(1)");
  unsigned long long e1 = 0, n1 = 0, by = 0; boom_ppmd_dict_cache_stats(nullptr, nullptr, &e1, &by, &n1);
  CHECK(n1 >= 1 && n1 < n0 + (n0 == 1), "cap 1 MiB kept %llu of %llu entries", n1, n0);
  { Frame fr = enc(files[0], 1, dicts[0], 0x29); std::vector<char> o(files[0].size()); CHECK(dec(fr, dicts[0], o) == 0 && same(o, files[0]), "decode after eviction"); }
  CHECK(boom_ppmd_dict_cache_set_cap_mib(0) == -1, "set_cap_mib(0) must be refused");
  std::printf("4. cap 1 MiB: entries %llu -> %llu, evictions +%llu\n", n0, n1, e1 - e0);
  boom_ppmd_dict_cache_set_cap_mib(512);

  // 5. timing (informational): first file, dictionary 1, 0x27
  // (the ENCODER self-checks its frame through the cached decoder, so clear AFTER encoding)
  Frame tf = enc(files[0], 1, dicts[0], 0x27);
  boom_ppmd_dict_cache_clear();
  const unsigned long long mc = misses();
  std::vector<char> o(files[0].size()); auto t0 = std::chrono::steady_clock::now(); dec(tf, dicts[0], o); const double cold = ms(t0);
  CHECK(misses() - mc == 1, "timing: the cold decode was not a miss");
  double warm = 1e9; for (int rep = 0; rep < 9; ++rep) { std::vector<char> o2(files[0].size()); auto t1 = std::chrono::steady_clock::now(); dec(tf, dicts[0], o2); warm = std::min(warm, ms(t1)); }
  for (size_t k = 0; k < dicts.size(); ++k) { Frame fr = enc(files[0], (unsigned)k + 1, dicts[k], 0x27); std::vector<char> o3(files[0].size()); dec(fr, dicts[k], o3); }
  unsigned long long bytes = 0; boom_ppmd_dict_cache_stats(nullptr, nullptr, nullptr, &bytes, nullptr);
  struct rusage ru; getrusage(RUSAGE_SELF, &ru);
  std::printf("5. %zu B input, %zu B dict, 0x27: cold %.2f ms, warm min-of-9 %.2f ms; all %zu dicts warm = %llu B cached; peak RSS %ld %s\n",
              files[0].size(), dicts[0].size(), cold, warm, dicts.size(), bytes, (long)ru.ru_maxrss,
#ifdef __APPLE__
              "B"
#else
              "KiB"
#endif
  );
  std::printf(fails ? "FAILED (%d)\n" : "OK\n", fails);
  return fails ? 1 : 0;
}
