// test_ppt_snapshot_race.cpp — flag (0x02, 0x28) snapshot PUBLICATION under concurrency. Run it under
// ThreadSanitizer (make test-ppt-snapshot-race builds it with -fsanitize=thread, clean objects).
//
//   test_ppt_snapshot_race <real-world-content dir>
//
// Registry::snapOf / cmSnapOf / hxSnapOf build a snapshot inside std::call_once; prefaultSnapshots()
// must not build anything, so it reads the PUBLISHED pointer (DictEntry::snapPub / cmPub / hxPub,
// release after the build, acquire on read). Until 2026-11-21 it read the owning fields directly,
// a data race with a concurrent build (CM v1 and PPMd before CM-HX existed, CM-HX after).
//
// Shape: entries X (CM, type XML only) and P (PPMd, type XML only) start UNBUILT. PRIMERS threads build
// X as CM v1 and as CM-HX and build P; READERS threads loop prefaultSnapshots(TYPE_XML) and decode two
// real frames that name X (coder 2 and coder 4) and check them byte-exact. The frames are encoded
// first against entry Y (same blob and hashBits as X, type CSS, so encoding never builds X) and then
// re-pointed at X by the compact selector's dictId nibble; the CRC covers the original bytes only.
// Real files only: blob = css_772_uber_com.css, input = css_265_techcrunch_com.css.
#include "primed_ppmd_text.hpp"
#include <cstdio>
#include <string>
#include <thread>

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

int main(int argc, char** argv) {
  if (argc < 2) { std::fprintf(stderr, "usage: test_ppt_snapshot_race <real-world-content dir>\n"); return 2; }
  std::vector<uint8_t> blob, in;
  if (!rf(std::string(argv[1]) + "/css_772_uber_com.css", blob) || !rf(std::string(argv[1]) + "/css_265_techcrunch_com.css", in)) {
    std::printf("FAIL real files missing in %s\n", argv[1]); return 1;
  }
  const uint32_t Y = 2, X = 3, P = 4;
  const unsigned HB = 12;
  Registry& R = Registry::get();
  if (R.addCm(Y, blob.data(), blob.size(), HB, TYPE_CSS) != OK || R.addCm(X, blob.data(), blob.size(), HB, TYPE_XML) != OK ||
      R.add(P, blob.data(), blob.size(), 8, 16, TYPE_XML) != OK) { std::printf("FAIL registration\n"); return 1; }
  // Two primed frames against Y, re-pointed at X.
  std::vector<uint8_t> frames[2];
  const uint8_t kinds[2] = {CODER_CM_PRIMED, CODER_HX_PRIMED};
  for (int k = 0; k < 2; k++) {
    ColdOrders co; co.cm = 2; co.hx = true;
    const uint32_t pin = coderKey(Coder{Y, 0, 0, kinds[k]});
    if (!encodeWith(in.data(), in.size(), 0, 512, TYPE_CSS, co, frames[k], &pin) || frames[k][6] != LAYOUT_COMPACT) {
      std::printf("FAIL encode coder %u\n", kinds[k]); return 1;
    }
    uint8_t& sel = frames[k][7 + varLen(in.size()) + 4];
    if ((sel >> 4) != kinds[k] || (sel & 15) != Y) { std::printf("FAIL coder %u not chosen (sel 0x%02x)\n", kinds[k], sel); return 1; }
    sel = static_cast<uint8_t>((kinds[k] << 4) | X);
  }
  DictEntry* ex = R.find(X);
  DictEntry* ep = R.find(P);
  if (ex->cmPub.load() || ex->hxPub.load() || ep->snapPub.load()) { std::printf("FAIL X / P built before the race\n"); return 1; }

  constexpr int PRIMERS = 3, READERS = 3, ROUNDS = 6;
  std::atomic<int> primersLeft{PRIMERS}, bad{0};
  std::atomic<size_t> pages{0};
  std::vector<std::thread> t;
  for (int i = 0; i < PRIMERS; i++)
    t.emplace_back([&, i] {
      // different orders so the three builds start from different threads
      for (int k = 0; k < 3; k++) {
        const int w = (i + k) % 3;
        if (w == 0 && !Registry::cmSnapOf(ex)) bad++;
        if (w == 1 && !Registry::hxSnapOf(ex)) bad++;
        if (w == 2 && !Registry::snapOf(ep)) bad++;
      }
      primersLeft--;
    });
  for (int i = 0; i < READERS; i++)
    t.emplace_back([&, i] {
      int r = 0;
      while (primersLeft.load() > 0 || r < ROUNDS) {
        pages += prefaultSnapshots(TYPE_XML);
        if (r < ROUNDS) {
          std::vector<uint8_t> o;
          const auto& f = frames[(i + r) & 1];
          if (decode(f.data(), f.size(), o) != OK || o != in) bad++;
        }
        r++;
        std::this_thread::yield();
      }
      releaseThread();
    });
  for (auto& th : t) th.join();
  const size_t after = prefaultSnapshots(TYPE_XML);
  const bool built = ex->cmPub.load() && ex->hxPub.load() && ep->snapPub.load();
  std::printf("%s decodes byte-exact under concurrent builds (%d bad)\n", bad.load() ? "FAIL" : "ok  ", bad.load());
  std::printf("%s all three snapshots published after the builds; prefault then touches %zu pages (%zu during the race)\n",
              built && after > 0 ? "ok  " : "FAIL", after, pages.load());
  const bool pass = !bad.load() && built && after > 0;
  std::printf("%s\n", pass ? "PASS" : "FAIL");
  return pass ? 0 : 1;
}
