/**
 * BCn / BC7 shuffle primitives for the standalone-DDS lossless tournament.
 *
 * Portions of the BCn byte-shuffle approach are derived from Microsoft's
 * Game Asset Conditioning Library (GACL), Copyright (c) Microsoft Corporation,
 * licensed under the MIT License (https://github.com/microsoft/GACL).
 * See THIRD-PARTY-NOTICES.md at the repository root.
 *
 * C++ port of boom-quantum-compressor bindings/c-abi/src/bcn_shuffle.rs.
 * Only the pieces needed by the libboom_lz lossless BC7 tournament are
 * ported:
 *   - parse_dds()              : DDS header parse (legacy FourCC + DX10)
 *   - shuffle / unshuffle      : positional byte transpose (BC1/3/4/5/7-JOIN)
 *   - shuffle_bc7_bucketed     : Algorithm-A mode-bucketed transpose (BC7)
 *   - unshuffle_bc7_bucketed   : inverse of the above
 *   - BucketedBc7 to/from_bytes: `BC7B` wire format
 *
 * Wire formats are byte-identical to the Rust reference so that
 * quantum::decompress() round-trips C++-produced payloads.
 *
 * BC7-JOIN / mode-bucket techniques adapted from Microsoft GACL (MIT license).
 */
#ifndef BOOM_BCN_SHUFFLE_HPP
#define BOOM_BCN_SHUFFLE_HPP

#include <cstdint>
#include <cstring>
#include <vector>
#include <array>
#include <optional>
#include <utility>

