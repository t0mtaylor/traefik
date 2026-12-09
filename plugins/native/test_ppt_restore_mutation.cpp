// Mutation test for the flag-0x28 primed-PPMd RESTORE (ppmd7-dict/boom_ppmd7_snapshot.c).
//
// Built from source with -DBOOM_PPMD_SNAP_TEST_HOOKS (never part of libboom_lz). With
// boom_ppmd7_snap_test_skip_page = 1, every ENCODE restore comes back with ONE symbol frequency
// changed in a non-root context (SummFreq kept consistent), i.e. a restore that dropped or
// mis-copied a page; DECODE restores stay correct, as an independent decoder in another process
// would be. The test proves, on
// REAL files and the REAL registered dictionaries:
//   1. the mutation is real: the unchecked tournament emits frames that do NOT decode back;
//   2. encodeBest (decode-before-emit self-check, now applied to EVERY frame) catches each one
//      and declines, and never returns a frame that fails to decode;
//   3. with the hook off, encodeBest's frames are unchanged and round-trip.
// Run in both restore modes (copy-on-write and BOOM_PPMD_SNAPSHOT_RESTORE=memcpy).
//
// --cm: the same proof for the PRIMED-CM self-check (built with -DBOOM_PPT_CM_TEST_HOOKS). The hook
// corrupts the ENCODER's CM workspace persistently (outside the undo journal, as the 2026-11-16
// APM leak did) before every primed-CM stream, on real <= 8 KiB files in interactive mode:
//   1. unchecked, the corrupted workspace emits frames an independent decoder rejects;
//   2. encodeBest declines every one of them (the frame it returns round-trips independently);
//   3. NEGATIVE CONTROL: with the self-check pointed at the encoder's own workspace (what a
//      non-independent verifier would do), the broken frames ARE emitted - so the check catches
//      them only because its model is independent (a copy-on-write view, or a deep copy);
//   4. with the hook off, frames round-trip.
// Run in both CM modes (copy-on-write view and BOOM_CM_SNAPSHOT_RESTORE=memcpy).
//
//   make test-ppt-restore-mutation
#include "primed_ppmd_text.hpp"

#include <cstdio>
#include <cstdlib>
#include <string>
#include <vector>

extern "C" int boom_ppmd7_snap_test_skip_page;
extern "C" int boom_ppmd7_snap_test_mutations;

