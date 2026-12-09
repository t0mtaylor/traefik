// Regression test for the flag-0x28 FRAMED-SIZE candidate ranking (2026-11-17; the same twin test
// lives in Rust plugins/rust/src/ppmd/ppt_enc.rs and JS).
//
// A synthetic registry id 16 is an exact TWIN of id 1 (same blob, order, memory, type mask) and is
// registered FIRST, so it is listed first in codersFor order and its stream is byte-identical to
// id 1's. Ranked by stream length (the old rule) the first of two equal candidates wins, so the
// frame carries dictId 16, which cannot use the compact layout (selector nibble 1..15), and is
// LARGER than the id-1 frame. Ranked by framed size, id 1 scores 1 + plen against id 16's
// 1 + varint(16) + varint(plen) + plen and must win.
//
// Asserts, on REAL CSS files with the REAL css-2m dictionary:
//   1. no frame is layout 1 with dictId 16 (the twin never wins);
//   2. at least one frame is the compact id-1 form (the primed coder really competes, so 1 is not
//      passing vacuously).
// The Makefile target also builds it with -DBOOM_PPT_STREAM_RANK_MUTATION (stream ranking
// restored) and requires THAT build to fail.
//
//   make test-ppt-framed-rank
#include "primed_ppmd_text.hpp"

#include <cstdio>
#include <string>
#include <vector>

static bool readFile(const std::string& p, std::vector<uint8_t>& out) {
  FILE* f = std::fopen(p.c_str(), "rb");
  if (!f) return false;
  out.clear();
  uint8_t buf[65536];
  size_t n;
  while ((n = std::fread(buf, 1, sizeof buf, f)) > 0) out.insert(out.end(), buf, buf + n);
  std::fclose(f);
  return true;
}

int main(int argc, char** argv) {
  using namespace boom::ppt;
  if (argc < 3) { std::fprintf(stderr, "usage: %s <dict-dir> <css-file>...\n", argv[0]); return 2; }
  std::vector<uint8_t> blob;
  if (!readFile(std::string(argv[1]) + "/css-2m.bin", blob)) { std::fprintf(stderr, "missing css-2m.bin\n"); return 2; }
  // id 16 first (listed first), then its twin id 1 (registry entry 1: css-2m, order 32, 256 MiB, css).
  if (Registry::get().add(16, blob.data(), blob.size(), 32, 256, TYPE_CSS) != 0 ||
      Registry::get().add(1, blob.data(), blob.size(), 32, 256, TYPE_CSS) != 0) { std::fprintf(stderr, "register failed\n"); return 2; }
  int bad = 0, compactId1 = 0;
  for (int a = 2; a < argc; a++) {
    std::vector<uint8_t> in, frame;
    if (!readFile(argv[a], in) || in.empty()) { std::fprintf(stderr, "cannot read %s\n", argv[a]); return 2; }
    ColdOrders o;  // defaults: compact on, PPMd coders only
    if (!encodeWith(in.data(), in.size(), 0, 512, TYPE_CSS, o, frame)) { std::fprintf(stderr, "encode failed %s\n", argv[a]); return 2; }
    const size_t rec = 7 + varLen(in.size()) + 4 + (frame[6] == LAYOUT_COMPACT ? 0 : 1);  // compact has no transforms byte
    const char* what;
    if (frame[6] == LAYOUT_COMPACT) {
      const unsigned id = frame[rec] & 0x0F;
      what = id == 1 ? "compact id 1" : "compact (other)";
      compactId1 += id == 1;
    } else {
      Reader r(frame.data() + rec + (frame[6] == LAYOUT_CODER ? 1 : 0), frame.size() - rec);
      const uint64_t id = r.var();
      what = id == 16 ? "layout 1/2 dictId 16  <-- the twin won" : "layout 1/2 (other)";
      bad += id == 16;
    }
    std::printf("%-70s %7zu B -> %6zu B  %s\n", argv[a], in.size(), frame.size(), what);
  }
  if (bad) { std::printf("FAIL: the id-16 twin won %d frame(s): candidates are ranked by stream, not frame, size\n", bad); return 1; }
  if (!compactId1) { std::printf("FAIL: no frame chose the compact id-1 coder (test would pass vacuously)\n"); return 1; }
  std::printf("PASS: id-16 twin never wins (%d compact id-1 frames)\n", compactId1);
  return 0;
}
