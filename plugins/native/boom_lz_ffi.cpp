/**
 * BOOM LZ FFI Implementation
 *
 * Wraps the header-only C++ Text LZ encoder/decoder (boom_lz.hpp) in a
 * simple C API suitable for consumption via ctypes, JNA, CGO, FFI, etc.
 */

#include "boom_lz_ffi.h"
#include <algorithm>
#include "boom/boom_lz.hpp"
#include "boom/lz_prefix_dict.hpp"
#include "boom/boom_lz_streaming.hpp"
#include "boom/boom_css_micro.hpp"
#include "boom/micro.hpp"
#include "boom/columnar_entropy.hpp"  // Columnar-E 0xC1/0xC9 decode (ffi 13800)
#include "boom/json_lz_turbo.hpp"
#include "boom/json_lz_turbo_encode.hpp"
#include "boom/boom.hpp"
#include "boom/boom_http.hpp"
#include "boom/ppmd_policy.hpp"  // shared PPMd inline-encode DoS policy (memcode + gate)
#include "quantum_inverse.hpp"
#include "bcn_shuffle.hpp"
#include "json_struct_ppmd.hpp"
#include "ppmd8/boom_ppmd8.h"   // vendored PPMd var.I decode driver (flag 0x1B, method 0x01)
#include "ppmd7/boom_ppmd7.h"   // vendored PPMd var.H decode driver (flag 0x1B, method 0x02)
#include "json_struct_ppmd_encode.hpp"
#include "primed_ppmd_text.hpp"
#include "ppmd_dict_snapshot_cache.hpp"  // 0x27/0x29 primed-model snapshot cache (ffi 12700)
#include "json_ppmd_dict.hpp"        // 0x27 stage without its envelope (shared with the TINY frame)
#include "tiny_frame.hpp"            // BOOM TINY frame decode, markers 0xA1-0xA4 (ffi 13900)
#include "boom/routing_c.h"     // generated: ppt28-interactive requestPath (mode 2 pruning knobs)

// The request-path prune modes routing_c.h names must be the codec's own values.
static_assert(BOOM_PPT_PRUNE_CASCADE == boom::ppt::PRUNE_CASCADE, "routing_c.h prune modes != codec");
static_assert(BOOM_PPT_PRUNE_NO_LRD == boom::ppt::PRUNE_NO_LRD, "routing_c.h prune modes != codec");
static_assert(BOOM_PPT_PRUNE_CASCADE_NO_LRD == boom::ppt::PRUNE_CASCADE_NO_LRD, "routing_c.h prune modes != codec");
static_assert(BOOM_PPT_PRUNE_TF0 == boom::ppt::PRUNE_TF0, "routing_c.h prune modes != codec");

#include <climits>
#include <cstring>
#include <cmath>
#include <cstdlib>
#include <cstdio>
#include <string_view>
#include <cstdint>
#include <string>
#include <vector>
#include <memory>
#include <stdexcept>
#include <optional>
#include <zstd.h>
#include <lzma.h>
#include <brotli/encode.h>
#include <brotli/decode.h>

// ── Internal helpers for the BC7 lossless tournament (sub-formats 0x0C/0x07/0x0D)
//
// These mirror boom-quantum-compressor bindings/rust/src/compress.rs so the
// Rust/WASM quantum::decompress() can round-trip C++-produced payloads.
namespace {

// Wire constants (match Rust compress.rs).
constexpr uint8_t STANDALONE_DDS_SUB_ENGINE = 0x70;
constexpr uint8_t STANDALONE_DDS_VERSION    = 0x01;
constexpr uint8_t SUBFMT_POSITIONAL         = 0x06;
constexpr uint8_t SUBFMT_BC7_BUCKETED       = 0x07;
constexpr uint8_t SUBFMT_RAW_XZ9            = 0x0C;
constexpr uint8_t SUBFMT_ALGA_BROTLI        = 0x0D;
constexpr uint8_t BLER_THRESHOLD_LOSSLESS   = 0x00;
// Quantum header: strategy ENGINE (0x0D) in high nibble, ZSTD (0x01) low nibble.
constexpr uint8_t QUANTUM_COMBINED_ENGINE_ZSTD = 0xD1;

// <generated:quantum-amplification> DO NOT EDIT - scripts/generate-quantum-markers.mjs writes this from docs/plans/quantum-marker-registry.json `amplification` (MEASURED).
constexpr size_t kQuantumAmpHardCap = 268435456;
constexpr size_t kQuantumAmpK = 16384;
constexpr size_t kQuantumAmpKDds = 131072;
constexpr size_t kQuantumAmpWindowFloor = 8388608;
constexpr size_t kQuantumAmpXzMemlimitFloor = 69206016;
constexpr bool kQuantumAmpFcsRequired = true;
constexpr size_t kQuantumBrowserHardCap = 16777216;
// </generated:quantum-amplification>

// The Quantum decompression-amplification budget: min(hard cap, k x payload bytes),
// overflow-safe. k = kQuantumAmpK for every strategy, kQuantumAmpKDds for 0x0d 0x70 only.
inline size_t quantum_amp_budget(size_t payload, size_t k) {
    return payload > kQuantumAmpHardCap / k ? kQuantumAmpHardCap
                                            : std::min(kQuantumAmpHardCap, payload * k);
}

// "BOOM" magic present (any version/flag). Used to tell "another BOOM mode"
// (-2) apart from "not BOOM / corrupt" (-1) in the text decoders.
inline bool has_boom_magic(const unsigned char* d, int n) {
    return n >= 6 && d[0] == 0x42 && d[1] == 0x4F && d[2] == 0x4F && d[3] == 0x4D;
}

// ── THE CAPACITY GUARD, shared by every (out, out_capacity, out_len) entry point ──
//
// This ABI reports sizes as `int`, and the obvious guard
//
//     if (static_cast<int>(result.size()) > out_capacity) { ... return -1; }
//     std::memcpy(out, result.data(), result.size());
//
// is an UNBOUNDED HEAP WRITE. `result.size()` is a size_t; past INT_MAX the cast is
// implementation-defined and in practice wraps NEGATIVE, so the comparison is false,
// the guard is skipped, and the memcpy then runs with the full untruncated size_t
// length. That pattern was at fourteen sites in this file until 2026-11-09.
//
// It is not theoretical: these entry points are what every server module (nginx,
// Apache, lighttpd, LiteSpeed, IIS, Tomcat, Jetty, gunicorn, puma, Caddy and the five
// proxies) calls on UNTRUSTED NETWORK FRAMES, this library is distributed publicly
// through boom-format releases, and no decoder here bounds its output against its
// input - an ordinary decompression-bomb shape reaches 2 GB.
//
// Two rules:
//   * every entry point must already have refused `out_capacity <= 0`, because
//     `static_cast<size_t>(out_capacity)` below depends on it;
//   * a needed size over INT_MAX reports `*out_len = 0`, NOT a truncated value. The
//     size is not representable in this ABI, and a truncated figure would make the
//     caller allocate too little and come straight back. `*out_len = 0` rather than a
//     needed size is already how this library distinguishes the Quantum store-guard
//     -1 from the capacity -1 (CLAUDE.md), so the convention is consistent.
//
// Prefer refusing BEFORE decoding wherever the frame declares its output length - see
// boom_declared_text_size below and the call sites that use it. This is the backstop
// for the formats that declare nothing.
inline int boom_ffi_fits(size_t n, int out_capacity, int* out_len) {
    if (n > static_cast<size_t>(INT_MAX)) {
        *out_len = 0;
        return -1;
    }
    if (n > static_cast<size_t>(out_capacity)) {
        *out_len = static_cast<int>(n);   // the size the caller needs
        return -1;
    }
    return 0;
}

/** boom_ffi_fits plus the copy, for the common single-buffer case. */
inline int boom_ffi_emit(const void* src, size_t n,
                         void* out, int out_capacity, int* out_len) {
    const int rc = boom_ffi_fits(n, out_capacity, out_len);
    if (rc != 0) return rc;
    if (n > 0) std::memcpy(out, src, n);
    *out_len = static_cast<int>(n);
    return 0;
}

/**
 * The DECLARED output size of a BOOM text envelope: a LEB128 varint at offset 6
 * (flags 0x01 Text LZ and 0x06 Stored Text both carry one).
 *
 * Reading it lets boom_text_decode refuse a decompression bomb BEFORE the decoder
 * allocates the buffer it declares, which is the difference between an early -1 and a
 * 2 GB allocation. Returns false when the varint is absent or truncated, in which case
 * the caller falls back to the post-decode guard.
 */
/** boom_text_decode's input-tied bound on a declared size: max(FLOOR, K x input). */
constexpr uint64_t BOOM_TEXT_DECLARED_K = 1024;
constexpr uint64_t BOOM_TEXT_DECLARED_FLOOR = 65536;

inline bool boom_declared_text_size(const unsigned char* d, int n, uint64_t* declared) {
    if (n < 7) return false;
    uint64_t v = 0;
    int shift = 0;
    for (int i = 6; i < n; ++i) {
        v |= static_cast<uint64_t>(d[i] & 0x7F) << shift;
        if ((d[i] & 0x80) == 0) { *declared = v; return true; }
        shift += 7;
        if (shift > 63) return false;
    }
    return false;
}

void write_varint(std::vector<uint8_t>& out, uint64_t v) {
    while (v >= 0x80) {
        out.push_back((uint8_t)((v & 0x7F) | 0x80));
        v >>= 7;
    }
    out.push_back((uint8_t)v);
}

// Read a LEB128 varint. Returns false on truncation/overflow.
bool read_varint(const uint8_t* data, size_t len, size_t& pos, uint64_t& out) {
    uint64_t result = 0;
    uint32_t shift = 0;
    while (true) {
        if (pos >= len) return false;
        uint8_t b = data[pos++];
        result |= (uint64_t)(b & 0x7F) << shift;
        if ((b & 0x80) == 0) break;
        shift += 7;
        if (shift > 63) return false;
    }
    out = result;
    return true;
}

// BC7-tuned LZMA2 (#283): preset 9|extreme, lc=0, lp=0, pb=4, nice_len=273,
// BinaryTree4 match finder, normal mode. Produces a standard .xz container
// with CRC32 check — identical params to the Rust xz2 path, so decode reads
// the filter properties back from the LZMA2 header automatically.
bool xz_compress_tuned(const uint8_t* data, size_t len, std::vector<uint8_t>& out) {
    lzma_options_lzma opt;
    if (lzma_lzma_preset(&opt, 9 | LZMA_PRESET_EXTREME)) return false;
    opt.lc = 0;
    opt.lp = 0;
    opt.pb = 4;
    opt.nice_len = 273;
    opt.mf = LZMA_MF_BT4;
    opt.mode = LZMA_MODE_NORMAL;

    lzma_filter filters[2];
    filters[0].id = LZMA_FILTER_LZMA2;
    filters[0].options = &opt;
    filters[1].id = LZMA_VLI_UNKNOWN;
    filters[1].options = nullptr;

    lzma_stream strm = LZMA_STREAM_INIT;
    if (lzma_stream_encoder(&strm, filters, LZMA_CHECK_CRC32) != LZMA_OK) {
        lzma_end(&strm);
        return false;
    }

    size_t cap = lzma_stream_buffer_bound(len);
    out.resize(cap);
    strm.next_in = data;
    strm.avail_in = len;
    strm.next_out = out.data();
    strm.avail_out = out.size();
    lzma_ret ret;
    do {
        ret = lzma_code(&strm, LZMA_FINISH);
        if (ret != LZMA_OK && ret != LZMA_STREAM_END) {
            lzma_end(&strm);
            return false;
        }
    } while (ret != LZMA_STREAM_END);
    out.resize(out.size() - strm.avail_out);
    lzma_end(&strm);
    return true;
}

// Decode a standard .xz stream (any filter properties; reads lc/lp/pb back).
// Bounded stream decoders for the standalone-DDS (0x70) inverse. Return 0 ok, -1 corrupt,
// -3 the amplification bound: output past `cap`, or (xz) a declared dictionary needing more
// decoder memory than max(cap, kQuantumAmpXzMemlimitFloor) - the floor is what the encoder's
// own preset 9e needs (64 MiB dictionary, measured 65 MiB), so a frame cannot buy more.
int xz_decompress_plain(const uint8_t* data, size_t len, std::vector<uint8_t>& out, size_t cap) {
    lzma_stream strm = LZMA_STREAM_INIT;
    if (lzma_stream_decoder(&strm, (uint64_t)std::max(cap, kQuantumAmpXzMemlimitFloor), 0) != LZMA_OK) {
        lzma_end(&strm);
        return -1;
    }
    out.clear();
    strm.next_in = data;
    strm.avail_in = len;
    uint8_t buf[65536];
    lzma_ret ret;
    do {
        strm.next_out = buf;
        strm.avail_out = sizeof(buf);
        ret = lzma_code(&strm, LZMA_FINISH);
        if (ret == LZMA_MEMLIMIT_ERROR) { lzma_end(&strm); return -3; }
        if (ret != LZMA_OK && ret != LZMA_STREAM_END) {
            lzma_end(&strm);
            return -1;
        }
        const size_t got = sizeof(buf) - strm.avail_out;
        if (got > cap - out.size()) { lzma_end(&strm); return -3; }
        out.insert(out.end(), buf, buf + got);
    } while (ret != LZMA_STREAM_END);
    lzma_end(&strm);
    return 0;
}

// Brotli quality 11, window bits 22, default mode (matches Rust brotli writer).
bool brotli_compress_q11(const uint8_t* data, size_t len, std::vector<uint8_t>& out) {
    size_t cap = BrotliEncoderMaxCompressedSize(len);
    if (cap == 0) cap = len + 1024;
    out.resize(cap);
    size_t encoded = cap;
    BROTLI_BOOL ok = BrotliEncoderCompress(
        11, 22, BROTLI_MODE_GENERIC,
        len, data, &encoded, out.data());
    if (!ok) return false;
    out.resize(encoded);
    return true;
}

int brotli_decompress_plain(const uint8_t* data, size_t len, std::vector<uint8_t>& out, size_t cap) {
    out.clear();
    BrotliDecoderState* st = BrotliDecoderCreateInstance(nullptr, nullptr, nullptr);
    if (!st) return -1;
    const uint8_t* next_in = data;
    size_t avail_in = len;
    uint8_t buf[65536];
    BrotliDecoderResult r;
    do {
        uint8_t* next_out = buf;
        size_t avail_out = sizeof(buf);
        r = BrotliDecoderDecompressStream(st, &avail_in, &next_in,
                                          &avail_out, &next_out, nullptr);
        if (r == BROTLI_DECODER_RESULT_ERROR) {
            BrotliDecoderDestroyInstance(st);
            return -1;
        }
        const size_t got = sizeof(buf) - avail_out;
        if (got > cap - out.size()) { BrotliDecoderDestroyInstance(st); return -3; }
        out.insert(out.end(), buf, buf + got);
    } while (r != BROTLI_DECODER_RESULT_SUCCESS &&
             r != BROTLI_DECODER_RESULT_NEEDS_MORE_INPUT);
    bool done = (r == BROTLI_DECODER_RESULT_SUCCESS);
    BrotliDecoderDestroyInstance(st);
    return done ? 0 : -1;
}

// zstd level 21 with LDM, matching the Rust zstd_compress(data, 21) path used
// by the bucketed-shuffle candidate (sub-format 0x07).
//
// THE CONTENT CHECKSUM IS ON, and this is why it is ZSTD_compress2 on an
// explicit context rather than the one-line ZSTD_compress: the simple API has
// no way to set the flag. A Quantum payload carries NO integrity check of its
// own, and the measured consequence is not theoretical - on dictionary-backed
// bodies 27% and 21% of single-byte flips decoded to WRONG OUTPUT WITH NO
// ERROR, none of them benign. The frame's 4-byte checksum took 42 such silent
// misreads to 0.
//
// EMIT ONLY. No decoder here REQUIRES a checksum: every payload emitted before
// this change has none, including all six committed quantum fixtures, so
// requiring one would reject them all and needs an accept-old window like the
// deprecated-flag rule. zstd verifies the checksum when present and ignores its
// absence, so turning it on is backward compatible in both directions.
bool zstd_compress_level(const uint8_t* data, size_t len, int level,
                         std::vector<uint8_t>& out) {
    size_t cap = ZSTD_compressBound(len);
    out.resize(cap);
    ZSTD_CCtx* cctx = ZSTD_createCCtx();
    if (!cctx) return false;
    ZSTD_CCtx_setParameter(cctx, ZSTD_c_compressionLevel, level);
    ZSTD_CCtx_setParameter(cctx, ZSTD_c_checksumFlag, 1);
    size_t r = ZSTD_compress2(cctx, out.data(), cap, data, len);
    ZSTD_freeCCtx(cctx);
    if (ZSTD_isError(r)) return false;
    out.resize(r);
    return true;
}

// fcsRequired (registry amplification.fcsRequired): every ZSTD decode in this library - here
// and detail::zstdInflate in quantum_inverse.hpp - is ONE-SHOT into a buffer sized from the
// frame's declared Frame_Content_Size, and refuses a frame without one. That is fcsRequired by
// construction; there is no streaming path that could honour `false`. So the registry value is
// asserted, not branched on: flipping it must break this build, not be silently ignored.
static_assert(kQuantumAmpFcsRequired,
              "registry fcsRequired=false, but libboom_lz can only decode a ZSTD frame that declares its size");

int zstd_decompress_plain(const uint8_t* data, size_t len, std::vector<uint8_t>& out, size_t cap) {
    unsigned long long content = ZSTD_getFrameContentSize(data, len);
    if (content == ZSTD_CONTENTSIZE_ERROR || content == ZSTD_CONTENTSIZE_UNKNOWN) {
        return -1;
    }
    if (content > (unsigned long long)cap) return -3;   // declared size past the bound
    // One-shot decode straight into the sized buffer; the window is capped all the same
    // (log2 of max(cap, floor), rounded up) so a declared window cannot exceed it.
    int wlog = 10;
    while (wlog < 31 && ((size_t)1 << wlog) < std::max(cap, kQuantumAmpWindowFloor)) ++wlog;
    out.resize((size_t)content);
    ZSTD_DCtx* dctx = ZSTD_createDCtx();
    if (!dctx) return -1;
    ZSTD_DCtx_setParameter(dctx, ZSTD_d_windowLogMax, wlog);
    size_t r = ZSTD_decompressDCtx(dctx, out.data(), out.size(), data, len);
    ZSTD_freeDCtx(dctx);
    if (ZSTD_isError(r)) return -1;
    out.resize(r);
    return 0;
}

// Build the standalone-DDS inner payload (after the 2-byte Quantum header).
// Layout: version, sub_format, bcn_byte, bler_threshold, varint hdr_len,
//         hdr bytes, varint payload_len, payload bytes.
std::vector<uint8_t> build_dds_payload(uint8_t sub_format, uint8_t bcn_byte,
                                       const uint8_t* header, size_t header_len,
                                       const std::vector<uint8_t>& compressed) {
    std::vector<uint8_t> p;
    p.reserve(4 + 5 + header_len + compressed.size());
    p.push_back(STANDALONE_DDS_VERSION);
    p.push_back(sub_format);
    p.push_back(bcn_byte);
    p.push_back(BLER_THRESHOLD_LOSSLESS);
    write_varint(p, header_len);
    p.insert(p.end(), header, header + header_len);
    write_varint(p, compressed.size());
    p.insert(p.end(), compressed.begin(), compressed.end());
    return p;
}

} // namespace

