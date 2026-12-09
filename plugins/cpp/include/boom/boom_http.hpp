/**
 * BOOM HTTP client helpers (header-only, C++17)
 *
 * Implements the BOOM HTTP client contract
 * (docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md):
 *
 *   Request   - every request carries `Accept-Encoding: boom` (appended to any
 *               value the caller already set). `Accept` is left to the caller.
 *   Response  - the body is BOOM when `Content-Encoding: boom` is present OR the
 *               bytes sniff as BOOM (magic "BOOM" at 0, or CSS Micro "CM"/"CL").
 *               Dispatch is on the bytes, in this order:
 *                 "CM"/"CL"          -> CSS Micro decode          (bytes)
 *                 0xB1/0xB9          -> BOOM Micro decode         (bytes)
 *                                       ONLY under Content-Encoding: boom -
 *                                       one self-framed header byte is not a
 *                                       magic number, so an unframed body that
 *                                       merely starts 0xB1 passes through
 *                                       untouched (spec 3.6)
 *                 0xC1/0xC9          -> BOOM Columnar-E decode    (bytes)
 *                                       same rule as BOOM Micro: ONLY under
 *                                       Content-Encoding: boom; a reserved or
 *                                       future 0xC0-0xCF byte there is refused
 *                                       by name
 *                 BOOM + 0x81        -> streaming Text LZ decode  (bytes)
 *                 BOOM + 0x01 / 0x06 -> buffered Text LZ decode   (bytes)
 *                 BOOM + 0x00        -> Binary Object decode      (Value)
 *                 BOOM + 0x16        -> JSON LZ Turbo (hook)      (JSON text)
 *                 BOOM + 0x25        -> Quantum (hook)            (JSON text)
 *                 BOOM + 0x26        -> Quantum (hook) -> Binary  (Value)
 *                 anything else      -> DecodeException naming the flag
 *               Header-only C++ decodes CSS Micro, 0x81, 0x01/0x06 and 0x00 on
 *               its own. 0x16/0x25/0x26 need a decoder the caller plugs in via
 *               `Decoders` (e.g. libboom_lz's boom_quantum_decode_binary through
 *               dlopen); without one they raise an explicit error - never raw
 *               bytes, never a guess.
 *   Shape     - follows the response Content-Type (the ORIGINAL type; servers
 *               keep it unchanged and also send X-Boom-Original-Type):
 *                 application/json, *+json                  -> Value
 *                 text/<any>, application/javascript, xml, svg -> std::string
 *                 otherwise                                 -> bytes
 *               Flags 0x00/0x26 always yield a Value (there is no byte form).
 *   Stats     - X-Boom-Original-Size / X-Boom-Compressed-Size / X-Boom-Quality /
 *               X-Boom-Original-Type (nginx: X-Boom-Original-Content-Type) are
 *               exposed as `BoomStats` when present.
 *   Plain     - non-BOOM responses pass through with the same shape rules. Bodies
 *               below the server's minimum length arrive plain; that is normal.
 *
 * Also provides (unchanged public surface, used by the native FFI, the server
 * wrappers, the benchmark and the C++ tests):
 *   - parseJson() / toJson()          JSON <-> boom::Value
 *   - BoomMode + ContentType          request-body encoding for POST/PUT/PATCH
 *   - StreamDecoder, encodeWithLength / decodeWithLength (length-prefixed frames)
 *   - ThresholdConfig / select_format (optional size-based format selection)
 *
 * C++ has no built-in HTTP: supply an `HttpTransport` (libcurl, boost::beast,
 * a raw socket, ...). The transport MUST deliver the body raw - if it
 * auto-decompresses it must leave unknown Content-Encoding values alone.
 */

#ifndef BOOM_HTTP_HPP
#define BOOM_HTTP_HPP

#include "boom.hpp"
#include "boom_lz.hpp"
#include "boom_lz_streaming.hpp"
#include "boom_css_micro.hpp"

// BOOM Micro - the sub-2 KB JSON codec servers now emit for small JSON. It is
// the only decoder reached from here that carries trained static tables
// (micro_tables.hpp), and it is included UNCONDITIONALLY on purpose: the
// framing helpers it defines (HDR_CODED/HDR_STORED, microHeaderName) are what
// lets this file sniff a Micro body and NAME a future version it must refuse,
// so an opt-out would have to duplicate those constants and could drift from
// the codec. The tables are constexpr data and cost nothing in a binary that
// never decodes a Micro frame.
#include "micro.hpp"

// BOOM Columnar-E - self-framed (0xC1 range-coded / 0xC9 stored) JSON codec.
// Same reasoning as micro.hpp: included unconditionally so the sniff and the
// refusal of a reserved/future header byte use the codec's own constants.
#include "columnar_entropy.hpp"

#include <algorithm>
#include <cctype>
#include <cerrno>
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <functional>
#include <map>
#include <memory>
#include <optional>
#include <stdexcept>
#include <string>
#include <unordered_map>
#include <utility>
#include <vector>

namespace boom {
namespace http {

// =============================================================================
// Exceptions
// =============================================================================

/** Network / protocol / usage errors. statusCode() is 0 unless an HTTP status applies. */
class HttpException : public std::runtime_error {
public:
    explicit HttpException(const std::string& msg, int statusCode = 0)
        : std::runtime_error(msg), statusCode_(statusCode) {}
    int statusCode() const { return statusCode_; }
private:
    int statusCode_;
};

/** Malformed JSON text (parseJson). */
class JsonException : public HttpException {
public:
    explicit JsonException(const std::string& msg) : HttpException(msg) {}
};

/** A BOOM body that cannot be decoded: unsupported flag, chained encoding, corrupt payload. */
class DecodeException : public HttpException {
public:
    explicit DecodeException(const std::string& msg) : HttpException(msg) {}
};

// =============================================================================
// JSON <-> Value
// =============================================================================

namespace detail {

inline void appendUtf8(std::string& out, uint32_t cp) {
    if (cp < 0x80) {
        out += static_cast<char>(cp);
    } else if (cp < 0x800) {
        out += static_cast<char>(0xC0 | (cp >> 6));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    } else if (cp < 0x10000) {
        out += static_cast<char>(0xE0 | (cp >> 12));
        out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    } else {
        out += static_cast<char>(0xF0 | (cp >> 18));
        out += static_cast<char>(0x80 | ((cp >> 12) & 0x3F));
        out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    }
}

/**
 * Strict-enough JSON parser producing boom::Value.
 * - integers -> int64_t (falls back to double when they do not fit)
 * - \uXXXX escapes decoded to UTF-8; UTF-16 surrogate pairs combined; lone
 *   surrogates become U+FFFD (BOOM strings are UTF-8, a lone surrogate has no
 *   valid encoding)
 * - trailing non-whitespace after the document is an error
 */
class JsonParser {
public:
    explicit JsonParser(const char* data, size_t len) : s_(data), n_(len) {}

    Value parseDocument() {
        pos_ = 0;
        Value v = parseValue();
        skipWhitespace();
        if (pos_ != n_) fail("Unexpected trailing characters");
        return v;
    }

private:
    [[noreturn]] void fail(const std::string& what) const {
        throw JsonException(what + " at position " + std::to_string(pos_));
    }

    void skipWhitespace() {
        while (pos_ < n_ && (s_[pos_] == ' ' || s_[pos_] == '\t' || s_[pos_] == '\n' || s_[pos_] == '\r')) ++pos_;
    }

    void expect(const char* literal) {
        size_t len = std::strlen(literal);
        if (pos_ + len > n_ || std::memcmp(s_ + pos_, literal, len) != 0) {
            fail(std::string("Expected '") + literal + "'");
        }
        pos_ += len;
    }

    Value parseValue() {
        skipWhitespace();
        if (pos_ >= n_) fail("Unexpected end of JSON");
        switch (s_[pos_]) {
            case 'n': expect("null");  return nullptr;
            case 't': expect("true");  return true;
            case 'f': expect("false"); return false;
            case '"': return parseString();
            case '[': return parseArray();
            case '{': return parseObject();
            default:
                if (s_[pos_] == '-' || (s_[pos_] >= '0' && s_[pos_] <= '9')) return parseNumber();
                fail(std::string("Invalid JSON character '") + s_[pos_] + "'");
        }
    }

