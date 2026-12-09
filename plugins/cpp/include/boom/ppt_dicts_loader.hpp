// Load + VERIFY the flag-0x28 (primed PPMd text) dictionaries and register them into
// libboom_lz, for C server modules. Include from ONE C++ translation unit that links
// -lboom_lz; C code calls boom_ppt_load_dicts() through the prototype in its own header.
//
// The registry is the GENERATED boom/ppt_registry_c.h (scripts/generate-server-codec-tables.mjs
// from src/primed-ppmd-text-dict-registry.json). Every blob is checked for its registered size
// and sha256 BEFORE it is handed to the library: a wrong dictionary does not fail to decode, it
// decodes to different bytes in every client, so an unverified blob is never registered. A blob
// that is missing or wrong leaves its ids UNREGISTERED and is reported by name; the encoder then
// simply has fewer candidates (and the decoder answers -4 for a frame naming such an id).
//
// SHA-256 is implemented here (FIPS 180-4) so a module needs no crypto library for it.

#ifndef BOOM_PPT_DICTS_LOADER_HPP
#define BOOM_PPT_DICTS_LOADER_HPP

#include "boom/ppt_registry_c.h"

#include <cstdint>
#include <cstdio>
#include <cstring>
#include <string>
#include <vector>

extern "C" int boom_primed_text_register_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                              unsigned int order, unsigned int mem_mib, unsigned int type_mask);
extern "C" int boom_primed_text_register_dict_ex(unsigned int id, const unsigned char* dict, int dict_len,
                                                 unsigned int order, unsigned int mem_mib, unsigned int type_mask,
                                                 unsigned int min_len);
extern "C" int boom_primed_text_set_resident_hint(unsigned int id, unsigned long long bytes);  // ffi >= 13400
extern "C" int boom_primed_text_register_cm_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                                 unsigned int hash_bits, unsigned int type_mask);

namespace boom::ppt_loader {

inline std::string sha256_hex(const unsigned char* data, std::size_t len) {
    static const std::uint32_t K[64] = {
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
        0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
        0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
        0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
        0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
        0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
        0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
        0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2};
    std::uint32_t h[8] = {0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
                          0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19};
    auto rotr = [](std::uint32_t x, int n) { return (x >> n) | (x << (32 - n)); };
    auto block = [&](const unsigned char* p) {
        std::uint32_t w[64];
        for (int i = 0; i < 16; i++)
            w[i] = (std::uint32_t(p[4 * i]) << 24) | (std::uint32_t(p[4 * i + 1]) << 16) |
                   (std::uint32_t(p[4 * i + 2]) << 8) | std::uint32_t(p[4 * i + 3]);
        for (int i = 16; i < 64; i++) {
            const std::uint32_t s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >> 3);
            const std::uint32_t s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16] + s0 + w[i - 7] + s1;
        }
        std::uint32_t a = h[0], b = h[1], c = h[2], d = h[3], e = h[4], f = h[5], g = h[6], hh = h[7];
        for (int i = 0; i < 64; i++) {
            const std::uint32_t t1 = hh + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + K[i] + w[i];
            const std::uint32_t t2 = (rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c));
            hh = g; g = f; f = e; e = d + t1; d = c; c = b; b = a; a = t1 + t2;
        }
        h[0] += a; h[1] += b; h[2] += c; h[3] += d; h[4] += e; h[5] += f; h[6] += g; h[7] += hh;
    };
    std::size_t i = 0;
    for (; i + 64 <= len; i += 64) block(data + i);
    unsigned char tail[128] = {0};
    const std::size_t rem = len - i;
    if (rem) std::memcpy(tail, data + i, rem);
    tail[rem] = 0x80;
    const std::size_t tl = rem < 56 ? 64 : 128;
    const std::uint64_t bits = static_cast<std::uint64_t>(len) * 8;
    for (int k = 0; k < 8; k++) tail[tl - 1 - k] = static_cast<unsigned char>(bits >> (8 * k));
    block(tail);
    if (tl == 128) block(tail + 64);
    static const char* hex = "0123456789abcdef";
    std::string out(64, '0');
    for (int k = 0; k < 8; k++)
        for (int j = 0; j < 4; j++) {
            const unsigned v = (h[k] >> (24 - 8 * j)) & 0xff;
            out[8 * k + 2 * j] = hex[v >> 4];
            out[8 * k + 2 * j + 1] = hex[v & 15];
        }
    return out;
}

