// ppt_tool — native encoder/decoder/bench driver for BOOM flag 0x28 (primed PPMd text).
// Uses ONLY primed_ppmd_text.hpp + the shared Ppmd7 engine (+ snapshot delta).
//
//   ppt_tool [-d id:path:order:memMiB:types]... [-c coldOrders] [-l lrdMins] enc <css|js|html> <in> <out>
//   ppt_tool [-d ...]... [-c ..] encfix <css|js|html> <transforms> <lrdMin> <in> <out>
//   ppt_tool [-d ...]... dec <in.boom> <out>
//   ppt_tool [-d ...]... [-c ..] [-l ..] bench <css|js|html> <file>...   # one JSON line per file
//   -m 0|1|2  CM v1 coder off / competing / only (layout 2 frames); -M <bytes> CM minimum component size
//   -k id:path:hashBits:types  primed-CM registry entry (coder 2); -P <bytes> primed CM competes below this
//   -x 0|1    CM-HX v1 (coders 3 / 4) off (default) / competing wherever CM v1 does (needs -m 1 or 2)
//
// types: comma list of css,js,html,xml (xml = RSS / Atom feeds; which content types may select this dict).
// bench encodes with the full tournament, DECODES every emitted frame with the real
// decoder and memcmp's it against the input (ok flag), and reports per-transform sizes.
#include "primed_ppmd_text.hpp"
#include <chrono>
#include <cstdio>
#include <string>

using namespace boom::ppt;
static std::vector<uint8_t> rf(const char* p) {
  std::vector<uint8_t> b; FILE* f = std::fopen(p, "rb"); if (!f) { std::perror(p); std::exit(2); }
  std::fseek(f, 0, SEEK_END); long s = std::ftell(f); std::fseek(f, 0, SEEK_SET);
  b.resize(static_cast<size_t>(s)); if (s && std::fread(b.data(), 1, b.size(), f) != b.size()) std::exit(2); std::fclose(f); return b;
}
static void wf(const char* p, const std::vector<uint8_t>& b) {
  FILE* f = std::fopen(p, "wb"); if (!f) { std::perror(p); std::exit(2); } std::fwrite(b.data(), 1, b.size(), f); std::fclose(f);
}
static unsigned typeOf(const std::string& t) { return t == "css" ? TYPE_CSS : t == "js" ? TYPE_JS : t == "html" ? TYPE_HTML : (t == "xml" || t == "rss") ? TYPE_XML : 0; }
static std::vector<size_t> nums(const char* s) { std::vector<size_t> v; std::string t(s); size_t p = 0; while (p < t.size()) { size_t q = t.find(',', p); if (q == std::string::npos) q = t.size(); if (q > p) v.push_back(std::stoul(t.substr(p, q - p))); p = q + 1; } return v; }
static double now() { return std::chrono::duration<double>(std::chrono::steady_clock::now().time_since_epoch()).count(); }

