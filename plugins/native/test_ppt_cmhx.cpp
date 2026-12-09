// test_ppt_cmhx.cpp — flag (0x02, 0x28) record coders 3 / 4 (CM-HX v1 cold / primed) in the native
// codec (primed_ppmd_text.hpp + primed_ppmd_text_cm.hpp, built from source).
//
//   test_ppt_cmhx <ppt_vectors.txt> <real-world-content dir>
//
// 1. BYTE IDENTITY with the JS reference (src/primed-ppmd-text*.ts): for each real file in GOLD, the
//    cold CM-HX stream, the frame primedPpmdTextEncode(d, type, {cm: 2, hx: true}) and the CM v1 frame
//    {cm: 2} (CM v1 must not change) have the JS length and CRC-32 recorded below. Every frame also
//    decodes byte-exact, and the primed CM-HX workspace rolls back exactly (encode twice = same bytes =
//    a fresh copy of the snapshot).
// 2. HOSTILE vectors (the same shapes as test/primed-ppmd-text-cmhx.test.js): exact return codes.
// Dictionaries: the dict / cmdict lines of testdata/ppt_vectors.txt (the registry, in registry order).
// Real files only; a missing file or dictionary is a FAILURE, never a skip.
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
static int fails = 0;
static void check(bool c, const std::string& what) { std::printf("%s %s\n", c ? "ok  " : "FAIL", what.c_str()); if (!c) fails++; }
static uint32_t crcOf(const std::vector<uint8_t>& v) { return crc32(v.data(), v.size()); }
static void vl(std::vector<uint8_t>& o, uint64_t v) { putVar(o, v); }
// layout 3: BOOM 02 28 03 | varint n | crc32 (0) | sel | payload
static std::vector<uint8_t> compact(uint64_t n, uint8_t sel, size_t plen) {
  std::vector<uint8_t> f = {0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x28, 0x03};
  vl(f, n); f.insert(f.end(), 4, 0); f.push_back(sel); f.insert(f.end(), plen, 0);
  return f;
}
// layout 2, no transforms, one record: coder | rec | varint plen | payload
static std::vector<uint8_t> layout2(uint64_t n, uint8_t coder, const std::vector<uint8_t>& rec, size_t plen) {
  std::vector<uint8_t> f = {0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x28, 0x02, 0x00};
  vl(f, n); f.insert(f.end(), 4, 0); f.push_back(coder); f.insert(f.end(), rec.begin(), rec.end());
  vl(f, plen); f.insert(f.end(), plen, 0);
  return f;
}
static int rcOf(const std::vector<uint8_t>& f) { std::vector<uint8_t> o; return decode(f.data(), f.size(), o); }

// JS reference output (src/primed-ppmd-text.ts at 6e0ad15d, bundled, 2026-11-21): per file the cold
// CM-HX stream cmEncode(d, undefined, 'hx'), and the untransformed frames {cm: 2, hx: true} and {cm: 2}.
struct Gold { const char* file; unsigned type; size_t cold; uint32_t coldCrc; size_t hx; uint32_t hxCrc; size_t v1; uint32_t v1Crc; uint8_t hxCoder; };
static const Gold GOLD[] = {
    {"js_108_dev_to.js", TYPE_JS, 751, 0xe42a52efu, 530, 0xedeaedcfu, 534, 0x55af698eu, 4},
    {"js_487_wayfair_com.js", TYPE_JS, 643, 0xe07ffc99u, 657, 0x7ce08015u, 752, 0xffb2b1d4u, 3},
    {"js_1285_tailwindcss_com.js", TYPE_JS, 781, 0x60589b62u, 752, 0x27cc3b5eu, 838, 0x960e03b1u, 4},
    {"css_772_uber_com.css", TYPE_CSS, 201, 0xad16202eu, 173, 0xb5b6b826u, 178, 0x950537e8u, 4},
    {"css_580_baidu_com.css", TYPE_CSS, 1326, 0x363cdb75u, 1140, 0xf487dbc1u, 1140, 0xf487dbc1u, 2},
    {"html_28_bestbuy_com.html", TYPE_HTML, 1681, 0xa9e3914cu, 1344, 0xac5f22b5u, 1344, 0xac5f22b5u, 2},
};