inline bool read_file(const std::string& path, std::vector<unsigned char>& out) {
    std::FILE* f = std::fopen(path.c_str(), "rb");
    if (!f) return false;
    out.clear();
    unsigned char buf[65536];
    std::size_t n;
    while ((n = std::fread(buf, 1, sizeof buf, f)) > 0) out.insert(out.end(), buf, buf + n);
    const bool ok = !std::ferror(f);
    std::fclose(f);
    return ok;
}

}  // namespace boom::ppt_loader

/**
 * Register every registry entry whose blob in `dir` has the registered size + sha256, and whose
 * type mask intersects `type_filter` (1 CSS, 2 JS, 4 HTML, 8 XML; 15 = all). Returns the number of
 * entries registered. `report` (may be NULL) receives a one-line summary naming every blob that
 * was refused and why; a module logs it at startup.
 */
extern "C" int boom_ppt_load_dicts(const char* dir, unsigned type_filter, char* report, std::size_t report_len) {
    using namespace boom::ppt_loader;
    std::string msg;
    int registered = 0;
    std::vector<int> blob_ok(BOOM_PPT_BLOB_COUNT, -1);  // -1 unread, 0 bad, 1 ok
    std::vector<std::vector<unsigned char>> bytes(BOOM_PPT_BLOB_COUNT);
    for (int e = 0; e < BOOM_PPT_ENTRY_COUNT; e++) {
        const boom_ppt_entry& en = BOOM_PPT_ENTRIES[e];
        if ((en.type_mask & type_filter) == 0) continue;
        const boom_ppt_blob& bl = BOOM_PPT_BLOBS[en.blob];
        if (blob_ok[en.blob] < 0) {
            const std::string path = std::string(dir ? dir : "") + "/" + bl.name + ".bin";
            if (!read_file(path, bytes[en.blob])) {
                blob_ok[en.blob] = 0;
                msg += std::string(bl.name) + ".bin MISSING; ";
            } else if (bytes[en.blob].size() != bl.size) {
                blob_ok[en.blob] = 0;
                msg += std::string(bl.name) + ".bin size " + std::to_string(bytes[en.blob].size()) +
                       " != registered " + std::to_string(bl.size) + "; ";
            } else if (sha256_hex(bytes[en.blob].data(), bytes[en.blob].size()) != bl.sha256) {
                blob_ok[en.blob] = 0;
                msg += std::string(bl.name) + ".bin sha256 mismatch; ";
            } else {
                blob_ok[en.blob] = 1;
            }
        }
        if (blob_ok[en.blob] != 1) continue;
        const std::vector<unsigned char>& b = bytes[en.blob];
        const int rc = en.coder == BOOM_PPT_CODER_CM
            ? boom_primed_text_register_cm_dict(en.id, b.data(), static_cast<int>(b.size()), en.hash_bits, en.type_mask)
            : boom_primed_text_register_dict_ex(en.id, b.data(), static_cast<int>(b.size()), en.order, en.mem_mib, en.type_mask,
                                                en.min_len);
        // A PPMd entry's measured snapshot size is its charge against the primed-model memory cap; without
        // it the library charges the whole arena and would refuse a cold id 1-4 build under the default.
        if (rc == 0 && en.coder != BOOM_PPT_CODER_CM && en.resident_bytes &&
            boom_primed_text_set_resident_hint(en.id, en.resident_bytes) != 0)
            msg += "id " + std::to_string(en.id) + " resident hint refused; ";
        if (rc == 0) registered++;
        else msg += "id " + std::to_string(en.id) + " refused by libboom_lz (rc " + std::to_string(rc) + "); ";
    }
    msg = std::to_string(registered) + " flag-0x28 dictionary entr" + (registered == 1 ? "y" : "ies") +
          " registered from " + (dir ? dir : "(null)") + (msg.empty() ? "" : "; ") + msg;
    if (report && report_len) {
        const std::size_t n = msg.size() < report_len - 1 ? msg.size() : report_len - 1;
        std::memcpy(report, msg.data(), n);
        report[n] = '\0';
    }
    return registered;
}

#endif  // BOOM_PPT_DICTS_LOADER_HPP
