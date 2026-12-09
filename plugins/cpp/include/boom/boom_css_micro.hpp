/**
 * BOOM CSS Micro Encoder - Zero-overhead encoding for small CSS files
 *
 * Matches TypeScript: src/css-micro-encoder.ts
 *
 * Format:
 * - Header: "CM" (2 bytes) - CSS Micro, or "CL" - CSS Micro with LZ
 * - Original length: 2 bytes little-endian (max 65535)
 * - Encoded data: pattern refs + literals + LZ matches
 *
 * Markers:
 * - 0x00-0x7F: Tier1 pattern reference (1 byte)
 * - 0x80-0x8F + byte: Tier2/3 pattern reference (2 bytes)
 * - 0x90: LZ match marker (CL mode only)
 *   - distance: 2 bytes LE
 *   - length: 1 byte
 * - 0x91-0x9F: Whitespace run (2-16 spaces)
 * - 0xA0-0xFE: Direct literal (byte = value - 0xA0 + 0x20)
 * - 0xFF: Literal run marker, followed by length byte, then raw bytes
 */

#ifndef BOOM_CSS_MICRO_HPP
#define BOOM_CSS_MICRO_HPP

#include "boom_css_dict.hpp"
#include <algorithm>
#include <cstddef>
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <string>
#include <vector>