int main(int argc, char** argv) {
  if (argc < 3) { std::fprintf(stderr, "usage: test_ppt_cmhx <ppt_vectors.txt> <real-world-content dir>\n"); return 2; }
  // Every CM v1 and CM-HX snapshot of the registry is built in this ONE process: lift the primed-model
  // memory cap (ffi 13400; its own test is test_ppt_budget.cpp).
  Registry::get().setMemoryCap(static_cast<size_t>(1) << 40);
  // ---- registry (dict / cmdict lines, registry order) ----
  FILE* L = std::fopen(argv[1], "r");
  if (!L) { std::perror(argv[1]); return 2; }
  char line[4096], path[1024];
  int dicts = 0;
  while (std::fgets(line, sizeof line, L)) {
    unsigned id, a, b, mask;
    std::vector<uint8_t> d;
    if (std::sscanf(line, "dict %u %1023s %u %u %u", &id, path, &a, &b, &mask) == 5) {
      if (!rf(path, d)) { check(false, std::string("dictionary ") + path); continue; }
      check(Registry::get().add(id, d.data(), d.size(), a, b, mask) == OK, "register PPMd dict " + std::to_string(id)); dicts++;
    } else if (std::sscanf(line, "cmdict %u %1023s %u %u", &id, path, &a, &mask) == 4) {
      if (!rf(path, d)) { check(false, std::string("dictionary ") + path); continue; }
      check(Registry::get().addCm(id, d.data(), d.size(), a, mask) == OK, "register CM dict " + std::to_string(id)); dicts++;
    }
  }
  std::fclose(L);
  check(dicts >= 8, "registry loaded (" + std::to_string(dicts) + " entries)");
  // A CM entry whose hashBits (20) is past the CM-HX cap: coder 4 may not name it.
  {
    std::vector<uint8_t> d;
    DictEntry* e7 = Registry::get().find(7);
    if (e7) d = e7->bytes;
    check(!d.empty() && Registry::get().addCm(30, d.data(), d.size(), 20, 0) == OK, "register CM dict 30 at hashBits 20 (type mask 0: never an encoder candidate)");
  }

  // ---- 1. byte identity with the JS reference, round trips, workspace roll-back ----
  ColdOrders hx; hx.cm = 2; hx.hx = true;
  ColdOrders v1; v1.cm = 2;
  for (const Gold& g : GOLD) {
    std::vector<uint8_t> d;
    if (!rf(std::string(argv[2]) + "/" + g.file, d)) { check(false, std::string("read ") + g.file); continue; }
    const std::string f = g.file;
    std::vector<uint8_t> s, back(d.size());
    cm::encodeHx(d.data(), d.size(), cm::hxHashCap(d.size()), s);
    check(s.size() == g.cold && crcOf(s) == g.coldCrc, f + ": cold CM-HX stream == JS (" + std::to_string(s.size()) + " B)");
    check(cm::decodeHx(s.data(), s.size(), cm::hxHashCap(d.size()), back.data(), d.size()) && back == d, f + ": cold CM-HX stream round trip");
    std::vector<uint8_t> fh, fv, o;
    check(encodeWith(d.data(), d.size(), 0, 512, g.type, hx, fh), f + ": hx frame encodes");
    check(fh.size() == g.hx && crcOf(fh) == g.hxCrc, f + ": {cm:2, hx:true} frame == JS (" + std::to_string(fh.size()) + " B)");
    check(decode(fh.data(), fh.size(), o) == OK && o == d, f + ": hx frame decodes byte-exact");
    {
      cm::FreshPrimedScope fresh;  // decode as an independent decoder would (fresh snapshot copy)
      check(decode(fh.data(), fh.size(), o) == OK && o == d, f + ": hx frame decodes on a fresh snapshot copy");
    }
    const size_t h = 7 + varLen(d.size()) + 4;
    const uint8_t won = fh[6] == LAYOUT_COMPACT ? static_cast<uint8_t>(fh[h] >> 4) : 0xFF;
    check(won == g.hxCoder, f + ": winning coder " + std::to_string(won) + " == JS " + std::to_string(g.hxCoder));
    check(encodeWith(d.data(), d.size(), 0, 512, g.type, v1, fv), f + ": CM v1 frame encodes");
    check(fv.size() == g.v1 && crcOf(fv) == g.v1Crc, f + ": {cm:2} CM v1 frame == JS, unchanged (" + std::to_string(fv.size()) + " B)");
    check(fh.size() <= fv.size(), f + ": adding the CM-HX candidates never grows the frame");
    // primed CM-HX on the type's first CM entry: the journaled workspace rolls back exactly
    auto ents = Registry::get().forType(g.type, CODER_CM_PRIMED);
    if (ents.empty()) { check(false, f + ": a CM entry for the type"); continue; }
    const cm::ModelHx* snap = Registry::hxSnapOf(ents[0]);
    check(snap != nullptr, f + ": CM-HX snapshot of entry " + std::to_string(ents[0]->id));
    if (!snap) continue;
    std::vector<uint8_t> p1, p2, p3;
    cm::encodePrimed(*snap, d.data(), d.size(), p1);
    cm::encodePrimed(*snap, d.data(), d.size(), p2);
    { cm::ModelHx copy(*snap); cm::encodeWith(copy, d.data(), d.size(), p3); }
    check(p1 == p2 && p1 == p3, f + ": primed CM-HX workspace rolls back exactly (" + std::to_string(p1.size()) + " B)");
  }

  // ---- 2. hostile vectors ----
  {
    const auto f = compact(1u << 20, cm::HX_CODER_ID << 4, 2000);
    check(budgetFor(f.size()) >= (1u << 20), "work bomb passes the amplification bound (so the CPU bound is what refuses it)");
    check(rcOf(f) == BOMB, "coder 3 declaring 1 MiB from a 2,000-byte payload: -3 (CPU bound)");
    const auto g = layout2(1u << 20, cm::HX_CODER_ID, {19}, 2000);
    check(rcOf(g) == BOMB, "layout-2 coder 3 work bomb: -3");
    const auto p = compact(1u << 20, static_cast<uint8_t>((cm::HX_CODER_ID_PRIMED << 4) | 5), 2000);
    check(rcOf(p) == BOMB, "coder 4 work bomb: -3");
  }
  check(rcOf(compact(100, static_cast<uint8_t>((cm::HX_CODER_ID_PRIMED << 4) | 15), 20)) == NO_DICT, "coder 4 naming unregistered id 15: -4");
  check(rcOf(compact(100, static_cast<uint8_t>((cm::HX_CODER_ID_PRIMED << 4) | 1), 20)) == NO_DICT, "coder 4 naming PPMd entry 1: -4");
  { std::vector<uint8_t> r; vl(r, 99); check(rcOf(layout2(100, cm::HX_CODER_ID_PRIMED, r, 20)) == NO_DICT, "layout-2 coder 4 naming unregistered id 99: -4"); }
  { std::vector<uint8_t> r; vl(r, 30); check(rcOf(layout2(100, cm::HX_CODER_ID_PRIMED, r, 20)) == BOMB, "coder 4 naming a hashBits-20 CM entry: -3 (CM-HX memory cap)"); }
  { std::vector<uint8_t> r; vl(r, 7); check(rcOf(layout2(100, cm::HX_CODER_ID_PRIMED, r, 20)) == ERR, "control: coder 4 naming hashBits-19 CM entry 7 decodes (zero CRC: -1)"); }
  check(rcOf(compact(100, 5 << 4, 20)) == NOT_THIS, "compact coder 5 (unallocated): -2");
  check(rcOf(layout2(100, 5, {}, 20)) == NOT_THIS, "layout-2 coder 5 (unallocated): -2");
  for (unsigned hb : {20u, 21u}) {
    const auto f = layout2(1u << 21, cm::HX_CODER_ID, {static_cast<uint8_t>(hb)}, 4096);
    check(rcOf(f) == BOMB, "coder 3 hashBits " + std::to_string(hb) + " at L = 2 MiB: -3 (cap 19)");
    const auto c = layout2(1u << 21, CODER_CM, {20}, 4096);
    if (hb == 20) check(rcOf(c) == BOMB, "control: the same record as coder 1 passes the memory cap and stops at the CPU bound (-3)");
  }
  check(rcOf(layout2(100, cm::HX_CODER_ID, {9}, 20)) == ERR, "coder 3 hashBits 9 (< 10): -1");
  check(rcOf(compact(100, static_cast<uint8_t>((cm::HX_CODER_ID << 4) | 3), 20)) == ERR, "compact cold CM-HX with a dictId nibble: -1");
  {
    std::vector<uint32_t> ids;
    const auto a = compact(100, static_cast<uint8_t>((cm::HX_CODER_ID_PRIMED << 4) | 6), 20);
    check(dictIds(a.data(), a.size(), ids) == OK && ids.size() == 1 && ids[0] == 6, "dictIds: a coder-4 frame names its entry");
    const auto b = compact(100, cm::HX_CODER_ID << 4, 20);
    check(dictIds(b.data(), b.size(), ids) == OK && ids.empty(), "dictIds: a coder-3 frame names none");
    std::vector<uint8_t> r; vl(r, 6);
    const auto c = layout2(100, cm::HX_CODER_ID_PRIMED, r, 20);
    check(dictIds(c.data(), c.size(), ids) == OK && ids.size() == 1 && ids[0] == 6, "dictIds: a layout-2 coder-4 record names its entry");
    const auto e = compact(100, 5 << 4, 20);
    check(dictIds(e.data(), e.size(), ids) == NOT_THIS, "dictIds: coder 5 is -2");
  }
  std::printf("%s (%d failure%s)\n", fails ? "FAIL" : "PASS", fails, fails == 1 ? "" : "s");
  return fails ? 1 : 0;
}
