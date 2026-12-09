/**
 * BOOM PPMd Text decode (flag 0x1B) — in-process C++ decoder, BOTH methods.
 *
 * Decodes the FROZEN BOOM PPMd Text wire:
 *
 *     "BOOM" 0x02 0x1B  method  params  <body>
 *
 *   method 0x01 = Ppmd8 var.I (7-Zip LZMA SDK, RESTART restore). EndMarker
 *                 terminated, NO stored length, decode-order cap 16.
 *   method 0x02 = Ppmd7 var.H (7-Zip LZMA SDK, 7z range coder). NO EndMarker;
 *                 the body begins with a LEB128 varint uncompressed length,
 *                 then the raw stream. decode-order cap 64.
 *   params      = (order << 2) | memCode ; memCode -> {16,32,64,128} MiB arena.
 *
 * Normative spec: docs/plans/BOOM-PPMD-TEXT-WIRE-2026-11-10.md
 *
 * ---------------------------------------------------------------------------
 * REUSE, not re-port. The PPMd model itself is the vendored public-domain
 * 7-Zip LZMA SDK code in plugins/native/ppmd7/ and plugins/native/ppmd8/,
 * reached through BOOM's thin C decode drivers (boom_ppmd7.c / boom_ppmd8.c):
 *
 *     ppmd8_decode_alloc()  — var.I, EndMarker terminated
 *     ppmd7_decode_alloc()  — var.H, exact symbol count
 *
 * This header does ONLY BOOM framing, the params codec, the LEB128 length,
 * the decompression-amplification bound and the capacity copy — byte-for-byte
 * the same policy as the FFI in plugins/native/boom_lz_ffi.cpp
 * (boom_ppmd_text_decode / _frame), so a frame decodes identically here, under
 * libboom_lz, under the WASM decoder and under the JS reference.
 *
 * BUILD / LINK (this is NOT a fully header-only unit — the coder lives in C):
 *   The six vendored C translation units must be compiled and linked in. See
 *   plugins/cpp/test/ppmd_text_test.cpp for the exact command. In short:
 *     cc  -c plugins/native/ppmd7/ *.c   (3 objs, as C)
 *     cc  -c plugins/native/ppmd8/ *.c   (3 objs, as C)
 *     g++ -std=c++17 -I plugins/cpp/include your_tu.cpp <the 6 objs>
 *   (boom_ppmd7.c and boom_ppmd8.c each define a file-local CByteIn, so they
 *   MUST stay SEPARATE translation units — never unity-include both.)
 *
 * ---------------------------------------------------------------------------
 * DECOMPRESSION-AMPLIFICATION BOUND (normative, BOTH methods)
 *
 * Output is bounded by an INPUT-TIED budget  min(HARD_CAP, bodyBytes * K)
 * with K = 256 (10x the largest real-corpus ratio of 25x) and HARD_CAP 256 MiB,
 * charged BEFORE/while allocating the output:
 *   - var.I: the C driver grows the output buffer only up to the budget and
 *     refuses (-3) the moment the next byte would cross it — a frame that emits
 *     a lot from few bytes is stopped early.
 *   - var.H: the declared varint length is validated against the budget BEFORE
 *     the output buffer is allocated, so a lying length can never force an
 *     over-allocation.
 * The model ARENA (memCode, up to 128 MiB) is deliberately NOT tied to input:
 * it is a fixed format ceiling, symmetric with the encoder, and freed on
 * completion (see the spec's "model arena" section). Only OUTPUT is attacker-
 * amplifiable, and only OUTPUT is bounded against input.
 */
#ifndef BOOM_PPMD_TEXT_HPP
#define BOOM_PPMD_TEXT_HPP

#include <cstddef>
#include <cstdint>
#include <vector>

// Vendored C decode drivers (plugins/native/ppmd{7,8}/boom_ppmd{7,8}.h). The
// wire is frozen, so the prototypes are declared inline here to keep this header
// free of a path dependency on the native tree. They must match those files.
extern "C" {
int ppmd8_decode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char* in, size_t in_len,
                       unsigned char** out, size_t* out_len,
                       size_t budget_cap);
void ppmd8_free(unsigned char* p);
int ppmd7_decode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char* in, size_t in_len,
                       size_t out_length,
                       unsigned char** out, size_t* out_len,
                       size_t budget_cap);
void ppmd7_free(unsigned char* p);
}

