// test_primed_cm_journal.cpp — regression test for the primed-CM workspace undo journal (flag 0x28).
//
// WHY THIS EXISTS. The 2026-11-16 web-top5000 bench (docs/plans/CORPUS-AUDIT-2026-11-16.md part 3,
// finding 3) found 14 of 3,385 real inputs whose 0x28 batch (CM) frames failed their own decoder.
// Root cause: primed CM streams run on ONE per-thread copy of the snapshot that an undo journal rolls
// back after every stream, and journalBegin() did not journal the APM1 row that the stream's FIRST
// update() writes (a1i_ was chosen by the predict() that ran before the journal was on). One APM
// cell pair leaked per primed stream, so every later stream on the thread coded against a model
// that a fresh decoder does not have. 10 of the 14 were good frames that the bench decoded on the
// polluted workspace; 4 (split HTML frames with several primed-CM streams) were emitted corrupt.
//
// What it pins:
//   1. two primed encodes of the same input in one process are byte-identical, and equal to an
//      encode on a FRESH copy of the snapshot (the JS semantics: src/primed-ppmd-text-cm.ts clones);
//   2. a frame from the full tournament (encodeBest, CM competing) decodes IN-PROCESS after the
//      encodes, and also through the self-check's fresh-snapshot decode (roundTrips);
//   3. the self-check can fail: roundTrips() rejects a frame with one payload byte flipped.
// Mutation-checked: with the journal fix removed, cases 1 and 2 fail on this fixture.
//
// Fixture: the smallest real reproducer, a third-party file kept in the PRIVATE fixture dir
// (test/fixtures/web-top5000-private/PROVENANCE.md). Dictionary: registry id 6 (web-2m, CM,
// hashBits 19, js), build output of `node scripts/build-web-ppmd-dicts.mjs`. A missing input is a
// FAILURE, never a skip. NOT wired into CI: CI does not build the web dictionaries.
//
// Build + run from plugins/native:
//   for c in ppmd7/Ppmd7.c ppmd7/Ppmd7Enc.c ppmd7/Ppmd7Dec.c ppmd7/boom_ppmd7.c \
//            ppmd7-dict/boom_ppmd7_dict.c ppmd7-dict/boom_ppmd7_snapshot.c; do
//     cc -O2 -Ippmd7 -Ippmd7-dict -c $c -o /tmp/$(basename $c .c).o; done
//   c++ -std=c++17 -O2 -I. -Ippmd7 -Ippmd7-dict test_primed_cm_journal.cpp /tmp/Ppmd7*.o \
//       /tmp/boom_ppmd7*.o -o /tmp/test_primed_cm_journal && /tmp/test_primed_cm_journal
#include "primed_ppmd_text.hpp"

#include <cstdio>
#include <cstdlib>
#include <string>
#include <vector>

using namespace boom::ppt;

static int failures = 0;
#define CHECK(cond, msg)                                         \
  do {                                                           \
    if (cond) std::printf("  [PASS] %s\n", msg);                 \
    else { std::printf("  [FAIL] %s\n", msg); ++failures; }      \
  } while (0)

static std::vector<uint8_t> readFile(const std::string& p) {
  FILE* f = std::fopen(p.c_str(), "rb");
  if (!f) { std::printf("  [FAIL] cannot open %s\n", p.c_str()); std::exit(1); }
  std::vector<uint8_t> b;
  std::fseek(f, 0, SEEK_END); const long s = std::ftell(f); std::fseek(f, 0, SEEK_SET);
  b.resize(static_cast<size_t>(s));
  if (s && std::fread(b.data(), 1, b.size(), f) != b.size()) { std::printf("  [FAIL] short read %s\n", p.c_str()); std::exit(1); }
  std::fclose(f);
  return b;
}

int main(int argc, char** argv) {
  const std::string dictPath = argc > 1 ? argv[1] : "build/web-ppmd-dicts/web-2m.bin";
  const std::string inPath = argc > 2 ? argv[2] : "../../test/fixtures/web-top5000-private/js__ext__3208_hinet.net_3.js";
  const auto dict = readFile(dictPath);
  const auto in = readFile(inPath);
  std::printf("primed-CM journal regression (dict %zu B, input %zu B)\n", dict.size(), in.size());
  if (in.size() != 5807) { std::printf("  [FAIL] %s is not the 5,807 B audit file\n", inPath.c_str()); return 1; }

  // 1. cm level: the workspace must roll back EXACTLY.
  cm::Model snap(19, dict.size(), cm::PRIMED_MATCH_BITS);
  snap.prime(dict.data(), dict.size());
  std::vector<uint8_t> a, b, fresh;
  cm::encodePrimed(snap, in.data(), in.size(), a);
  cm::encodePrimed(snap, in.data(), in.size(), b);
  { cm::Model copy(snap); cm::encodeWith(copy, in.data(), in.size(), fresh); }
  CHECK(a == b, "two primed encodes in one process are byte-identical");
  CHECK(a == fresh, "a primed encode equals an encode on a fresh snapshot copy (JS semantics)");
  std::vector<uint8_t> back(in.size());
  cm::decodePrimed(snap, a.data(), a.size(), back.data(), back.size());
  CHECK(back == in, "primed decode after two encodes round-trips");

  // 2. frame level: registry entry 6 exactly as src/primed-ppmd-text-dict-registry.json has it.
  if (Registry::get().addCm(6, dict.data(), dict.size(), 19, TYPE_JS) != OK) { std::printf("  [FAIL] addCm\n"); return 1; }
  ColdOrders batch; batch.cm = 1;
  std::vector<uint8_t> frame;
  const bool ok = encodeBest(in.data(), in.size(), TYPE_JS, batch, {48, 64, 128, 256, 512, 1024}, frame);
  CHECK(ok, "encodeBest (batch, CM competing) builds a frame");
  std::vector<uint32_t> ids;
  dictIds(frame.data(), frame.size(), ids);
  CHECK(ids.size() == 1 && ids[0] == 6, "the frame selects primed-CM dictionary 6 (the audit's failing choice)");
  std::vector<uint8_t> out;
  CHECK(decode(frame.data(), frame.size(), out) == OK && out == in, "the frame decodes in-process, after the tournament's encodes");
  CHECK(roundTrips(frame, in.data(), in.size()), "the frame decodes on a fresh snapshot (the self-check's decoder)");

  // 3. the self-check is able to fail.
  std::vector<uint8_t> bad = frame;
  bad[bad.size() / 2] ^= 0x01;
  CHECK(!roundTrips(bad, in.data(), in.size()), "the self-check rejects a frame with one payload byte flipped");

  std::printf("%s\n", failures ? "FAILED" : "all passed");
  return failures ? 1 : 0;
}