int main(int argc, char** argv) {
  ColdOrders cold; std::vector<size_t> lrd = {512};
  int i = 1;
  for (; i < argc && argv[i][0] == '-'; i += 2) {
    if (i + 1 >= argc) return 2;
    std::string o = argv[i];
    if (o == "-d") {
      std::string s = argv[i + 1]; std::vector<std::string> p; size_t a = 0;
      for (int k = 0; k < 4; k++) { size_t q = s.find(':', a); p.push_back(s.substr(a, q - a)); a = q + 1; }
      p.push_back(s.substr(a));
      size_t minLen = 0;  // optional 6th field: id:path:order:memMiB:types:minLen (encoder hint)
      if (const size_t q = p[4].find(':'); q != std::string::npos) { minLen = std::stoul(p[4].substr(q + 1)); p[4] = p[4].substr(0, q); }
      unsigned mask = 0; size_t b = 0; std::string ts = p[4];
      while (b <= ts.size()) { size_t q = ts.find(',', b); if (q == std::string::npos) q = ts.size(); mask |= typeOf(ts.substr(b, q - b)); b = q + 1; }
      auto d = rf(p[1].c_str());
      if (Registry::get().add(std::stoul(p[0]), d.data(), d.size(), std::stoul(p[2]), std::stoul(p[3]), mask, minLen) != OK) { std::fprintf(stderr, "bad dict %s\n", s.c_str()); return 2; }
    } else if (o == "-c") {  // same cold orders for every type: -c 16,32  (or per type: -C css:32 -C html:32,64)
      std::vector<unsigned> v; for (auto x : nums(argv[i + 1])) v.push_back(static_cast<unsigned>(x));
      cold.css = cold.js = cold.html = cold.xml = v;
    } else if (o == "-C") {
      std::string s = argv[i + 1]; const size_t c = s.find(':'); std::vector<unsigned> v;
      for (auto x : nums(s.substr(c + 1).c_str())) v.push_back(static_cast<unsigned>(x));
      const unsigned t = typeOf(s.substr(0, c)); (t == TYPE_CSS ? cold.css : t == TYPE_JS ? cold.js : t == TYPE_XML ? cold.xml : cold.html) = v;
    }
    else if (o == "-l") { lrd = nums(argv[i + 1]); }
    else if (o == "-m") { cold.cm = std::stoi(argv[i + 1]); }        // CM v1 coder: 0 off, 1 compete, 2 only
    else if (o == "-M") { cold.cmMin = std::stoul(argv[i + 1]); }    // CM competes only for components >= this
    else if (o == "-i") { cold.interactive = std::stoi(argv[i + 1]); }  // 1 = interactive mode (decode-rule safe)
    else if (o == "-P") { cold.cmPrimedMax = std::stoul(argv[i + 1]); }  // primed CM competes only below this
    else if (o == "-x") { cold.hx = std::stoi(argv[i + 1]) != 0; }   // 1 = CM-HX v1 (coders 3 / 4) competes wherever CM v1 does
    else if (o == "-k") {  // primed-CM registry entry  id:path:hashBits:types
      std::string s = argv[i + 1]; std::vector<std::string> p; size_t a = 0;
      for (int k = 0; k < 3; k++) { size_t q = s.find(':', a); p.push_back(s.substr(a, q - a)); a = q + 1; }
      p.push_back(s.substr(a));
      unsigned mask = 0; size_t b = 0; const std::string ts = p[3];
      while (b <= ts.size()) { size_t q = ts.find(',', b); if (q == std::string::npos) q = ts.size(); mask |= typeOf(ts.substr(b, q - b)); b = q + 1; }
      auto d = rf(p[1].c_str());
      if (Registry::get().addCm(std::stoul(p[0]), d.data(), d.size(), std::stoul(p[2]), mask) != OK) { std::fprintf(stderr, "bad cm dict %s\n", s.c_str()); return 2; }
    }
    else return 2;
  }
  if (i >= argc) { std::fprintf(stderr, "usage: see header\n"); return 2; }
  std::string cmd = argv[i++];
  if (cmd == "enc" && i + 3 <= argc) {
    auto in = rf(argv[i + 1]); std::vector<uint8_t> f; Best b;
    if (!encodeBest(in.data(), in.size(), typeOf(argv[i]), cold, lrd, f, &b)) return 1;
    wf(argv[i + 2], f); std::fprintf(stderr, "%zu -> %zu tf=%u lrd=%zu\n", in.size(), f.size(), b.tf, b.lrdMin); return 0;
  }
  if (cmd == "encfix" && i + 5 <= argc) {  // fixed transforms: encfix <type> <tf> <lrdMin> <in> <out>
    auto in = rf(argv[i + 3]); std::vector<uint8_t> f;
    if (!encodeWith(in.data(), in.size(), static_cast<uint8_t>(std::stoul(argv[i + 1])), std::stoul(argv[i + 2]), typeOf(argv[i]), cold, f)) return 1;
    wf(argv[i + 4], f); return 0;
  }
  if (cmd == "dec" && i + 2 <= argc) {
    auto f = rf(argv[i]); std::vector<uint8_t> o; int r = decode(f.data(), f.size(), o);
    if (r != OK) { std::fprintf(stderr, "decode rc=%d\n", r); return r == BOMB ? 3 : r == NOT_THIS ? 4 : r == NO_DICT ? 5 : 1; }
    wf(argv[i + 1], o); return 0;
  }
  if (cmd == "decrep" && i + 2 <= argc) {  // decrep <in.boom> <N>: decode N times in-process (restore cost timing)
    auto f = rf(argv[i]); const int N = std::stoi(argv[i + 1]); std::vector<uint8_t> o; int r = 0;
    r = decode(f.data(), f.size(), o);  // first call builds the snapshots (one-time cost, not timed)
    const double t0 = now();
    for (int k = 0; k < N; k++) r = decode(f.data(), f.size(), o);
    std::fprintf(stderr, "decrep rc=%d  %d decodes  %.2f ms/decode\n", r, N, (now() - t0) * 1000 / N);
    return 0;
  }
  if (cmd == "sizes" && i + 1 <= argc) {  // per-coder literal-stream sizes, no transforms (dict tuning)
    const unsigned t = typeOf(argv[i++]);
    for (; i < argc; i++) {
      auto in = rf(argv[i]);
      const char* base = std::strrchr(argv[i], '/'); base = base ? base + 1 : argv[i];
      std::string js = "{\"file\":\"" + std::string(base) + "\",\"n\":" + std::to_string(in.size()) + ",\"s\":{";
      bool first = true; std::vector<uint8_t> o;
      for (const auto& c : codersFor(t, in.size(), cold)) {
        const bool ok = ppmdEncode(c.dictId, c.order, c.memLog2, in.data(), in.size(), o, 0);
        js += std::string(first ? "" : ",") + "\"" + (c.dictId ? std::to_string(c.dictId) : "c" + std::to_string(c.order)) + "\":" + (ok ? std::to_string(o.size()) : "-1");
        first = false;
      }
      std::printf("%s}}\n", js.c_str()); std::fflush(stdout);
    }
    return 0;
  }
  if (cmd == "bench" && i + 1 <= argc) {
    const unsigned t = typeOf(argv[i++]);
    for (; i < argc; i++) {
      auto in = rf(argv[i]); std::vector<uint8_t> f; Best b;
      double t0 = now(); bool ok = encodeBest(in.data(), in.size(), t, cold, lrd, f, &b); double te = now() - t0;
      int rc = -9; double td = 0; bool same = false;
      if (ok) { std::vector<uint8_t> o; t0 = now(); rc = decode(f.data(), f.size(), o); td = now() - t0; same = rc == OK && o == in; }
      std::vector<uint32_t> ids; dictIds(f.data(), f.size(), ids);
      std::string idl; for (auto x : ids) idl += (idl.empty() ? "" : ",") + std::to_string(x);
      const char* base = std::strrchr(argv[i], '/'); base = base ? base + 1 : argv[i];
      std::string al; for (auto& kv : b.all) al += (al.empty() ? "" : ",") + ("\"" + kv.first + "\":" + std::to_string(kv.second));
      std::printf("{\"file\":\"%s\",\"n\":%zu,\"size\":%zu,\"tf\":%u,\"lrd\":%zu,\"dicts\":[%s],\"rc\":%d,\"ok\":%d,\"te\":%.3f,\"td\":%.4f,\"all\":{%s}}\n",
                  base, in.size(), ok ? f.size() : 0, b.tf, b.lrdMin, idl.c_str(), rc, same ? 1 : 0, te, td, al.c_str());
      std::fflush(stdout);
    }
    return 0;
  }
  std::fprintf(stderr, "bad command\n"); return 2;
}