namespace boom {
namespace ppmd {

// Status mirrors the FFI return convention (boom_lz_ffi.cpp):
//   Ok (0), Error (-1) corrupt/bad-params, NotPpmdText (-2) wrong frame/method,
//   BoundExceeded (-3) the input-tied amplification bound (a declared or
//   attempted output over min(HARD_CAP, bodyBytes*K)).
enum class Status : int {
  Ok = 0,
  Error = -1,
  NotPpmdText = -2,
  BoundExceeded = -3,
  IntegrityMismatch = -5,  // method 0x03 / 0x04: decoded bytes do not match the frame's CRC32
};

// Reflected CRC-32 (0xEDB88320), as flag 0x28 and 0x1B methods 0x03 / 0x04.
inline uint32_t crc32(const uint8_t* d, size_t n) {
  struct T { uint32_t t[256]; T() { for (uint32_t i = 0; i < 256; i++) { uint32_t c = i; for (int k = 0; k < 8; k++) c = (c & 1) ? 0xEDB88320u ^ (c >> 1) : c >> 1; t[i] = c; } } };
  static const T tab;
  uint32_t c = 0xFFFFFFFFu;
  for (size_t i = 0; i < n; i++) c = tab.t[(c ^ d[i]) & 0xFF] ^ (c >> 8);
  return c ^ 0xFFFFFFFFu;
}

// FROZEN constants — must equal boom_lz_ffi.cpp's.
static const uint64_t kHardCap = 256ULL * 1024 * 1024;  // 256 MiB
static const uint64_t kRatioK  = 256;                   // per body byte
static const unsigned kMemMiB[4] = { 16u, 32u, 64u, 128u };

// Decode a raw PPMd body (everything after the 8-byte BOOM header).
//   method/params : offsets 6 and 7 of the frame.
//   in/in_len     : the body (offset 8..end); for method 0x02 this INCLUDES the
//                   LEB128 length prefix, and the budget is tied to its length —
//                   exactly as the FFI charges it.
inline Status decode(int method, int params,
                     const uint8_t* in, size_t in_len,
                     std::vector<uint8_t>& out) {
  out.clear();
  if (in == nullptr) return Status::Error;

  // Methods 0x04 / 0x03 = var.I / var.H + a little-endian CRC32 of the ORIGINAL bytes
  // (0x04: crc32 then the var.I stream; 0x03: LEB128 length, crc32, then the var.H stream).
  // 0x01 / 0x02 carry no integrity field: a damaged stream can decode to wrong bytes with no
  // error. The CRC bytes are not charged to the amplification budget (as libboom_lz).
  if (method == 0x04 || method == 0x03) {
    size_t at = 0;
    if (method == 0x03) {
      for (;;) {
        if (at >= in_len || at > 9) return Status::Error;
        if ((in[at++] & 0x80) == 0) break;
      }
    }
    if (in_len < at + 4) return Status::Error;
    const uint32_t want = static_cast<uint32_t>(in[at]) | (static_cast<uint32_t>(in[at + 1]) << 8) |
                          (static_cast<uint32_t>(in[at + 2]) << 16) | (static_cast<uint32_t>(in[at + 3]) << 24);
    std::vector<uint8_t> body(in, in + at);
    body.insert(body.end(), in + at + 4, in + in_len);
    const Status st = decode(method == 0x04 ? 0x01 : 0x02, params, body.data(), body.size(), out);
    if (st != Status::Ok) return st;
    if (crc32(out.data(), out.size()) != want) { out.clear(); return Status::IntegrityMismatch; }
    return Status::Ok;
  }

  const unsigned order    = static_cast<unsigned>((params >> 2) & 0x3F);
  const unsigned mem_size = kMemMiB[params & 0x03] << 20;

  uint64_t budget = static_cast<uint64_t>(in_len) * kRatioK;
  if (budget > kHardCap) budget = kHardCap;

  if (method == 0x01) {
    // Ppmd8 var.I: EndMarker terminated, no stored length. order <= 16.
    if (order < 2 || order > 16) return Status::Error;
    unsigned char* decoded = nullptr;
    size_t decoded_len = 0;
    const int rc = ppmd8_decode_alloc(order, mem_size, in, in_len,
                                      &decoded, &decoded_len,
                                      static_cast<size_t>(budget));
    if (rc != 0) {
      if (decoded) ppmd8_free(decoded);
      return (rc == -3) ? Status::BoundExceeded : Status::Error;
    }
    out.assign(decoded, decoded + decoded_len);
    ppmd8_free(decoded);
    return Status::Ok;
  }

  if (method == 0x02) {
    // Ppmd7 var.H: NO EndMarker. Body = LEB128(uncompressedLength) + stream.
    if (order < 2 || order > 64) return Status::Error;
    uint64_t declared = 0;
    int shift = 0;
    size_t pos = 0;
    for (;;) {
      if (pos >= in_len) return Status::Error;           // truncated varint
      const unsigned b = in[pos++];
      declared += static_cast<uint64_t>(b & 0x7F) << shift;
      if ((b & 0x80) == 0) break;
      shift += 7;
      if (shift > 56) return Status::Error;              // absurd length
    }
    // Reject a lying length against the input-tied budget BEFORE allocating.
    if (declared > budget) return Status::BoundExceeded;
    const uint8_t* stream = in + pos;
    const size_t stream_len = in_len - pos;
    unsigned char* decoded = nullptr;
    size_t decoded_len = 0;
    const int rc = ppmd7_decode_alloc(order, mem_size, stream, stream_len,
                                      static_cast<size_t>(declared),
                                      &decoded, &decoded_len,
                                      static_cast<size_t>(budget));
    if (rc != 0) {
      if (decoded) ppmd7_free(decoded);
      return (rc == -3) ? Status::BoundExceeded : Status::Error;
    }
    out.assign(decoded, decoded + decoded_len);
    ppmd7_free(decoded);
    return Status::Ok;
  }

  return Status::NotPpmdText;  // unsupported method byte
}

// True if `data` begins with a BOOM PPMd Text header ("BOOM" 0x02 0x1B).
inline bool isPpmdTextFrame(const uint8_t* data, size_t len) {
  return data != nullptr && len >= 8 &&
         data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D &&
         data[4] == 0x02 && data[5] == 0x1B;
}

// Decode a complete BOOM PPMd Text frame ("BOOM" 0x02 0x1B method params body).
// Returns NotPpmdText for any non-0x1B BOOM frame or a frame too short to hold
// the 8-byte header.
inline Status decodeFrame(const uint8_t* data, size_t len,
                          std::vector<uint8_t>& out) {
  out.clear();
  if (!isPpmdTextFrame(data, len)) return Status::NotPpmdText;
  const int method = data[6];
  const int params = data[7];
  return decode(method, params, data + 8, len - 8, out);
}

}  // namespace ppmd
}  // namespace boom

#endif  // BOOM_PPMD_TEXT_HPP
