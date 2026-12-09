// tiny_frame.hpp - BOOM TINY frame v1 DECODE: a self-framed envelope for ONE small 0x28 or 0x27
// record. Spec: docs/plans/TINY-FRAME-2026-11-21.md. Markers: docs/plans/tiny-frame-registry.json
// (checked by scripts/generate-ppt28-registry.mjs --check). RESEARCH, unreleased. JS reference:
// src/tiny-frame.ts (tinyDecode).
//
//   short  marker | u8 (n-1)     | crc32 LE | sel | payload     n = 1 .. 256
//   long   marker | u16 LE (n-1) | crc32 LE | sel | payload     n = 257 .. 8192
//
// This file owns only the framing: marker, canonical length, the n <= 8192 bound, the CRC. The
// record rules belong to each family's own module, so a TINY record is never decoded by a second,
// drifting path:
//   0x28 (0xA1 / 0xA2): boom::ppt::decodeTinyRecord (primed_ppmd_text.hpp);
//   0x27 (0xA3 / 0xA4): boom::jpd::decodePayload (json_ppmd_dict.hpp).
//
// Return convention (the FFI's): 0 ok; -1 malformed / CRC; -2 not this format (any first byte
// outside 0xA1..0xA4, including the reserved 0xA0 and 0xA5..0xAF); -3 a declared limit; -4 an
// unknown 0x28 dictionary (0x27: the binding's named refusal, see decode()).
//
// Trailing bytes (lead decision 2026-11-21): the record's coder must consume the payload EXACTLY to the
// frame's last byte, else -1 ("trailing bytes after frame"); 0x28 via the layout-3 rule in
// ppt::decodeStream, 0x27 via jpd::decodePayload(exact).
//
// Bounds, in the spec's order (section 5): n <= 8192 by construction (the amplification bound);
// CM CPU, primed restore and the 1 B primed floor are charged BEFORE any allocation or restore.
#pragma once
#include "primed_ppmd_text.hpp"
#include "json_ppmd_dict.hpp"
#include <cstdint>
#include <vector>

namespace boom {
namespace tiny {

constexpr uint8_t TINY_PPT_SHORT = 0xA1;
constexpr uint8_t TINY_PPT_LONG = 0xA2;
constexpr uint8_t TINY_JSP_SHORT = 0xA3;
constexpr uint8_t TINY_JSP_LONG = 0xA4;
constexpr size_t TINY_MAX = 8192;      // the largest original a TINY frame may declare
constexpr size_t SHORT_MAX = 256;
constexpr size_t TINY_MIN_PAYLOAD = 1;  // primed floor inside TINY (both families)

enum Family : int { FAMILY_PPT = 0x28, FAMILY_JPD = 0x27 };

struct Header {
  uint8_t marker = 0;
  int family = 0;
  size_t n = 0;        // original length, 1..8192
  uint32_t crc = 0;    // IEEE CRC-32 of the ORIGINAL
  size_t selAt = 0;    // offset of sel (0x28: the layout-3 byte; 0x27: the varint dictId)
  uint32_t dictId = 0; // 0x28: the sel's low nibble for primed coders (0 for cold CM); 0x27: the varint
  size_t payloadAt = 0;
};

inline bool isTinyMarker(uint8_t m) { return m >= TINY_PPT_SHORT && m <= TINY_JSP_LONG; }

// Rules 1-3 of section 5 plus the 0x27 sel varint. Reads no payload, allocates nothing.
inline int parseHeader(const uint8_t* f, size_t len, Header& h) {
  if (!f || len < 1) return -2;
  const uint8_t m = f[0];
  if (!isTinyMarker(m)) return -2;                               // rule 1 (0xA0, 0xA5..0xAF included)
  const bool isLong = m == TINY_PPT_LONG || m == TINY_JSP_LONG;
  const size_t hl = isLong ? 7 : 6;
  if (len < hl + 1) return -1;                                  // rule 2: header + sel
  const size_t n = (isLong ? (static_cast<size_t>(f[1]) | (static_cast<size_t>(f[2]) << 8)) : f[1]) + 1;
  if (isLong && (n <= SHORT_MAX || n > TINY_MAX)) return -1;     // rule 3: canonical length
  h.marker = m;
  h.family = (m == TINY_PPT_SHORT || m == TINY_PPT_LONG) ? FAMILY_PPT : FAMILY_JPD;
  h.n = n;
  h.crc = static_cast<uint32_t>(f[hl - 4]) | (static_cast<uint32_t>(f[hl - 3]) << 8) |
          (static_cast<uint32_t>(f[hl - 2]) << 16) | (static_cast<uint32_t>(f[hl - 1]) << 24);
  h.selAt = hl;
  if (h.family == FAMILY_PPT) {
    const uint8_t sel = f[hl];
    const uint8_t kind = static_cast<uint8_t>(sel >> 4);
    h.dictId = ppt::coldCmKind(kind) ? 0u : static_cast<uint32_t>(sel & 15u);
    h.payloadAt = hl + 1;
  } else {
    // varint dictId; the JS reference refuses a 6th continuation (mul > 2^28): at most 5 bytes.
    uint64_t v = 0; size_t p = hl; int sh = 0;
    for (;;) {
      if (p >= len) return -1;                                  // truncated dictId
      const uint8_t b = f[p++];
      v |= static_cast<uint64_t>(b & 0x7F) << sh;
      if (!(b & 0x80)) break;
      sh += 7;
      if (sh > 28) return -1;                                   // dictId varint overflow
    }
    if (v > 0xFFFFFFFFu) return -1;
    h.dictId = static_cast<uint32_t>(v);
    h.payloadAt = p;
  }
  return 0;
}

// Decode a TINY frame to its EXACT original bytes (rules 4-7). For 0x27 the BINDING resolves
// h.dictId against src/json-ppmd-dict-registry.json and hands the bytes in (dict_len 0 = cold);
// a dictId != 0 with no dictionary is refused -4 here, never decoded cold. For 0x28 `dict` is
// ignored: the record names a libboom_lz registry entry (unknown: -4 by name).
inline int decode(const uint8_t* f, size_t len, const uint8_t* dict, size_t dictLen, std::vector<uint8_t>& out) {
  out.clear();
  Header h;
  int rc = parseHeader(f, len, h);
  if (rc != 0) return rc;
  std::vector<uint8_t> dec;
  if (h.family == FAMILY_PPT) {
    rc = ppt::decodeTinyRecord(f, len, h.selAt, h.n, dec);
    if (rc != 0) return rc;
  } else {
    if (h.dictId != 0 && dictLen == 0) return -4;               // unknown dictionary: by name
    if (h.dictId == 0 && dictLen != 0) return -1;               // cold frames carry no dictionary
    // Spec 5.5: the restore is charged against THIS frame's bytes before anything is restored
    // (one rule, one constant set for both families).
    if (dictLen > ppt::primedBudgetFor(len)) return -3;
    rc = jpd::decodePayload(h.dictId, dict, dictLen, f + h.payloadAt, len - h.payloadAt, h.n, TINY_MAX,
                            TINY_MIN_PAYLOAD, dec, /*exact=*/true);  // trailing bytes after the frame: -1
    if (rc != 0) return rc;
  }
  if (dec.size() != h.n) return -1;                             // the record decoded to the wrong length
  if (ppt::crc32(dec.data(), dec.size()) != h.crc) return -1;   // rule 7: corrupt, nothing written
  out.swap(dec);
  return 0;
}

}  // namespace tiny
}  // namespace boom
