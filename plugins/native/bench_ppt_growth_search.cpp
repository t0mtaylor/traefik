// bench_ppt_growth_search.cpp — ADVERSARIAL SEARCH (measurement, not a test) for the PPMd arena growth per
// coded byte, against the bound the 0x28 primed-model cap charges (12 x order per byte; enforced per symbol
// at runtime regardless, see ppmd7_snap_*_ex). Lead request 2026-11-21.
//
//   bench_ppt_growth_search <ppt_vectors.txt>
//
// For every primed PPMd registry entry (ids 1-4 and the feed entries) and every candidate stream (<= 256 KiB):
//   xorshift   200,000 pseudo-random bytes over the full alphabet (the committed baseline vector)
//   debruijn2/4/16   de Bruijn sequences B(k, n) over 2 / 4 / 16 symbols, the largest n with k^n <= 256 KiB
//   zimin      nested repeats s(i+1) = s(i) + c(i) + s(i) with a fresh byte c(i) each level (x, xyx, xyxzxyx, ...)
//   dictfork   the priming dictionary's own order-length windows, each followed by a byte that did not follow it
//              (deep known contexts forced to diverge: up to `order` new contexts per fork)
//   dictflip   64-byte dictionary windows with one byte perturbed at offset 32
// it encodes the stream from the restored snapshot (no cap, no hook) and records the arena high-water.
// Output, one TSV line per (entry, candidate):
//   growth  id  order  memMiB  cand  len  restored  highwater  B_per_byte  bound(12*order)  ratio  FLAG
// FLAG = FINDING when B_per_byte >= bound / 2 (within 2x of the bound). The candidate with the largest ratio on
// ids 1-4 is written (layout 1, unsplit, that entry) to build/ppt_hostile_growth_worst.boom.
#include "primed_ppmd_text.hpp"
#include <cstdio>
#include <string>

using namespace boom::ppt;
static bool rf(const std::string& p, std::vector<uint8_t>& b) {
  FILE* f = std::fopen(p.c_str(), "rb");
  if (!f) return false;
  std::fseek(f, 0, SEEK_END); const long s = std::ftell(f); std::fseek(f, 0, SEEK_SET);
  b.resize(static_cast<size_t>(s));
  const bool ok = !s || std::fread(b.data(), 1, b.size(), f) == b.size();
  std::fclose(f);
  return ok;
}
static const size_t MAXL = 256 * 1024;
static std::vector<uint8_t> xorshift(size_t L) {
  std::vector<uint8_t> d(L); uint64_t x = 0x9E3779B97F4A7C15ull;
  for (size_t k = 0; k < L; k++) { x ^= x << 13; x ^= x >> 7; x ^= x << 17; d[k] = static_cast<uint8_t>(x >> 32); }
  return d;
}
// de Bruijn B(k, n) (FKM algorithm), symbols mapped to printable bytes
static void db(int t, int p, int k, int n, std::vector<int>& a, std::vector<uint8_t>& out) {
  if (t > n) { if (n % p == 0) for (int j = 1; j <= p; j++) out.push_back(static_cast<uint8_t>("0123456789abcdef"[a[j]])); return; }
  a[t] = a[t - p]; db(t + 1, p, k, n, a, out);
  for (int j = a[t - p] + 1; j < k; j++) { a[t] = j; db(t + 1, t, k, n, a, out); }
}
static std::vector<uint8_t> debruijn(int k) {
  int n = 1; size_t len = k;
  while (len * k <= MAXL) { len *= k; n++; }
  std::vector<int> a(n + 1, 0); std::vector<uint8_t> out;
  db(1, 1, k, n, a, out);
  return out;
}
static std::vector<uint8_t> zimin() {
  std::vector<uint8_t> s; uint8_t c = 'A';
  while (s.size() * 2 + 1 <= MAXL && c <= 'z') { std::vector<uint8_t> t = s; t.push_back(c++); t.insert(t.end(), s.begin(), s.end()); s.swap(t); }
  return s;
}
static std::vector<uint8_t> dictfork(const std::vector<uint8_t>& dict, unsigned order) {
  std::vector<uint8_t> out; uint64_t x = 0x243F6A8885A308D3ull;
  if (dict.size() < order + 2) return out;
  while (out.size() + order + 1 <= MAXL) {
    x ^= x << 13; x ^= x >> 7; x ^= x << 17;
    const size_t off = static_cast<size_t>(x % (dict.size() - order - 1));
    out.insert(out.end(), dict.begin() + off, dict.begin() + off + order);
    out.push_back(static_cast<uint8_t>(dict[off + order] ^ 0x55));  // a byte that did not follow this window
  }
  return out;
}
static std::vector<uint8_t> dictflip(const std::vector<uint8_t>& dict) {
  std::vector<uint8_t> out; uint64_t x = 0x13198A2E03707344ull;
  if (dict.size() < 65) return out;
  while (out.size() + 64 <= MAXL) {
    x ^= x << 13; x ^= x >> 7; x ^= x << 17;
    const size_t off = static_cast<size_t>(x % (dict.size() - 64));
    std::vector<uint8_t> w(dict.begin() + off, dict.begin() + off + 64);
    w[32] = static_cast<uint8_t>(w[32] ^ 0x5A);
    out.insert(out.end(), w.begin(), w.end());
  }
  return out;
}

