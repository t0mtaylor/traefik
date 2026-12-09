/**
 * BOOM Quantum Compression Bridge (C++)
 *
 * Integrates the Quantum V3 Compressor into BOOM's encoding/decoding pipeline.
 * Quantum fills gaps where BOOM LZ loses to Brotli:
 * - Small JSON (<100KB): Flag 0x25
 * - BOOM Binary data: Flag 0x26
 *
 * Requires: libzstd, plus the Quantum encoder provided at link time.
 *
 * @see docs/QUANTUM-INTEGRATION-PLAN.md
 */

#pragma once

#include <cstdint>
#include <cstring>
#include <string>
#include <vector>
#include <stdexcept>

namespace boom {
namespace quantum {

// BOOM header constants
constexpr uint8_t BOOM_MAGIC[4] = {0x42, 0x4F, 0x4F, 0x4D};
constexpr uint8_t BOOM_VERSION = 0x01;
constexpr uint8_t FLAG_QUANTUM_JSON = 0x25;
constexpr uint8_t FLAG_QUANTUM_BOOM_BINARY = 0x26;
constexpr size_t  BOOM_HEADER_SIZE = 6;

// Size threshold: use Quantum for JSON below this size
constexpr size_t QUANTUM_JSON_THRESHOLD = 100 * 1024; // 100KB

/**
 * Check if data has a BOOM header with a Quantum flag (0x25 or 0x26).
 */
inline bool isQuantumFormat(const uint8_t* data, size_t size) {
    if (size < BOOM_HEADER_SIZE) return false;
    if (std::memcmp(data, BOOM_MAGIC, 4) != 0) return false;
    return data[5] == FLAG_QUANTUM_JSON || data[5] == FLAG_QUANTUM_BOOM_BINARY;
}

/**
 * Write a 6-byte BOOM header with the given flag.
 */
inline void writeBoomHeader(uint8_t* output, uint8_t flag) {
    std::memcpy(output, BOOM_MAGIC, 4);
    output[4] = BOOM_VERSION;
    output[5] = flag;
}

/**
 * Compress JSON data using the Quantum V3 compressor, wrapped in a BOOM header.
 *
 * The actual compression is delegated to qcomp::QuantumCompressorV3.
 * This function wraps the output with a 6-byte BOOM header (flag 0x25 or 0x26).
 *
 * @param input JSON string data
 * @param input_len Length of input
 * @param output Pre-allocated output buffer
 * @param output_len Size of buffer (in), bytes written (out)
 * @param flag BOOM flag byte (0x25 for JSON, 0x26 for BOOM binary)
 * @return 0 on success, -1 on error
 *
 * Note: This is a declaration only. Implementation requires linking
 * quantum_v3_compressor.cpp and libzstd.
 */
int quantumEncode(
    const uint8_t* input,
    size_t input_len,
    uint8_t* output,
    size_t* output_len,
    uint8_t flag = FLAG_QUANTUM_JSON
);

/**
 * Decompress Quantum-compressed data.
 *
 * Strips the BOOM header if present, then delegates to qcomp::QuantumCompressorV3::decompress().
 *
 * @param input Compressed data (with or without BOOM header)
 * @param input_len Length of input
 * @param output Pre-allocated output buffer
 * @param output_len Size of buffer (in), bytes written (out)
 * @return 0 on success, -1 on error
 */
int quantumDecode(
    const uint8_t* input,
    size_t input_len,
    uint8_t* output,
    size_t* output_len
);

/**
 * Get the maximum possible output size for Quantum compression.
 * Used for pre-allocating output buffers.
 */
inline size_t quantumMaxCompressedSize(size_t input_len) {
    // BOOM header (6) + Quantum header (2) + ZSTD worst case (~input + 1%)
    return BOOM_HEADER_SIZE + 2 + input_len + (input_len / 100) + 128;
}

} // namespace quantum
} // namespace boom