namespace boom {
namespace bcn {

enum class BcnFormat : uint8_t {
    Bc1 = 0,
    Bc3 = 1,
    Bc4 = 2,
    Bc5 = 3,
    Bc7Join = 4,
};

inline size_t block_bytes(BcnFormat f) {
    switch (f) {
        case BcnFormat::Bc1:
        case BcnFormat::Bc4:
            return 8;
        case BcnFormat::Bc3:
        case BcnFormat::Bc5:
        case BcnFormat::Bc7Join:
            return 16;
    }
    return 16;
}

inline uint8_t bcn_format_to_byte(BcnFormat f) {
    return static_cast<uint8_t>(f);
}

inline std::optional<BcnFormat> byte_to_bcn_format(uint8_t b) {
    switch (b) {
        case 0: return BcnFormat::Bc1;
        case 1: return BcnFormat::Bc3;
        case 2: return BcnFormat::Bc4;
        case 3: return BcnFormat::Bc5;
        case 4: return BcnFormat::Bc7Join;
        default: return std::nullopt;
    }
}

/**
 * Parse a DDS header. Returns {format, header_len} or nullopt for
 * out-of-scope / malformed files. Mirrors bcn_shuffle.rs::parse_dds exactly.
 */
inline std::optional<std::pair<BcnFormat, size_t>> parse_dds(const uint8_t* data, size_t len) {
    if (len < 128) return std::nullopt;
    if (std::memcmp(data, "DDS ", 4) != 0) return std::nullopt;
    const uint8_t* four_cc = data + 84;
    if (std::memcmp(four_cc, "DXT1", 4) == 0) return std::make_pair(BcnFormat::Bc1, (size_t)128);
    if (std::memcmp(four_cc, "DXT5", 4) == 0) return std::make_pair(BcnFormat::Bc3, (size_t)128);
    if (std::memcmp(four_cc, "ATI1", 4) == 0 || std::memcmp(four_cc, "BC4U", 4) == 0)
        return std::make_pair(BcnFormat::Bc4, (size_t)128);
    if (std::memcmp(four_cc, "ATI2", 4) == 0 || std::memcmp(four_cc, "BC5U", 4) == 0)
        return std::make_pair(BcnFormat::Bc5, (size_t)128);
    if (std::memcmp(four_cc, "DX10", 4) == 0) {
        if (len < 148) return std::nullopt;
        uint32_t dxgi = (uint32_t)data[128] | ((uint32_t)data[129] << 8) |
                        ((uint32_t)data[130] << 16) | ((uint32_t)data[131] << 24);
        switch (dxgi) {
            case 71: case 72: return std::make_pair(BcnFormat::Bc1, (size_t)148);
            case 77: case 78: return std::make_pair(BcnFormat::Bc3, (size_t)148);
            case 80: case 81: return std::make_pair(BcnFormat::Bc4, (size_t)148);
            case 83: case 84: return std::make_pair(BcnFormat::Bc5, (size_t)148);
            case 97: case 98: case 99: return std::make_pair(BcnFormat::Bc7Join, (size_t)148);
            default: return std::nullopt;
        }
    }
    return std::nullopt;
}

/**
 * The EXACT BCn payload size a DDS header declares (sum over mips of
 * ceil(w/4) x ceil(h/4) x block bytes, x depth for volumes, x DX10 arraySize, x 6 for
 * cube maps) - computed from the DIMENSIONS, never read from a length field. Mirrors
 * boomstorage::bcn_shuffle::dds_declared_payload_len (Rust) exactly; verified equal to
 * file size - header length on all 428 real BCn files in the local GACL corpus.
 * nullopt: not a header parse_dds accepts, or the size overflows 64 bits.
 */
inline std::optional<uint64_t> dds_declared_payload_len(const uint8_t* h, size_t len) {
    auto parsed = parse_dds(h, len);
    if (!parsed) return std::nullopt;
    const size_t header_len = parsed->second;
    if (len < header_len) return std::nullopt;
    auto u32 = [&](size_t o) -> uint64_t {
        return (uint64_t)h[o] | ((uint64_t)h[o + 1] << 8) | ((uint64_t)h[o + 2] << 16) | ((uint64_t)h[o + 3] << 24);
    };
    const uint64_t flags = u32(8), height = u32(12), width = u32(16), depth = u32(24), mips = u32(28);
    const uint64_t caps2 = u32(112);
    bool cube = (caps2 & 0x200) != 0;
    const bool volume = (caps2 & 0x200000) != 0;
    uint64_t array = 1;
    if (header_len == 148) {
        cube = cube || (u32(136) & 0x4) != 0;
        array = u32(140) > 0 ? u32(140) : 1;
    }
    const uint64_t levels = ((flags & 0x20000) != 0 && mips > 0) ? mips : 1;
    if (levels > 32) return std::nullopt;
    const uint64_t bb = block_bytes(parsed->first);
    const uint64_t LIM = ~(uint64_t)0;
    uint64_t total = 0;
    for (uint64_t i = 0; i < levels; ++i) {
        uint64_t wi = width >> i, hi = height >> i;
        if (wi == 0) wi = 1;
        if (hi == 0) hi = 1;
        uint64_t di = volume ? (depth >> i) : 1;
        if (di == 0) di = 1;
        const uint64_t bw = (wi + 3) / 4, bh = (hi + 3) / 4;   // each <= 2^30
        uint64_t lvl = bw * bh;                                // <= 2^60
        if (lvl > LIM / bb) return std::nullopt;
        lvl *= bb;
        if (di != 0 && lvl > LIM / di) return std::nullopt;
        lvl *= di;
        if (total > LIM - lvl) return std::nullopt;
        total += lvl;
    }
    const uint64_t mult = array * (cube ? 6 : 1);              // array <= 2^32
    if (mult != 0 && total > LIM / mult) return std::nullopt;
    return total * mult;
}

/** Positional transpose. Returns false if not block-aligned. */
inline bool shuffle(BcnFormat format, const uint8_t* data, size_t len, std::vector<uint8_t>& out) {
    size_t stride = block_bytes(format);
    if (len % stride != 0) return false;
    size_t block_count = len / stride;
    out.assign(len, 0);
    for (size_t p = 0; p < stride; ++p) {
        size_t dst_off = p * block_count;
        for (size_t b = 0; b < block_count; ++b)
            out[dst_off + b] = data[b * stride + p];
    }
    return true;
}

/** Inverse positional transpose. */
inline bool unshuffle(BcnFormat format, const uint8_t* data, size_t len, std::vector<uint8_t>& out) {
    size_t stride = block_bytes(format);
    if (len % stride != 0) return false;
    size_t block_count = len / stride;
    out.assign(len, 0);
    for (size_t p = 0; p < stride; ++p) {
        size_t src_off = p * block_count;
        for (size_t b = 0; b < block_count; ++b)
            out[b * stride + p] = data[src_off + b];
    }
    return true;
}

// ── BC7 mode-bucketed shuffle (Algorithm A) ─────────────────────────────────

struct BucketedBc7 {
    std::array<uint32_t, 8> counts{};
    std::vector<uint8_t> mode_stream;
    std::array<std::vector<uint8_t>, 8> buckets;

    /** Serialise into the `BC7B` wire layout (matches Rust to_bytes). */
    std::vector<uint8_t> to_bytes() const {
        uint64_t total_blocks = 0;
        for (uint32_t c : counts) total_blocks += c;
        std::vector<uint8_t> out;
        out.reserve(4 + 32 + (size_t)total_blocks + (size_t)total_blocks * 16);
        out.insert(out.end(), {'B', 'C', '7', 'B'});
        for (uint32_t c : counts) {
            out.push_back((uint8_t)(c & 0xFF));
            out.push_back((uint8_t)((c >> 8) & 0xFF));
            out.push_back((uint8_t)((c >> 16) & 0xFF));
            out.push_back((uint8_t)((c >> 24) & 0xFF));
        }
        out.insert(out.end(), mode_stream.begin(), mode_stream.end());
        for (int m = 0; m < 8; ++m)
            out.insert(out.end(), buckets[m].begin(), buckets[m].end());
        return out;
    }