    uint32_t parseHex4(size_t at) const {
        if (at + 4 > n_) throw JsonException("Truncated \\u escape at position " + std::to_string(at));
        uint32_t v = 0;
        for (size_t i = 0; i < 4; ++i) {
            char c = s_[at + i];
            uint32_t d;
            if (c >= '0' && c <= '9')      d = static_cast<uint32_t>(c - '0');
            else if (c >= 'a' && c <= 'f') d = static_cast<uint32_t>(c - 'a' + 10);
            else if (c >= 'A' && c <= 'F') d = static_cast<uint32_t>(c - 'A' + 10);
            else throw JsonException("Invalid hex digit in \\u escape at position " + std::to_string(at + i));
            v = (v << 4) | d;
        }
        return v;
    }

    // pos_ is on the 'u'. Consumes the 4 hex digits (and a following low
    // surrogate escape if it completes a pair); leaves pos_ on the last consumed char.
    uint32_t parseUnicodeEscape() {
        uint32_t cp = parseHex4(pos_ + 1);
        pos_ += 4;
        if (cp >= 0xD800 && cp <= 0xDBFF) {
            if (pos_ + 2 < n_ && s_[pos_ + 1] == '\\' && s_[pos_ + 2] == 'u') {
                uint32_t lo = parseHex4(pos_ + 3);
                if (lo >= 0xDC00 && lo <= 0xDFFF) {
                    pos_ += 6;
                    return 0x10000 + (((cp - 0xD800) << 10) | (lo - 0xDC00));
                }
            }
            return 0xFFFD;
        }
        if (cp >= 0xDC00 && cp <= 0xDFFF) return 0xFFFD;
        return cp;
    }

    std::string parseString() {
        if (s_[pos_] != '"') fail("Expected '\"'");
        ++pos_;
        std::string out;
        while (pos_ < n_ && s_[pos_] != '"') {
            char c = s_[pos_];
            if (c == '\\') {
                ++pos_;
                if (pos_ >= n_) fail("Unexpected end of string");
                switch (s_[pos_]) {
                    case '"':  out += '"';  break;
                    case '\\': out += '\\'; break;
                    case '/':  out += '/';  break;
                    case 'b':  out += '\b'; break;
                    case 'f':  out += '\f'; break;
                    case 'n':  out += '\n'; break;
                    case 'r':  out += '\r'; break;
                    case 't':  out += '\t'; break;
                    case 'u':  appendUtf8(out, parseUnicodeEscape()); break;
                    default:   fail(std::string("Invalid escape sequence '\\") + s_[pos_] + "'");
                }
            } else {
                out += c;
            }
            ++pos_;
        }
        if (pos_ >= n_) fail("Unterminated string");
        ++pos_;
        return out;
    }

    Value parseNumber() {
        size_t start = pos_;
        bool isFloat = false;
        if (s_[pos_] == '-') ++pos_;
        while (pos_ < n_ && s_[pos_] >= '0' && s_[pos_] <= '9') ++pos_;
        if (pos_ < n_ && s_[pos_] == '.') {
            isFloat = true;
            ++pos_;
            while (pos_ < n_ && s_[pos_] >= '0' && s_[pos_] <= '9') ++pos_;
        }
        if (pos_ < n_ && (s_[pos_] == 'e' || s_[pos_] == 'E')) {
            isFloat = true;
            ++pos_;
            if (pos_ < n_ && (s_[pos_] == '+' || s_[pos_] == '-')) ++pos_;
            while (pos_ < n_ && s_[pos_] >= '0' && s_[pos_] <= '9') ++pos_;
        }
        std::string num(s_ + start, pos_ - start);
        if (num.empty() || num == "-") fail("Invalid number");
        if (!isFloat) {
            errno = 0;
            char* end = nullptr;
            long long v = std::strtoll(num.c_str(), &end, 10);
            if (errno != ERANGE && end == num.c_str() + num.size()) return static_cast<int64_t>(v);
            // does not fit int64: fall through to double (what JSON.parse yields)
        }
        errno = 0;
        char* end = nullptr;
        double d = std::strtod(num.c_str(), &end);
        if (end != num.c_str() + num.size()) fail("Invalid number '" + num + "'");
        return d;
    }

    Array parseArray() {
        ++pos_;  // '['
        Array arr;
        skipWhitespace();
        if (pos_ < n_ && s_[pos_] == ']') { ++pos_; return arr; }
        while (true) {
            arr.push_back(parseValue());
            skipWhitespace();
            if (pos_ >= n_) fail("Unterminated array");
            if (s_[pos_] == ']') { ++pos_; break; }
            if (s_[pos_] != ',') fail("Expected ',' or ']' in array");
            ++pos_;
        }
        return arr;
    }

    Object parseObject() {
        ++pos_;  // '{'
        Object obj;
        skipWhitespace();
        if (pos_ < n_ && s_[pos_] == '}') { ++pos_; return obj; }
        while (true) {
            skipWhitespace();
            if (pos_ >= n_ || s_[pos_] != '"') fail("Expected string key");
            std::string key = parseString();
            skipWhitespace();
            if (pos_ >= n_ || s_[pos_] != ':') fail("Expected ':' after key");
            ++pos_;
            obj[key] = parseValue();
            skipWhitespace();
            if (pos_ >= n_) fail("Unterminated object");
            if (s_[pos_] == '}') { ++pos_; break; }
            if (s_[pos_] != ',') fail("Expected ',' or '}' in object");
            ++pos_;
        }
        return obj;
    }

    const char* s_;
    size_t n_;
    size_t pos_ = 0;
};

inline void appendJsonString(std::string& out, const std::string& s) {
    static const char* HEX = "0123456789abcdef";
    out += '"';
    for (unsigned char c : s) {
        switch (c) {
            case '"':  out += "\\\""; break;
            case '\\': out += "\\\\"; break;
            case '\b': out += "\\b";  break;
            case '\f': out += "\\f";  break;
            case '\n': out += "\\n";  break;
            case '\r': out += "\\r";  break;
            case '\t': out += "\\t";  break;
            default:
                if (c < 0x20) {
                    out += "\\u00";
                    out += HEX[c >> 4];
                    out += HEX[c & 0x0F];
                } else {
                    out += static_cast<char>(c);
                }
        }
    }
    out += '"';
}

/** Shortest decimal that round-trips (like JS Number#toString for finite values). */
inline std::string formatDouble(double d) {
    if (std::isnan(d) || std::isinf(d)) return "null";  // JSON has no NaN/Infinity
    char buf[40];
    for (int prec = 15; prec <= 17; ++prec) {
        std::snprintf(buf, sizeof buf, "%.*g", prec, d);
        if (prec == 17 || std::strtod(buf, nullptr) == d) break;
    }
    return buf;
}

inline void appendJson(std::string& out, const Value& value) {
    std::visit([&](auto&& arg) {
        using T = std::decay_t<decltype(arg)>;
        if constexpr (std::is_same_v<T, std::nullptr_t>) {
            out += "null";
        } else if constexpr (std::is_same_v<T, bool>) {
            out += arg ? "true" : "false";
        } else if constexpr (std::is_same_v<T, int64_t> || std::is_same_v<T, uint64_t>) {
            out += std::to_string(arg);
        } else if constexpr (std::is_same_v<T, double>) {
            out += formatDouble(arg);
        } else if constexpr (std::is_same_v<T, std::string>) {
            appendJsonString(out, arg);
        } else if constexpr (std::is_same_v<T, Binary>) {
            out += '[';
            for (size_t i = 0; i < arg.size(); ++i) {
                if (i) out += ',';
                out += std::to_string(arg[i]);
            }
            out += ']';
        } else if constexpr (std::is_same_v<T, Array>) {
            out += '[';
            for (size_t i = 0; i < arg.size(); ++i) {
                if (i) out += ',';
                appendJson(out, arg[i]);
            }
            out += ']';
        } else if constexpr (std::is_same_v<T, Object>) {
            out += '{';
            bool first = true;
            for (const auto& [key, val] : arg) {
                if (!first) out += ',';
                first = false;
                appendJsonString(out, key);
                out += ':';
                appendJson(out, val);
            }
            out += '}';
        }
    }, value.variant());
}

} // namespace detail

/** Parse JSON text into a boom::Value. Throws JsonException on malformed input. */
inline Value parseJson(const char* data, size_t len) {
    return detail::JsonParser(data, len).parseDocument();
}
inline Value parseJson(const std::string& json) {
    return parseJson(json.data(), json.size());
}
inline Value parseJson(const std::vector<uint8_t>& json) {
    return parseJson(reinterpret_cast<const char*>(json.data()), json.size());
}

/** Compact JSON text for a boom::Value (UTF-8 passthrough, Binary as a byte array). */
inline std::string toJson(const Value& value) {
    std::string out;
    detail::appendJson(out, value);
    return out;
}

// =============================================================================
// Request-body modes + Content-Type constants
// =============================================================================

/** Encoding used for request bodies (POST/PUT/PATCH) and BoomClient::encode/decode. */
enum class BoomMode {
    Binary, // BOOM Binary Object (application/x-boom)
    Text,   // BOOM Debug Text - reserved; BoomClient does not encode or decode it
    Json    // JSON (application/json)
};

namespace ContentType {
    constexpr const char* Binary = "application/x-boom";
    constexpr const char* Text = "application/x-boom-text";
    constexpr const char* Json = "application/json";