// ── Compact JSON writer for boom_binary_decode() ───────────────────────────
// Numbers use the shortest round-trip representation (std::to_chars) so
// float32-packed values print exactly like JS/Python (0.1 -> "0.1"). Binary
// values have no JSON form and are emitted as base64 strings.
#include <charconv>
namespace boom_ffi_json {
    static void write_string(const std::string& sv, std::string& out) {
        static const char* HEX = "0123456789abcdef";
        out.push_back('"');
        for (unsigned char c : sv) {
            switch (c) {
                case '"':  out += "\\\""; break;
                case '\\': out += "\\\\"; break;
                case '\b': out += "\\b";  break;
                case '\f': out += "\\f";  break;
                case '\n': out += "\\n";  break;
                case '\r': out += "\\r";  break;
                case '\t': out += "\\t";  break;
                default:
                    if (c < 0x20) { out += "\\u00"; out.push_back(HEX[c >> 4]); out.push_back(HEX[c & 15]); }
                    else out.push_back((char)c);
            }
        }
        out.push_back('"');
    }
    static void write_base64(const std::vector<uint8_t>& b, std::string& out) {
        static const char* T = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
        out.push_back('"');
        size_t i = 0;
        for (; i + 2 < b.size(); i += 3) {
            uint32_t v = (b[i] << 16) | (b[i+1] << 8) | b[i+2];
            out.push_back(T[(v >> 18) & 63]); out.push_back(T[(v >> 12) & 63]);
            out.push_back(T[(v >> 6) & 63]);  out.push_back(T[v & 63]);
        }
        if (i + 1 == b.size()) {
            uint32_t v = b[i] << 16;
            out.push_back(T[(v >> 18) & 63]); out.push_back(T[(v >> 12) & 63]); out += "==";
        } else if (i + 2 == b.size()) {
            uint32_t v = (b[i] << 16) | (b[i+1] << 8);
            out.push_back(T[(v >> 18) & 63]); out.push_back(T[(v >> 12) & 63]);
            out.push_back(T[(v >> 6) & 63]); out.push_back('=');
        }
        out.push_back('"');
    }
    static void write_double(double d, std::string& out) {
        if (std::isnan(d) || std::isinf(d)) { out += "null"; return; }   // JSON has no NaN/Inf (JSON.stringify -> null)
        // Shortest representation that round-trips (libc++ on Apple clang 14
        // has no floating-point std::to_chars): try 15, 16, then 17 digits.
        char buf[40];
        for (int prec = 15; prec <= 17; prec++) {
            int n = std::snprintf(buf, sizeof(buf), "%.*g", prec, d);
            if (n > 0 && (prec == 17 || std::strtod(buf, nullptr) == d)) { out.append(buf, (size_t)n); break; }
        }
        // integral doubles print as "3" via %g — matches JSON.stringify(3.0) === "3"
    }
    static void write(const boom::Value& v, std::string& out) {
        if (v.isNull())        { out += "null"; }
        else if (v.isBool())   { out += v.get<bool>() ? "true" : "false"; }
        else if (v.isInt())    { char b[24]; auto r = std::to_chars(b, b + 24, v.get<int64_t>()); out.append(b, (size_t)(r.ptr - b)); }
        else if (v.isUint())   { char b[24]; auto r = std::to_chars(b, b + 24, v.get<uint64_t>()); out.append(b, (size_t)(r.ptr - b)); }
        else if (v.isDouble()) { write_double(v.get<double>(), out); }
        else if (v.isString()) { write_string(v.get<std::string>(), out); }
        else if (v.isBinary()) { write_base64(v.get<boom::Binary>(), out); }
        else if (v.isArray()) {
            out.push_back('[');
            bool first = true;
            for (const boom::Value& e : v.get<boom::Array>()) { if (!first) out.push_back(','); first = false; write(e, out); }
            out.push_back(']');
        }
        else if (v.isObject()) {
            out.push_back('{');
            bool first = true;
            for (const auto& kv : v.get<boom::Object>()) {
                if (!first) out.push_back(','); first = false;
                write_string(kv.first, out); out.push_back(':'); write(kv.second, out);
            }
            out.push_back('}');
        }
        else out += "null";
    }
}

// ---------------------------------------------------------------------------
// Quantum "minimal" RAW+ZSTD path, shared by flag 0x26 (BOOM Binary) and
// flag 0x25 (JSON).
//
// The 19-engine Quantum tournament (JSONH, BWT+MTF, URL dedup, archetype /
// domain / pattern dictionaries) lives in a separate library and is NOT linked
// here — see boom_quantum_encode_json's header comment for why. What this file
// can emit and invert on its own is the tournament's simplest legal strategy:
//   strategy RAW (0x5) + compressor ZSTD (0x1) == combined marker 0x51
// which is plain ZSTD over the untransformed input, no dictionary. Every
// existing Quantum decoder (the browser extensions' fzstd path, the Rust/WASM
// quantum::decompress(), and boom_quantum_decode_* below) round-trips it.
//
// Wire layout (identical for both flags, only byte 5 differs):
//   [0..3] "BOOM"  [4] 0x01  [5] flag  [6] 0x51  [7..] ZSTD frame
// ---------------------------------------------------------------------------
// Anonymous outer namespace: internal linkage, so these helpers never appear
// as exported symbols in the shared library.
namespace { namespace boom_ffi_quantum {

constexpr unsigned char MARKER_RAW_ZSTD = 0x51;  // strategy RAW<<4 | ZSTD

int decode_quantum(unsigned char flag, const unsigned char* data, int data_len,
                   unsigned char* out, int out_capacity, int* out_len);  // below

int encode_raw_zstd(unsigned char flag,
                    const unsigned char* input, int input_len,
                    unsigned char* out, int out_capacity, int* out_len)
{
    if (!input || input_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }
    // BROWSER HARD CAP (registry amplification.browserHardCap, generated above). The
    // extensions' bounded WASM decoder refuses a Quantum plaintext larger than this, so a
    // frame over it is one a browser can never read. Refuse it HERE, with the store guard's
    // exact shape (-1, *out_len = 0: "send the body uncompressed / pick another encoding"),
    // rather than emit it. Plaintext = input for marker 0x51 (raw + zstd, no transform).
    if ((size_t)input_len > kQuantumBrowserHardCap) {
        *out_len = 0;
        return -1;
    }

    try {
        size_t max_out = ZSTD_compressBound((size_t)input_len);
        std::vector<uint8_t> compressed(max_out);

        ZSTD_CCtx* cctx = ZSTD_createCCtx();
        if (!cctx) return -1;
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_compressionLevel, 21);
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_windowLog, 27);
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_enableLongDistanceMatching, 1);
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_ldmHashLog, 24);
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_ldmMinMatch, 64);
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_ldmBucketSizeLog, 3);
        // 4 bytes of integrity for a format that otherwise has none. See
        // zstd_compress_level above for the measurement and for why this is
        // emit-only: no decoder requires it, so older payloads still decode.
        // NOTE the interaction with the store guard below - +4 B can tip a
        // marginal payload into "compression did not shrink the input", which
        // is the correct answer, not a regression.
        ZSTD_CCtx_setParameter(cctx, ZSTD_c_checksumFlag, 1);
        size_t comp_size = ZSTD_compress2(cctx, compressed.data(), max_out,
                                           input, (size_t)input_len);
        ZSTD_freeCCtx(cctx);
        if (ZSTD_isError(comp_size)) return -1;

        // BOOM header (6) + strategy marker (1) + ZSTD payload
        size_t total = 6 + 1 + comp_size;
        if (int rc = boom_ffi_fits(total, out_capacity, out_len); rc != 0) return rc;
        // Never emit a "compressed" form that is >= the input: callers must
        // fall back to the uncompressed body (CLAUDE.md server strategy).
        if (total >= (size_t)input_len) return -1;

        out[0] = 0x42; out[1] = 0x4F;
        out[2] = 0x4F; out[3] = 0x4D;
        out[4] = 0x01; out[5] = flag;
        out[6] = MARKER_RAW_ZSTD;
        std::memcpy(out + 7, compressed.data(), comp_size);

        // ENCODER SELF-CHECK: emit only what the fleet decoder accepts (the same
        // amplification bound, decode_quantum). A frame it would refuse - real data past
        // K x payload bytes - is -1 with *out_len = 0, the store-guard answer: send the
        // body uncompressed. Never a frame some decoder refuses.
        std::vector<unsigned char> check((size_t)input_len);
        int got = 0;
        if (decode_quantum(flag, out, (int)total, check.data(), input_len, &got) != 0 ||
            got != input_len || std::memcmp(check.data(), input, (size_t)input_len) != 0) {
            *out_len = 0;
            return -1;
        }
        *out_len = (int)total;
        return 0;
    } catch (...) {
        return -1;
    }
}

// ── The registered trained-dictionary provider ─────────────────────────────
// Two strategies and one compressor compress against a trained side dictionary
// the payload does not carry. That set is large and distributed separately, so
// this library does not go looking for it: a host registers a provider through
// boom_quantum_set_dict_provider. With none registered those markers return -2,
// which is exactly what they returned before this decoder existed - capability
// is only ever added here, never removed.
//
// Deliberately a plain global rather than thread-local: a provider is process
// configuration set once at startup, and every server module that calls this
// library does so from many threads. Registration is NOT thread-safe against a
// concurrent decode; register before serving.
boom::quantum::DictProvider g_dict_provider;

// Translate the header's status enum into this ABI's return codes. They are the
// same integers by construction (see InvStatus), so this is a guard against
// drift rather than a mapping table.
inline int to_rc(boom::quantum::InvStatus s) { return static_cast<int>(s); }

int decode_quantum(unsigned char flag,
                   const unsigned char* data, int data_len,
                   unsigned char* out, int out_capacity, int* out_len)
{
    // Minimum: 6-byte BOOM header + 1 marker byte + at least 1 payload byte.
    if (!data || data_len <= 7 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        // Validate BOOM header + the expected Quantum flag. A wrong envelope is
        // -1 (corrupt / not ours), NOT -2: -2 means "a Quantum marker this build
        // cannot invert", and conflating the two would tell a caller to go find
        // a fuller decoder for a frame that is simply not Quantum.
        if (data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F ||
            data[3] != 0x4D || data[4] != 0x01 || data[5] != flag) {
            return -1;
        }

        // DECOMPRESSION-AMPLIFICATION BOUND (CLAUDE.md; the fleet constant): the output is
        // capped at an INPUT-tied budget W = min(256 MiB, 1024 x Quantum payload bytes), not
        // at whatever capacity the caller offers. Before 1.18.0 the cap was the caller's
        // buffer, so an 18-byte frame declaring 512 MiB came back as "-1, need 536,870,896"
        // and a binding following the capacity protocol allocated it. Every stage of the
        // inverse is sized against max_output, so capping it at W bounds the whole chain;
        // a declared size past W is refused -3 with no size reported. (One-shot
        // ZSTD_decompressDCtx decodes straight into the sized buffer, so a declared window
        // allocates nothing extra.)
        const size_t payload = (size_t)data_len - 6;
        const size_t W = quantum_amp_budget(payload, kQuantumAmpK);
        std::vector<uint8_t> plain;
        boom::quantum::InvLimits limits;
        limits.max_output = std::min<size_t>((size_t)out_capacity, W);
        const boom::quantum::InvStatus st = boom::quantum::inverseDecodeBody(
            data + 6, payload, g_dict_provider, limits, plain);
        if (st == boom::quantum::InvStatus::Corrupt && limits.needed > W) {
            *out_len = 0;
            return to_rc(boom::quantum::InvStatus::LimitExceeded);   // amplification bound
        }
        if (st != boom::quantum::InvStatus::Ok) {
            // A declared size larger than the caller's buffer is the ordinary
            // capacity case: -1 with the size the caller needs, exactly as
            // boom_ffi_fits reports it, and as this entry point reported it
            // before the inverse transforms landed. Every other refusal writes
            // nothing and reports no size.
            if (st == boom::quantum::InvStatus::Corrupt && limits.needed > 0 &&
                limits.needed <= (size_t)INT_MAX) {
                *out_len = (int)limits.needed;
            } else {
                *out_len = 0;
            }
            return to_rc(st);
        }

        return boom_ffi_emit(plain.data(), plain.size(), out, out_capacity, out_len);
    } catch (const std::bad_alloc&) {
        *out_len = 0;
        return -1;
    } catch (...) {
        *out_len = 0;
        return -1;
    }
}

} } // namespace (anonymous)::boom_ffi_quantum