static int cmMain(int argc, char** argv);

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
  if (argc < 3) { std::fprintf(stderr, "usage: %s <dict-dir> [--cm] <type:file>...\n", argv[0]); return 2; }
  if (std::string(argv[2]) == "--cm") return cmMain(argc, argv);
  const std::string dir = argv[1];
  // Registry ids 1-4 (primed PPMd entries; src/primed-ppmd-text-dict-registry.json).
  struct E { uint32_t id; const char* blob; unsigned order, mem, mask; };
  const E es[] = {{1, "css-2m", 32, 256, 1}, {2, "web-2m", 16, 256, 1}, {3, "web-4m", 16, 256, 2}, {4, "web-2m", 32, 256, 6}};
  for (const E& e : es) {
    std::vector<uint8_t> b;
    if (!readFile(dir + "/" + e.blob + ".bin", b)) { std::fprintf(stderr, "missing %s\n", e.blob); return 2; }
    if (boom::ppt::Registry::get().add(e.id, b.data(), b.size(), e.order, e.mem, e.mask) != 0) return 2;
  }
  // PPMd candidates only, and PRIMED ones only (no cold orders): the test targets the snapshot
  // restore, and a cold candidate never restores a snapshot, so it would win around the defect
  // and hide it (measured: with cold orders on, the mutation broke 0 winning frames).
  boom::ppt::ColdOrders co;
  co.css.clear(); co.js.clear(); co.html.clear(); co.xml.clear();
  int files = 0, broken = 0, caught = 0, emittedBroken = 0, cleanOk = 0, shared = -1;
  for (int a = 2; a < argc; a++) {
    const std::string spec = argv[a];
    const auto c = spec.find(':');
    const std::string t = spec.substr(0, c);
    const unsigned tb = t == "css" ? 1 : t == "js" ? 2 : 4;
    std::vector<uint8_t> in;
    if (!readFile(spec.substr(c + 1), in)) { std::fprintf(stderr, "missing %s\n", spec.c_str()); return 2; }
    files++;
    if (shared < 0) {
      auto ents = boom::ppt::Registry::get().forType(tb);
      if (!ents.empty()) shared = ppmd7_snap_is_shared(boom::ppt::Registry::snapOf(ents[0]));
    }
    std::vector<uint8_t> clean, f, back;
    boom_ppmd7_snap_test_skip_page = 0;
    const bool okClean = boom::ppt::encodeBest(in.data(), in.size(), tb, co, {512}, clean);
    if (okClean && boom::ppt::decode(clean.data(), clean.size(), back) == 0 && back == in) cleanOk++;
    boom_ppmd7_snap_test_skip_page = 1;
    // 1. unchecked: does the mutated restore produce a frame that does not decode back?
    if (boom::ppt::encodeTournament(in.data(), in.size(), tb, co, {512}, f, nullptr)) {
      boom_ppmd7_snap_test_skip_page = 0;  // decode as an independent, correct decoder
      const bool rt = boom::ppt::decode(f.data(), f.size(), back) == 0 && back == in;
      boom_ppmd7_snap_test_skip_page = 1;
      if (!rt) broken++;
    }
    // 2. checked: encodeBest must decline rather than emit a broken frame
    f.clear();
    const bool ok = boom::ppt::encodeBest(in.data(), in.size(), tb, co, {512}, f);
    boom_ppmd7_snap_test_skip_page = 0;
    if (ok) {
      const bool rt = boom::ppt::decode(f.data(), f.size(), back) == 0 && back == in;
      if (!rt) emittedBroken++;
    } else {
      caught++;
    }
    std::printf("%-6s %8zu B  clean=%s  mutated: %s\n", t.c_str(), in.size(), okClean ? "ok" : "declined",
                ok ? "frame returned (verified)" : "DECLINED by the self-check");
  }
  std::printf("encode restores corrupted by the hook: %d\n", boom_ppmd7_snap_test_mutations);
  std::printf("restore mode: %s (BOOM_PPMD_SNAPSHOT_RESTORE=%s, BOOM_PPMD_COW_MAX_INPUT=%s)\n",
              shared == 1 ? "copy-on-write" : "memcpy",
              std::getenv("BOOM_PPMD_SNAPSHOT_RESTORE") ? std::getenv("BOOM_PPMD_SNAPSHOT_RESTORE") : "(unset)",
              std::getenv("BOOM_PPMD_COW_MAX_INPUT") ? std::getenv("BOOM_PPMD_COW_MAX_INPUT") : "(unset: 4096)");
  const bool pass = files > 0 && boom_ppmd7_snap_test_mutations > 0 && cleanOk == files && broken > 0 && emittedBroken == 0 && caught >= broken;
  std::printf("%s: %d files; clean round-trips %d/%d; mutation broke %d unchecked frame(s); self-check declined %d; "
              "broken frames emitted %d\n", pass ? "PASS" : "FAIL", files, cleanOk, files, broken, caught, emittedBroken);
  return pass ? 0 : 1;
}

// ---- primed-CM self-check mutation (--cm) ------------------------------------------------------
static bool independentRoundTrip(const std::vector<uint8_t>& f, const std::vector<uint8_t>& in) {
  if (f.empty()) return false;
  boom::ppt::cm::testVerifyOnWorkspace() = 0;
  return boom::ppt::roundTrips(f, in.data(), in.size());  // fresh model, never the workspace
}

