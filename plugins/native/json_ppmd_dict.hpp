// json_ppmd_dict.hpp - the flag 0x27 dict-primed PPMd stage WITHOUT its envelope, shared by the
// enveloped (2,0x27) frame (boom_json_ppmd_dict_decode / _encode in boom_lz_ffi.cpp) and the TINY
// frame (markers 0xA3 / 0xA4, docs/plans/TINY-FRAME-2026-11-21.md section 4), so both carry exactly
// the same coded stream and the same refusals.
//
// Return convention (the FFI's): 0 ok; -1 malformed / data error; -3 a declared LIMIT (the
// amplification bound or the primed-payload floor). The dictionary is resolved by the CALLER
// (an unknown dictId is the binding's named refusal); dict_len 0 means cold.
//
// Bounds, charged BEFORE any restore or allocation:
//   n <= min(256 MiB, 1024 x payload bytes, max_out)   (max_out only TIGHTENS; pass 0 for none)
//   dictId != 0  =>  payload >= min_payload            (8 B enveloped; TINY passes its own floor)
// The PPMd stage itself keeps the same input-tied ceiling, so max_out cannot loosen the bound.
#pragma once
#include "ppmd7-dict/boom_ppmd7_dict.h"
#include "ppmd_dict_snapshot_cache.hpp"
#include <cstdint>
#include <cstdlib>
#include <vector>

namespace boom {
namespace jpd {

constexpr unsigned PPMD_ORDER = 16;
constexpr unsigned PPMD_MEM = 256u * 1024u * 1024u;
constexpr size_t AMP_HARD_CAP = static_cast<size_t>(256u) * 1024u * 1024u;
constexpr size_t AMP_K = 1024u;
constexpr size_t PRIMED_MIN_PAYLOAD = 8;   // the 0x28 rule, shared (user decision 2026-11-21)

inline size_t ampBound(size_t payload_len) {
    return payload_len > AMP_HARD_CAP / AMP_K ? AMP_HARD_CAP : payload_len * AMP_K;
}

// The checks alone (so a caller can report a needed capacity only for a frame that passes them).
inline int checkPayload(uint64_t dict_id, size_t payload_len, uint64_t n, uint64_t max_out, size_t min_payload) {
    if (n == 0) return -1;                                   // malformed: no encoder declares 0
    uint64_t bound = ampBound(payload_len);
    if (max_out != 0 && max_out < bound) bound = max_out;
    if (n > bound) return -3;                                // decompression bomb refused
    if (dict_id != 0 && payload_len < min_payload) return -3;   // no near-free dictionary restores
    return 0;
}

// `exact` (BOOM TINY only, lead decision 2026-11-21): the PPMd range decoder must read the payload to
// its last byte, else -1 (trailing bytes after the frame). The enveloped (2,0x27) frame passes false and
// keeps its old behaviour.
inline int decodePayload(uint64_t dict_id, const uint8_t* dict, size_t dict_len,
                         const uint8_t* payload, size_t payload_len, uint64_t n,
                         uint64_t max_out, size_t min_payload, std::vector<uint8_t>& out,
                         bool exact = false) {
    const int c = checkPayload(dict_id, payload_len, n, max_out, min_payload);
    if (c != 0) return c;
    try {
        // Primed AND cold restore the cached snapshot (ppmd_dict_snapshot_cache.hpp): the snapshot and this
        // thread's arena are charged to the primed-model budget and the arena is enforced per symbol
        // (ffi 13900). -3 = refused by that cap, by name; -1 = a data error. `exact`: trailing bytes after
        // the payload are refused (-1), as the tip's 0x27 / TINY rule requires.
        out.clear();
        size_t used = 0;
        const int rc = boom::ppmdcache::decodePrimed(PPMD_ORDER, PPMD_MEM, dict, dict_len, payload, payload_len,
                                                     static_cast<size_t>(n), out, &used);
        if (rc != 0) { out.clear(); return rc; }
        if (exact && used != payload_len) { out.clear(); return -1; }   // trailing bytes after the frame
        return 0;
    } catch (...) { return -1; }
}

// Encode the PPMd payload; refuses (-3) what the decoder would refuse: a ratio past the
// amplification bound, or a dict-primed payload under min_payload.
inline int encodePayload(uint64_t dict_id, const uint8_t* dict, size_t dict_len,
                         const uint8_t* in, size_t n, size_t min_payload, std::vector<uint8_t>& payload) {
    if (n == 0) return -1;
    // through the cached snapshot, charged + enforced as the decode (byte-identical to ppmd7_encode_primed)
    const int r = boom::ppmdcache::encodePrimed(PPMD_ORDER, PPMD_MEM, dict, dict_len, in, n, payload);
    if (r != 0) { payload.clear(); return r; }
    const int c = checkPayload(dict_id, payload.size(), n, 0, min_payload);
    if (c != 0) { payload.clear(); return c; }
    return 0;
}

}  // namespace jpd
}  // namespace boom