    inline const char* forMode(BoomMode mode) {
        switch (mode) {
            case BoomMode::Text: return Text;
            case BoomMode::Json: return Json;
            case BoomMode::Binary:
            default: return Binary;
        }
    }

    /** Media type (lowercase, parameters stripped, trimmed) of a Content-Type header value. */
    inline std::string mediaType(const std::string& contentType) {
        std::string ct = contentType;
        auto semicolon = ct.find(';');
        if (semicolon != std::string::npos) ct.erase(semicolon);
        while (!ct.empty() && std::isspace(static_cast<unsigned char>(ct.back()))) ct.pop_back();
        size_t start = 0;
        while (start < ct.size() && std::isspace(static_cast<unsigned char>(ct[start]))) ++start;
        ct.erase(0, start);
        std::transform(ct.begin(), ct.end(), ct.begin(),
                       [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
        return ct;
    }

    /** Map a Content-Type to a BoomMode, or nullopt if it is none of the three BOOM types. */
    inline std::optional<BoomMode> parseMode(const std::string& contentType) {
        std::string ct = mediaType(contentType);
        if (ct == Binary) return BoomMode::Binary;
        if (ct == Text) return BoomMode::Text;
        if (ct == Json) return BoomMode::Json;
        return std::nullopt;
    }

    /** application/json or any *+json subtype. */
    inline bool isJson(const std::string& contentType) {
        std::string ct = mediaType(contentType);
        return ct == "application/json" || ct == "text/json" ||
               (ct.size() > 5 && ct.compare(ct.size() - 5, 5, "+json") == 0);
    }

    /** text/<any>, JavaScript, XML and SVG: decoded bodies are returned as std::string. */
    inline bool isText(const std::string& contentType) {
        std::string ct = mediaType(contentType);
        return ct.rfind("text/", 0) == 0 ||
               ct == "application/javascript" || ct == "application/x-javascript" ||
               ct == "application/ecmascript" || ct == "application/xml" ||
               ct == "image/svg+xml";
    }
} // namespace ContentType

// =============================================================================
// Raw HTTP types (transport boundary)
// =============================================================================

namespace detail {
    inline bool iequals(const std::string& a, const std::string& b) {
        return a.size() == b.size() &&
               std::equal(a.begin(), a.end(), b.begin(), [](unsigned char x, unsigned char y) {
                   return std::tolower(x) == std::tolower(y);
               });
    }

    inline std::string toLower(std::string s) {
        std::transform(s.begin(), s.end(), s.begin(),
                       [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
        return s;
    }

    inline std::string trim(const std::string& s) {
        size_t b = 0, e = s.size();
        while (b < e && std::isspace(static_cast<unsigned char>(s[b]))) ++b;
        while (e > b && std::isspace(static_cast<unsigned char>(s[e - 1]))) --e;
        return s.substr(b, e - b);
    }

    /** Case-insensitive header lookup (exact-case hit preferred). */
    inline std::map<std::string, std::string>::const_iterator
    findHeader(const std::map<std::string, std::string>& headers, const std::string& name) {
        auto exact = headers.find(name);
        if (exact != headers.end()) return exact;
        for (auto it = headers.begin(); it != headers.end(); ++it) {
            if (iequals(it->first, name)) return it;
        }
        return headers.end();
    }

    /** Comma-separated token list (lowercased, trimmed). */
    inline std::vector<std::string> splitTokens(const std::string& value) {
        std::vector<std::string> out;
        size_t start = 0;
        while (start <= value.size()) {
            size_t comma = value.find(',', start);
            if (comma == std::string::npos) comma = value.size();
            std::string tok = toLower(trim(value.substr(start, comma - start)));
            auto semi = tok.find(';');  // drop q= parameters
            if (semi != std::string::npos) tok = trim(tok.substr(0, semi));
            if (!tok.empty()) out.push_back(tok);
            start = comma + 1;
        }
        return out;
    }
} // namespace detail

struct HttpRequest {
    std::string method;
    std::string url;
    std::map<std::string, std::string> headers;
    std::vector<uint8_t> body;
};

struct HttpResponse {
    int statusCode = 0;
    std::map<std::string, std::string> headers;
    std::vector<uint8_t> body;

    bool isSuccess() const { return statusCode >= 200 && statusCode < 300; }

    /** Header value by name, case-insensitive; "" when absent. */
    std::string getHeader(const std::string& name) const {
        auto it = detail::findHeader(headers, name);
        return it != headers.end() ? it->second : std::string();
    }
    bool hasHeader(const std::string& name) const {
        return detail::findHeader(headers, name) != headers.end();
    }
};

/**
 * Transport interface: implement with libcurl, boost::beast, a socket, ...
 * Must return the body RAW (no transparent decoding of `Content-Encoding: boom`)
 * and throw HttpException on network errors.
 */
class HttpTransport {
public:
    virtual ~HttpTransport() = default;
    virtual HttpResponse execute(const HttpRequest& request) = 0;
};

// =============================================================================
// Byte sniffing
// =============================================================================

enum class BoomFormat : uint8_t {
    None,          // not a BOOM body (plain)
    CssMicro,      // "CM" / "CL" - CSS Micro, no BOOM header
    StreamingLZ,   // BOOM flag 0x81 - streaming Text LZ
    TextLZ,        // BOOM version 0x02 + flag 0x01 - buffered Text LZ
    StoredText,    // BOOM flag 0x06 - stored (store guard)
    BinaryObject,  // BOOM flag 0x00 - Binary Object
    // BOOM version 0x01 + flag 0x01 - Binary Object whose strings use the 0x61
    // DICT_REF marker into the shared 299-word dictionary. Byte 5 alone cannot
    // tell it apart from TextLZ (flag 0x01 at version 0x02) - see sniff().
    BinaryObjectDict,
    JsonLZTurbo,   // BOOM flag 0x16 - JSON LZ Turbo
    QuantumJson,   // BOOM flag 0x25 - Quantum JSON
    QuantumBinary, // BOOM flag 0x26 - Quantum BOOM Binary
    JsonStructPpmd, // BOOM version 0x02 + flag 0x29 - structural PPMd large JSON
    JsonPpmdDict,   // BOOM version 0x02 + flag 0x27 - dict-primed PPMd large JSON
    PrimedPpmdText, // BOOM version 0x02 + flag 0x28 - primed PPMd text (web HTML/CSS/JS/XML)
    // BOOM Micro - SELF-FRAMED: byte 0 (0xB1 coded / 0xB9 stored) is the whole
    // header, there is no BOOM envelope and no registered flag byte.
    //
    // WEAKER EVIDENCE than every other value here: "BOOM", "CM" and "CL" are
    // chosen magics, whereas this is ONE byte a JPEG, a font or a zstd frame
    // can legitimately begin with. sniff() reports it honestly;
    // decodeResponse() acts on it ONLY when Content-Encoding framed the body
    // as BOOM (spec 3.6).
    Micro,
    // BOOM Columnar-E - SELF-FRAMED: byte 0 (0xC1 range-coded / 0xC9 stored)
    // is the whole header. Exactly the same evidence problem as Micro (one
    // byte, not a chosen magic), so exactly the same rule: decodeResponse()
    // acts on it ONLY under Content-Encoding: boom.
    ColumnarEntropy,
    Unknown        // BOOM magic with any other flag
};

inline const char* formatName(BoomFormat f) {
    switch (f) {
        case BoomFormat::None:          return "plain";
        case BoomFormat::CssMicro:      return "css-micro";
        case BoomFormat::StreamingLZ:   return "streaming-lz";
        case BoomFormat::TextLZ:        return "text-lz";
        case BoomFormat::StoredText:    return "stored-text";
        case BoomFormat::BinaryObject:  return "binary-object";
        case BoomFormat::BinaryObjectDict: return "binary-object-dict";
        case BoomFormat::JsonLZTurbo:   return "json-lz-turbo";
        case BoomFormat::QuantumJson:   return "quantum-json";
        case BoomFormat::QuantumBinary: return "quantum-binary";
        case BoomFormat::JsonStructPpmd: return "json-struct-ppmd";
        case BoomFormat::JsonPpmdDict:  return "json-ppmd-dict";
        case BoomFormat::PrimedPpmdText: return "primed-ppmd-text";
        case BoomFormat::Micro:         return "boom-micro";
        case BoomFormat::ColumnarEntropy: return "columnar-e";
        case BoomFormat::Unknown:
        default:                        return "unknown";
    }
}

/**
 * Map a BOOM header (byte 4 = version, byte 5 = flag) to a format.
 *
 * Byte 5 is VERSION-QUALIFIED: 0x01 is ambiguous and MUST be read together
 * with byte 4.
 *
 *   version 0x02 + 0x01 -> Text LZ (an rANS bitstream; NO value tree at offset 6)
 *   version 0x01 + 0x01 -> Binary Object whose strings use the 0x61 DICT_REF
 *                          marker into the shared 299-word dictionary
 *
 * Ruby (pure and C ext) sets that bit whenever dictionary interning is on,
 * which is its DEFAULT, so ordinary Ruby output is "BOOM 01 01". Mapping from
 * the flag alone routed it to lz::textDecode, which throws "Unsupported
 * version" - while boom::decode reads the very same bytes. There is
 * deliberately NO flag-only overload: passing the version is mandatory.
 */
inline BoomFormat formatForHeader(uint8_t version, uint8_t flag) {
    // JSON LZ Turbo ORs mode bits into the top three bits of byte 5, so the wire flag is
    // 0x76/0x56/0x16, never a bare 0x16; a switch on the exact byte would miss it. Match the
    // 5-bit base first - nothing else in the flag set (0x00/0x01/0x06/0x25/0x26/0x81) shares
    // base 0x16, so this is unambiguous.
    if ((flag & 0x1F) == 0x16) return BoomFormat::JsonLZTurbo;
    switch (flag) {
        case 0x00: return BoomFormat::BinaryObject;
        case 0x01: return version == 0x01 ? BoomFormat::BinaryObjectDict : BoomFormat::TextLZ;
        case 0x06: return BoomFormat::StoredText;
        case 0x25: return BoomFormat::QuantumJson;
        case 0x26: return BoomFormat::QuantumBinary;
        case 0x27: return version == 0x02 ? BoomFormat::JsonPpmdDict : BoomFormat::Unknown;
        case 0x28: return version == 0x02 ? BoomFormat::PrimedPpmdText : BoomFormat::Unknown;
        case 0x29: return version == 0x02 ? BoomFormat::JsonStructPpmd : BoomFormat::Unknown;
        case 0x81: return BoomFormat::StreamingLZ;
        default:   return BoomFormat::Unknown;
    }
}

/** True when the format carries a Binary Object value tree at offset 6. */
inline bool isBinaryObjectFormat(BoomFormat f) {
    return f == BoomFormat::BinaryObject || f == BoomFormat::BinaryObjectDict;
}

struct SniffResult {
    BoomFormat format = BoomFormat::None;
    bool boomMagic = false;  // "BOOM" at offset 0
    bool cssMicro = false;   // "CM" / "CL" at offset 0
    // BOOM Micro: byte 0 is 0xB1 or 0xB9 and the body is long enough to carry a
    // length field and a 24-bit checksum. A SNIFF, not proof - see BoomFormat::Micro.
    bool micro = false;
    uint8_t microHeader = 0; // byte 0 when micro
    // BOOM Columnar-E: byte 0 is 0xC1 or 0xC9. A SNIFF, not proof - see
    // BoomFormat::ColumnarEntropy.
    bool columnarEntropy = false;
    uint8_t columnarEntropyHeader = 0; // byte 0 when columnarEntropy
    int version = -1;        // byte 4 when boomMagic
    int flag = -1;           // byte 5 when boomMagic

    bool isBoom() const { return boomMagic || cssMicro || micro || columnarEntropy; }
    /** "0x81", "CSS-Micro-CL", "micro", "plain" - for logs and error messages. */
    std::string label() const {
        if (cssMicro) return std::string("CSS-Micro-C") + (flag == 'L' ? "L" : "M");
        // The bare string "micro", matching sniffWireFormat() in
        // src/http/decode.ts and BoomFormat::label() in the Rust crate: BOOM
        // Micro has no flag byte, so it is never labelled "0xNN".
        if (micro) return "micro";
        // Self-framed like Micro, so a name rather than "0xNN" - the same
        // string sniffWireFormat() in src/http/decode.ts reports.
        if (columnarEntropy) return "columnar-e";
        if (boomMagic) {
            // Byte 5 alone does not name the format: 0x01 is Text LZ at
            // version 0x02 but a dictionary Binary Object at version 0x01.
            if (format == BoomFormat::BinaryObjectDict) return "0x01-dict";
            char buf[8];
            std::snprintf(buf, sizeof buf, "0x%02x", flag);
            return buf;
        }
        return "plain";
    }
};

/** Inspect the first bytes of a body. Never throws. */
inline SniffResult sniff(const uint8_t* data, size_t len) {
    SniffResult r;
    if (len >= 2 && data[0] == 'C' && (data[1] == 'M' || data[1] == 'L')) {
        r.format = BoomFormat::CssMicro;
        r.cssMicro = true;
        r.flag = data[1];
        return r;
    }
    if (len >= 6 && data[0] == 'B' && data[1] == 'O' && data[2] == 'O' && data[3] == 'M') {
        r.boomMagic = true;
        r.version = data[4];
        r.flag = data[5];
        r.format = formatForHeader(data[4], data[5]);
        return r;
    }
    // Checked LAST, deliberately: a body carrying the BOOM magic is never Micro
    // ('B' = 0x42) and CM/CL ('C' = 0x43) never collide with 0xB1/0xB9, so
    // ordering ONE ambiguous byte ahead of a four-byte chosen magic could only
    // weaken the sniff. micro::isMicroFrame compares the WHOLE header byte:
    // 0xB2 is a FUTURE version and must not sniff as v1 - matching on
    // (b0 & 0xF0) == 0xB0 is a conformance violation, not a shortcut.
    if (micro::isMicroFrame(data, len)) {
        r.micro = true;
        r.microHeader = data[0];
        r.format = BoomFormat::Micro;
        return r;
    }
    // Columnar-E: the WHOLE header byte is compared (0xC0 is reserved, 0xC2+
    // are future versions), for the same reason as Micro above.
    if (columnar_entropy::isColumnarEntropyFrame(data, len)) {
        r.columnarEntropy = true;
        r.columnarEntropyHeader = data[0];
        r.format = BoomFormat::ColumnarEntropy;
    }
    return r;
}
inline SniffResult sniff(const std::vector<uint8_t>& data) { return sniff(data.data(), data.size()); }

// =============================================================================
// Decoded response
// =============================================================================

enum class BodyKind { Value, Text, Bytes };

/** X-Boom-* response headers (present on encoded responses from every BOOM server module). */
struct BoomStats {
    std::optional<uint64_t> originalSize;    // X-Boom-Original-Size
    std::optional<uint64_t> compressedSize;  // X-Boom-Compressed-Size
    std::optional<int> quality;              // X-Boom-Quality
    std::optional<std::string> originalType; // X-Boom-Original-Type | X-Boom-Original-Content-Type

    bool present() const { return originalSize || compressedSize || quality || originalType; }

    static BoomStats fromHeaders(const std::map<std::string, std::string>& headers) {
        BoomStats s;
        auto text = [&](const char* name) -> std::optional<std::string> {
            auto it = detail::findHeader(headers, name);
            if (it == headers.end()) return std::nullopt;
            return detail::trim(it->second);
        };
        auto number = [&](const char* name) -> std::optional<uint64_t> {
            auto v = text(name);
            if (!v || v->empty()) return std::nullopt;
            char* end = nullptr;
            unsigned long long n = std::strtoull(v->c_str(), &end, 10);
            if (end != v->c_str() + v->size()) return std::nullopt;
            return static_cast<uint64_t>(n);
        };
        s.originalSize = number("X-Boom-Original-Size");
        s.compressedSize = number("X-Boom-Compressed-Size");
        if (auto q = number("X-Boom-Quality")) s.quality = static_cast<int>(*q);
        s.originalType = text("X-Boom-Original-Type");
        if (!s.originalType) s.originalType = text("X-Boom-Original-Content-Type");
        return s;
    }
};

/**
 * Decoders for formats header-only C++ cannot handle by itself. Each receives
 * the WHOLE body (BOOM header included) and returns the decompressed payload:
 *   quantum      0x25 -> JSON text bytes; 0x26 -> BOOM Binary Object bytes
 *   jsonLzTurbo  0x16 -> JSON text bytes
 * Leave empty to get a DecodeException naming the flag instead.
 */
struct Decoders {
    using Fn = std::function<std::vector<uint8_t>(const uint8_t* data, size_t len)>;
    Fn quantum;
    Fn jsonLzTurbo;
    Fn jsonStructPpmd;   // (2,0x29) -> ORIGINAL body bytes, e.g. libboom_lz boom_json_struct_ppmd_decode
    Fn jsonPpmdDict;     // (2,0x27) -> ORIGINAL JSON text, e.g. libboom_lz boom_json_ppmd_dict_decode
    Fn primedPpmdText;   // (2,0x28) -> ORIGINAL body bytes, e.g. libboom_lz boom_primed_text_decode
};

struct DecodedBody {
    bool boom = false;                      // body was BOOM-encoded (header or sniff)
    BoomFormat format = BoomFormat::None;
    std::string formatLabel = "plain";      // "0x00", "0x81", "CSS-Micro-CL", "plain"
    BodyKind kind = BodyKind::Bytes;
    Value value;                            // kind == Value
    std::string text;                       // kind == Text
    std::vector<uint8_t> bytes;             // kind == Bytes
    std::string contentType;                // response Content-Type as received
    size_t decodedSize = 0;                 // bytes of decoded payload (JSON text length for Value bodies parsed from text)

    const Value& asValue() const {
        if (kind != BodyKind::Value) throw HttpException("Body is not a JSON value (Content-Type: " + contentType + ")");
        return value;
    }
    const std::string& asText() const {
        if (kind != BodyKind::Text) throw HttpException("Body is not text (Content-Type: " + contentType + ")");
        return text;
    }
    const std::vector<uint8_t>& asBytes() const {
        if (kind != BodyKind::Bytes) throw HttpException("Body is not raw bytes (Content-Type: " + contentType + ")");
        return bytes;
    }
};

namespace detail {

inline BodyKind kindForContentType(const std::string& contentType) {
    if (ContentType::isJson(contentType)) return BodyKind::Value;
    if (ContentType::isText(contentType)) return BodyKind::Text;
    return BodyKind::Bytes;
}

/** Give decoded payload bytes the shape the Content-Type demands. */
inline void shapeBytes(DecodedBody& out, std::vector<uint8_t>&& payload) {
    out.decodedSize = payload.size();
    switch (kindForContentType(out.contentType)) {
        case BodyKind::Value:
            out.kind = BodyKind::Value;
            out.value = payload.empty() ? Value(nullptr) : parseJson(payload);
            break;
        case BodyKind::Text:
            out.kind = BodyKind::Text;
            out.text.assign(payload.begin(), payload.end());
            break;
        case BodyKind::Bytes:
        default:
            out.kind = BodyKind::Bytes;
            out.bytes = std::move(payload);
            break;
    }
}

inline void shapeValue(DecodedBody& out, Value&& v) {
    out.kind = BodyKind::Value;
    out.value = std::move(v);
    out.decodedSize = 0;
}

inline std::string hexPrefix(const uint8_t* data, size_t len) {
    std::string s;
    char buf[4];
    for (size_t i = 0; i < len && i < 8; ++i) {
        std::snprintf(buf, sizeof buf, "%02x", data[i]);
        if (i) s += ' ';
        s += buf;
    }
    return s;
}

} // namespace detail

/**
 * Contract entry point: decode one HTTP response body.
 *
 * @param contentEncoding  the response Content-Encoding header ("" when absent)
 * @param contentType      the response Content-Type header (original type)
 * @param data,len         raw body bytes exactly as received
 * @param decoders         optional hooks for 0x16 / 0x25 / 0x26
 * @throws DecodeException for chained encodings, unsupported flags, corrupt payloads
 * @throws JsonException   when a JSON-typed body does not parse
 *
 * CSS Micro ("CM"/"CL") has no magic beyond two letters, so without a
 * `Content-Encoding: boom` header it is only honoured for text/css responses
 * (the only type any server module produces it for); a text/plain body that
 * merely starts with "CM" is passed through instead of being mangled.
 */
inline DecodedBody decodeResponse(const std::string& contentEncoding,
                                  const std::string& contentType,
                                  const uint8_t* data, size_t len,
                                  const Decoders& decoders = Decoders{}) {
    DecodedBody out;
    out.contentType = contentType;

    bool headerSaysBoom = false;
    std::vector<std::string> encodings = detail::splitTokens(contentEncoding);
    if (encodings.size() > 1) {
        for (const auto& e : encodings) {
            if (e == "boom") {
                throw DecodeException("Chained Content-Encoding '" + detail::trim(contentEncoding) +
                                      "' is unsupported (expected exactly 'boom')");
            }
        }
    } else if (encodings.size() == 1) {
        headerSaysBoom = encodings[0] == "boom";
    }

    SniffResult s = sniff(data, len);
    // NOTE what is deliberately ABSENT from this disjunction: s.micro and
    // s.columnarEntropy (the same rule applies to both self-framed codecs). BOOM
    // Micro is identified by CONTEXT, never by its bytes alone - one header
    // byte is not a magic number, and decoding every body that happens to
    // start 0xB1 would corrupt arbitrary binary downloads, which is strictly
    // worse than having no Micro support. Without Content-Encoding: boom the
    // sniff is DOWNGRADED to plain below and the bytes pass through untouched
    // (spec 3.6; mirrors decodeHttpResponse() in src/http/decode.ts).
    bool bodyIsBoom = headerSaysBoom || s.boomMagic ||
                      (s.cssMicro && ContentType::mediaType(contentType) == "text/css");

    if (!bodyIsBoom) {
        out.boom = false;
        out.format = BoomFormat::None;
        out.formatLabel = "plain";
        detail::shapeBytes(out, std::vector<uint8_t>(data, data + len));
        return out;
    }

    if (!s.isBoom()) {
        // A body whose first byte IS a BOOM Micro header but not one this build
        // implements (0xB2 is a FUTURE version, 0xB0 the reserved version 0)
        // gets a message that says so. Same exception CLASS as any other
        // "declared boom, body is not BOOM" - only the diagnosis gets richer.
        // Same for a Columnar-E header byte this build does not implement
        // (0xC0 reserved, 0xC2..0xCF future versions/forms).
        std::string headerName = len >= 1 ? micro::microHeaderName(data[0]) : std::string();
        if (headerName.empty() && len >= 1 && (data[0] & 0xF0) == 0xC0) {
            const int version = data[0] & 0x07;
            headerName = version == 0
                ? std::string("BOOM Columnar-E, reserved version 0 (INVALID, never emitted)")
                : "BOOM Columnar-E v" + std::to_string(version) +
                      ((data[0] & 0x08) ? " (stored body)" : " (range-coded body)") +
                      " - this build implements v1 (0xc1 coded, 0xc9 stored) only";
        }
        throw DecodeException("Content-Encoding: boom but the body has neither BOOM magic nor CSS Micro CM/CL "
                              "(first bytes: " + detail::hexPrefix(data, len) + ", " + std::to_string(len) + " B)" +
                              (headerName.empty() ? "" : " - byte 0 is " + headerName));
    }

    out.boom = true;
    out.format = s.format;
    out.formatLabel = s.label();

    try {
        switch (s.format) {
            case BoomFormat::CssMicro:
                detail::shapeBytes(out, css::cssMicroDecode(data, len));
                return out;

            // Reached ONLY when Content-Encoding framed the body as BOOM (see
            // the bodyIsBoom note above). BOOM Micro recovers the ORIGINAL JSON
            // TEXT, so it is shaped exactly like the other byte-yielding
            // formats and is never parsed and re-serialised.
            case BoomFormat::Micro:
                try {
                    detail::shapeBytes(out, micro::microDecode(data, len));
                } catch (const micro::MicroLimitError& e) {
                    // A DECLARED LIMIT, not damage: the decoder stopped early
                    // on purpose. Kept textually distinct from the integrity
                    // case below because collapsing the two is exactly the
                    // defect that made the FFI add return code -3.
                    throw DecodeException(std::string("BOOM Micro declared-limit stop: ") + e.what() +
                                          " (the decoder stopped early on purpose; the frame was not decoded)");
                } catch (const micro::MicroIntegrityError& e) {
                    throw DecodeException(std::string("BOOM Micro integrity failure: ") + e.what() +
                                          " (nothing was decoded; partial output is never returned)");
                } catch (const micro::MicroError& e) {
                    throw DecodeException(std::string("BOOM Micro decode failed: ") + e.what());
                }
                return out;

            // Reached ONLY under Content-Encoding: boom, exactly like Micro.
            // The decoded bytes are the minified JSON text, shaped like every
            // other byte-yielding format (a JSON Content-Type parses them).
            case BoomFormat::ColumnarEntropy:
                try {
                    detail::shapeBytes(out, columnar_entropy::decode(data, len));
                } catch (const columnar_entropy::LimitError& e) {
                    throw DecodeException(std::string("BOOM Columnar-E declared-limit stop (ColumnarEntropyLimitError): ") +
                                          e.what() + " (the decoder stopped early on purpose; the frame was not decoded)");
                } catch (const columnar_entropy::IntegrityError& e) {
                    throw DecodeException(std::string("BOOM Columnar-E integrity failure (ColumnarEntropyIntegrityError): ") +
                                          e.what() + " (nothing was decoded; partial output is never returned)");
                } catch (const columnar_entropy::FormatError& e) {
                    throw DecodeException(std::string("BOOM Columnar-E decode failed: ") + e.what());
                }
                return out;

            case BoomFormat::StreamingLZ:
                detail::shapeBytes(out, lz::streaming::streamingDecode(data, len));
                return out;

            case BoomFormat::TextLZ:
            case BoomFormat::StoredText:
                detail::shapeBytes(out, lz::textDecode(data, len));
                return out;

            // Both spellings of a Binary Object header: flag 0x00, and flag
            // 0x01 at version 0x01 (dictionary form). Must be handled here and
            // never fall through to the Text LZ case above.
            case BoomFormat::BinaryObject:
            case BoomFormat::BinaryObjectDict:
                detail::shapeValue(out, boom::decode(data, len));
                return out;

            case BoomFormat::JsonLZTurbo:
                if (!decoders.jsonLzTurbo) {
                    throw DecodeException("BOOM flag 0x16 (JSON LZ Turbo): no decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::jsonLzTurbo)");
                }
                detail::shapeBytes(out, decoders.jsonLzTurbo(data, len));
                return out;

            case BoomFormat::QuantumJson:
                if (!decoders.quantum) {
                    throw DecodeException("BOOM flag 0x25 (Quantum JSON): no Quantum decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::quantum, e.g. libboom_lz)");
                }
                detail::shapeBytes(out, decoders.quantum(data, len));
                return out;

            case BoomFormat::QuantumBinary: {
                if (!decoders.quantum) {
                    throw DecodeException("BOOM flag 0x26 (Quantum BOOM Binary): no Quantum decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::quantum, e.g. libboom_lz boom_quantum_decode_binary)");
                }
                std::vector<uint8_t> binary = decoders.quantum(data, len);
                detail::shapeValue(out, boom::decode(binary));
                return out;
            }

            case BoomFormat::JsonStructPpmd:
                if (!decoders.jsonStructPpmd) {
                    throw DecodeException("BOOM version 0x02 flag 0x29 (structural PPMd): no decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::jsonStructPpmd, e.g. libboom_lz)");
                }
                detail::shapeBytes(out, decoders.jsonStructPpmd(data, len));
                return out;

            case BoomFormat::JsonPpmdDict:
                if (!decoders.jsonPpmdDict) {
                    throw DecodeException("BOOM version 0x02 flag 0x27 (dict-primed PPMd): no decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::jsonPpmdDict, e.g. libboom_lz)");
                }
                detail::shapeBytes(out, decoders.jsonPpmdDict(data, len));
                return out;

            case BoomFormat::PrimedPpmdText:
                if (!decoders.primedPpmdText) {
                    throw DecodeException("BOOM version 0x02 flag 0x28 (primed PPMd text): no decoder available in header-only C++ "
                                          "(plug one in via boom::http::Decoders::primedPpmdText, e.g. libboom_lz)");
                }
                detail::shapeBytes(out, decoders.primedPpmdText(data, len));
                return out;

            case BoomFormat::Unknown:
            case BoomFormat::None:
            default:
                break;
        }
    } catch (const HttpException&) {
        throw;
    } catch (const std::exception& e) {
        throw DecodeException("BOOM " + s.label() + " (" + formatName(s.format) + ") decode failed: " + e.what());
    }

    throw DecodeException("Unsupported BOOM flag " + s.label() + " (version " + std::to_string(s.version) +
                          ", " + std::to_string(len) + " B) - refusing to return raw bytes");
}

inline DecodedBody decodeResponse(const std::string& contentEncoding,
                                  const std::string& contentType,
                                  const std::vector<uint8_t>& body,
                                  const Decoders& decoders = Decoders{}) {
    return decodeResponse(contentEncoding, contentType, body.data(), body.size(), decoders);
}

/** Decoded response: status + headers + shaped body + X-Boom stats. */
struct BoomResponse {
    int statusCode = 0;
    std::map<std::string, std::string> headers;
    DecodedBody body;
    BoomStats stats;

    bool isSuccess() const { return statusCode >= 200 && statusCode < 300; }
    std::string getHeader(const std::string& name) const {
        auto it = detail::findHeader(headers, name);
        return it != headers.end() ? it->second : std::string();
    }
    bool boom() const { return body.boom; }
    const Value& value() const { return body.asValue(); }
    const std::string& text() const { return body.asText(); }
    const std::vector<uint8_t>& bytes() const { return body.asBytes(); }
};

/** Decode a raw HttpResponse (headers drive Content-Encoding / Content-Type / stats). */
inline BoomResponse decodeResponse(const HttpResponse& response, const Decoders& decoders = Decoders{}) {
    BoomResponse r;
    r.statusCode = response.statusCode;
    r.headers = response.headers;
    r.stats = BoomStats::fromHeaders(response.headers);
    r.body = decodeResponse(response.getHeader("Content-Encoding"),
                            response.getHeader("Content-Type"),
                            response.body, decoders);
    return r;
}

// =============================================================================
// BoomClient
// =============================================================================

/**
 * HTTP client implementing the contract on top of a user-supplied transport.
 *
 *   auto client = boom::http::BoomClient(std::make_shared<MyCurlTransport>());
 *   auto res = client.get("https://api.example.com/users");   // Accept-Encoding: boom
 *   const boom::Value& users = res.value();                     // application/json -> Value
 *   auto css = client.get("https://cdn.example.com/app.css").text();
 *   if (res.stats.compressedSize) ... // X-Boom-* headers
 *
 * Request bodies (post/put/patch) are encoded per setMode(): Binary ->
 * application/x-boom, Json -> application/json.
 */
class BoomClient {
public:
    explicit BoomClient(std::shared_ptr<HttpTransport> transport)
        : transport_(std::move(transport)) {}

    void setMode(BoomMode mode) { mode_ = mode; }
    BoomMode getMode() const { return mode_; }

    /** String interning for Binary request bodies. */
    void setInterning(bool enable) { enableInterning_ = enable; }
    bool getInterning() const { return enableInterning_; }

    /** Header sent on every request (per-call headers override it). */
    void setDefaultHeader(const std::string& name, const std::string& value) { defaultHeaders_[name] = value; }
    void removeDefaultHeader(const std::string& name) { defaultHeaders_.erase(name); }
    const std::map<std::string, std::string>& defaultHeaders() const { return defaultHeaders_; }

    /** Hooks for flags 0x16 / 0x25 / 0x26 (see Decoders). */
    Decoders& decoders() { return decoders_; }
    const Decoders& decoders() const { return decoders_; }

    BoomResponse get(const std::string& url, const std::map<std::string, std::string>& headers = {}) {
        return send(build("GET", url, headers));
    }
    BoomResponse del(const std::string& url, const std::map<std::string, std::string>& headers = {}) {
        return send(build("DELETE", url, headers));
    }
    BoomResponse post(const std::string& url, const Value& body, const std::map<std::string, std::string>& headers = {}) {
        return send(withBody(build("POST", url, headers), body));
    }
    BoomResponse put(const std::string& url, const Value& body, const std::map<std::string, std::string>& headers = {}) {
        return send(withBody(build("PUT", url, headers), body));
    }
    BoomResponse patch(const std::string& url, const Value& body, const std::map<std::string, std::string>& headers = {}) {
        return send(withBody(build("PATCH", url, headers), body));
    }

    /**
     * Execute any request: fills in default headers (without overriding the
     * request's own), ensures `Accept-Encoding` contains `boom`, and decodes the
     * response per the contract. Throws HttpException for non-2xx statuses
     * (statusCode() carries the status).
     */
    BoomResponse send(HttpRequest request) {
        if (!transport_) throw HttpException("No HTTP transport configured");
        for (const auto& [name, value] : defaultHeaders_) {
            if (detail::findHeader(request.headers, name) == request.headers.end()) request.headers[name] = value;
        }
        ensureBoomAcceptEncoding(request.headers);

        HttpResponse response = transport_->execute(request);
        if (!response.isSuccess()) {
            throw HttpException("HTTP " + std::to_string(response.statusCode) + " for " + request.method + " " + request.url,
                                response.statusCode);
        }
        return decodeResponse(response);
    }

    /** Decode a response obtained elsewhere (uses this client's Decoders). */
    BoomResponse decodeResponse(const HttpResponse& response) const {
        return boom::http::decodeResponse(response, decoders_);
    }

    /** Encode a request body per the current mode. */
    std::vector<uint8_t> encode(const Value& value) const { return encodeWithMode(value, mode_); }
    std::vector<uint8_t> encodeWithMode(const Value& value, BoomMode mode) const {
        switch (mode) {
            case BoomMode::Binary: return boom::encode(value, enableInterning_);
            case BoomMode::Json: {
                std::string json = toJson(value);
                return std::vector<uint8_t>(json.begin(), json.end());
            }
            case BoomMode::Text:
            default:
                throw HttpException("BoomMode::Text (BOOM Debug Text) is not supported for HTTP bodies");
        }
    }

    /** Decode a body that is known to be in the given mode (no sniffing). */
    Value decode(const std::vector<uint8_t>& data) const { return decodeWithMode(data, mode_); }
    Value decodeWithMode(const std::vector<uint8_t>& data, BoomMode mode) const {
        switch (mode) {
            case BoomMode::Binary: return boom::decode(data);
            case BoomMode::Json: return parseJson(data);
            case BoomMode::Text:
            default:
                throw HttpException("BoomMode::Text (BOOM Debug Text) is not supported for HTTP bodies");
        }
    }

    /**
     * Add `boom` to an Accept-Encoding header map in place: sets
     * "Accept-Encoding: boom" when absent, appends ", boom" when the value lacks
     * the token, leaves it alone when already present. Header key casing is kept.
     */
    static void ensureBoomAcceptEncoding(std::map<std::string, std::string>& headers) {
        auto it = detail::findHeader(headers, "Accept-Encoding");
        if (it == headers.end()) {
            headers["Accept-Encoding"] = "boom";
            return;
        }
        for (const auto& tok : detail::splitTokens(it->second)) {
            if (tok == "boom") return;
        }
        std::string current = detail::trim(it->second);
        headers[it->first] = current.empty() ? std::string("boom") : current + ", boom";
    }

private:
    HttpRequest build(const std::string& method, const std::string& url,
                      const std::map<std::string, std::string>& headers) const {
        HttpRequest request;
        request.method = method;
        request.url = url;
        request.headers = headers;
        return request;
    }

    HttpRequest withBody(HttpRequest request, const Value& body) const {
        request.body = encode(body);
        if (detail::findHeader(request.headers, "Content-Type") == request.headers.end()) {
            request.headers["Content-Type"] = ContentType::forMode(mode_);
        }
        return request;
    }

    std::shared_ptr<HttpTransport> transport_;
    BoomMode mode_ = BoomMode::Binary;
    bool enableInterning_ = true;
    std::map<std::string, std::string> defaultHeaders_;
    Decoders decoders_;
};

// =============================================================================
// Length-prefixed message streams (WebSocket / long-lived HTTP bodies)
// =============================================================================

/**
 * Decodes a stream of BOOM Binary messages, each prefixed with a 4-byte
 * little-endian length.
 */
class StreamDecoder {
public:
    using MessageCallback = std::function<void(const Value&)>;
    using ErrorCallback = std::function<void(const std::exception&)>;

    StreamDecoder() = default;

    void onMessage(MessageCallback callback) { messageCallback_ = std::move(callback); }
    void onError(ErrorCallback callback) { errorCallback_ = std::move(callback); }

    void feed(const std::vector<uint8_t>& data) { feed(data.data(), data.size()); }
    void feed(const uint8_t* data, size_t size) {
        buffer_.insert(buffer_.end(), data, data + size);
        processBuffer();
    }

    void reset() {
        buffer_.clear();
        expectedLength_ = 0;
        state_ = State::ReadingLength;
    }

    size_t bufferedBytes() const { return buffer_.size(); }
    bool isClean() const { return buffer_.empty() && state_ == State::ReadingLength; }

private:
    enum class State { ReadingLength, ReadingMessage };

    void processBuffer() {
        while (true) {
            if (state_ == State::ReadingLength) {
                if (buffer_.size() < 4) return;
                expectedLength_ = static_cast<uint32_t>(buffer_[0]) |
                                  (static_cast<uint32_t>(buffer_[1]) << 8) |
                                  (static_cast<uint32_t>(buffer_[2]) << 16) |
                                  (static_cast<uint32_t>(buffer_[3]) << 24);
                buffer_.erase(buffer_.begin(), buffer_.begin() + 4);
                state_ = State::ReadingMessage;
            }
            if (buffer_.size() < expectedLength_) return;

            std::vector<uint8_t> messageData(buffer_.begin(), buffer_.begin() + expectedLength_);
            buffer_.erase(buffer_.begin(), buffer_.begin() + expectedLength_);
            state_ = State::ReadingLength;
            try {
                Value message = boom::decode(messageData);
                if (messageCallback_) messageCallback_(message);
            } catch (const std::exception& e) {
                if (errorCallback_) errorCallback_(e);
            }
        }
    }

    std::vector<uint8_t> buffer_;
    uint32_t expectedLength_ = 0;
    State state_ = State::ReadingLength;
    MessageCallback messageCallback_;
    ErrorCallback errorCallback_;
};

/** BOOM Binary encode with a 4-byte little-endian length prefix. */
inline std::vector<uint8_t> encodeWithLength(const Value& value, bool enableInterning = true) {
    std::vector<uint8_t> encoded = boom::encode(value, enableInterning);
    if (encoded.size() > UINT32_MAX) throw HttpException("Encoded message too large for length prefix");

    uint32_t length = static_cast<uint32_t>(encoded.size());
    std::vector<uint8_t> result;
    result.reserve(4 + encoded.size());
    result.push_back(static_cast<uint8_t>(length & 0xFF));
    result.push_back(static_cast<uint8_t>((length >> 8) & 0xFF));
    result.push_back(static_cast<uint8_t>((length >> 16) & 0xFF));
    result.push_back(static_cast<uint8_t>((length >> 24) & 0xFF));
    result.insert(result.end(), encoded.begin(), encoded.end());
    return result;
}

/** Decode one length-prefixed message; bytesConsumed = 4 + message length. */
inline Value decodeWithLength(const std::vector<uint8_t>& data, size_t& bytesConsumed) {
    if (data.size() < 4) throw HttpException("Incomplete length prefix");
    uint32_t length = static_cast<uint32_t>(data[0]) |
                      (static_cast<uint32_t>(data[1]) << 8) |
                      (static_cast<uint32_t>(data[2]) << 16) |
                      (static_cast<uint32_t>(data[3]) << 24);
    if (data.size() < 4 + static_cast<size_t>(length)) throw HttpException("Incomplete message body");
    bytesConsumed = 4 + length;
    return boom::decode(data.data() + 4, length);
}

inline Value decodeWithLength(const std::vector<uint8_t>& data) {
    size_t consumed;
    return decodeWithLength(data, consumed);
}

// =============================================================================
// Optional payload-size threshold system
// =============================================================================
//
// OPTIONAL. BOOM aims to be faster than JSON always; these helpers exist for
// callers who want size-based format selection between Binary and JSON bodies.

namespace headers {
    constexpr const char* MIN_SIZE = "X-Boom-Min-Size";
    constexpr const char* PREFER_SIZE = "X-Boom-Prefer-Size";
    constexpr const char* FORCE_SIZE = "X-Boom-Force-Size";
    constexpr const char* EXPECTED_SIZE = "X-Boom-Expected-Size";
    constexpr const char* FORMAT = "X-Boom-Format";
    constexpr const char* REASON = "X-Boom-Reason";
} // namespace headers

namespace defaults {
    constexpr size_t MIN_SIZE = 1024;
    constexpr size_t PREFER_SIZE = 10240;
    constexpr size_t FORCE_SIZE = 102400;
} // namespace defaults

struct ThresholdConfig {
    size_t min_size = defaults::MIN_SIZE;       // below: JSON
    size_t prefer_size = defaults::PREFER_SIZE; // above: prefer BOOM
    size_t force_size = defaults::FORCE_SIZE;   // above: always BOOM
    bool auto_detect = true;
    bool respect_client_hint = true;
};

struct FormatSelection {
    BoomMode mode;
    std::string reason;
};

namespace detail {
    inline size_t parse_size(const std::string& s) {
        try { return std::stoull(s); } catch (...) { return 0; }
    }
} // namespace detail

inline FormatSelection select_format(size_t payload_size,
                                     const ThresholdConfig& config = ThresholdConfig{},
                                     const std::optional<std::string>& client_hint = std::nullopt) {
    if (!config.auto_detect) return FormatSelection{BoomMode::Binary, "auto-detect-disabled"};

    if (config.respect_client_hint && client_hint.has_value()) {
        const std::string& hint = client_hint.value();
        if (hint == "large") return FormatSelection{BoomMode::Binary, "client-hint"};
        if (hint == "small") return FormatSelection{BoomMode::Json, "client-hint"};
        size_t hinted_size = detail::parse_size(hint);
        if (hinted_size > 0) {
            if (hinted_size >= config.prefer_size) return FormatSelection{BoomMode::Binary, "client-hint"};
            if (hinted_size < config.min_size) return FormatSelection{BoomMode::Json, "client-hint"};
        }
    }

    if (payload_size < config.min_size) return FormatSelection{BoomMode::Json, "size-below-threshold"};
    if (payload_size >= config.force_size) return FormatSelection{BoomMode::Binary, "size-above-force"};
    if (payload_size >= config.prefer_size) return FormatSelection{BoomMode::Binary, "size-above-prefer"};
    return FormatSelection{BoomMode::Binary, "default"};
}

/** Fast approximation of the BOOM Binary encoded size of a value. */
inline size_t estimate_size(const boom::Value& value) {
    return std::visit([](auto&& arg) -> size_t {
        using T = std::decay_t<decltype(arg)>;
        if constexpr (std::is_same_v<T, std::nullptr_t> || std::is_same_v<T, bool>) {
            return 1;
        } else if constexpr (std::is_same_v<T, int64_t>) {
            int64_t v = arg;
            if (v >= -128 && v <= 127) return 2;
            if (v >= -32768 && v <= 32767) return 3;
            if (v >= INT32_MIN && v <= INT32_MAX) return 5;
            return 9;
        } else if constexpr (std::is_same_v<T, uint64_t>) {
            uint64_t v = arg;
            if (v <= 255) return 2;
            if (v <= 65535) return 3;
            if (v <= UINT32_MAX) return 5;
            return 9;
        } else if constexpr (std::is_same_v<T, double>) {
            return 9;
        } else if constexpr (std::is_same_v<T, std::string> || std::is_same_v<T, boom::Binary>) {
            return 2 + arg.size();
        } else if constexpr (std::is_same_v<T, boom::Array>) {
            size_t size = 2;
            for (const auto& item : arg) size += estimate_size(item);
            return size;
        } else if constexpr (std::is_same_v<T, boom::Object>) {
            size_t size = 2;
            for (const auto& [key, val] : arg) size += 2 + key.size() + estimate_size(val);
            return size;
        } else {
            return 10;
        }
    }, value.variant());
}

inline std::unordered_map<std::string, std::string> create_threshold_headers(
    const ThresholdConfig& config = ThresholdConfig{}) {
    std::unordered_map<std::string, std::string> result;
    result[headers::MIN_SIZE] = std::to_string(config.min_size);
    result[headers::PREFER_SIZE] = std::to_string(config.prefer_size);
    result[headers::FORCE_SIZE] = std::to_string(config.force_size);
    return result;
}

inline std::optional<ThresholdConfig> parse_threshold_headers(
    const std::unordered_map<std::string, std::string>& headers) {
    auto find_header = [&headers](const char* name) -> std::optional<std::string> {
        auto it = headers.find(name);
        if (it != headers.end()) return it->second;
        return std::nullopt;
    };
    auto min_size_str = find_header(headers::MIN_SIZE);
    auto prefer_size_str = find_header(headers::PREFER_SIZE);
    auto force_size_str = find_header(headers::FORCE_SIZE);
    if (!min_size_str && !prefer_size_str && !force_size_str) return std::nullopt;

    ThresholdConfig config;
    if (min_size_str) config.min_size = detail::parse_size(*min_size_str);
    if (prefer_size_str) config.prefer_size = detail::parse_size(*prefer_size_str);
    if (force_size_str) config.force_size = detail::parse_size(*force_size_str);
    return config;
}

} // namespace http
} // namespace boom

#endif // BOOM_HTTP_HPP