static int cmMain(int argc, char** argv) {
  const std::string dir = argv[1];
  // Registry ids 5-8 (primed-CM entries; src/primed-ppmd-text-dict-registry.json), plus the PPMd
  // ids 1-4 so the CM-off re-run has its normal candidates.
  struct E { uint32_t id; const char* blob; unsigned order, mem, mask; };
  const E es[] = {{1, "css-2m", 32, 256, 1}, {2, "web-2m", 16, 256, 1}, {3, "web-4m", 16, 256, 2}, {4, "web-2m", 32, 256, 6}};
  for (const E& e : es) {
    std::vector<uint8_t> b;
    if (!readFile(dir + "/" + e.blob + ".bin", b)) { std::fprintf(stderr, "missing %s\n", e.blob); return 2; }
    if (boom::ppt::Registry::get().add(e.id, b.data(), b.size(), e.order, e.mem, e.mask) != 0) return 2;
  }
  struct C { uint32_t id; const char* blob; unsigned hb, mask; };
  const C cs[] = {{5, "rscsvg-2m", 19, 2}, {6, "web-2m", 19, 2}, {7, "css-2m", 19, 1}, {8, "htmlmix-2m", 19, 4}};
  for (const C& c : cs) {
    std::vector<uint8_t> b;
    if (!readFile(dir + "/" + c.blob + ".bin", b)) { std::fprintf(stderr, "missing %s\n", c.blob); return 2; }
    if (boom::ppt::Registry::get().addCm(c.id, b.data(), b.size(), c.hb, c.mask) != 0) return 2;
  }
  boom::ppt::ColdOrders co;  // the request path: interactive, CM on (boom_primed_text_encode_ex mode 1)
  co.cm = 1;
  co.interactive = 1;
  int files = 0, cleanOk = 0, broken = 0, caught = 0, emittedBroken = 0, controlEmitted = 0, shared = -1;
  for (int a = 3; a < argc; a++) {
    const std::string spec = argv[a];
    const auto c = spec.find(':');
    const std::string t = spec.substr(0, c);
    const unsigned tb = t == "css" ? 1 : t == "js" ? 2 : 4;
    std::vector<uint8_t> in;
    if (!readFile(spec.substr(c + 1), in)) { std::fprintf(stderr, "missing %s\n", spec.c_str()); return 2; }
    files++;
    if (shared < 0) {
      auto ents = boom::ppt::Registry::get().forType(tb, boom::ppt::CODER_CM_PRIMED);
      if (!ents.empty()) shared = boom::ppt::Registry::cmSnapOf(ents[0])->shared() ? 1 : 0;
    }
    std::vector<uint8_t> clean, f;
    boom::ppt::cm::testCorruptWorkspace() = 0;
    boom::ppt::cm::testVerifyOnWorkspace() = 0;
    const bool okClean = boom::ppt::encodeBest(in.data(), in.size(), tb, co, {512}, clean);
    if (okClean && independentRoundTrip(clean, in)) cleanOk++;
    // 1. unchecked, corrupted workspace
    boom::ppt::cm::testCorruptWorkspace() = 1;
    const int before = boom::ppt::cm::testCorruptions();
    bool isBroken = false;
    if (boom::ppt::encodeTournament(in.data(), in.size(), tb, co, {512}, f, nullptr) && boom::ppt::cm::testCorruptions() > before)
      isBroken = !independentRoundTrip(f, in);
    if (isBroken) broken++;
    // 2. checked (independent verifier)
    std::vector<uint8_t> g;
    boom::ppt::cm::testCorruptWorkspace() = 1;
    const bool ok = boom::ppt::encodeBest(in.data(), in.size(), tb, co, {512}, g);
    boom::ppt::cm::testCorruptWorkspace() = 0;
    const bool gOk = ok && independentRoundTrip(g, in);
    if (ok && !gOk) emittedBroken++;
    if (isBroken && (!ok || (gOk && g != f))) caught++;
    // 3. negative control: the verifier decodes on the encoder's (corrupted) workspace
    std::vector<uint8_t> h;
    boom::ppt::cm::testCorruptWorkspace() = 1;
    boom::ppt::cm::testVerifyOnWorkspace() = 1;
    const bool okH = boom::ppt::encodeBest(in.data(), in.size(), tb, co, {512}, h);
    boom::ppt::cm::testVerifyOnWorkspace() = 0;
    boom::ppt::cm::testCorruptWorkspace() = 0;
    const bool controlBroken = okH && !independentRoundTrip(h, in);
    if (isBroken && controlBroken) controlEmitted++;
    boom::ppt::cm::releaseWorkspaces();  // drop the corrupted workspaces before the next file
    std::printf("%-5s %6zu B  clean=%s  corrupted-unchecked=%s  checked=%s  control(verify-on-workspace)=%s\n", t.c_str(),
                in.size(), okClean ? "ok" : "declined", isBroken ? "BROKEN" : "ok/no-cm",
                ok ? (gOk ? "verified frame" : "BROKEN FRAME EMITTED") : "declined",
                controlBroken ? "broken frame emitted" : "ok");
  }
  std::printf("cm workspace corruptions by the hook: %d\n", boom::ppt::cm::testCorruptions());
  const size_t cmMax = boom::ppt::cm::SnapConfig::get().cowMaxInput;
  std::printf("cm verifier model: %s (snapshot %s, view for streams <= %zu B; BOOM_CM_SNAPSHOT_RESTORE=%s)\n",
              shared == 1 && cmMax >= 8192 ? "copy-on-write view" : shared == 1 && cmMax > 0 ? "view / deep copy by size" : "deep copy",
              shared == 1 ? "shared" : "private", cmMax,
              std::getenv("BOOM_CM_SNAPSHOT_RESTORE") ? std::getenv("BOOM_CM_SNAPSHOT_RESTORE") : "(unset)");
  const bool pass = files > 0 && cleanOk == files && broken > 0 && emittedBroken == 0 && caught == broken && controlEmitted == broken;
  std::printf("%s: %d files; clean round-trips %d/%d; corruption broke %d unchecked frame(s); self-check caught %d; "
              "broken frames emitted %d; negative control emitted %d/%d\n", pass ? "PASS" : "FAIL", files, cleanOk, files,
              broken, caught, emittedBroken, controlEmitted, broken);
  return pass ? 0 : 1;
}