    /** Deserialise from `BC7B` wire layout. Returns nullopt on malformed. */
    static std::optional<BucketedBc7> from_bytes(const uint8_t* data, size_t len) {
        if (len < 4 + 32) return std::nullopt;
        if (std::memcmp(data, "BC7B", 4) != 0) return std::nullopt;
        BucketedBc7 b;
        uint64_t total_blocks = 0;
        for (int m = 0; m < 8; ++m) {
            size_t off = 4 + m * 4;
            b.counts[m] = (uint32_t)data[off] | ((uint32_t)data[off + 1] << 8) |
                          ((uint32_t)data[off + 2] << 16) | ((uint32_t)data[off + 3] << 24);
            total_blocks += b.counts[m];
        }
        size_t total = (size_t)total_blocks;
        size_t mode_stream_off = 4 + 32;
        size_t mode_stream_end = mode_stream_off + total;
        size_t buckets_total = total * 16;
        size_t expected_len = mode_stream_end + buckets_total;
        if (len != expected_len) return std::nullopt;
        b.mode_stream.assign(data + mode_stream_off, data + mode_stream_end);
        std::array<uint32_t, 8> measured{};
        for (uint8_t m : b.mode_stream) {
            if (m > 7) return std::nullopt;
            measured[m]++;
        }
        if (measured != b.counts) return std::nullopt;
        size_t cursor = mode_stream_end;
        for (int m = 0; m < 8; ++m) {
            size_t blen = (size_t)b.counts[m] * 16;
            b.buckets[m].assign(data + cursor, data + cursor + blen);
            cursor += blen;
        }
        return b;
    }
};

/** mode = lowest set bit of byte[0]; 0 if byte0 == 0. */
inline uint8_t bc7_mode_of(uint8_t byte0) {
    if (byte0 == 0) return 0;
    return (uint8_t)__builtin_ctz((unsigned)byte0);
}

/** Shuffle raw BC7 payload (16-byte blocks) into mode-bucketed form. */
inline std::optional<BucketedBc7> shuffle_bc7_bucketed(const uint8_t* data, size_t len) {
    const size_t STRIDE = 16;
    if (len % STRIDE != 0) return std::nullopt;
    size_t block_count = len / STRIDE;

    BucketedBc7 b;
    b.mode_stream.reserve(block_count);
    for (size_t i = 0; i < block_count; ++i) {
        uint8_t m = bc7_mode_of(data[i * STRIDE]);
        b.mode_stream.push_back(m);
        b.counts[m]++;
    }

    std::array<std::vector<uint8_t>, 8> bucket_raw;
    for (int m = 0; m < 8; ++m)
        bucket_raw[m].reserve((size_t)b.counts[m] * STRIDE);
    for (size_t i = 0; i < block_count; ++i) {
        uint8_t m = bc7_mode_of(data[i * STRIDE]);
        bucket_raw[m].insert(bucket_raw[m].end(), data + i * STRIDE, data + i * STRIDE + STRIDE);
    }

    for (int m = 0; m < 8; ++m) {
        size_t n = b.counts[m];
        if (n == 0) { b.buckets[m].clear(); continue; }
        std::vector<uint8_t> t(n * STRIDE, 0);
        for (size_t p = 0; p < STRIDE; ++p) {
            size_t dst_off = p * n;
            for (size_t blk = 0; blk < n; ++blk)
                t[dst_off + blk] = bucket_raw[m][blk * STRIDE + p];
        }
        b.buckets[m] = std::move(t);
    }
    return b;
}

/** Inverse of shuffle_bc7_bucketed. Returns false on malformed input. */
inline bool unshuffle_bc7_bucketed(const uint8_t* data, size_t len, std::vector<uint8_t>& out) {
    auto parsed = BucketedBc7::from_bytes(data, len);
    if (!parsed) return false;
    const size_t STRIDE = 16;
    size_t total_blocks = 0;
    for (uint32_t c : parsed->counts) total_blocks += c;

    std::array<std::vector<uint8_t>, 8> bucket_raw;
    for (int m = 0; m < 8; ++m) {
        size_t n = parsed->counts[m];
        if (n == 0) { bucket_raw[m].clear(); continue; }
        const std::vector<uint8_t>& t = parsed->buckets[m];
        if (t.size() != n * STRIDE) return false;
        std::vector<uint8_t> raw(n * STRIDE, 0);
        for (size_t p = 0; p < STRIDE; ++p) {
            size_t src_off = p * n;
            for (size_t b = 0; b < n; ++b)
                raw[b * STRIDE + p] = t[src_off + b];
        }
        bucket_raw[m] = std::move(raw);
    }

    out.assign(total_blocks * STRIDE, 0);
    std::array<size_t, 8> bucket_cursor{};
    for (size_t i = 0; i < parsed->mode_stream.size(); ++i) {
        uint8_t m = parsed->mode_stream[i];
        const std::vector<uint8_t>& raw = bucket_raw[m];
        size_t src = bucket_cursor[m] * STRIDE;
        std::memcpy(out.data() + i * STRIDE, raw.data() + src, STRIDE);
        bucket_cursor[m]++;
    }
    return true;
}

} // namespace bcn
} // namespace boom

#endif // BOOM_BCN_SHUFFLE_HPP