namespace boom {
namespace css {

// Maximum input size for micro encoder
static const size_t MAX_MICRO_INPUT = 65535;

// Markers - matching JS spec exactly
static const uint8_t MARKER_LZ_MATCH = 0x90;
static const uint8_t WS_RUN_BASE = 0x91;      // 0x91-0x9F = 2-16 spaces
static const uint8_t LIT_BASE = 0xA0;         // Direct literals 0x20-0x7E map to 0xA0-0xFE
static const uint8_t LIT_MAX = 0xFE;
static const uint8_t LIT_RUN_MARKER = 0xFF;   // Followed by length byte, then raw bytes

/**
 * Find LZ match at position
 */
struct LZMatch {
    int distance;
    int length;
};

inline LZMatch findLZMatch(const uint8_t* data, size_t dataLen, size_t pos, size_t maxDist = 32768) {
    LZMatch best = {0, 0};
    if (pos < 4 || pos >= dataLen) return best;

    size_t searchStart = (pos > maxDist) ? (pos - maxDist) : 0;

    for (size_t i = searchStart; i < pos; ++i) {
        int len = 0;
        size_t maxLen = std::min(static_cast<size_t>(255), dataLen - pos);
        while (len < static_cast<int>(maxLen) && data[i + len] == data[pos + len]) {
            ++len;
        }

        if (len >= 4 && len > best.length) {
            best.distance = static_cast<int>(pos - i);
            best.length = len;
        }
    }

    return best;
}

/**
 * Encode a single literal byte using JS format
 * Returns number of bytes written to output
 */
inline size_t encodeLiteral(std::vector<uint8_t>& output, uint8_t byte) {
    // Printable ASCII (0x20-0x7E) can use direct encoding
    if (byte >= 0x20 && byte <= 0x7E) {
        output.push_back(LIT_BASE + (byte - 0x20));
        return 1;
    }
    // Non-printable: use literal run with length 1
    output.push_back(LIT_RUN_MARKER);
    output.push_back(1);
    output.push_back(byte);
    return 3;
}

/**
 * Flush pending literals using JS format
 * - Single printable ASCII: direct encode (1 byte)
 * - Multiple or non-printable: literal run (0xFF + len + bytes)
 */
inline void flushLiterals(std::vector<uint8_t>& output, std::vector<uint8_t>& pending) {
    if (pending.empty()) return;

    // Check if all are printable ASCII
    bool allPrintable = true;
    for (uint8_t b : pending) {
        if (b < 0x20 || b > 0x7E) {
            allPrintable = false;
            break;
        }
    }

    if (allPrintable && pending.size() <= 4) {
        // Small runs of printable ASCII: encode each directly (1 byte each)
        for (uint8_t b : pending) {
            output.push_back(LIT_BASE + (b - 0x20));
        }
    } else {
        // Use literal run for longer runs or non-printable bytes
        size_t i = 0;
        while (i < pending.size()) {
            size_t runLen = std::min(pending.size() - i, static_cast<size_t>(255));
            output.push_back(LIT_RUN_MARKER);
            output.push_back(static_cast<uint8_t>(runLen));
            for (size_t j = 0; j < runLen; ++j) {
                output.push_back(pending[i + j]);
            }
            i += runLen;
        }
    }
    pending.clear();
}

/**
 * CSS Micro Encode (CM format - dictionary only)
 */
inline std::vector<uint8_t> cssMicroEncode(const uint8_t* input, size_t inputLen) {
    if (inputLen > MAX_MICRO_INPUT) {
        throw std::runtime_error("Input too large for micro encoder");
    }

    std::vector<uint8_t> output;
    output.reserve(inputLen);

    // Header: "CM"
    output.push_back('C');
    output.push_back('M');

    // Original length as 2-byte little-endian (matching JS spec)
    output.push_back(inputLen & 0xFF);
    output.push_back((inputLen >> 8) & 0xFF);

    // Encode data
    std::vector<uint8_t> pendingLiterals;

    size_t pos = 0;
    while (pos < inputLen) {
        // Try pattern match
        PatternMatch match = findBestMatch(input, inputLen, pos);

        if (match.savings > 0) {
            // Found a good pattern match
            flushLiterals(output, pendingLiterals);
            encodePatternRef(output, match.index);
            pos += match.length;
        } else {
            // Check for whitespace runs
            if (input[pos] == 0x20) {
                // Count consecutive spaces
                size_t spaceCount = 0;
                while (pos + spaceCount < inputLen &&
                       input[pos + spaceCount] == 0x20 &&
                       spaceCount < 16) {
                    ++spaceCount;
                }

                if (spaceCount >= 2) {
                    // Use whitespace run encoding
                    flushLiterals(output, pendingLiterals);
                    output.push_back(WS_RUN_BASE + (spaceCount - 2));
                    pos += spaceCount;
                    continue;
                }
            }

            // No pattern match - add as literal
            pendingLiterals.push_back(input[pos]);
            ++pos;

            // Flush if buffer getting large
            if (pendingLiterals.size() >= 255) {
                flushLiterals(output, pendingLiterals);
            }
        }
    }

    flushLiterals(output, pendingLiterals);
    return output;
}

/**
 * CSS Micro LZ Encode (CL format - dictionary + LZ)
 */
inline std::vector<uint8_t> cssMicroLZEncode(const uint8_t* input, size_t inputLen) {
    if (inputLen > MAX_MICRO_INPUT) {
        throw std::runtime_error("Input too large for micro encoder");
    }

    std::vector<uint8_t> output;
    output.reserve(inputLen);

    // Header: "CL"
    output.push_back('C');
    output.push_back('L');

    // Original length as 2-byte little-endian (matching JS spec)
    output.push_back(inputLen & 0xFF);
    output.push_back((inputLen >> 8) & 0xFF);

    // Encode data
    std::vector<uint8_t> pendingLiterals;

    size_t pos = 0;
    while (pos < inputLen) {
        // Try pattern match first
        PatternMatch patMatch = findBestMatch(input, inputLen, pos);

        // Try LZ match
        LZMatch lzMatch = findLZMatch(input, inputLen, pos);

        // Calculate savings for each option
        int patSavings = patMatch.savings;
        int lzSavings = (lzMatch.length >= 4) ? (lzMatch.length - 4) : 0;

        if (patSavings > 0 && patSavings >= lzSavings) {
            // Use pattern match
            flushLiterals(output, pendingLiterals);
            encodePatternRef(output, patMatch.index);
            pos += patMatch.length;
        } else if (lzSavings > 0) {
            // Use LZ match
            flushLiterals(output, pendingLiterals);
            output.push_back(MARKER_LZ_MATCH);
            output.push_back(lzMatch.distance & 0xFF);
            output.push_back((lzMatch.distance >> 8) & 0xFF);
            output.push_back(static_cast<uint8_t>(lzMatch.length));
            pos += lzMatch.length;
        } else {
            // Check for whitespace runs
            if (input[pos] == 0x20) {
                size_t spaceCount = 0;
                while (pos + spaceCount < inputLen &&
                       input[pos + spaceCount] == 0x20 &&
                       spaceCount < 16) {
                    ++spaceCount;
                }

                if (spaceCount >= 2) {
                    flushLiterals(output, pendingLiterals);
                    output.push_back(WS_RUN_BASE + (spaceCount - 2));
                    pos += spaceCount;
                    continue;
                }
            }

            // No match - add as literal
            pendingLiterals.push_back(input[pos]);
            ++pos;

            if (pendingLiterals.size() >= 255) {
                flushLiterals(output, pendingLiterals);
            }
        }
    }

    flushLiterals(output, pendingLiterals);
    return output;
}

/**
 * CSS Micro Encode Best - tries both CM and CL, returns smaller
 */
inline std::vector<uint8_t> cssMicroEncodeBest(const uint8_t* input, size_t inputLen) {
    auto cm = cssMicroEncode(input, inputLen);
    auto cl = cssMicroLZEncode(input, inputLen);
    return (cm.size() <= cl.size()) ? cm : cl;
}

/**
 * CSS Micro Decode - handles both CM and CL formats
 * Compatible with both JS and legacy C++ encoded data
 */
inline std::vector<uint8_t> cssMicroDecode(const uint8_t* encoded, size_t encodedLen) {
    if (encodedLen < 4) {
        throw std::runtime_error("Invalid micro mode header: too short");
    }

    // Check header - accept both "CM" and "CL"
    if (encoded[0] != 'C' || (encoded[1] != 'M' && encoded[1] != 'L')) {
        throw std::runtime_error("Invalid micro mode header");
    }

    bool isLZMode = (encoded[1] == 'L');

    // Read original length - 2 bytes little-endian
    uint32_t originalLength = encoded[2] | (encoded[3] << 8);
    size_t pos = 4;

    std::vector<uint8_t> output;
    output.reserve(originalLength);

    while (pos < encodedLen && output.size() < originalLength) {
        uint8_t byte = encoded[pos];

        if (byte < 0x80) {
            // Tier1 pattern reference (0x00-0x7F)
            size_t patLen;
            const char* pat = getPatternByIndex(byte, patLen);
            if (pat) {
                for (size_t i = 0; i < patLen && output.size() < originalLength; ++i) {
                    output.push_back(static_cast<uint8_t>(pat[i]));
                }
            }
            ++pos;
        } else if (byte < MARKER_LZ_MATCH) {
            // Tier2/3 pattern reference (0x80-0x8F + byte)
            if (pos + 1 >= encodedLen) break;
            int index = ((byte & 0x0F) << 8) | encoded[pos + 1];
            size_t patLen;
            const char* pat = getPatternByIndex(index, patLen);
            if (pat) {
                for (size_t i = 0; i < patLen && output.size() < originalLength; ++i) {
                    output.push_back(static_cast<uint8_t>(pat[i]));
                }
            }
            pos += 2;
        } else if (byte == MARKER_LZ_MATCH && isLZMode) {
            // LZ match: 0x90 + distance(2 bytes LE) + length(1 byte)
            if (pos + 4 > encodedLen) break;
            size_t distance = encoded[pos + 1] | (encoded[pos + 2] << 8);
            int length = encoded[pos + 3];
            if (distance == 0 || distance > output.size()) {
                throw std::runtime_error("Invalid micro LZ match distance");
            }
            size_t srcPos = output.size() - distance;
            for (int i = 0; i < length && output.size() < originalLength; ++i) {
                // Copy through a local: push_back may reallocate the buffer
                // the source reference points into.
                uint8_t b = output[srcPos + i];
                output.push_back(b);
            }
            pos += 4;
        } else if (byte >= WS_RUN_BASE && byte < LIT_BASE) {
            // Whitespace run: 0x91-0x9F = 2-16 spaces
            int wsCount = (byte - WS_RUN_BASE) + 2;
            for (int i = 0; i < wsCount && output.size() < originalLength; ++i) {
                output.push_back(0x20);
            }
            ++pos;
        } else if (byte >= LIT_BASE && byte <= LIT_MAX) {
            // Direct literal: 0xA0-0xFE maps to 0x20-0x7E
            output.push_back(0x20 + (byte - LIT_BASE));
            ++pos;
        } else if (byte == LIT_RUN_MARKER) {
            // Literal run: 0xFF + length + raw bytes
            if (pos + 1 >= encodedLen) break;
            int runLen = encoded[pos + 1];
            pos += 2;
            for (int i = 0; i < runLen && pos < encodedLen && output.size() < originalLength; ++i) {
                output.push_back(encoded[pos++]);
            }
        } else {
            // Unknown - skip
            ++pos;
        }
    }

    return output;
}

/**
 * Check if data is micro encoded
 */
inline bool isMicroEncoded(const uint8_t* data, size_t dataLen) {
    return dataLen >= 2 && data[0] == 'C' && (data[1] == 'M' || data[1] == 'L');
}

// String convenience wrappers
inline std::vector<uint8_t> cssMicroEncode(const std::string& css) {
    return cssMicroEncode(reinterpret_cast<const uint8_t*>(css.data()), css.size());
}

inline std::vector<uint8_t> cssMicroLZEncode(const std::string& css) {
    return cssMicroLZEncode(reinterpret_cast<const uint8_t*>(css.data()), css.size());
}

inline std::vector<uint8_t> cssMicroEncodeBest(const std::string& css) {
    return cssMicroEncodeBest(reinterpret_cast<const uint8_t*>(css.data()), css.size());
}

inline std::string cssMicroDecodeStr(const uint8_t* encoded, size_t encodedLen) {
    auto decoded = cssMicroDecode(encoded, encodedLen);
    return std::string(decoded.begin(), decoded.end());
}

} // namespace css

// Promote the decoder entry points to boom:: so callers that already use
// boom::lz::textDecode() / boom::lz::streamingDecode() find them alongside.
using css::cssMicroDecode;
using css::cssMicroDecodeStr;
using css::isMicroEncoded;

} // namespace boom

#endif // BOOM_CSS_MICRO_HPP