extern "C" {

int boom_text_encode(const char* text, int text_len, int quality,
                     unsigned char* out, int out_capacity, int* out_len)
{
    if (!text || text_len < 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        // Clamp quality to valid 1-11 range (matches streaming FFI; was unclamped).
        int q = quality;
        if (q < 1) q = 1;
        if (q > 11) q = 11;
        auto compressed = boom::lz::textEncode(
            reinterpret_cast<const uint8_t*>(text),
            static_cast<size_t>(text_len),
            q
        );

        return boom_ffi_emit(compressed.data(), compressed.size(),
                             out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_text_decode(const unsigned char* data, int data_len,
                     char* out, int out_capacity, int* out_len)
{
    if (!data || data_len < 6 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // A well-formed BOOM header carrying another mode (0x00 Binary Object,
    // 0x81 Streaming LZ, 0x26 Quantum, ...) is "not mine" (-2), not corrupt (-1),
    // so callers can route it to the matching decoder.
    if (has_boom_magic(data, data_len) &&
        !(data[4] == 0x02 && (data[5] == 0x01 || data[5] == 0x06))) {
        return -2;
    }

    // REFUSE BEFORE DECODING, AND FAIL CLOSED. The envelope declares its output
    // size as a varint at offset 6, and boom::lz::textDecode allocates exactly
    // that, so a crafted frame declaring 4 GB otherwise costs a 4 GB allocation
    // before any guard runs.
    //
    // This guard previously read `if (parsed && declared > INT_MAX)`, i.e. it let
    // an UNPARSEABLE varint fall through to the post-decode guard. That is a
    // parser differential and it defeats the guard with the exact input the guard
    // exists to stop: the post-decode check runs AFTER textDecode has allocated,
    // so a frame whose length varint is truncated or over-long (>10 continuation
    // bytes) skipped the pre-decode refusal entirely. Fixed 2026-11-09.
    //
    // A frame carrying BOOM magic with version 2 and flag 0x01/0x06 MUST have a
    // readable varint there, so an unreadable one is corrupt (-1), not "not mine".
    // Anything without that envelope is left to textDecode to classify, so this
    // cannot turn an existing -2 into a -1.
    const bool is_text_envelope =
        has_boom_magic(data, data_len) && data_len >= 7 &&
        data[4] == 0x02 && (data[5] == 0x01 || data[5] == 0x06);
    uint64_t declared = 0;
    const bool declared_ok = boom_declared_text_size(data, data_len, &declared);
    if (is_text_envelope && !declared_ok) {
        *out_len = 0;
        return -1;   // malformed length varint in a frame that must carry one
    }
    if (declared_ok && declared > static_cast<uint64_t>(INT_MAX)) {
        *out_len = 0;
        return -1;
    }
    // INPUT-TIED BOUND (php-ffi-outbuf N0, 2026-12-06). Under INT_MAX the declaration
    // used to be trusted, so an 811 B frame declaring 200,000,000 B decoded to 200 MB
    // of padding here and every binding was then told to allocate 200 MB
    // (pact/ffi-outbuf-vectors/ffi_outbuf_text_declared_huge). A text envelope may
    // now declare at most max(BOOM_TEXT_DECLARED_FLOOR, BOOM_TEXT_DECLARED_K x input)
    // bytes - K = 1024 is the library's 0x27 / 0x29 amplification factor; the
    // largest real Text LZ ratio among the 280 committed frames is 21.8x
    // (nginx-encoded/large.html) - and anything over it is a DECLARED LIMIT (-3),
    // refused before textDecode allocates a byte. *out_len = 0: no size to retry with.
    if (is_text_envelope &&
        declared > std::max<uint64_t>(BOOM_TEXT_DECLARED_FLOOR,
                                      BOOM_TEXT_DECLARED_K * static_cast<uint64_t>(data_len))) {
        *out_len = 0;
        return -3;
    }

    try {
        auto decoded = boom::lz::textDecode(
            reinterpret_cast<const uint8_t*>(data),
            static_cast<size_t>(data_len)
        );

        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_json_lz_turbo_decode(const unsigned char* data, int data_len,
                              char* out, int out_capacity, int* out_len)
{
    if (!data || data_len < 6 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // A well-formed BOOM header whose flag is NOT a JSON LZ Turbo flag (base nibble
    // != 0x16 after masking the mode bits) is "not mine" (-2), so callers can route
    // it to the matching decoder. A frame without BOOM magic is also -2.
    if (!(has_boom_magic(data, data_len) && (data[5] & 0x1F) == 0x16)) {
        return -2;
    }

    try {
        std::string decoded = boom::json_turbo::decode(
            reinterpret_cast<const unsigned char*>(data),
            static_cast<size_t>(data_len));
        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (...) {
        // Unsupported sub-mode, amplification refusal, or corrupt frame.
        *out_len = 0;
        return -1;
    }
}

int boom_json_lz_turbo_encode(const char* json, int json_len, int quality,
                              unsigned char* out, int out_capacity, int* out_len)
{
    if (!json || json_len < 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }
    try {
        // Direct sub-modes only (0x60 / 0x40), every candidate decode-verified before
        // it may win - see plugins/cpp/include/boom/json_lz_turbo_encode.hpp.
        std::vector<uint8_t> frame = boom::json_turbo::encode(
            std::string(json, static_cast<size_t>(json_len)), quality);
        return boom_ffi_emit(frame.data(), frame.size(), out, out_capacity, out_len);
    } catch (...) {
        *out_len = 0;
        return -1;
    }
}

int boom_json_lz_turbo_max_size(int input_len)
{
    // The frame is the 6-byte header + a <=10-byte varint + an inner Text LZ frame,
    // which the store guard caps at input + its own header (<= 16 bytes).
    if (input_len < 0) return 0;
    return input_len + 64;
}

int boom_text_max_size(int input_len)
{
    if (input_len < 0) return 0;

    // Same logic as boom_lz_max_compressed_size: MAX(input*2, input+2048)
    int min_overhead = 2048;
    int doubled = input_len * 2;
    int with_overhead = input_len + min_overhead;
    return doubled > with_overhead ? doubled : with_overhead;
}

int boom_quantum_encode_binary(const unsigned char* input, int input_len,
                               unsigned char* out, int out_capacity, int* out_len)
{
    return boom_ffi_quantum::encode_raw_zstd(0x26, input, input_len,
                                             out, out_capacity, out_len);
}

int boom_quantum_decode_binary(const unsigned char* data, int data_len,
                               unsigned char* out, int out_capacity, int* out_len)
{
    return boom_ffi_quantum::decode_quantum(0x26, data, data_len,
                                            out, out_capacity, out_len);
}

int boom_quantum_encode_json(const char* json_text, int json_len,
                             unsigned char* out, int out_capacity, int* out_len)
{
    return boom_ffi_quantum::encode_raw_zstd(
        0x25, reinterpret_cast<const unsigned char*>(json_text), json_len,
        out, out_capacity, out_len);
}

int boom_quantum_decode_json(const unsigned char* data, int data_len,
                             char* out, int out_capacity, int* out_len)
{
    return boom_ffi_quantum::decode_quantum(
        0x25, data, data_len,
        reinterpret_cast<unsigned char*>(out), out_capacity, out_len);
}

/**
 * Register the trained side-dictionary provider, or pass NULL to clear it.
 *
 * Two Quantum strategies and one compressor compress against a trained
 * dictionary the payload does not carry. That set is large and is distributed
 * separately from this library, so libboom_lz does not go looking for it: a
 * host supplies a callback that resolves (kind, index) to dictionary bytes.
 *
 *   kind  0 = the 16-entry set selected by the low nibble of the extra byte
 *         1 = the 90-entry set selected by the low 7 bits of the extra byte
 *   return 0 and set *out_dict / *out_dict_len on success, non-zero otherwise.
 *
 * The bytes must stay valid and unchanged for as long as decoding may run; the
 * provider is expected to hand back a cached, owned buffer and this library
 * never frees it.
 *
 * With NO provider registered, the markers that need one return -2 - which is
 * what they returned before any of this existed, so registering is purely
 * additive. Set it once at startup: registration is not synchronised against a
 * concurrent decode.
 *
 * Returns 0 always; present so a binding can detect the symbol. Gate on
 * boom_ffi_version() >= 10900.
 */
int boom_quantum_set_dict_provider(boom_quantum_dict_provider_fn fn, void* user_data)
{
    boom_ffi_quantum::g_dict_provider.fn =
        reinterpret_cast<boom::quantum::DictProviderFn>(fn);
    boom_ffi_quantum::g_dict_provider.user_data = user_data;
    return 0;
}

int boom_binary_encode(const char* json_text, int json_len,
                       unsigned char* out, int out_capacity, int* out_len)
{
    if (!json_text || json_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        std::string json(json_text, (size_t)json_len);

        // Parse JSON to BOOM Value using boom::Value::fromJSON (inline parser)
        boom::Value value = boom::http::parseJson(json);

        // Encode to BOOM Binary Object
        boom::Encoder encoder(true, 64);
        auto result = encoder.encode(value);

        return boom_ffi_emit(result.data(), result.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_binary_decode(const unsigned char* data, int data_len,
                       char* out, int out_capacity, int* out_len)
{
    if (!data || data_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // Inspect the header before decoding. Byte 5 is VERSION-QUALIFIED: only
    // (version 0x01, flag 0x00) and (version 0x01, flag 0x01 - the dictionary
    // variant Ruby emits by default) carry a Binary Object value tree at
    // offset 6. Without this check a Text LZ / streaming / Quantum body was
    // parsed as values and could return "null" with rc 0, which the caller
    // cannot tell apart from a null document. -2 = "not this format/flag",
    // the same convention boom_text_decode uses.
    if (data_len < 6 ||
        data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D) {
        return -2;
    }
    if (!boom::isBinaryObjectHeader(data[4], data[5])) {
        return -2;
    }

    try {
        boom::Decoder decoder(64);
        boom::Value value = decoder.decode(data, (size_t)data_len);
        std::string json;
        json.reserve((size_t)data_len * 2);
        boom_ffi_json::write(value, json);
        return boom_ffi_emit(json.data(), json.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_quantum_max_size(int input_len)
{
    if (input_len <= 0) return 128;
    return 7 + (int)ZSTD_compressBound((size_t)input_len) + 64;
}

int boom_text_encode_streaming(const char* text, int text_len, int quality,
                               unsigned char* out, int out_capacity, int* out_len)
{
    if (!text || text_len < 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        // Clamp quality to 1-11
        int q = quality;
        if (q < 1) q = 1;
        if (q > 11) q = 11;

        // Get appropriate block size for quality level (matches nginx)
        size_t block_size = boom::lz::streaming::getBlockSizeForQuality(q);

        // Create streaming encoder
        auto encoder = boom::lz::streaming::createStreamingEncoder(q, block_size);
        if (!encoder) {
            return -1;
        }

        // Write all input data
        int rc = boom::lz::streaming::streamingEncoderWrite(
            *encoder,
            reinterpret_cast<const uint8_t*>(text),
            static_cast<size_t>(text_len)
        );
        if (rc != 0) {
            return -1;
        }

        // Finish and get output (includes BOOM header with flag 0x81)
        auto result = boom::lz::streaming::streamingEncoderFinish(*encoder);

        return boom_ffi_emit(result.data(), result.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_streaming_threshold(void)
{
    return 10240;  // 10KB — matches nginx/Apache/lighttpd
}

int boom_text_decode_streaming(const unsigned char* data, int data_len,
                               char* out, int out_capacity, int* out_len)
{
    if (!data || data_len < 6 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // Valid BOOM header but not the streaming mode: let the caller route it.
    if (has_boom_magic(data, data_len) && !(data[4] == 0x02 && data[5] == 0x81)) {
        return -2;
    }

    try {
        auto decoded = boom::lz::streamingDecode(
            reinterpret_cast<const uint8_t*>(data),
            static_cast<size_t>(data_len)
        );

        // No pre-decode guard is possible here: the streaming block format declares no
        // total output size (each block carries its own header), so the post-decode
        // guard is the only one available.
        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_css_micro_encode(const char* css, int css_len,
                          unsigned char* out, int out_capacity, int* out_len)
{
    if (!css || css_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // The CSS Micro frame stores the original length in 2 bytes, so anything
    // over 65535 cannot be represented at all: "not this format" (-2), not a
    // failure. Callers should use Text LZ (flag 0x01) for larger CSS.
    if (css_len > 65535) {
        return -2;
    }

    try {
        // cssMicroEncodeBest runs both sub-formats and keeps the smaller:
        //   "CM" - static CSS dictionary only
        //   "CL" - static dictionary + LZ back-references
        auto encoded = boom::css::cssMicroEncodeBest(
            reinterpret_cast<const uint8_t*>(css),
            static_cast<size_t>(css_len)
        );

        return boom_ffi_emit(encoded.data(), encoded.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_css_micro_max_size(int input_len)
{
    if (input_len <= 0) return 64;
    // Worst case is alternating printable / non-printable bytes: a printable
    // byte costs 1, an isolated non-printable costs 3 (0xFF, len, byte). Bound
    // it at 2x + the 4-byte frame header + slack.
    return input_len * 2 + 64;
}

int boom_css_micro_decode(const unsigned char* data, int data_len,
                          char* out, int out_capacity, int* out_len)
{
    if (!data || data_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // Not "CM"/"CL": not a CSS Micro payload at all.
    if (!boom::isMicroEncoded(reinterpret_cast<const uint8_t*>(data),
                              static_cast<size_t>(data_len))) {
        return -2;
    }

    try {
        auto decoded = boom::cssMicroDecode(
            reinterpret_cast<const uint8_t*>(data),
            static_cast<size_t>(data_len)
        );

        // CSS Micro's own length field is 2 bytes (max 65535), so INT_MAX is
        // unreachable here - the shared guard is used anyway so no site in this file
        // carries the truncating comparison.
        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_bc7_encode_lossless(const unsigned char* input, int input_len,
                             unsigned char* out, int out_capacity, int* out_len)
{
    if (!input || input_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        const uint8_t* in = reinterpret_cast<const uint8_t*>(input);
        size_t len = (size_t)input_len;

        auto parsed = boom::bcn::parse_dds(in, len);
        if (!parsed) return -1;  // not a recognised BCn DDS
        boom::bcn::BcnFormat format = parsed->first;
        size_t header_len = parsed->second;
        if (header_len > len) return -1;
        const uint8_t* raw_payload = in + header_len;
        size_t raw_len = len - header_len;
        if (raw_len == 0) return -1;
        // Contract with the decoder: 0x70 carries only a payload EXACTLY the size its DDS
        // header declares (the decoder refuses anything else), so a DDS with trailing or
        // missing bytes is not this format - the caller sends it another way.
        auto declared = boom::bcn::dds_declared_payload_len(in, header_len);
        if (!declared || *declared != (uint64_t)raw_len) return -2;
        uint8_t bcn_byte = boom::bcn::bcn_format_to_byte(format);
        bool is_bc7 = (format == boom::bcn::BcnFormat::Bc7Join);

        // Collect tournament candidates. Each candidate's score is its inner
        // payload size + 2 (Quantum combined byte + extra_byte), matching the
        // Rust min_by_key header accounting.
        // Candidates in insertion order; the winner is the smallest that the fleet decoder
        // ACCEPTS (encoder self-check below), ties to the earliest - the old strict-`<` rule.
        std::vector<std::vector<uint8_t>> cands;
        auto consider = [&](std::vector<uint8_t>&& payload) { cands.push_back(std::move(payload)); };

        // Candidate 0x0C: raw xz-9e tuned (no shuffle) — the -9.41% winner.
        {
            std::vector<uint8_t> xz;
            if (xz_compress_tuned(raw_payload, raw_len, xz)) {
                consider(build_dds_payload(SUBFMT_RAW_XZ9, bcn_byte,
                                           in, header_len, xz));
            }
        }

        // BC7-only candidates require 16-byte alignment.
        if (is_bc7 && (raw_len % 16 == 0)) {
            auto bucketed = boom::bcn::shuffle_bc7_bucketed(raw_payload, raw_len);
            if (bucketed) {
                std::vector<uint8_t> wire = bucketed->to_bytes();

                // Candidate 0x07: Algorithm-A bucketed shuffle -> zstd-21.
                std::vector<uint8_t> z;
                if (zstd_compress_level(wire.data(), wire.size(), 21, z)) {
                    consider(build_dds_payload(SUBFMT_BC7_BUCKETED,
                                               boom::bcn::bcn_format_to_byte(
                                                   boom::bcn::BcnFormat::Bc7Join),
                                               in, header_len, z));
                }

                // Candidate 0x0D: Algorithm-A bucketed shuffle -> brotli-11.
                std::vector<uint8_t> br;
                if (brotli_compress_q11(wire.data(), wire.size(), br)) {
                    consider(build_dds_payload(SUBFMT_ALGA_BROTLI,
                                               boom::bcn::bcn_format_to_byte(
                                                   boom::bcn::BcnFormat::Bc7Join),
                                               in, header_len, br));
                }
            }
        }

        if (cands.empty()) return -1;
        std::vector<size_t> order(cands.size());
        for (size_t i = 0; i < order.size(); ++i) order[i] = i;
        std::stable_sort(order.begin(), order.end(),
                         [&](size_t a, size_t b) { return cands[a].size() < cands[b].size(); });

        // ENCODER SELF-CHECK (a safety net, not a different output): a candidate wins only
        // if boom_bc7_decode_lossless - the same bounds every fleet decoder applies - returns
        // the input byte-exact. A refused candidate is skipped and the next one wins, so this
        // encoder can never emit a frame the fleet refuses.
        std::vector<uint8_t> frame, check(len);
        for (size_t i : order) {
            frame.assign(2 + cands[i].size(), 0);
            frame[0] = QUANTUM_COMBINED_ENGINE_ZSTD;  // 0xD1
            frame[1] = STANDALONE_DDS_SUB_ENGINE;     // 0x70
            std::memcpy(frame.data() + 2, cands[i].data(), cands[i].size());
            int got = 0;
            if (boom_bc7_decode_lossless(frame.data(), (int)frame.size(), check.data(),
                                         (int)check.size(), &got) == 0 &&
                (size_t)got == len && std::memcmp(check.data(), in, len) == 0) {
                if (int rc = boom_ffi_fits(frame.size(), out_capacity, out_len); rc != 0) return rc;
                std::memcpy(out, frame.data(), frame.size());
                *out_len = (int)frame.size();
                return 0;
            }
        }
        return -1;
    } catch (...) {
        return -1;
    }
}

int boom_bc7_decode_lossless(const unsigned char* data, int data_len,
                             unsigned char* out, int out_capacity, int* out_len)
{
    // Min: 2-byte Quantum header + 4-byte inner header + varints.
    if (!data || data_len < 8 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    try {
        const uint8_t* d = reinterpret_cast<const uint8_t*>(data);
        size_t len = (size_t)data_len;

        // Quantum header: combined byte (ENGINE strategy) + extra_byte 0x70.
        uint8_t strategy = (d[0] >> 4) & 0x0F;
        if (strategy != 0x0D) return -1;            // not ENGINE
        if (d[1] != STANDALONE_DDS_SUB_ENGINE) return -1;

        const uint8_t* p = d + 2;
        size_t plen = len - 2;
        size_t pos = 0;

        if (plen < 4) return -1;
        uint8_t version = p[pos++];
        if (version != STANDALONE_DDS_VERSION) return -1;
        uint8_t sub_format = p[pos++];
        uint8_t bcn_byte = p[pos++];
        uint8_t bler_threshold = p[pos++];

        bool is_positional = (sub_format == SUBFMT_POSITIONAL);
        bool is_bucketed   = (sub_format == SUBFMT_BC7_BUCKETED);
        bool is_raw_xz9    = (sub_format == SUBFMT_RAW_XZ9);
        bool is_alga_brotli= (sub_format == SUBFMT_ALGA_BROTLI);
        if (!is_positional && !is_bucketed && !is_raw_xz9 && !is_alga_brotli) {
            return -2;  // includes lossy BLER sub-formats 0x0B/0x0E/0x0F
        }
        // All lossless sub-formats this decoder handles use threshold 0.
        if (bler_threshold != 0) return -2;

        auto format = boom::bcn::byte_to_bcn_format(bcn_byte);
        if (!format) return -1;
        if ((is_bucketed || is_alga_brotli) &&
            *format != boom::bcn::BcnFormat::Bc7Join) {
            return -1;
        }

        uint64_t header_len64;
        if (!read_varint(p, plen, pos, header_len64)) return -1;
        size_t header_len = (size_t)header_len64;
        if (pos + header_len > plen) return -1;
        const uint8_t* header_bytes = p + pos;
        pos += header_len;

        // AMPLIFICATION (0x70 only, kQuantumAmpKDds): the texture size comes from the DDS
        // header's DIMENSIONS and is refused here, before anything is decoded or allocated,
        // past min(256 MiB, K_DDS x frame bytes); the decoded payload must then EQUAL it.
        auto declared64 = boom::bcn::dds_declared_payload_len(header_bytes, header_len);
        if (!declared64) return -1;
        const size_t dds_cap = quantum_amp_budget(len, kQuantumAmpKDds);
        if (*declared64 > (uint64_t)dds_cap || header_len > dds_cap - (size_t)*declared64) {
            *out_len = 0;
            return -3;
        }
        const size_t declared = (size_t)*declared64;
        // Every inner stage is capped at the EXACT size the header implies - the texture, or
        // for the bucketed 0x07 (zstd) / 0x0D (brotli) the BC7B wire (36 + one mode byte per
        // 16-byte block + the blocks) - never at the wider K_DDS allowance, which only ADMITS
        // the frame. A ZSTD inner frame declaring any other size is refused -3 before decoding.
        const size_t inner_cap = (is_bucketed || is_alga_brotli)
                                     ? 36 + declared + declared / 16
                                     : declared;
        if (inner_cap > dds_cap) { *out_len = 0; return -3; }

        uint64_t inner_len64;
        if (!read_varint(p, plen, pos, inner_len64)) return -1;
        size_t inner_len = (size_t)inner_len64;
        if (pos + inner_len > plen) return -1;
        const uint8_t* inner = p + pos;

        std::vector<uint8_t> raw_payload;
        if (is_raw_xz9) {
            if (int rc = xz_decompress_plain(inner, inner_len, raw_payload, inner_cap); rc != 0) {
                *out_len = 0;
                return rc;
            }
        } else if (is_alga_brotli) {
            std::vector<uint8_t> wire;
            if (int rc = brotli_decompress_plain(inner, inner_len, wire, inner_cap); rc != 0) {
                *out_len = 0;
                return rc;
            }
            if (!boom::bcn::unshuffle_bc7_bucketed(wire.data(), wire.size(),
                                                   raw_payload)) {
                return -1;
            }
        } else {
            std::vector<uint8_t> inner_dec;
            const unsigned long long fcs = ZSTD_getFrameContentSize(inner, inner_len);
            if (fcs != ZSTD_CONTENTSIZE_ERROR && fcs != ZSTD_CONTENTSIZE_UNKNOWN &&
                fcs != (unsigned long long)inner_cap) {
                *out_len = 0;
                return -3;
            }
            if (int rc = zstd_decompress_plain(inner, inner_len, inner_dec, inner_cap); rc != 0) {
                *out_len = 0;
                return rc;
            }
            if (is_bucketed) {
                if (!boom::bcn::unshuffle_bc7_bucketed(
                        inner_dec.data(), inner_dec.size(), raw_payload)) {
                    return -1;
                }
            } else {  // positional shuffle (sub-format 0x06)
                if (!boom::bcn::unshuffle(*format, inner_dec.data(),
                                          inner_dec.size(), raw_payload)) {
                    return -1;
                }
            }
        }

        if (raw_payload.size() != declared) return -1;   // contradicts its own header
        size_t total = header_len + raw_payload.size();
        if (int rc = boom_ffi_fits(total, out_capacity, out_len); rc != 0) return rc;
        std::memcpy(out, header_bytes, header_len);
        std::memcpy(out + header_len, raw_payload.data(), raw_payload.size());
        *out_len = (int)total;
        return 0;
    } catch (...) {
        return -1;
    }
}

int boom_bc7_max_size(int input_len)
{
    if (input_len <= 0) return 256;
    // xz bound + framing headroom; xz can expand on incompressible data.
    size_t bound = lzma_stream_buffer_bound((size_t)input_len);
    return (int)(bound + (size_t)input_len + 256);
}

// ---------------------------------------------------------------------------
// BOOM Micro (self-framed, header byte 0xB1 / 0xB9) - the sub-2 KB JSON codec
//
// Header-only C++ port in boom/micro.hpp, byte-identical to the JavaScript
// reference (src/micro) and to the Python port over all 156 files of
// benchmarks/micro-json/corpus. Exposed here so the FFI languages (Go/CGO,
// Java/JNA, Python/ctypes, Ruby/Fiddle, ...) inherit BOOM Micro without each
// hand-porting an arithmetic coder and a 30 KB trained-table container - the
// same reason boom_css_micro_encode exists.
// ---------------------------------------------------------------------------

int boom_micro_encode(const char* json, int json_len,
                      unsigned char* out, int out_capacity, int* out_len)
{
    if (!json || json_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // A frame declares its original length in an LEB128 field capped at
    // MICRO_MAX_LENGTH; an input longer than that cannot be expressed at all:
    // "not this format" (-2), not a failure. (Unreachable through an int
    // parameter, since INT_MAX == MICRO_MAX_LENGTH; kept so the contract is
    // stated rather than implied.)
    if (static_cast<long long>(json_len) > 0x7fffffffLL) {
        return -2;
    }

    try {
        // The encoder never throws on well-formed arguments: input it cannot
        // code falls back to the STORED form, so the result is at most
        // json_len + 9 bytes.
        const std::vector<uint8_t> encoded = boom::micro::microEncode(
            reinterpret_cast<const uint8_t*>(json), static_cast<size_t>(json_len));

        return boom_ffi_emit(encoded.data(), encoded.size(), out, out_capacity, out_len);
    } catch (...) {
        return -1;
    }
}

int boom_micro_decode(const unsigned char* data, int data_len,
                      char* out, int out_capacity, int* out_len)
{
    if (!data || data_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }

    // Byte 0 is the WHOLE header, version included. This build decodes v1
    // (0xB1 coded / 0xB9 stored) AND v2 (0xB2 coded, the infix-LZ form). Any
    // other 0xB* is a FUTURE Micro version this build cannot decode and is
    // "not this format" (-2). Matching on `data[0] & 0xF0` here would be exactly
    // the byte-5 class of bug - 0xB3+ must still be refused.
    if (data[0] != 0xB1 && data[0] != 0xB2 && data[0] != 0xB9) {
        return -2;
    }

    try {
        const std::vector<uint8_t> decoded = boom::micro::microDecode(
            data, static_cast<size_t>(data_len));

        // BOOM Micro's declared length is checked inside microDecode, which raises
        // MicroLimitError (-3 below) past its cap, so a bomb never reaches here.
        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (const boom::micro::MicroLimitError&) {
        // -3 = a declared LIMIT was exceeded (declared length over the cap, too
        // many length groups, or the decoder's work budget). Distinct from -1
        // because pact/micro-vectors/MANIFEST.json requires limit failures to
        // surface by NAME, and collapsing them into -1 made them
        // indistinguishable from a checksum mismatch at the ABI. The work-budget
        // case is only knowable in here: a caller cannot pre-validate it from
        // the frame header, which is why this arm exists rather than leaving
        // every binding to approximate it.
        *out_len = 0;
        return -3;
    } catch (...) {
        // A damaged frame (length or checksum mismatch) returns -1 and writes
        // NOTHING: never partially decoded data.
        *out_len = 0;
        return -1;
    }
}

int boom_columnar_entropy_decode(const unsigned char* data, int data_len,
                                 char* out, int out_capacity, int* out_len)
{
    if (!data || data_len <= 0 || !out || out_capacity <= 0 || !out_len) return -1;
    // WHOLE-byte dispatch: 0xC0 is reserved and 0xC2..0xCF are future versions - not this format.
    if (data[0] != boom::columnar_entropy::HDR_CODED && data[0] != boom::columnar_entropy::HDR_STORED) return -2;
    try {
        const std::vector<uint8_t> decoded = boom::columnar_entropy::decode(data, static_cast<size_t>(data_len));
        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (const boom::columnar_entropy::LimitError&) {
        *out_len = 0;
        return -3;
    } catch (const boom::columnar_entropy::FormatError&) {
        *out_len = 0;
        return -2;
    } catch (...) {
        *out_len = 0;
        return -1;
    }
}

int boom_micro_max_size(int input_len)
{
    return boom::micro::microMaxSize(input_len);
}

// ── A3 prefix dictionary, flag 0x19 VERSION 2 (decode only) ─────────────────
//
// HOW THE CALLER SUPPLIES THE DICTIONARY, and why it is an explicit argument.
// A 0x19 frame references a dictionary its payload does NOT carry, and before
// this there was no export that decoded a dictionary frame at all. The
// mechanism is a plain (dict, dict_len) pair on the decode call:
//
//     1. boom_lz_prefix_dict_frame_info() reads the 4-byte dictionary id the
//        frame names, without decoding anything;
//     2. the caller finds that dictionary in ITS OWN store (keyed by the id,
//        which boom_lz_prefix_dict_id() computes for any candidate);
//     3. the caller passes the bytes to boom_lz_prefix_dict_decode().
//
// There is deliberately NO registry and NO side channel in here. A process-global
// dictionary table inside a shared library would make WHICH dictionary a decode
// used depend on load order and on unrelated callers, and a wrong dictionary does
// not fail loudly - it produces a plausible WRONG document. So the library holds
// no dictionary state, and a mismatch is refused by a DISTINCT return code (-4)
// rather than decoded.

/**
 * Read the prologue of a flag 0x19 frame without decoding it.
 * See boom_lz_ffi.h for the parameter contract.
 */
int boom_lz_prefix_dict_frame_info(const unsigned char* data, int data_len,
                                   int* version, unsigned char* dict_id_out,
                                   unsigned char* digest_out, int* payload_len)
{
    if (!data || data_len <= 0) {
        return -1;
    }
    // A well-formed BOOM header carrying another mode is "not mine" (-2).
    if (data_len >= 6 && data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F &&
        data[3] == 0x4D && data[5] != 0x19) {
        return -2;
    }
    try {
        const boom::lz::prefixdict::FrameInfo info =
            boom::lz::prefixdict::frameInfo(reinterpret_cast<const unsigned char*>(data),
                                            static_cast<size_t>(data_len));
        if (version) *version = static_cast<int>(info.version);
        if (dict_id_out) std::memcpy(dict_id_out, info.dictId.data(), 4);
        if (digest_out) std::memcpy(digest_out, info.digest.data(), 4);
        if (payload_len) *payload_len = static_cast<int>(info.payloadLength);
        return 0;
    } catch (const boom::lz::prefixdict::FormatError&) {
        return -2;
    } catch (...) {
        return -1;
    }
}

/**
 * Compute the 4-byte prefix-dictionary id of a candidate dictionary, so a caller
 * can index its own dictionary store by the same id a frame names without
 * implementing SHA-256.
 */
int boom_lz_prefix_dict_id(const unsigned char* dict, int dict_len,
                           unsigned char* id_out)
{
    if (!id_out || dict_len < 0 || (dict_len > 0 && !dict)) {
        return -1;
    }
    const std::array<unsigned char, 4> id =
        boom::lz::prefixdict::dictionaryId(dict, static_cast<size_t>(dict_len));
    std::memcpy(id_out, id.data(), 4);
    return 0;
}

/**
 * Decode a flag 0x19 VERSION 2 (Text LZ + prefix dictionary) frame.
 * See boom_lz_ffi.h for the return-code contract, including the two codes that
 * exist only here: -4 (wrong/absent dictionary) and -5 (payload digest mismatch).
 */
int boom_lz_prefix_dict_decode(const unsigned char* data, int data_len,
                               const unsigned char* dict, int dict_len,
                               char* out, int out_capacity, int* out_len)
{
    if (!data || data_len <= 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }
    if (dict_len < 0 || (dict_len > 0 && !dict)) {
        return -1;
    }
    if (data_len >= 6 && data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F &&
        data[3] == 0x4D && data[5] != 0x19) {
        return -2;
    }

    try {
        // REFUSE BEFORE DECODING, same as boom_text_decode and the two Quantum
        // decoders. This entry point was added without the pre-decode cap its
        // siblings have, so a flag 0x19 frame declaring an enormous payload made
        // prefixdict::decode allocate dict_len + payloadLength before any guard
        // ran. frameInfo reads the prologue WITHOUT decoding, which is exactly
        // what makes the early refusal possible.
        const boom::lz::prefixdict::FrameInfo pre =
            boom::lz::prefixdict::frameInfo(data, static_cast<size_t>(data_len));
        if (pre.payloadLength > static_cast<size_t>(INT_MAX)) {
            *out_len = 0;
            return -1;
        }
        // The seeded decoder allocates dict_len + payloadLength; refuse an
        // overflowing or unrepresentable sum rather than wrapping it.
        if (pre.payloadLength > static_cast<size_t>(INT_MAX) - static_cast<size_t>(dict_len)) {
            *out_len = 0;
            return -1;
        }
        // N0b (ffi-outbuf, 2026-12-06): the same input-tied bound as boom_text_decode,
        // with the dictionary counted as input because a payload may copy from it.
        // A declaration past max(FLOOR, K x (frame + dictionary)) is a DECLARED LIMIT
        // (-3), refused BEFORE the -1 size report below: otherwise a 556 B frame told
        // every caller to allocate 200 MB (pact/ffi-outbuf-vectors,
        // ffi_outbuf_prefix_dict_declared_huge). *out_len = 0: no size to retry with.
        if (static_cast<uint64_t>(pre.payloadLength) >
            std::max<uint64_t>(BOOM_TEXT_DECLARED_FLOOR,
                               BOOM_TEXT_DECLARED_K * (static_cast<uint64_t>(data_len) +
                                                       static_cast<uint64_t>(dict_len)))) {
            *out_len = 0;
            return -3;
        }
        // Declared output larger than the caller's buffer: report the needed size
        // through the ordinary capacity contract instead of decoding it first.
        if (pre.payloadLength > static_cast<size_t>(out_capacity)) {
            *out_len = static_cast<int>(pre.payloadLength);
            return -1;
        }

        const std::vector<unsigned char> decoded = boom::lz::prefixdict::decode(
            data, static_cast<size_t>(data_len),
            dict_len > 0 ? dict : nullptr, static_cast<size_t>(dict_len));

        return boom_ffi_emit(decoded.data(), decoded.size(), out, out_capacity, out_len);
    } catch (const boom::lz::prefixdict::DictionaryError&) {
        // -4: the frame names a dictionary this call did not supply, or supplied a
        // different one. NEVER decoded against the wrong dictionary - that is the
        // failure mode that returns exit 0 and a plausible wrong document.
        *out_len = 0;
        return -4;
    } catch (const boom::lz::prefixdict::IntegrityError&) {
        // -5: decoded to the declared LENGTH but not the declared BYTES. Distinct
        // from -1 because it means the frame and dictionary were accepted and the
        // bytes still did not survive - the caller must not retry with another
        // dictionary, it must treat the payload as corrupt.
        *out_len = 0;
        return -5;
    } catch (const boom::lz::prefixdict::FormatError&) {
        // Not a flag 0x19 version-2 frame (wrong magic, wrong flag, or version 1,
        // which is A3's own codec and is NOT decoded here).
        *out_len = 0;
        return -2;
    } catch (...) {
        *out_len = 0;
        return -1;
    }
}

// ---------------------------------------------------------------------------
// Flag 0x27 — dict-primed PPMd large-JSON decode (FLAG_JSON_PPMD_DICT).
//
// The shared Ppmd7 var.H engine (public-domain 7-Zip LZMA SDK) and the priming
// delta (plugins/native/ppmd7-dict/boom_ppmd7_dict.c) are compiled INTO this
// library, so the eleven FFI languages inherit 0x27 decode exactly as they
// inherit boom_micro_decode. ppmd7_decode_primed warms the model on a preset
// dictionary without the dictionary ever touching the wire; the binding resolves
// the varint dictId against src/json-ppmd-dict-registry.json and passes the
// resolved bytes in (0 => empty / cold). An UNKNOWN dictId is a NAMED refusal at
// the binding (never a substituted dictionary — the fail-OPEN defect); this entry
// point only decodes against the dictionary it is handed.
//
// Security: the decompression-amplification bound (declared length <=
// min(256 MiB, 1024 * payload bytes)) is charged HERE, before any allocation, and
// ppmd7_decode_primed re-charges an input-tied ceiling the caller cannot loosen.
// A tiny frame declaring gigabytes is refused with -3.
extern "C" int ppmd7_decode_primed(unsigned, unsigned,
    const unsigned char*, size_t, const unsigned char*, size_t, size_t,
    unsigned char**, size_t*, size_t);

int boom_json_ppmd_dict_decode(const unsigned char* frame, int frame_len,
                               const unsigned char* dict, int dict_len,
                               char* out, int out_capacity, int* out_len)
{
    boom::ppt::Registry::lastRefusal().clear();  // the reason belongs to THIS call (boom_primed_text_last_refusal)
    if (!frame || frame_len < 6 || !out || out_capacity < 0 || !out_len) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict)) return -1;
    *out_len = 0;
    // (version, flag) PAIR — byte 5 alone is ambiguous across the format family.
    if (!(frame[0] == 0x42 && frame[1] == 0x4F && frame[2] == 0x4F && frame[3] == 0x4D))
        return -2;
    if (frame[4] != 0x02 || frame[5] != 0x27) return -2;

    // varint dictId (already resolved by the caller into `dict`), varint outLen.
    int p = 6;
    uint64_t vals[2] = {0, 0};
    for (int k = 0; k < 2; ++k) {
        uint64_t v = 0; int shift = 0;
        for (;;) {
            if (p >= frame_len) return -1;            // truncated varint
            unsigned char b = frame[p++];
            v |= static_cast<uint64_t>(b & 0x7F) << shift;
            if ((b & 0x80) == 0) break;
            shift += 7;
            if (shift > 63) return -1;                // varint overflow
        }
        vals[k] = v;
    }
    const uint64_t outLen = vals[1];
    const unsigned char* payload = frame + p;
    const size_t payload_len = static_cast<size_t>(frame_len - p);

    // Every bound lives in json_ppmd_dict.hpp, shared with the TINY frame (markers 0xA3 / 0xA4):
    // a declared output of 0 is MALFORMED (-1; no encoder emits it, so decoding 0 symbols would be a
    // silent misread of a forged all-zeros frame); the amplification bound min(256 MiB, 1024 x payload)
    // and the primed-payload floor (ffi 13100: dictId != 0 needs >= 8 B of payload, the 0x28 rule) are
    // both LIMITS (-3), charged BEFORE any allocation or dictionary restore.
    const int c = boom::jpd::checkPayload(vals[0], payload_len, outLen, 0, boom::jpd::PRIMED_MIN_PAYLOAD);
    if (c != 0) return c;
    if (static_cast<uint64_t>(out_capacity) < outLen) {
        if (outLen <= static_cast<uint64_t>(INT_MAX)) *out_len = static_cast<int>(outLen);
        return -1;                                     // capacity too small; needed in *out_len
    }
    std::vector<uint8_t> dec;
    const int r = boom::jpd::decodePayload(vals[0], dict, static_cast<size_t>(dict_len), payload, payload_len,
                                           outLen, 0, boom::jpd::PRIMED_MIN_PAYLOAD, dec);
    if (r != 0) return r;
    return boom_ffi_emit(dec.data(), dec.size(), out, out_capacity, out_len);
}

// ---------------------------------------------------------------------------
// BOOM TINY frame v1 (markers 0xA1-0xA4, self-framed, no BOOM envelope), DECODE only, RESEARCH.
// Spec: docs/plans/TINY-FRAME-2026-11-21.md; framing in tiny_frame.hpp, record rules shared with
// the enveloped 0x28 / 0x27 decoders. Since boom_ffi_version() >= 13700.
//
// boom_tiny_info: read the header only (no payload, no allocation). *family = 0x28 or 0x27,
// *dict_id = the dictionary the frame names (0x28: the sel low nibble, 0 for cold CM; 0x27: the
// varint, 0 = cold), *orig_len = n. A binding calls it to resolve a 0x27 dictId against
// src/json-ppmd-dict-registry.json before boom_tiny_decode. Returns 0, -1 malformed, -2 not TINY.
int boom_tiny_info(const unsigned char* frame, int frame_len, int* family, unsigned int* dict_id, int* orig_len)
{
    if (!frame || frame_len < 0 || !family || !dict_id || !orig_len) return -1;
    *family = 0; *dict_id = 0; *orig_len = 0;
    boom::tiny::Header h;
    const int r = boom::tiny::parseHeader(frame, static_cast<size_t>(frame_len), h);
    if (r != 0) return r;
    *family = h.family; *dict_id = h.dictId; *orig_len = static_cast<int>(h.n);
    return 0;
}

// boom_tiny_decode: decode to the EXACT original. 0x28: `dict` is ignored (the record names a
// registered 0x28 entry; unknown -4). 0x27: the caller passes the resolved dictionary bytes
// (dict_len 0 = cold); a primed frame with no dictionary is -4, a cold frame with one is -1.
// Returns 0 ok; -1 malformed / CRC / capacity (then *out_len = the needed n); -2 not TINY
// (incl. reserved 0xA0 / 0xA5-0xAF); -3 a declared limit (CM CPU bound, restore budget, the 1 B
// primed floor, the primed-model memory cap); -4 unknown dictionary. Nothing is written on error.
int boom_tiny_decode(const unsigned char* frame, int frame_len, const unsigned char* dict, int dict_len,
                     char* out, int out_capacity, int* out_len)
{
    if (!frame || frame_len < 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict)) return -1;
    *out_len = 0;
    try {
        boom::tiny::Header h;
        int r = boom::tiny::parseHeader(frame, static_cast<size_t>(frame_len), h);
        if (r != 0) return r;
        if (static_cast<size_t>(out_capacity) < h.n) { *out_len = static_cast<int>(h.n); return -1; }  // n <= 8192
        std::vector<uint8_t> o;
        r = boom::tiny::decode(frame, static_cast<size_t>(frame_len), dict, static_cast<size_t>(dict_len), o);
        if (r != 0) return r;
        return boom_ffi_emit(o.data(), o.size(), out, out_capacity, out_len);
    } catch (const std::bad_alloc&) { return -1; } catch (...) { return -1; }
}

// ---------------------------------------------------------------------------
// Flag 0x29 — structural PPMd large-JSON decode (FLAG_JSON_STRUCT_PPMD), RESEARCH.
// Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md. Same dict-primed
// Ppmd7 stage as 0x27, then the inverse SPLIT and DEDUP transforms in
// json_struct_ppmd.hpp. The binding resolves the dictId (read it with
// boom_json_struct_ppmd_dict_id) and passes the dictionary bytes in, exactly as
// for 0x27; an unknown dictId is the binding's NAMED refusal.
//
// Security: declared lengths are checked against W = min(256 MiB, 1024 * payload)
// BEFORE the PPMd arena or any output is allocated, and every byte the inverse
// transforms write — each dedup back-reference copy included — is charged against
// its budget before it is written. A back-reference bomb returns -3.
int boom_json_struct_ppmd_dict_id(const unsigned char* frame, int frame_len, unsigned int* dict_id)
{
    if (!frame || frame_len < 0 || !dict_id) return -1;
    *dict_id = 0;
    boom::jsp::Header h;
    const int r = boom::jsp::parseHeader(frame, static_cast<size_t>(frame_len), h);
    if (r != 0) return r;
    if (h.dictId > 0xFFFFFFFFull) return -1;
    *dict_id = static_cast<unsigned int>(h.dictId);
    return 0;
}

int boom_json_struct_ppmd_decode(const unsigned char* frame, int frame_len,
                                 const unsigned char* dict, int dict_len,
                                 char* out, int out_capacity, int* out_len)
{
    boom::ppt::Registry::lastRefusal().clear();  // the reason belongs to THIS call (boom_primed_text_last_refusal)
    if (!frame || frame_len < 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict)) return -1;
    *out_len = 0;
    try {
        boom::jsp::Header h;
        int r = boom::jsp::parseHeader(frame, static_cast<size_t>(frame_len), h);
        if (r != 0) return r;
        const size_t payload_len = static_cast<size_t>(frame_len) - h.payloadOffset;
        if (payload_len < 5) return -1;
        if (h.origLen == 0 || h.interLen == 0) return -1;      // malformed, never encoded
        // The input that legitimately expands is the PPMd payload, the TOKPACK/TOKREF side
        // region and the INTLANE lane (transform bit 0x20); all are bytes that actually arrived.
        const size_t body = boom::jsp::bodyBytes(h, static_cast<size_t>(frame_len));
        const size_t W = boom::jsp::budgetFor(body);
        const size_t V = boom::jsp::valueBudgetFor(body);     // INTLANE value ceiling
        if (h.origLen > W || h.interLen > W) return -3;        // charged BEFORE allocation
        // Primed-payload floor (ffi 13200; the 0x27/0x28 rule): a dict-primed frame under 8 B of payload
        // would buy a whole dictionary restore almost for free. A LIMIT, refused before any restore.
        if (h.dictId != 0 && payload_len < 8) return -3;
        r = boom::jsp::checkLaneBudget(h, V);
        if (r != 0) return r;
        if (h.skelLen > h.interLen) return -1;
        if (static_cast<uint64_t>(out_capacity) < h.origLen) {
            *out_len = static_cast<int>(h.origLen);            // <= 256 MiB, fits int
            return -1;
        }
        std::vector<uint8_t> result;
        {
            // Primed AND cold: the cached snapshot (ppmd_dict_snapshot_cache.hpp), charged to the primed-model
            // budget with the arena enforced per symbol (ffi 13900); interLen is charged against W above.
            // -3 = refused by that cap, by name.
            std::vector<uint8_t> inter;
            const int d = boom::ppmdcache::decodePrimed(16, 256u * 1024u * 1024u, dict, static_cast<size_t>(dict_len),
                                                        frame + h.payloadOffset, payload_len, static_cast<size_t>(h.interLen), inter);
            if (d != 0) return d;
            r = boom::jsp::reconstruct(inter.data(), inter.size(), h, W, result, V);
        }
        if (r != 0) return r;
        return boom_ffi_emit(result.data(), result.size(), out, out_capacity, out_len);
    } catch (const std::bad_alloc&) {
        return -1;
    } catch (...) {
        return -1;
    }
}

// ── PPMd Text, flag 0x1B (DECODE ONLY) ──────────────────────────────────────
//
// The model is the vendored public-domain Ppmd8 codec (7-Zip LZMA SDK); this
// layer does BOOM framing, parameter decode, the amplification bound and the
// capacity copy. Encode lives in the JS/other paths, not here.
//
// Amplification bound: the frame carries NO output length, so output is capped
// at min(HARD_CAP, in_len * K). K = 256 is 10x the largest ratio seen on the
// real JS corpus (25x), so no legitimate frame is refused, while a tiny crafted
// frame cannot expand without bound. See boom_ppmd8.c for where the cap is
// charged (while the output buffer grows).
static const uint64_t BOOM_PPMD_HARD_CAP = 256ULL * 1024 * 1024;  // 256 MiB
static const uint64_t BOOM_PPMD_RATIO_K  = 256;

// FROZEN PARAMS layout (shared by both methods): params = (order << 2) | memCode
//   order   : bits 7..2, value 2..63
//   memCode : bits 1..0  -> { 0:16, 1:32, 2:64, 3:128 } MiB
static const unsigned BOOM_PPMD_MEM_MIB[4] = { 16u, 32u, 64u, 128u };

int boom_ppmd_text_decode(int method, int params,
                          const unsigned char* in, int in_len,
                          char* out, int out_capacity, int* out_len)
{
    if (!in || in_len < 0 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }
    const unsigned order    = static_cast<unsigned>((params >> 2) & 0x3F);
    const unsigned mem_size = BOOM_PPMD_MEM_MIB[params & 0x03] << 20;

    // Methods 0x04 / 0x03 = var.I / var.H + CRC32 (reflected 0xEDB88320, as flag 0x28) of the
    // ORIGINAL bytes: 0x04 = crc32LE then the var.I stream; 0x03 = LEB128 length, crc32LE, then
    // the var.H stream. 0x01 / 0x02 carry no integrity field and a damaged stream decodes to
    // wrong bytes without error (14.4% of single-bit flips on a real var.H frame), so a CRC
    // mismatch is refused with -5 (integrity check failed, nothing written; ffi >= 12900). The CRC bytes are not stream bytes: they are
    // excluded from the amplification budget.
    const bool with_crc = method == 0x03 || method == 0x04;
    if (method == 0x04) method = 0x01;
    else if (method == 0x03) method = 0x02;
    uint32_t want_crc = 0;
    auto take_crc = [&](const unsigned char* p) {
        want_crc = static_cast<uint32_t>(p[0]) | (static_cast<uint32_t>(p[1]) << 8) |
                   (static_cast<uint32_t>(p[2]) << 16) | (static_cast<uint32_t>(p[3]) << 24);
    };
    auto crc_ok = [&](const unsigned char* d, size_t n) {
        return !with_crc || boom::ppt::crc32(d, n) == want_crc;
    };
    if (with_crc && method == 0x01) {
        if (in_len < 4) { *out_len = 0; return -1; }
        take_crc(in);
        in += 4; in_len -= 4;
    }

    uint64_t budget = static_cast<uint64_t>(in_len) * BOOM_PPMD_RATIO_K;
    if (budget > BOOM_PPMD_HARD_CAP) budget = BOOM_PPMD_HARD_CAP;

    if (method == 0x01) {
        // Ppmd8 var.I: EndMarker-terminated, no stored length. var.I order <= 16.
        if (order < 2 || order > 16) { *out_len = 0; return -1; }
        unsigned char* decoded = nullptr;
        size_t decoded_len = 0;
        const int rc = ppmd8_decode_alloc(
            order, mem_size, in, static_cast<size_t>(in_len),
            &decoded, &decoded_len, static_cast<size_t>(budget));
        if (rc != 0) { *out_len = 0; return rc; }    // -1 corrupt, -3 amplification
        if (!crc_ok(decoded, decoded_len)) { ppmd8_free(decoded); *out_len = 0; return -5; }
        const int fit = boom_ffi_emit(decoded, decoded_len, out, out_capacity, out_len);
        ppmd8_free(decoded);
        return fit;
    }

    if (method == 0x02) {
        // Ppmd7 var.H: NO EndMarker. The stream begins with a varint uncompressed
        // length; decode exactly that many symbols. var.H order <= 64.
        if (order < 2 || order > 64) { *out_len = 0; return -1; }
        // Parse the LEB128 length prefix.
        uint64_t declared = 0;
        int shift = 0, pos = 0;
        for (;;) {
            if (pos >= in_len) { *out_len = 0; return -1; } // truncated varint
            const unsigned b = in[pos++];
            declared += static_cast<uint64_t>(b & 0x7F) << shift;
            if ((b & 0x80) == 0) break;
            shift += 7;
            if (shift > 56) { *out_len = 0; return -1; }    // absurd length
        }
        // Reject a lying length against the input-tied budget BEFORE allocating.
        if (with_crc) {
            if (in_len - pos < 4) { *out_len = 0; return -1; }
            take_crc(in + pos);
            pos += 4;
            budget = static_cast<uint64_t>(in_len - 4) * BOOM_PPMD_RATIO_K;
            if (budget > BOOM_PPMD_HARD_CAP) budget = BOOM_PPMD_HARD_CAP;
        }
        if (declared > budget) { *out_len = 0; return -3; }
        const unsigned char* stream = in + pos;
        const int stream_len = in_len - pos;
        if (stream_len < 0) { *out_len = 0; return -1; }
        unsigned char* decoded = nullptr;
        size_t decoded_len = 0;
        const int rc = ppmd7_decode_alloc(
            order, mem_size, stream, static_cast<size_t>(stream_len),
            static_cast<size_t>(declared),
            &decoded, &decoded_len, static_cast<size_t>(budget));
        if (rc != 0) { *out_len = 0; return rc; }    // -1 corrupt, -3 amplification
        if (!crc_ok(decoded, decoded_len)) { ppmd7_free(decoded); *out_len = 0; return -5; }
        const int fit = boom_ffi_emit(decoded, decoded_len, out, out_capacity, out_len);
        ppmd7_free(decoded);
        return fit;
    }

    *out_len = 0;
    return -2;   // unsupported method
}

int boom_ppmd_text_decode_frame(const unsigned char* data, int data_len,
                                char* out, int out_capacity, int* out_len)
{
    if (!data || data_len < 8 || !out || out_capacity <= 0 || !out_len) {
        return -1;
    }
    // "BOOM" 0x02 0x1B method params <stream>. A different BOOM mode is -2.
    if (!has_boom_magic(data, data_len) || data[4] != 0x02 || data[5] != 0x1B) {
        *out_len = 0;
        return -2;
    }
    const int method = data[6];
    const int params = data[7];
    return boom_ppmd_text_decode(method, params, data + 8, data_len - 8,
                                 out, out_capacity, out_len);
}

// ── PPMd Text ENCODE, flag 0x1B method 0x02 (Ppmd7 var.H) ───────────────────
//
// Byte-identical to the JS reference for the same (order, memCode): the stream
// comes from the vendored public-domain Ppmd7Enc.c (7-Zip range coder) over the
// SAME model Ppmd7.c the decoder already uses, and the JS encoder (src/ppmd7.ts)
// is a faithful port of both. This layer only adds the frozen BOOM 0x1B framing:
//   "BOOM" 0x02 0x1B 0x02 params  LEB128(in_len)  <raw var.H stream>
// with params = (order << 2) | memCode. var.H has no EndMarker, so the length
// is stored (matching ppmd7_decode_alloc / the JS decoder).
// One implementation behind both exports. `max_out` is the ABORT-EARLY ceiling on the
// raw var.H STREAM (0 = unbounded): ppmd7_encode_alloc stops the optimal-parse loop the
// moment the stream would reach it, so a server can abandon a losing body cheaply.
static int boom_ppmd_text_encode_impl(int method, int order, int memCode,
                                      const unsigned char* in, int in_len, size_t max_out,
                                      unsigned char* out, int out_capacity, int* out_len)
{
    if (!out || out_capacity <= 0 || !out_len) return -1;
    if (in_len < 0 || (in_len > 0 && !in)) { *out_len = 0; return -1; }

    // var.H encode is built: 0x02, and 0x03 = var.H + CRC32 of the input (emit-new: callers
    // switch to 0x03 only once every decoder in the fleet accepts it).
    if (method != 0x02 && method != 0x03) { *out_len = 0; return -2; }
    const size_t crcbytes = method == 0x03 ? 4 : 0;

    // order 0 => frozen var.H default (32). Field is 6 bits, model allows <=64.
    unsigned ord = (order == 0) ? 32u : static_cast<unsigned>(order);
    if (ord < 2 || ord > 63) { *out_len = 0; return -1; }
    if (memCode < 0 || memCode > 3) { *out_len = 0; return -1; }
    const unsigned mem_size = BOOM_PPMD_MEM_MIB[memCode] << 20;
    const unsigned params = ((ord << 2) | static_cast<unsigned>(memCode)) & 0xFF;

    unsigned char* stream = nullptr;
    size_t stream_len = 0;
    // max_out = 0 for boom_ppmd_text_encode (the general primitive: the full stream is
    // produced so the capacity path reports the exact needed size); the server wrappers
    // call boom_ppmd_text_encode_bounded with the store-guard ceiling instead.
    const int rc = ppmd7_encode_alloc(ord, mem_size, in,
                                      static_cast<size_t>(in_len),
                                      &stream, &stream_len, max_out);
    if (rc != 0) { *out_len = 0; return -1; }

    // LEB128 of the uncompressed length.
    unsigned char lenbuf[10];
    size_t lenbytes = 0;
    {
        uint64_t x = static_cast<uint64_t>(in_len);
        do {
            unsigned char b = static_cast<unsigned char>(x & 0x7F);
            x >>= 7;
            if (x) b |= 0x80;
            lenbuf[lenbytes++] = b;
        } while (x);
    }

    const uint64_t frame_len = 8ULL + lenbytes + crcbytes + stream_len;
    if (frame_len > static_cast<uint64_t>(INT_MAX)) {
        ppmd7_free(stream);
        *out_len = 0;                 // cannot be expressed in the int ABI
        return -1;
    }
    if (frame_len > static_cast<uint64_t>(out_capacity)) {
        ppmd7_free(stream);
        *out_len = static_cast<int>(frame_len);   // needed size for retry
        return -1;
    }

    unsigned char* p = out;
    *p++ = 0x42; *p++ = 0x4F; *p++ = 0x4F; *p++ = 0x4D;   // "BOOM"
    *p++ = 0x02;                                           // version
    *p++ = 0x1B;                                           // flag PPMd Text
    *p++ = static_cast<unsigned char>(method);             // method var.H (0x02) / + CRC32 (0x03)
    *p++ = static_cast<unsigned char>(params);
    memcpy(p, lenbuf, lenbytes);  p += lenbytes;
    if (crcbytes) {
        const uint32_t c = boom::ppt::crc32(in, static_cast<size_t>(in_len));
        for (int k = 0; k < 4; k++) *p++ = static_cast<unsigned char>(c >> (8 * k));
    }
    memcpy(p, stream, stream_len); p += stream_len;

    ppmd7_free(stream);
    *out_len = static_cast<int>(frame_len);
    return 0;
}

int boom_ppmd_text_encode(int method, int order, int memCode,
                          const unsigned char* in, int in_len,
                          unsigned char* out, int out_capacity, int* out_len)
{
    return boom_ppmd_text_encode_impl(method, order, memCode, in, in_len, 0,
                                      out, out_capacity, out_len);
}

// The server path (nginx links libboom_lz since 8aacc65f; one engine fleet-wide). Same frame,
// byte-identical to boom_ppmd_text_encode whenever it completes; returns -1 with *out_len = 0
// the moment the var.H stream would reach `max_stream` bytes (0 = unbounded), so an
// incompressible body is abandoned cheaply instead of running the model to completion.
int boom_ppmd_text_encode_bounded(int method, int order, int memCode,
                                  const unsigned char* in, int in_len, int max_stream,
                                  unsigned char* out, int out_capacity, int* out_len)
{
    if (max_stream < 0) { if (out_len) *out_len = 0; return -1; }
    return boom_ppmd_text_encode_impl(method, order, memCode, in, in_len,
                                      static_cast<size_t>(max_stream),
                                      out, out_capacity, out_len);
}

// ── Shared PPMd inline-encode DoS policy (C ABI over boom/ppmd_policy.hpp) ──
//
// The four C server modules (nginx/apache/lighttpd/litespeed) compile the BOOM
// headers directly and call boom::ppmd::* from C++. Varnish links THIS library
// and reaches the same single definition through these C re-exports. See
// plugins/cpp/include/boom/ppmd_policy.hpp for the policy and the per-process
// scope note. Added at boom_ffi_version() >= 12000.

// Smallest PPMd memCode (0..3 -> 16/32/64/128 MiB arena) whose arena is >= ~8x
// len; 0 (16 MiB) for every body the servers offer to PPMd (<=256 KiB).
int boom_ppmd_memcode_for(int len)
{
    return boom::ppmd::memcode_for(len < 0 ? 0 : static_cast<std::size_t>(len));
}

// Per-process concurrency gate. try_acquire returns 1 when admitted (the caller
// MUST pair it with exactly one boom_ppmd_gate_release), 0 when over the cap
// (balanced internally; the caller does NOT release). One counter per process
// that loads this library.
int boom_ppmd_gate_try_acquire(void)
{
    return boom::ppmd::gate_try_acquire() ? 1 : 0;
}

void boom_ppmd_gate_release(void)
{
    boom::ppmd::gate_release();
}

// ---------------------------------------------------------------------------
// ENCODE side of the PPMd JSON frames (ffi >= 12200): flag 0x29 (structural PPMd,
// json_struct_ppmd_encode.hpp, a byte-identical port of src/json-struct-ppmd.ts) and
// flag 0x27 (dict-primed PPMd, src/json-ppmd-dict.ts jsonPpmdDictEncode). Before these,
// only JavaScript could PRODUCE either frame (SCOPE RULE: encode-required in all 16).
//
// Both keep the decoder's rules on the way OUT: a frame the decoder's amplification
// budget would refuse is not emitted (-3), and every frame is DECODED with the real
// decoder path and byte-compared with the input before it is returned (decode-before-emit;
// -1 if that ever fails). The dictionary is resolved by the CALLER (registry dictId ->
// bytes, 0 = cold) exactly as for decode; it is never on the wire.

namespace {
inline const uint8_t* jsp_chains_or_default(const unsigned char* chains, int n, size_t& count) {
    if (chains && n > 0) { count = static_cast<size_t>(n); return chains; }
    count = sizeof(boom::jsp::enc::TOURNAMENT_CHAINS);
    return boom::jsp::enc::TOURNAMENT_CHAINS;
}
}  // namespace

int boom_json_struct_ppmd_max_size(int input_len)
{
    if (input_len < 0) return -1;
    // PPMd on an incompressible intermediate expands by well under 1/8; the header,
    // markers and side region are bounded by the input. Generous, never tight.
    const long long n = input_len;
    const long long cap = n + n / 2 + 4096;
    return cap > INT_MAX ? INT_MAX : static_cast<int>(cap);
}

int boom_json_struct_ppmd_encode(const unsigned char* in, int in_len, int transforms,
                                 unsigned int dict_id, const unsigned char* dict, int dict_len,
                                 int tok_min_len,
                                 unsigned char* out, int out_capacity, int* out_len)
{
    if (!in || in_len <= 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict) || tok_min_len < 0) return -1;
    if (transforms < 0 || transforms > 0xFF) return -2;
    *out_len = 0;
    try {
        std::vector<uint8_t> f;
        const int r = boom::jsp::enc::encodeFrame(in, static_cast<size_t>(in_len), static_cast<uint8_t>(transforms),
                                                  dict_id, dict, static_cast<size_t>(dict_len),
                                                  static_cast<size_t>(tok_min_len), f);
        if (r != 0) return r;
        if (!boom::jsp::enc::decodesBack(f, dict, static_cast<size_t>(dict_len), in, static_cast<size_t>(in_len)))
            return -1;                                           // decode-before-emit
        return boom_ffi_emit(f.data(), f.size(), out, out_capacity, out_len);
    } catch (...) { return -1; }
}

int boom_json_struct_ppmd_encode_best(const unsigned char* in, int in_len,
                                      const unsigned char* chains, int n_chains,
                                      unsigned int dict_id, const unsigned char* dict, int dict_len,
                                      unsigned char* out, int out_capacity, int* out_len,
                                      int* chosen_transforms)
{
    if (!in || in_len <= 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict) || n_chains < 0) return -1;
    *out_len = 0;
    if (chosen_transforms) *chosen_transforms = -1;
    try {
        size_t nc = 0;
        const uint8_t* ch = jsp_chains_or_default(chains, n_chains, nc);
        // The default list also tries every chain | INTLANE when the input carries an eligible
        // integer array (same order as JS jsonStructPpmdBest; the order is the tie-break).
        std::vector<uint8_t> dflt;
        if (!(chains && n_chains > 0)) { dflt = boom::jsp::enc::defaultChains(in, static_cast<size_t>(in_len)); ch = dflt.data(); nc = dflt.size(); }
        const boom::jsp::enc::Dict d{dict_id, dict, static_cast<size_t>(dict_len)};
        std::vector<uint8_t> f;
        boom::jsp::enc::BestInfo info;
        const int r = boom::jsp::enc::encodeBest(in, static_cast<size_t>(in_len), ch, nc, &d, 1,
                                                 boom::jsp::enc::DEFAULT_TOK_MIN_LENS,
                                                 sizeof(boom::jsp::enc::DEFAULT_TOK_MIN_LENS) / sizeof(size_t), f, &info);
        if (r != 0) return r;
        if (chosen_transforms) *chosen_transforms = info.transforms;
        return boom_ffi_emit(f.data(), f.size(), out, out_capacity, out_len);
    } catch (...) { return -1; }
}

int boom_json_ppmd_dict_encode(const unsigned char* in, int in_len,
                               unsigned int dict_id, const unsigned char* dict, int dict_len,
                               unsigned char* out, int out_capacity, int* out_len)
{
    if (!in || in_len <= 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (dict_len < 0 || (dict_len > 0 && !dict)) return -1;
    *out_len = 0;
    // The wire carries BYTES and reconstructs them exactly (2026-11-17): a UTF-8 BOM or a
    // non-UTF-8 charset (Shift-JIS / Latin-1 "JSON") is encoded as served. The JS reference takes
    // the same bytes (jsonPpmdDictEncode(Uint8Array)), so the frames stay byte-identical.
    try {
        // json_ppmd_dict.hpp refuses (-3) what the decoder would refuse: a ratio past
        // min(256 MiB, 1024 * payload), or a dict-primed payload under the 8 B floor.
        std::vector<uint8_t> pay;
        const int c = boom::jpd::encodePayload(dict_id, dict, static_cast<size_t>(dict_len), in,
                                               static_cast<size_t>(in_len), boom::jpd::PRIMED_MIN_PAYLOAD, pay);
        if (c != 0) return c;
        std::vector<uint8_t> f = {0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x27};
        boom::jsp::enc::putVarint(f, dict_id);
        boom::jsp::enc::putVarint(f, static_cast<uint64_t>(in_len));
        f.insert(f.end(), pay.begin(), pay.end());
        // decode-before-emit through the shipped decoder entry point
        std::vector<char> back(static_cast<size_t>(in_len));
        int back_len = 0;
        if (boom_json_ppmd_dict_decode(f.data(), static_cast<int>(f.size()), dict, dict_len,
                                       back.data(), in_len, &back_len) != 0 ||
            back_len != in_len || std::memcmp(back.data(), in, static_cast<size_t>(in_len)) != 0) return -1;
        return boom_ffi_emit(f.data(), f.size(), out, out_capacity, out_len);
    } catch (...) { return -1; }
}

// ---------------------------------------------------------------------------
// Flag 0x28 — PRIMED PPMd TEXT (web HTML/CSS/JS), RESEARCH, unreleased.
// Spec: docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md; codec: primed_ppmd_text.hpp.
// Dictionaries are REGISTERED into the library once per process (the binding resolves the
// web registry src/primed-ppmd-text-dict-registry.json, verifies each blob's sha256 and
// passes the bytes); the library builds a primed-model SNAPSHOT per id on first use and
// restores it per call (memcpy of the used arena regions), so the ~0.3 s priming cost is paid
// once per process. A frame naming an unregistered id is a NAMED refusal (-4), never a
// substituted dictionary.

int boom_primed_text_register_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                   unsigned int order, unsigned int mem_mib, unsigned int type_mask)
{
    if (dict_len <= 0) return -1;
    try {
        return boom::ppt::Registry::get().add(id, dict, static_cast<size_t>(dict_len), order, mem_mib, type_mask);
    } catch (...) { return -1; }
}

// ffi >= 12200: the same, plus the registry's per-entry "minLen" (an ENCODER-only hint, never
// wire): the entry competes only for streams of at least min_len bytes, exactly as the JS
// reference codersFor() filters it. Without it the native encoder let every feed dictionary
// compete at every size (emitting frames the decode-speed rule meant to avoid, and differing
// from JS on real RSS). boom_primed_text_register_dict == this with min_len 0 (kept for ABI).
int boom_primed_text_register_dict_ex(unsigned int id, const unsigned char* dict, int dict_len,
                                      unsigned int order, unsigned int mem_mib, unsigned int type_mask,
                                      unsigned int min_len)
{
    if (dict_len <= 0) return -1;
    try {
        return boom::ppt::Registry::get().add(id, dict, static_cast<size_t>(dict_len), order, mem_mib, type_mask,
                                              static_cast<size_t>(min_len));
    } catch (...) { return -1; }
}

// A PRIMED-CM registry entry (registry "coder": "cm", record coder 2): the same blob store
// as the PPMd entries, but the model is a CM v1 context mixer primed with the blob and sized
// by hash_bits (registry "hashBits", 10..20). Until 1.16.0 this was reachable only from the
// C++ header (ppt_tool -k), so every FFI language refused ppt_js_cm_primed /
// ppt_compact_cm_primed with -4. type_mask as for register_dict: 1 CSS, 2 JS, 4 HTML, 8 XML
// (an encoder heuristic, never wire). Returns 0 ok (an identical re-registration is also 0);
// -1 bad args (id 0, null, len <= 0, len > PRIMED_FLOOR, hash_bits outside
// cm::MIN_HASH_BITS..MAX_HASH_BITS) or the id is already registered with different bytes,
// hashBits or coder (e.g. a PPMd entry).
int boom_primed_text_register_cm_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                      unsigned int hash_bits, unsigned int type_mask)
{
    if (!dict || dict_len <= 0) return -1;
    try {
        return boom::ppt::Registry::get().addCm(id, dict, static_cast<size_t>(dict_len), hash_bits, type_mask);
    } catch (...) { return -1; }
}

int boom_primed_text_dict_ids(const unsigned char* frame, int frame_len,
                              unsigned int* ids, int max_ids, int* n_ids)
{
    if (!frame || frame_len < 0 || !n_ids || max_ids < 0 || (max_ids > 0 && !ids)) return -1;
    *n_ids = 0;
    try {
        std::vector<uint32_t> v;
        const int r = boom::ppt::dictIds(frame, static_cast<size_t>(frame_len), v);
        if (r != 0) return r;
        if (static_cast<int>(v.size()) > max_ids) { *n_ids = static_cast<int>(v.size()); return -1; }
        for (size_t k = 0; k < v.size(); k++) ids[k] = v[k];
        *n_ids = static_cast<int>(v.size());
        return 0;
    } catch (...) { return -1; }
}

int boom_primed_text_decode(const unsigned char* frame, int frame_len,
                            char* out, int out_capacity, int* out_len)
{
    boom::ppt::Registry::lastRefusal().clear();  // the reason belongs to THIS call (boom_primed_text_last_refusal)
    if (!frame || frame_len < 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    *out_len = 0;
    try {
        boom::ppt::Header h;
        int r = boom::ppt::parseHeader(frame, static_cast<size_t>(frame_len), h);
        if (r != 0) return r;
        // amplification bound charged BEFORE any allocation (also re-checked in decode()).
        if (h.origLen > boom::ppt::budgetFor(static_cast<size_t>(frame_len))) return -3;
        if (static_cast<uint64_t>(out_capacity) < h.origLen) {
            if (h.origLen <= static_cast<uint64_t>(INT_MAX)) *out_len = static_cast<int>(h.origLen);
            return -1;
        }
        std::vector<uint8_t> o;
        r = boom::ppt::decode(frame, static_cast<size_t>(frame_len), o);
        if (r != 0) return r;
        return boom_ffi_emit(o.data(), o.size(), out, out_capacity, out_len);
    } catch (const std::bad_alloc&) { return -1; } catch (...) { return -1; }
}

// content_type: 1 = CSS, 2 = JS, 4 = HTML (selects which registered dicts compete; HTML also
// tries the component split). Full tournament over the registered dicts + cold PPMd; the
// caller's min() decides whether the frame beats its incumbent.
int boom_primed_text_encode(const unsigned char* in, int in_len, int content_type,
                            unsigned char* out, int out_capacity, int* out_len)
{
    boom::ppt::Registry::lastRefusal().clear();  // the reason belongs to THIS call (boom_primed_text_last_refusal)
    if (!in || in_len <= 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (content_type != 1 && content_type != 2 && content_type != 4 && content_type != 8) return -1;  // 8 = XML feeds
    *out_len = 0;
    try {
        std::vector<uint8_t> f;
        if (!boom::ppt::encodeBest(in, static_cast<size_t>(in_len), static_cast<unsigned>(content_type),
                                   boom::ppt::ColdOrders{}, {512}, f)) return -1;
        return boom_ffi_emit(f.data(), f.size(), out, out_capacity, out_len);
    } catch (...) { return -1; }
}

// mode 0 = batch (pre-compression: best bytes, CM coders included), 1 = interactive (per-request:
// CM only for inputs <= 8 KiB, so the frame meets max(size / 3 MB/s, 5 ms) decode on M1). Unlike
// boom_primed_text_encode (PPMd candidates only), both modes include the CM coders.
// mode 2 (ffi >= 12500) = interactive on the REQUEST PATH: mode 1, except that an input of at least
// BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES builds only the variants
// BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE names (routing-table.json ppt28-interactive.requestPath,
// generated into routing_c.h). Below the threshold mode 2 == mode 1 byte for byte. A server uses it
// for responses encoded per request; pre-compression and cache fills keep mode 0 / 1.
int boom_primed_text_encode_ex(const unsigned char* in, int in_len, int content_type, int mode,
                               unsigned char* out, int out_capacity, int* out_len)
{
    boom::ppt::Registry::lastRefusal().clear();  // the reason belongs to THIS call (boom_primed_text_last_refusal)
    if (!in || in_len <= 0 || !out_len || out_capacity < 0 || (out_capacity > 0 && !out)) return -1;
    if (content_type != 1 && content_type != 2 && content_type != 4 && content_type != 8) return -1;
    if (mode != 0 && mode != 1 && mode != 2) return -1;
    *out_len = 0;
    try {
        // the process-wide coder mask (boom_primed_text_set_coders; default PPMd + CM v1, as before)
        boom::ppt::ColdOrders co = boom::ppt::policyOrders(mode);
        if (mode == 2) {
            co.prune = BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE;
            co.pruneMin = BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES;
        }
        std::vector<uint8_t> f;
        if (!boom::ppt::encodeBest(in, static_cast<size_t>(in_len), static_cast<unsigned>(content_type), co, {512}, f)) return -1;
        return boom_ffi_emit(f.data(), f.size(), out, out_capacity, out_len);
    } catch (...) { return -1; }
}

// Build the primed snapshots of every registered 0x28 entry whose type mask intersects
// `type_mask` (1 CSS, 2 JS, 4 HTML, 8 XML) now rather than on first use. For a forking server:
// call it in the master after registration so workers share the immutable snapshots
// copy-on-write. Returns the number of entries built (>= 0), -1 on an internal failure.
// Since boom_ffi_version() >= 12100.
int boom_primed_text_prime(unsigned int type_mask)
{
    try {
        return boom::ppt::Registry::get().prime(type_mask);
    } catch (...) { return -1; }
}

// Per-thread 0x28 working memory: see boom_lz_ffi.h. Since boom_ffi_version() >= 12400.
int boom_primed_text_warm_thread(unsigned int type_mask)
{
    try {
        return boom::ppt::warmThread(type_mask);
    } catch (...) { return -1; }
}

long long boom_primed_text_release_thread(void)
{
    try {
        return static_cast<long long>(boom::ppt::releaseThread());
    } catch (...) { return -1; }
}

// Read-touch the built 0x28 snapshots of `type_mask` (see boom_lz_ffi.h). Since ffi >= 12600.
long long boom_primed_text_prefault(unsigned int type_mask)
{
    try {
        return static_cast<long long>(boom::ppt::prefaultSnapshots(type_mask));
    } catch (...) { return -1; }
}

// 0x28 primed-model memory cap (see boom_lz_ffi.h). Since ffi >= 13400.
unsigned long long boom_primed_text_set_memory_cap(unsigned long long bytes)
{
    try { return static_cast<unsigned long long>(boom::ppt::Registry::get().setMemoryCap(static_cast<size_t>(bytes))); }
    catch (...) { return 0; }
}
unsigned int boom_primed_text_set_max_models(unsigned int n)
{
    try { return boom::ppt::Registry::get().setMaxModels(n); } catch (...) { return 0; }
}
int boom_primed_text_set_resident_hint(unsigned int id, unsigned long long bytes)
{
    try { return boom::ppt::Registry::get().setResidentHint(id, static_cast<size_t>(bytes)); } catch (...) { return -1; }
}
unsigned long long boom_primed_server_cap_bytes(unsigned int type_mask, unsigned int threads_per_process,
                                                unsigned long long max_stream_bytes)
{
    try { return boom::ppt::serverCapBytes(type_mask, threads_per_process, max_stream_bytes); } catch (...) { return 0; }
}
unsigned long long boom_primed_server_cap_bytes2(unsigned int type_mask, unsigned int heavy_threads,
                                                 unsigned long long heavy_max_stream, unsigned int light_threads,
                                                 unsigned long long light_max_stream)
{
    try { return boom::ppt::serverCapBytes2(type_mask, heavy_threads, heavy_max_stream, light_threads, light_max_stream); }
    catch (...) { return 0; }
}
unsigned int boom_primed_text_set_coders(unsigned int mask)
{
    try { return boom::ppt::Registry::get().setCoders(mask); } catch (...) { return 0; }
}
unsigned long long boom_primed_server_cap_bytes3(unsigned int type_mask, unsigned int flags, unsigned int heavy_threads,
                                                 unsigned long long heavy_max_stream, unsigned int light_threads,
                                                 unsigned long long light_max_stream)
{
    try { return boom::ppt::serverCapBytes3(type_mask, flags, heavy_threads, heavy_max_stream, light_threads, light_max_stream); }
    catch (...) { return 0; }
}
unsigned int boom_primed_text_set_admit_wait_ms(unsigned int ms)
{
    try {
        boom::ppt::Registry& R = boom::ppt::Registry::get();
        const unsigned prev = R.admitWaitMs();
        R.setAdmitWaitMs(ms > 0x7FFFFFFFu ? 0x7FFFFFFF : static_cast<int>(ms));
        return prev;
    } catch (...) { return 0; }
}
int boom_primed_text_last_refusal(char* buf, unsigned int cap)
{
    try {
        const std::string& r = boom::ppt::Registry::lastRefusal();
        if (buf && cap) {
            const size_t k = r.size() < cap - 1 ? r.size() : cap - 1;
            std::memcpy(buf, r.data(), k);
            buf[k] = '\0';
        }
        return static_cast<int>(r.size());
    } catch (...) { return -1; }
}
unsigned int boom_primed_text_admit_wait_ms(void)
{
    try { return boom::ppt::Registry::get().admitWaitMs(); } catch (...) { return 0; }
}
int boom_primed_text_admit_stats(unsigned long long* waits, unsigned long long* timeouts, unsigned long long* refused_full,
                                 unsigned int* max_waiters)
{
    try {
        boom::ppt::Registry& R = boom::ppt::Registry::get();
        if (waits) *waits = R.admitWaits();
        if (timeouts) *timeouts = R.admitTimeouts();
        if (refused_full) *refused_full = R.admitRefusedFull();
        if (max_waiters) *max_waiters = R.admitMaxWaiters();
        return 0;
    } catch (...) { return -1; }
}
int boom_primed_text_budget_skips(unsigned long long* ppmd, unsigned long long* cm, unsigned long long* hx)
{
    try {
        boom::ppt::Registry& R = boom::ppt::Registry::get();
        if (ppmd) *ppmd = R.skips(boom::ppt::Registry::SKIP_PPMD);
        if (cm) *cm = R.skips(boom::ppt::Registry::SKIP_CM);
        if (hx) *hx = R.skips(boom::ppt::Registry::SKIP_HX);
        return 0;
    } catch (...) { return -1; }
}
int boom_primed_text_budget_stats(unsigned long long* resident, unsigned long long* cap, unsigned int* models)
{
    try {
        boom::ppt::Registry& R = boom::ppt::Registry::get();
        if (resident) *resident = R.resident();
        if (cap) *cap = R.memoryCap();
        if (models) *models = R.residentModels();
        return 0;
    } catch (...) { return -1; }
}

// 0x27/0x29 primed-model snapshot cache controls (ppmd_dict_snapshot_cache.hpp). Since ffi >= 12700.
int boom_ppmd_dict_cache_set_cap_mib(int mib)
{
    if (mib <= 0) return -1;
    try { boom::ppmdcache::Cache::get().setCapMiB(static_cast<size_t>(mib)); return 0; } catch (...) { return -1; }
}
int boom_ppmd_dict_cache_stats(unsigned long long* hits, unsigned long long* misses, unsigned long long* evictions,
                               unsigned long long* bytes, unsigned long long* entries)
{
    try {
        const boom::ppmdcache::Stats s = boom::ppmdcache::Cache::get().stats();
        if (hits) *hits = s.hits;
        if (misses) *misses = s.misses;
        if (evictions) *evictions = s.evictions;
        if (bytes) *bytes = s.bytes;
        if (entries) *entries = s.entries;
        return 0;
    } catch (...) { return -1; }
}
void boom_ppmd_dict_cache_clear(void)
{
    try { boom::ppmdcache::Cache::get().clear(); } catch (...) { }
}

int boom_ffi_version(void)
{
    // 1.39.0 — ONE landing (number assigned at merge, after TINY 13700; Col-E holds 13800), three parts:
    //         (c) flag 0x28 idle-snapshot EVICTION and admission:
    //         refcounted snapshots, an idle one (nothing pins it) evicted LRU-first when a charge does not fit
    //         (census #306: native skipped candidates Rust tried); a stream-boundary self-release of the thread's
    //         own idle charges; cross-thread reclaim of IDLE threads' arenas / CM workspaces (Go's cgo threads
    //         stranded them); decoder REbuilds of evicted snapshots spend the fleet rebuild credit; and the decoder
    //         ADMISSION WAIT, OPT-IN: boom_primed_text_set_admit_wait_ms(ms) (library DEFAULT 0 = fail fast; env
    //         BOOM_PRIMED_ADMIT_WAIT_MS) - a valid frame then waits for streams in flight instead of being refused -3,
    //         so a decode MAY BLOCK up to ms under contention; event-loop hosts keep 0. Read back with
    //         boom_primed_text_admit_wait_ms() / boom_primed_text_admit_stats().
    //         (b) flag 0x28 primed-model cap follow-ups (lead decisions 2026-11-21): boom_primed_text_set_coders(mask)
    //         (process-wide record-coder mask, bit 1 << coder id, default 0b00111 = PPMd + CM v1; prime() /
    //         warm_thread() build CM snapshots only when primed CM is enabled, so mask 1 = PPMd-only never builds or
    //         charges a CM model; decode unaffected; boom_primed_text_encode_ex now follows the mask) and
    //         boom_primed_server_cap_bytes3(type_mask, flags, heavy_threads, heavy_max_stream, light_threads,
    //         light_max_stream) (flags 1 CM, 2 HX; 0 = the PPMd-only figure; all-zero threads = the shared part).
    //         A thread keeps at most 3 of its own CM workspaces (LRU, views only). And boom_primed_text_budget_skips(&ppmd,
    //         &cm, &hx): process-wide counts of encoder candidates SKIPPED because the cap refused a charge (servers log
    //         them; a proof under the configured cap asserts 0).
    //         (a) flags 0x27 / 0x29 JOIN the process-wide primed-model memory budget of 0x28 (pre-release
    //         security item, lead 2026-11-21): their snapshots (dict-primed AND cold) are charged before the
    //         build and trued after it, and every 0x27 / 0x29 PPMd stream (decode AND encode) restores into the
    //         shared per-thread arena under the 0x28 ThreadCharge high-water, enforced per symbol through
    //         ppmd7_snap_decode_ex / _encode_ex (admission estimate: snapshot used bytes + 12 x order x stream
    //         length). A refusal is -3 by name ("... primed-model memory cap ...; refusing by name"); an encoder
    //         candidate refused by the cap is skipped. Output bytes unchanged (the snapshot contract).
    // 1.38.0 — added boom_columnar_entropy_decode: BOOM Columnar-E (self-framed 0xC1 coded / 0xC9 stored)
    //         decode, byte-identical to src/columnar-entropy.ts on pact/columnar-entropy-vectors; every bound
    //         tied to the frame bytes (length 256x, arena 34110 + 1024x, work 4096x); -3 names a limit.
    // 1.37.0 — BOOM TINY frame DECODE (markers 0xA1 / 0xA2 = one 0x28 record, 0xA3 / 0xA4 = one 0x27
    //         record; docs/plans/TINY-FRAME-2026-11-21.md): boom_tiny_info / boom_tiny_decode. Canonical
    //         length, n <= 8192, CRC-32 of the original, the 1 B primed floor with the restore charged;
    //         0xA0 / 0xA5-0xAF -2. No encoder emits TINY yet.
    // 1.36.0 — added boom_primed_server_cap_bytes2(type_mask, heavy_threads, heavy_max_stream, light_threads,
    //         light_max_stream): two thread classes, each with its own arena estimate; (m, n, s, 0, 0) ==
    //         boom_primed_server_cap_bytes(m, n, s). (It first appeared under 13500 in 25ae32bd; a 13500 library
    //         may lack it, so gate on >= 13600.) And the 0x28 PPMd arena estimate is ENFORCED: after every symbol
    //         a primed PPMd encode / decode whose arena use passes its charge reserves the delta or stops with -3
    //         by name (the overshoot is at most one symbol's allocation; the charge is a high-water mark).
    // 1.35.0 — flag 0x28 primed-model cap, RESIDENT accounting (lead decision 2026-11-21, option c): a PPMd working
    //         arena (per thread) and a build transient are charged min(arena, resident_base + growth_per_byte x
    //         stream length) from the generated BOOM_PRIMED_ARENA_RESIDENT[] instead of their virtual size; CM
    //         workspaces and self-check copies stay charged in full. Added boom_primed_server_cap_bytes(type_mask,
    //         threads_per_process, max_stream_bytes): the per-process cap a server sets BEFORE priming (snapshot
    //         union + one build transient + threads x (largest arena at max_stream + every CM workspace of the mask)).
    // 1.34.0 — flag 0x28 process-wide PRIMED-MODEL MEMORY CAP (shared contract with Rust/WASM): every primed
    //         snapshot (PPMd, CM v1, CM-HX) is charged its planned bytes BEFORE it is built, and so is every
    //         working arena at its virtual size (build transient, per-thread PPMd arena, per-(thread, snapshot) CM
    //         workspace, the encoder self-check copy); past the cap the record is refused -3 by name (a limit,
    //         never an OOM) and the encoder skips that candidate. release_thread refunds the thread's part. Added
    //         boom_primed_text_set_memory_cap(bytes) / boom_primed_text_set_max_models(n) (return the previous
    //         value), boom_primed_text_set_resident_hint(id, bytes) (registry "residentBytes": the planned charge of
    //         a PPMd entry; without it the whole arena is charged) and boom_primed_text_budget_stats(). Env BOOM_PRIMED_MODEL_BUDGET_MIB; precedence setter >
    //         env > default; default 384 MiB is PROVISIONAL. A server that primes in its master sets its cap
    //         first. Older libraries have no cap (unbounded snapshot builds).
    // 1.33.0 — flag 0x28 record coders 3 (CM-HX v1, cold; record u8 hashBits 10..hxHashCap = min(cmHashCap, 19))
    //         and 4 (CM-HX v1 primed on a "coder":"cm" registry entry; record varint dictId): boom_primed_text_decode
    //         and _dict_ids accept them (docs/plans/ppt28-wire-registry.json), byte-identical to the JS reference.
    //         Bounds as coders 1 / 2 (CPU bound -3, primed restore budget + 8 B floor -3), plus hashBits above the
    //         CM-HX cap -3 and coder 4 on an entry with hashBits > 19 -3; an unknown / PPMd dictId is -4 and coder
    //         >= 5 stays -2. ENCODE is unchanged (the hx knob, ColdOrders::hx, is off): no frame any encoder entry
    //         point emits changes. A library older than this returns -2 for a coder-3/4 record (reserved coder).
    // 1.32.0 — flag 0x29 primed-payload floor, the same rule (lead decision 2026-11-21: any dict-primed
    //         PPMd frame): boom_json_struct_ppmd_decode refuses dictId != 0 with a payload under 8 B as -3
    //         before any restore; the encoders never emit one. Census before landing: no committed 0x29
    //         fixture and no best frame over 4,094 real JSON files carries a primed payload under 8 B.
    // 1.31.0 — flag 0x27 primed-payload floor (one min-payload rule for 0x27 and 0x28, user decision
    //         2026-11-21): boom_json_ppmd_dict_decode refuses a dict-primed frame (dictId != 0) whose
    //         payload is under 8 B with -3 BEFORE any restore, and boom_json_ppmd_dict_encode returns -3
    //         rather than emit one. Cold frames have no floor. Older libraries still decode such a
    //         frame; a body that small now codes cold instead (a few bytes at most, on inputs of a few bytes).
    // 1.30.0 — flag 0x29 transform bit 5 INTLANE (spec JSON-STRUCTURAL-PPMD-FRAME §4.5): small-integer
    //         arrays (INT8 / UINT8 / SIGNBITS) cut into a lane coded by the BOOM Micro range coder.
    //         boom_json_struct_ppmd_decode inverts it (value budget V = min(2^24, 16 x body) charged
    //         before each array = -3; exact lane consumption and the placeholder count = -1);
    //         boom_json_struct_ppmd_encode accepts 0x20 and _encode_best's default list appends
    //         chain|0x20 when eligible. A library older than this refuses bit 5 with -2 (reserved
    //         transform bit), never a misread: gate on boom_ffi_version() >= 13000.
    // 1.29.0 — PPMd Text (0x1B) methods 0x03 = var.H + CRC32 and 0x04 = var.I + CRC32 of the ORIGINAL
    //         bytes (reflected 0xEDB88320, as flag 0x28). Decode verifies it (a mismatch = -5, the
    //         library's integrity code, nothing written); 0x01 / 0x02 stay accepted forever. boom_ppmd_text_encode{,_bounded} accept
    //         method 0x03 (emit-new: callers switch once every decoder in the fleet accepts it).
    // 1.28.0 — Binary Object PACKED_UINT8 (value marker 0x86, wire `0x86 varint(count) count x u8`):
    //         boom_binary_decode reads it, refusing a count larger than the remaining bytes BEFORE
    //         allocating; boom_binary_encode emits it for an all-integer array (>= 4 elements) in
    //         0..255 with some value > 127 (int8-fitting arrays still emit 0x80). Byte-identical to
    //         the JS reference (pact/bo-packed-uint8-vectors/vectors.json).
    // 1.27.0 — wire-neutral: boom_json_ppmd_dict_decode (0x27) and boom_json_struct_ppmd_decode (0x29)
    //         restore a cached primed-model SNAPSHOT for a non-empty dictionary instead of re-priming
    //         the model on every frame (ppmd_dict_snapshot_cache.hpp: keyed by the exact dictionary
    //         bytes, LRU over snapshot bytes, cap $BOOM_PPT_MODEL_CACHE_MIB, default 512 MiB). Added
    //         boom_ppmd_dict_cache_set_cap_mib / boom_ppmd_dict_cache_stats / boom_ppmd_dict_cache_clear.
    // 1.26.0 — added boom_primed_text_prefault(type_mask): read-touch the BUILT 0x28 snapshots so a
    //         forked worker maps the master's pages without copying them (a server calls it in the
    //         worker before it takes traffic). And, wire-neutral: primed PPMd snapshots and primed-CM
    //         snapshot tables live in READ-ONLY SHARED mappings (memfd on Linux, unlinked shm_open
    //         on macOS) where available; a primed PPMd restore is a MAP_PRIVATE copy-on-write view
    //         (BOOM_PPMD_SNAPSHOT_RESTORE=memcpy keeps the copy, BOOM_PPMD_COW_MAX_INPUT bounds it),
    //         and the encoder's self-check decodes primed CM on a copy-on-write VIEW of the snapshot
    //         instead of a ~117 MiB deep copy (BOOM_CM_SNAPSHOT_RESTORE=memcpy, BOOM_CM_COW_MAX_INPUT).
    //         The self-check now decodes EVERY frame, PPMd-only ones included; one that fails is
    //         declined (-1). Output byte-identical to 12500. Gate prefault on >= 12600.
    // 1.25.0 — boom_primed_text_encode_ex mode 2 (flag 0x28 REQUEST path): mode 1, except that an
    //         input of at least BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES (10,240,
    //         routing-table.json ppt28-interactive.requestPath, generated into routing_c.h) runs the
    //         "cascade" variant set: each family's base variant with every coder, the TOKPACK / LRD
    //         variants with only the base's winning coder. Wire unchanged; modes 0 / 1 byte-identical.
    //         Gate on >= 12500 before passing mode 2 (older libraries return -1).
    // 1.24.0 — added boom_primed_text_warm_thread(type_mask) / boom_primed_text_release_thread()
    //         (flag 0x28 per-THREAD working memory). warm builds the calling thread's PPMd arena
    //         and CM workspaces now (a server calls it before the thread takes traffic, so the
    //         first small encode no longer pays the ~100 MiB-per-dict workspace copy); release
    //         frees them (a large encode leaves ~0.25 GiB of arena resident). Gate on >= 12400.
    // 1.23.0 — Quantum decode/encode hardening (integration agent). (a) Strategies 0x03 and 0x0a
    //         are REFUSED (-2, out_len 0), fleet decision 57febef6; both were returned as
    //         IDENTITY before. (b) 0x08 / 0x09 value interning are INVERTED (0x09 = VI then key
    //         tokens); both were identity, so a real interned frame came back as its table bytes
    //         with rc 0. (c) boom_quantum_encode_binary / _json refuse input over the registry
    //         browserHardCap (16 MiB) with -1 / out_len 0, the store guard's shape, instead of
    //         emitting a frame no browser extension will inflate. (d) standalone-DDS (0x70) inner
    //         stages are capped at the EXACT size the DDS header implies, not the K_DDS allowance;
    //         a ZSTD inner frame declaring another size is -3 before decoding. Gate on >= 12300.
    // 1.22.0 — PPMd-family ENCODE in the library: boom_json_struct_ppmd_encode / _encode_best /
    //         _max_size (flag 0x29, a byte-identical port of src/json-struct-ppmd.ts incl.
    //         TOKPACK/TOKREF) and boom_json_ppmd_dict_encode (flag 0x27). Every frame is decoded
    //         back before it is returned and is refused (-3) when the decoder's amplification
    //         budget would refuse it. Plus boom_primed_text_register_dict_ex (flag 0x28): the
    //         registry minLen encoder hint, so the native 0x28 encoder filters candidates exactly
    //         as JS (before it, feed dictionaries competed at every size). Gate on >= 12200.
    // 1.21.0 — added boom_primed_text_prime(type_mask): build the 0x28 primed snapshots now
    //         (a forking server primes in its master so workers share them copy-on-write).
    //         Numbers are allocated in plugins/native/ffi-version-ledger.json, checked by
    //         scripts/check-ffi-ledger.mjs, so concurrent branches cannot reuse one silently.
    // 1.20.0 — PPMd TEXT (flag 0x1B), merged from main (merge/ppmd-0x1b). New
    //         exports boom_ppmd_text_decode / boom_ppmd_text_decode_frame (BOTH
    //         methods: 0x01 Ppmd8 var.I, 0x02 Ppmd7 var.H), boom_ppmd_text_encode
    //         (var.H only, byte-identical to src/text-ppmd.ts), and the shared
    //         inline-encode DoS policy boom_ppmd_memcode_for /
    //         boom_ppmd_gate_try_acquire / boom_ppmd_gate_release, and
    //         boom_ppmd_text_encode_bounded (the abort-early server encode nginx
    //         calls now that it links this library). RENUMBERED: on
    //         main these landed as 1.10.0-1.13.0, numbers this line had already
    //         spent (Micro v2, 0x27, 0x29, TOKPACK), and 1.14.0-1.19.0 are 0x28 /
    //         TOKREF / CM dict / Turbo encode / Quantum decode cap / bounded 0x70, so the whole 0x1B group takes the
    //         next free number and every binding's 0x1B gate is >= 12000. The
    //         "[main 1.1x.0]" entries below are the PPMd line's original labels.
    // 1.19.0 — standalone-DDS (0x0d 0x70, boom_bc7_decode_lossless) is bounded: the texture
    //         size its DDS header declares (from the dimensions) is refused -3 before any
    //         decode past min(256 MiB, K_DDS x frame bytes), the decoded payload must EQUAL it
    //         (-1 otherwise), and every xz/brotli/zstd stage is capped (-3) - before this it
    //         was unbounded (zstd sized to the declared FCS with a 2 GiB window, xz/brotli
    //         grew without limit, xz memlimit unlimited). boom_bc7_encode_lossless returns -2
    //         for a DDS whose payload is not header-exact and, like the Quantum encoders,
    //         emits only a frame its own bounded decoder accepts (the encoder self-check).
    //         All constants are GENERATED from quantum-marker-registry.json `amplification`.
    //         Gate on >= 11900.
    // 1.18.0 — Quantum decode (boom_quantum_decode_json / _binary) caps output at the
    //         input-tied amplification bound min(256 MiB, 1024 x payload bytes) instead of
    //         the caller's capacity: a frame declaring more is -3 (no size reported) where
    //         it used to be -1 + "needed" = the declared size. Gate on >= 11800.
    // 1.17.0 — added boom_json_lz_turbo_encode / boom_json_lz_turbo_max_size (flag 0x16
    //         ENCODE, direct sub-modes 0x60/0x40, every candidate decode-verified; cf44d207
    //         shipped them without a bump). Gate on boom_ffi_version() >= 11700.
    // 1.16.0 — added boom_primed_text_register_cm_dict (flag 0x28 primed-CM registry entries,
    //         coder 2). Before it no FFI language could decode a primed-CM record: they
    //         returned -4 (unregistered dictId), a named refusal, never a misread. Gate on
    //         boom_ffi_version() >= 11600.
    // 1.15.0 — flag 0x29 gains transform bit 0x10 TOKREF (RESEARCH, unreleased): TOKPACK with
    //         token back-references (`0x03 'r' d [+o] 0x03`), applied after DEDUP; exclusive
    //         with TOKPACK. Frames without bit 0x10 are byte-identical to 1.14.0; a 1.14.0
    //         library returns -2 for a TOKREF frame (reserved bit), never a misread. Gate on
    //         boom_ffi_version() >= 11500. Spec: JSON-STRUCTURAL-PPMD-FRAME §4.4.
    // 1.14.0 — added flag 0x28 PRIMED PPMd TEXT (RESEARCH, unreleased; web HTML/CSS/JS):
    //         boom_primed_text_register_dict / _dict_ids / _decode / _encode. Same shared
    //         Ppmd7 engine, primed-model snapshots (ppmd7-dict/boom_ppmd7_snapshot.c).
    //         Returns 0 ok; -1 data error / CRC mismatch / capacity (*out_len = needed);
    //         -2 not a (2,0x28) layout-1 frame or reserved transform bits; -3 the declared
    //         length or a cold arena breached its input-tied cap (min(256 MiB, 1024 *
    //         frame bytes)); -4 the frame names a dictId that is not registered. Gate on
    //         boom_ffi_version() >= 11400.
    // 1.13.0 — flag 0x29 gains transform bit 0x08 TOKPACK (still RESEARCH, unreleased):
    //         high-entropy token runs inside JSON strings come back from a uniform
    //         range-coded side region (8 fixed alphabets). Frames without bit 0x08 are
    //         byte-identical to 1.12.0; a 1.12.0 library returns -2 for a TOKPACK frame
    //         (reserved bit), never a misread. Gate on boom_ffi_version() >= 11300.
    // 1.12.0 — added boom_json_struct_ppmd_decode + boom_json_struct_ppmd_dict_id
    //         (flag 0x29, FLAG_JSON_STRUCT_PPMD, RESEARCH — not emitted by any
    //         encoder in the fleet yet): structural PPMd large-JSON decode = the
    //         0x27 dict-primed Ppmd7 stage + inverse value-split + inverse subtree
    //         dedup, CRC32-checked, byte-exact to the ORIGINAL body. Returns 0 ok;
    //         -1 data error / CRC mismatch / capacity too small (*out_len =
    //         needed); -2 not a (2,0x29) layout-v1 frame or reserved transform
    //         bits; -3 a declared length or a back-reference expansion breached
    //         the budget min(256 MiB, 1024 * payload bytes). Gate on
    //         boom_ffi_version() >= 11200 before naming it.
    // 1.11.0 — added boom_json_ppmd_dict_decode (flag 0x27, FLAG_JSON_PPMD_DICT):
    //         dict-primed PPMd var.H large-JSON decode. The Ppmd7 engine + the
    //         priming delta are compiled in, so the eleven FFI languages inherit
    //         0x27 decode. The binding resolves the varint dictId against the
    //         versioned registry and passes the dictionary bytes in (0 = cold);
    //         an unknown dictId is the binding's NAMED refusal. Returns 0 ok;
    //         -1 data error / capacity too small (*out_len = needed); -2 not a
    //         (2,0x27) frame; -3 the declared length breached the amplification
    //         bound min(256 MiB, 1024 * payload bytes). Gate on
    //         boom_ffi_version() >= 11100 before naming it.
    // 1.10.0 — BOOM MICRO v2 (infix-LZ, header 0xB2). boom_micro_encode now emits
    //         v2 for inputs > 2048 B when it wins and is within the decoder's
    //         output budget (else v1); boom_micro_decode now ACCEPTS 0xB2 and runs
    //         the greedy LZ match-copy loop over the string residual, bounded by a
    //         per-OUTPUT-byte amplification budget (MicroLimitError -> -3). v1
    //         (0xB1/0xB9) output is byte-identical to before. 0xB3+ still -2. The
    //         eleven FFI languages inherit v2 decode AND encode through this.
    // [main 1.13.0, here part of 1.20.0] — SHARED PPMd inline-encode DoS POLICY. New exports
    //          boom_ppmd_memcode_for(size_t len) (smallest memCode whose arena
    //          is >= ~8x the body) and the per-process concurrency gate
    //          boom_ppmd_gate_try_acquire() / boom_ppmd_gate_release() (default
    //          cap 2 in flight). These were five SEPARATE copies, one per server
    //          (nginx/apache/lighttpd/litespeed/varnish); the one definition now
    //          lives in plugins/cpp/include/boom/ppmd_policy.hpp, the four C
    //          servers call it as C++ and Varnish calls these C re-exports.
    //          Behaviour is unchanged (memCode 0 for the <=256 KiB inline band,
    //          cap 2). Gate on boom_ffi_version() >= 12000 before naming them.
    // [main 1.12.0, here part of 1.20.0] — PPMd TEXT (flag 0x1B) method 0x02 (Ppmd7 var.H) ENCODE. New export
    //          boom_ppmd_text_encode(method, order, memCode, in, in_len, out,
    //          out_capacity, out_len) writes a complete BOOM 0x1B frame that is
    //          BYTE-IDENTICAL to the JS reference (src/text-ppmd.ts) for the same
    //          (order, memCode) — the stream is the vendored public-domain
    //          Ppmd7Enc.c (7-Zip range coder) over the SAME model Ppmd7.c the
    //          decoder already drives. method 0x02 only (var.I encode not built);
    //          order 0 => default 32; -2 for an unsupported method, -1 on a
    //          too-small buffer (*out_len = needed size, or 0 if > INT_MAX). This
    //          gives the 11 FFI languages PPMd Text encode and lets the C servers
    //          route large text/JSON through it. Gate on
    //          boom_ffi_version() >= 12000 before naming the encoder.
    // [main 1.11.0, here part of 1.20.0] — PPMd TEXT wire FREEZE + method 0x02 (Ppmd7 var.H) DECODE. The
    //          PARAMS byte is repartitioned to (order<<2)|memCode (6-bit order
    //          2..63, 2-bit memCode -> {16,32,64,128} MiB); this SUPERSEDES the
    //          old nibble layout (order-2 / memMiB-1) — both the decoder and the
    //          committed vectors use the new layout. boom_ppmd_text_decode now
    //          dispatches on method: 0x01 = Ppmd8 var.I (EndMarker, no length,
    //          order<=16); 0x02 = Ppmd7 var.H (vendored plugins/native/ppmd7/,
    //          7-Zip LZMA SDK; NO EndMarker, so the stream begins with a LEB128
    //          uncompressed length and order<=64). The -3 amplification bound
    //          applies to BOTH: var.H's declared length is validated against
    //          min(256 MiB, in_len*256) BEFORE allocation. Gate on
    //          boom_ffi_version() >= 12000 before naming method 0x02.
    // [main 1.10.0, here part of 1.20.0] — PPMd TEXT (flag 0x1B) DECODE. New exports boom_ppmd_text_decode
    //          (method+params+raw stream) and boom_ppmd_text_decode_frame (whole
    //          BOOM 0x1B envelope). DECODE ONLY — encode stays in the JS/other
    //          paths. Model is the vendored public-domain Ppmd8 var.I codec
    //          (plugins/native/ppmd8/, 7-Zip LZMA SDK). NEW RETURN CODE on these
    //          two entry points: -3 = the decompression-amplification bound
    //          (min(256 MiB, in_len*256)) was exceeded; the frame carries no
    //          output length so the bound is the only backstop. -2 = not a
    //          PPMd-Text frame / unsupported method. Gate on
    //          boom_ffi_version() >= 11000 before naming either.
    // 1.9.0 — QUANTUM STRATEGY-MARKER INVERSION. boom_quantum_decode_json and
    //         boom_quantum_decode_binary inverted exactly ONE marker (0x51, raw +
    //         zstd) and refused every other with -2. Eleven languages — go, java,
    //         java-openj9, kotlin, dotnet, swift, julia, ruby, ruby-ext, php,
    //         php-ext — have no Quantum code of their own and reach it only
    //         through this library, so they could read only the simplest payload
    //         the format allows. They now invert strategies 0x00-0x0A, 0x0D (per
    //         sub-marker), 0x0E and 0x0F, plus the packed-integer-series
    //         compressor, with no external data required.
    //         NEW RETURN CODE ON THESE TWO ENTRY POINTS: -3, a declared size or a
    //         decode work bound was exceeded. It was already -3 on
    //         boom_micro_decode; gate on boom_ffi_version() >= 10900 to name it
    //         here. Older bindings see a non-zero error, so it is backward
    //         compatible. -2 still means exactly "this build does not invert that
    //         marker", and a refusal still writes nothing.
    //         NEW EXPORT boom_quantum_set_dict_provider: the two dictionary
    //         strategies and the markup compressor need a trained dictionary the
    //         payload does not carry, and that set is distributed separately. With
    //         no provider registered they return -2 exactly as before, so this is
    //         purely additive.
    //         NOT inverted, deliberately and loudly: marker 0x10, compressor 0x02,
    //         and engine sub-markers 0x40/0x50/0x70/0x80 — each carries its own
    //         container, and treating one as transform-free would return
    //         transformed bytes with rc=0, which is the failure mode this whole
    //         change exists to avoid.
    // 1.8.0 — A2 + A3 DECODE.
    //         A2: boom_text_decode now reads wrapper marker 12 (FSE normalised-count
    //         frequency tables) wherever it read markers 4-11, so every JS-encoded
    //         buffered Text LZ payload remains readable now that 'fse' is the JS
    //         encoder's default table mode. No new export and no ABI change - the
    //         marker is inside the block, so a caller needs no code change at all.
    //         NOTE flag 0x81 (Streaming Text LZ) is NOT affected: its block format has
    //         fixed-size raw tables and no marker byte, so marker 12 cannot occur there.
    //         A3: new exports boom_lz_prefix_dict_frame_info / boom_lz_prefix_dict_id /
    //         boom_lz_prefix_dict_decode decode flag 0x19 VERSION 2 (Text LZ against a
    //         prefix dictionary). These introduce two return codes that exist nowhere
    //         else in this ABI: -4 = the dictionary the frame names was not supplied
    //         (or a different one was), and -5 = the payload digest did not match after
    //         decode. Gate on boom_ffi_version() >= 10800 before naming either; older
    //         bindings see only a non-zero error, so this is backward compatible.
    //         Frame version 1 (A3's own simpler codec) is refused by name as -2, never
    //         mis-read as version 2.
    // 1.7.0 — boom_micro_decode now returns -3 (not -1) when a declared LIMIT is
    //         exceeded, so a limit failure is distinguishable from a checksum
    //         mismatch at the ABI. MANIFEST.json requires limits by NAME, and the
    //         work-budget case cannot be pre-validated from the frame header.
    //         Bindings that do not know -3 still see a non-zero error, so this is
    //         backward compatible; gate on boom_ffi_version() >= 10700 to name it.
    // 1.6.0 — added boom_micro_encode / boom_micro_decode / boom_micro_max_size
    //         (BOOM Micro, the sub-2 KB JSON codec; self-framed 0xB1/0xB9, no
    //         BOOM envelope). Byte-identical to the JS reference and the Python
    //         port over all 156 benchmarks/micro-json/corpus files.
    // 1.5.0 — added boom_css_micro_encode + boom_css_micro_max_size (closes the
    //         "no FFI language can produce CSS Micro" gap) and
    //         boom_quantum_encode_json / boom_quantum_decode_json (flag 0x25,
    //         strategy RAW+ZSTD 0x51 only — the 19-engine tournament is not
    //         linked here; see the header for what that does and does not mean).
    // 1.4.0 — added boom_text_decode_streaming (flag 0x81) + boom_css_micro_decode;
    //         boom_text_decode now returns -2 for a BOOM header of another mode.
    // 1.3.0 — added BC7 lossless tournament (sub-formats 0x07/0x0C/0x0D)
    return 13900;
}

} // extern "C"