int main(int argc, char** argv) {
  if (argc < 2) { std::fprintf(stderr, "usage: bench_ppt_growth_search <ppt_vectors.txt>\n"); return 2; }
  Registry& R = Registry::get();
  R.setMemoryCap(static_cast<size_t>(1) << 40);
  FILE* L = std::fopen(argv[1], "r");
  if (!L) { std::perror(argv[1]); return 2; }
  char line[4096], path[1024];
  std::vector<uint32_t> ids;
  while (std::fgets(line, sizeof line, L)) {
    unsigned id, a, b, mask; std::vector<uint8_t> d;
    if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5 && rf(path, d) && R.add(id, d.data(), d.size(), a, b, mask) == OK) ids.push_back(id);
  }
  std::fclose(L);
  std::printf("growth\tid\torder\tmemMiB\tcand\tlen\trestored\thighwater\tB_per_byte\tbound\tratio\tflag\n");
  double worstRatio = -1; std::vector<uint8_t> worstData; uint32_t worstId = 0; std::string worstName;
  int findings = 0;
  for (uint32_t id : ids) {
    DictEntry* e = R.find(id);
    const boom_ppmd7_snap* s = Registry::snapOf(e);
    if (!s) { std::printf("FAIL snapshot id %u\n", id); return 1; }
    const size_t used0 = ppmd7_snap_used_bytes(s);
    const double bound = 12.0 * e->order;
    std::vector<std::pair<std::string, std::vector<uint8_t>>> cands = {
      {"xorshift", xorshift(200000)}, {"debruijn2", debruijn(2)}, {"debruijn4", debruijn(4)}, {"debruijn16", debruijn(16)},
      {"zimin", zimin()}, {"dictfork", dictfork(e->bytes, e->order)}, {"dictflip", dictflip(e->bytes)}};
    for (auto& c : cands) {
      if (c.second.empty()) continue;
      boom_ppmd7_ws ws{nullptr, 0};
      unsigned char* o = nullptr; size_t on = 0, hw = 0;
      const int rc = ppmd7_snap_encode_ex(s, &ws, c.second.data(), c.second.size(), &o, &on, 0, nullptr, nullptr, 0, &hw);
      if (o) ppmd7_free(o);
      ppmd7_ws_free(&ws);
      if (rc != 0) { std::printf("FAIL encode id %u %s rc %d\n", id, c.first.c_str(), rc); return 1; }
      const double bpb = hw > used0 ? static_cast<double>(hw - used0) / c.second.size() : 0.0, ratio = bpb / bound;
      const bool finding = bpb >= bound / 2;
      findings += finding;
      std::printf("growth\t%u\t%u\t%u\t%s\t%zu\t%zu\t%zu\t%.2f\t%.0f\t%.4f\t%s\n", id, e->order, e->memMiB, c.first.c_str(), c.second.size(),
                  used0, hw, bpb, bound, ratio, finding ? "FINDING" : "-");
      std::fflush(stdout);
      if (id <= 4 && ratio > worstRatio) { worstRatio = ratio; worstData = c.second; worstId = id; worstName = c.first; }
    }
  }
  // the worst stream on ids 1-4 as a layout-1 frame on that entry (so it decodes through the real codec)
  if (!worstData.empty()) {
    DictEntry* e = R.find(worstId);
    boom_ppmd7_ws ws{nullptr, 0};
    unsigned char* o = nullptr; size_t on = 0;
    if (ppmd7_snap_encode(Registry::snapOf(e), &ws, worstData.data(), worstData.size(), &o, &on, 0) == 0) {
      std::vector<uint8_t> fr;
      header(fr, 0, worstData.data(), worstData.size());
      putVar(fr, worstId); putVar(fr, on); fr.insert(fr.end(), o, o + on);
      if (FILE* w = std::fopen("build/ppt_hostile_growth_worst.boom", "wb")) { std::fwrite(fr.data(), 1, fr.size(), w); std::fclose(w); }
      std::printf("worst\tid=%u\tcand=%s\tratio=%.4f\tframe=%zu\tcrc32=%08x\n", worstId, worstName.c_str(), worstRatio, fr.size(), crc32(fr.data(), fr.size()));
      std::vector<uint8_t> back;
      std::printf("worst frame decodes: rc %d, %s\n", decode(fr.data(), fr.size(), back), back == worstData ? "byte-exact" : "MISMATCH");
    }
    if (o) ppmd7_free(o);
    ppmd7_ws_free(&ws);
  }
  std::printf("findings (>= half the bound): %d\n", findings);
  return 0;
}
