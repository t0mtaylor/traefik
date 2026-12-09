/**
 * BOOM LLM Text Format
 * Token-efficient text format for LLM context windows.
 *
 * The LLM text format provides 50-85% token savings compared to JSON
 * by using string interning and compact syntax.
 *
 * Format:
 * - $[string1,string2,...] - String table (defined once)
 * - $0, $1, $2, ... - String references
 * - T, F, N - true, false, null
 */

#ifndef BOOM_LLM_HPP
#define BOOM_LLM_HPP

#include "boom.hpp"
#include <algorithm>
#include <cctype>
#include <cerrno>
#include <cmath>
#include <cstdio>
#include <cstdlib>
#include <sstream>
#include <stdexcept>

namespace boom {
namespace llm {

namespace detail {

// isspace/isdigit take an int whose value must be representable as unsigned
// char (or EOF). Passing a raw `char` is UB for any byte >= 0x80, which every
// multibyte UTF-8 sequence contains. Always go through these.
inline bool is_space(char c) {
    return std::isspace(static_cast<unsigned char>(c)) != 0;
}

inline bool is_digit(char c) {
    return std::isdigit(static_cast<unsigned char>(c)) != 0;
}

inline bool is_ident_char(char c) {
    unsigned char u = static_cast<unsigned char>(c);
    return std::isalnum(u) != 0 || c == '_';
}

/**
 * Shortest round-tripping decimal representation of a double.
 *
 * `ostringstream << double` uses the default precision of 6 significant
 * digits, which silently truncates 3.14159265359 to "3.14159" and turns
 * 999999.999999 into "1e+06". Both the encoder and the JSON writer used it,
 * so C++ output was lossy for any float with more than 6 significant digits.
 */
inline std::string format_double(double d) {
    if (std::isnan(d) || std::isinf(d)) {
        return "null";  // JSON has no NaN/Infinity
    }
    char buf[64];
    for (int precision = 1; precision <= 17; ++precision) {
        std::snprintf(buf, sizeof(buf), "%.*g", precision, d);
        if (std::strtod(buf, nullptr) == d) {
            return std::string(buf);
        }
    }
    return std::string(buf);
}

// Append `s` to `out` with JSON string escaping (no surrounding quotes).
inline void append_escaped(std::string& out, const std::string& s) {
    static const char* HEX = "0123456789abcdef";
    for (char c : s) {
        unsigned char u = static_cast<unsigned char>(c);
        switch (c) {
            case '\\': out += "\\\\"; break;
            case '"':  out += "\\\""; break;
            case '\n': out += "\\n"; break;
            case '\r': out += "\\r"; break;
            case '\t': out += "\\t"; break;
            case '\b': out += "\\b"; break;
            case '\f': out += "\\f"; break;
            default:
                if (u < 0x20) {
                    // Control characters must be \uXXXX-escaped; emitting them
                    // raw produced text that is not valid JSON-style input.
                    out += "\\u00";
                    out += HEX[(u >> 4) & 0xF];
                    out += HEX[u & 0xF];
                } else {
                    // Bytes >= 0x80 are passed through verbatim: the format is
                    // UTF-8, so BMP and astral-plane characters survive as-is.
                    out += c;
                }
        }
    }
}

// Encode one Unicode code point as UTF-8 and append it.
inline void append_utf8(std::string& out, uint32_t cp) {
    if (cp <= 0x7F) {
        out += static_cast<char>(cp);
    } else if (cp <= 0x7FF) {
        out += static_cast<char>(0xC0 | (cp >> 6));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    } else if (cp <= 0xFFFF) {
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

} // namespace detail

// Options for LLM text encoding
struct Options {
    bool full_interning = false;  // Intern all strings regardless of frequency
    bool compact = true;          // Use compact format without extra spaces
};

// Token comparison results
struct TokenComparison {
    std::string json;
    std::string boom_llm;
    size_t json_chars;
    size_t boom_llm_chars;
    std::string savings;
    std::string char_reduction;
};

// Format comparison results
struct FormatComparison {
    std::string json;
    std::vector<uint8_t> boom_binary;
    std::string boom_llm;
    size_t json_bytes;
    size_t json_chars;
    size_t boom_binary_bytes;
    size_t boom_llm_chars;
    std::string binary_reduction;
    std::string llm_reduction;
    std::string combined_efficiency;
};

// Forward declaration
inline std::string value_to_json(const Value& value);

/**
 * LLM Text Encoder
 */
class Encoder {
public:
    explicit Encoder(const Options& opts = Options())
        : options_(opts) {}

    /**
     * Encode a value to LLM text format
     */
    std::string encode(const Value& value) {
        // Reset state
        string_table_.clear();
        string_list_.clear();

        // First pass: count string occurrences
        std::unordered_map<std::string, size_t> string_counts;
        count_strings(value, string_counts);

        // Build string table - sort by frequency (descending)
        std::vector<std::pair<std::string, size_t>> sorted(
            string_counts.begin(), string_counts.end()
        );
        std::sort(sorted.begin(), sorted.end(),
            [](const auto& a, const auto& b) { return a.second > b.second; });

        for (const auto& [s, count] : sorted) {
            // Only intern if it saves space
            bool should_intern = options_.full_interning ||
                (count >= 2 && s.length() >= 2);

            if (should_intern) {
                string_table_[s] = string_list_.size();
                string_list_.push_back(s);
            }
        }

        // Second pass: build output
        std::ostringstream result;

        // Write string table if not empty
        if (!string_list_.empty()) {
            result << "$[";
            for (size_t i = 0; i < string_list_.size(); ++i) {
                if (i > 0) result << ",";
                result << escape_string_table_entry(string_list_[i]);
            }
            result << "]\n";
        }

        // Write value
        encode_value(value, result);

        return result.str();
    }

private:
    Options options_;
    std::unordered_map<std::string, size_t> string_table_;
    std::vector<std::string> string_list_;

    void count_strings(const Value& value, std::unordered_map<std::string, size_t>& counts) {
        if (value.isString()) {
            counts[value.get<std::string>()]++;
        } else if (value.isArray()) {
            for (const auto& item : value.get<Array>()) {
                count_strings(item, counts);
            }
        } else if (value.isObject()) {
            for (const auto& [key, val] : value.get<Object>()) {
                counts[key]++;
                count_strings(val, counts);
            }
        }
    }

    void encode_value(const Value& value, std::ostringstream& ss) {
        if (value.isNull()) {
            ss << "N";
        } else if (value.isBool()) {
            ss << (value.get<bool>() ? "T" : "F");
        } else if (value.isInt()) {
            ss << value.get<int64_t>();
        } else if (value.isUint()) {
            ss << value.get<uint64_t>();
        } else if (value.isDouble()) {
            double d = value.get<double>();
            if (std::isfinite(d) && d == std::floor(d) &&
                std::abs(d) < static_cast<double>(INT64_MAX)) {
                ss << static_cast<int64_t>(d);
            } else {
                ss << detail::format_double(d);
            }
        } else if (value.isString()) {
            encode_string(value.get<std::string>(), ss);
        } else if (value.isArray()) {
            encode_array(value.get<Array>(), ss);
        } else if (value.isObject()) {
            encode_object(value.get<Object>(), ss);
        } else if (value.isBinary()) {
            // Encode binary as base64 string
            encode_string(base64_encode(value.get<Binary>()), ss);
        }
    }

    void encode_string(const std::string& s, std::ostringstream& ss) {
        // Check if in string table
        auto it = string_table_.find(s);
        if (it != string_table_.end()) {
            ss << "$" << it->second;
            return;
        }

        // Check if needs quoting
        if (needs_quotes(s)) {
            ss << '"' << escape_string(s) << '"';
        } else {
            ss << s;
        }
    }

    bool needs_quotes(const std::string& s) const {
        // Per BOOM LLM spec, all inline strings must be quoted for unambiguous parsing.
        // This ensures decoders can distinguish strings from special values (T, F, N)
        // and references ($N).
        return true;
    }

    std::string escape_string(const std::string& s) const {
        std::string result;
        detail::append_escaped(result, s);
        return result;
    }

    std::string escape_string_table_entry(const std::string& s) const {
        // Per BOOM LLM spec, string table entries must be JSON-style quoted strings
        std::string result = "\"";
        detail::append_escaped(result, s);
        result += "\"";
        return result;
    }

    void encode_array(const Array& arr, std::ostringstream& ss) {
        ss << "[";
        const char* sep = options_.compact ? "," : ", ";
        bool first = true;
        for (const auto& item : arr) {
            if (!first) ss << sep;
            first = false;
            encode_value(item, ss);
        }
        ss << "]";
    }

    void encode_object(const Object& obj, std::ostringstream& ss) {
        ss << "{";
        const char* sep = options_.compact ? "," : ", ";
        const char* kv_sep = options_.compact ? ":" : ": ";
        bool first = true;
        for (const auto& [key, val] : obj) {
            if (!first) ss << sep;
            first = false;
            encode_string(key, ss);
            ss << kv_sep;
            encode_value(val, ss);
        }
        ss << "}";
    }

    static std::string base64_encode(const Binary& data) {
        static const char* chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
        std::string result;
        int val = 0, valb = -6;
        for (uint8_t c : data) {
            val = (val << 8) + c;
            valb += 8;
            while (valb >= 0) {
                result.push_back(chars[(val >> valb) & 0x3F]);
                valb -= 6;
            }
        }
        if (valb > -6) result.push_back(chars[((val << 8) >> (valb + 8)) & 0x3F]);
        while (result.size() % 4) result.push_back('=');
        return result;
    }
};

/**
 * LLM Text Decoder
 */
class Decoder {
public:
    /**
     * Decode LLM text to a Value
     */
    Value decode(const std::string& text) {
        string_table_.clear();
        input_ = text;
        pos_ = 0;

        // Strip a UTF-8 BOM if present, then trim surrounding whitespace.
        if (input_.compare(0, 3, "\xEF\xBB\xBF") == 0) pos_ = 3;
        while (pos_ < input_.length() && detail::is_space(input_[pos_])) pos_++;
        while (input_.length() > pos_ && detail::is_space(input_.back())) input_.pop_back();

        // Reject BOOM LLM v2 constructs up front, by name, rather than letting
        // them fall through to the reference parser and surface as a generic
        // "Invalid string reference".
        reject_if_v2_marker();

        // Check for string table
        if (input_.compare(pos_, 2, "$[") == 0) {
            parse_string_table();
            skip_whitespace();
        }

        Value result = parse_value();

        skip_whitespace();
        if (pos_ < input_.length()) {
            reject_if_v2_marker();
            throw std::runtime_error(
                "Trailing content after BOOM LLM value at offset " +
                std::to_string(pos_));
        }
        return result;
    }

private:
    std::vector<std::string> string_table_;
    std::string input_;
    size_t pos_ = 0;

    /**
     * BOOM LLM v2 introduced `$table[...]`, `$map[...]`, `$class[...]`,
     * `$cls[...]`, `$frame[...]`, `$refs[...]` and the v2.7 positional class
     * form `$A(...)`. This decoder is v1-only. Naming the marker we saw is the
     * difference between an actionable error and the old, useless
     * "Invalid string reference".
     */
    std::string v2_marker_at(size_t p) const {
        if (p >= input_.length() || input_[p] != '$') return std::string();
        size_t q = p + 1;
        // "$0", "$12" are v1 string references, not markers.
        if (q < input_.length() && detail::is_digit(input_[q])) return std::string();
        while (q < input_.length() && detail::is_ident_char(input_[q])) q++;
        if (q == p + 1) return std::string();  // bare '$'
        // A marker is an identifier followed by '[' (v2.0-2.6) or '(' (v2.7).
        if (q < input_.length() && (input_[q] == '[' || input_[q] == '(')) {
            return input_.substr(p, q - p);
        }
        return std::string();
    }

    void reject_if_v2_marker() {
        std::string marker = v2_marker_at(pos_);
        if (!marker.empty()) {
            throw std::runtime_error(
                "Unsupported BOOM LLM v2 marker '" + marker +
                "' at offset " + std::to_string(pos_) +
                ": this C++ decoder implements BOOM LLM Text v1 only");
        }
    }

    void parse_string_table() {
        pos_ += 2; // Skip "$[" (may be preceded by whitespace/BOM)
        bool closed = false;

        while (pos_ < input_.length()) {
            skip_whitespace();
            if (pos_ >= input_.length()) break;
            char c = input_[pos_];

            if (c == ']') {
                pos_++;
                closed = true;
                break;
            } else if (c == ',') {
                pos_++;
                continue;
            } else if (c == '"') {
                // JSON-quoted string (per BOOM LLM spec)
                string_table_.push_back(parse_quoted_string_for_table());
            } else {
                // Legacy: bare unquoted string (for backwards compat)
                string_table_.push_back(parse_bare_string_for_table());
            }
        }

        if (!closed) {
            throw std::runtime_error("Unterminated $[...] string table");
        }
    }

    // Table entries and inline values use identical quoting rules.
    std::string parse_quoted_string_for_table() {
        return parse_quoted_string();
    }

    std::string parse_bare_string_for_table() {
        std::string current;

        while (pos_ < input_.length()) {
            char c = input_[pos_];

            if (c == ']' || c == ',') {
                break;
            } else if (c == '\\' && pos_ + 1 < input_.length()) {
                char next = input_[pos_ + 1];
                switch (next) {
                    case 'n': current += '\n'; break;
                    case 'r': current += '\r'; break;
                    case 't': current += '\t'; break;
                    case ',': current += ','; break;
                    case '[': current += '['; break;
                    case ']': current += ']'; break;
                    case '\\': current += '\\'; break;
                    default: current += next;
                }
                pos_ += 2;
            } else {
                current += c;
                pos_++;
            }
        }

        return current;
    }

    void skip_whitespace() {
        while (pos_ < input_.length() && detail::is_space(input_[pos_])) {
            pos_++;
        }
    }

    // True when the token that starts at pos_ ends at `pos_ + len`.
    bool token_ends_at(size_t len) const {
        size_t end = pos_ + len;
        return end >= input_.length() || is_delimiter(input_[end]);
    }

    bool literal_at(const char* lit, size_t len) const {
        return input_.compare(pos_, len, lit) == 0 && token_ends_at(len);
    }

    Value parse_value() {
        skip_whitespace();

        if (pos_ >= input_.length()) {
            return Value(nullptr);
        }

        char c = input_[pos_];

        // Single character primitives. They only count as primitives when the
        // token really is one character long -- otherwise an unquoted string
        // such as "North" would decode as null followed by garbage.
        if (c == 'N' && token_ends_at(1)) { pos_++; return Value(nullptr); }
        if (c == 'T' && token_ends_at(1)) { pos_++; return Value(true); }
        if (c == 'F' && token_ends_at(1)) { pos_++; return Value(false); }

        // JSON literals, for plain-JSON compatibility
        if (c == 'n' && literal_at("null", 4))  { pos_ += 4; return Value(nullptr); }
        if (c == 't' && literal_at("true", 4))  { pos_ += 4; return Value(true); }
        if (c == 'f' && literal_at("false", 5)) { pos_ += 5; return Value(false); }

        // String reference
        if (c == '$') return parse_reference();

        // Array
        if (c == '[') return parse_array();

        // Object
        if (c == '{') return parse_object();

        // Quoted string
        if (c == '"') return Value(parse_quoted_string());

        // Number or unquoted string
        return parse_number_or_string();
    }

    Value parse_reference() {
        reject_if_v2_marker();

        size_t dollar = pos_;
        pos_++; // Skip '$'
        size_t start = pos_;
        while (pos_ < input_.length() && detail::is_digit(input_[pos_])) {
            pos_++;
        }

        if (start == pos_) {
            if (pos_ < input_.length() && input_[pos_] == '[') {
                throw std::runtime_error(
                    "Unexpected '$[' string table at offset " +
                    std::to_string(dollar) +
                    ": the BOOM LLM v1 string table may only appear once, "
                    "as the first line");
            }
            // Name whatever follows the '$' so the failure is diagnosable.
            size_t end = pos_;
            while (end < input_.length() && !is_delimiter(input_[end])) end++;
            throw std::runtime_error(
                "Invalid string reference '" +
                input_.substr(dollar, std::max<size_t>(end - dollar, 1)) +
                "' at offset " + std::to_string(dollar) +
                ": expected $<digits>");
        }

        unsigned long long index = std::strtoull(
            input_.substr(start, pos_ - start).c_str(), nullptr, 10);
        if (index >= string_table_.size()) {
            throw std::runtime_error(
                "String reference $" + std::to_string(index) +
                " out of bounds (string table has " +
                std::to_string(string_table_.size()) + " entries)");
        }

        return Value(string_table_[static_cast<size_t>(index)]);
    }

    Value parse_array() {
        size_t open = pos_;
        pos_++; // Skip '['
        Array arr;

        skip_whitespace();

        if (pos_ < input_.length() && input_[pos_] == ']') {
            pos_++;
            // An empty array stays an empty array. Returning null here (as some
            // implementations do) loses the container type.
            return Value(std::move(arr));
        }

        while (true) {
            if (pos_ >= input_.length()) {
                throw std::runtime_error(
                    "Unterminated array starting at offset " + std::to_string(open));
            }

            arr.push_back(parse_value());
            skip_whitespace();

            if (pos_ >= input_.length()) {
                throw std::runtime_error(
                    "Unterminated array starting at offset " + std::to_string(open));
            }

            char c = input_[pos_];
            if (c == ']') { pos_++; break; }
            if (c != ',') {
                throw std::runtime_error(
                    std::string("Expected ',' or ']' in array at offset ") +
                    std::to_string(pos_) + ", found '" + c + "'");
            }
            pos_++;
            skip_whitespace();
        }

        return Value(std::move(arr));
    }

    Value parse_object() {
        size_t open = pos_;
        pos_++; // Skip '{'
        Object obj;

        skip_whitespace();

        if (pos_ < input_.length() && input_[pos_] == '}') {
            pos_++;
            // An empty object stays an empty object.
            return Value(std::move(obj));
        }

        while (true) {
            if (pos_ >= input_.length()) {
                throw std::runtime_error(
                    "Unterminated object starting at offset " + std::to_string(open));
            }

            // Parse key
            skip_whitespace();
            size_t key_pos = pos_;
            Value key_val = parse_value();
            if (!key_val.isString()) {
                throw std::runtime_error(
                    "Object key at offset " + std::to_string(key_pos) +
                    " is not a string");
            }
            std::string key = key_val.get<std::string>();

            // Skip colon
            skip_whitespace();
            if (pos_ >= input_.length() || input_[pos_] != ':') {
                throw std::runtime_error(
                    "Expected ':' after object key at offset " + std::to_string(pos_));
            }
            pos_++;

            // Parse value
            obj[key] = parse_value();

            skip_whitespace();

            if (pos_ >= input_.length()) {
                throw std::runtime_error(
                    "Unterminated object starting at offset " + std::to_string(open));
            }

            char c = input_[pos_];
            if (c == '}') { pos_++; break; }
            if (c != ',') {
                throw std::runtime_error(
                    std::string("Expected ',' or '}' in object at offset ") +
                    std::to_string(pos_) + ", found '" + c + "'");
            }
            pos_++;
        }

        return Value(std::move(obj));
    }

    // Reads 4 hex digits at pos_ (advancing past them). Returns false if the
    // input does not hold 4 hex digits there.
    bool read_hex4(uint32_t& out) {
        if (pos_ + 4 > input_.length()) return false;
        uint32_t v = 0;
        for (size_t i = 0; i < 4; ++i) {
            char c = input_[pos_ + i];
            uint32_t d;
            if (c >= '0' && c <= '9') d = static_cast<uint32_t>(c - '0');
            else if (c >= 'a' && c <= 'f') d = static_cast<uint32_t>(c - 'a' + 10);
            else if (c >= 'A' && c <= 'F') d = static_cast<uint32_t>(c - 'A' + 10);
            else return false;
            v = (v << 4) | d;
        }
        pos_ += 4;
        out = v;
        return true;
    }

    std::string parse_quoted_string() {
        size_t open = pos_;
        pos_++; // Skip opening quote
        std::string result;

        while (pos_ < input_.length()) {
            char c = input_[pos_];

            if (c == '"') { pos_++; return result; }

            if (c == '\\' && pos_ + 1 < input_.length()) {
                char next = input_[pos_ + 1];
                switch (next) {
                    case 'n': result += '\n'; pos_ += 2; break;
                    case 'r': result += '\r'; pos_ += 2; break;
                    case 't': result += '\t'; pos_ += 2; break;
                    case 'b': result += '\b'; pos_ += 2; break;
                    case 'f': result += '\f'; pos_ += 2; break;
                    case '/': result += '/';  pos_ += 2; break;
                    case '"': result += '"';  pos_ += 2; break;
                    case '\\': result += '\\'; pos_ += 2; break;
                    case 'u': {
                        // \uXXXX -- decode to UTF-8, joining surrogate pairs so
                        // astral-plane characters survive.
                        size_t esc = pos_;
                        pos_ += 2;
                        uint32_t cp = 0;
                        if (!read_hex4(cp)) {
                            pos_ = esc + 2;
                            result += 'u';
                            break;
                        }
                        if (cp >= 0xD800 && cp <= 0xDBFF &&
                            pos_ + 1 < input_.length() &&
                            input_[pos_] == '\\' && input_[pos_ + 1] == 'u') {
                            size_t save = pos_;
                            pos_ += 2;
                            uint32_t low = 0;
                            if (read_hex4(low) && low >= 0xDC00 && low <= 0xDFFF) {
                                cp = 0x10000 + ((cp - 0xD800) << 10) + (low - 0xDC00);
                            } else {
                                pos_ = save;
                            }
                        }
                        detail::append_utf8(result, cp);
                        break;
                    }
                    default: result += next; pos_ += 2; break;
                }
            } else {
                // Raw bytes (including every UTF-8 continuation byte) pass
                // through untouched.
                result += c;
                pos_++;
            }
        }

        throw std::runtime_error(
            "Unterminated string starting at offset " + std::to_string(open));
    }

    Value parse_number_or_string() {
        size_t start = pos_;
        bool has_decimal = false;
        bool has_exponent = false;
        bool has_digits = false;

        if (pos_ < input_.length() && (input_[pos_] == '-' || input_[pos_] == '+')) {
            pos_++;
        }

        while (pos_ < input_.length()) {
            char c = input_[pos_];

            if (detail::is_digit(c)) {
                has_digits = true;
                pos_++;
            } else if (c == '.' && !has_decimal && !has_exponent) {
                has_decimal = true;
                pos_++;
            } else if ((c == 'e' || c == 'E') && has_digits && !has_exponent) {
                has_exponent = true;
                pos_++;
                if (pos_ < input_.length() && (input_[pos_] == '+' || input_[pos_] == '-')) {
                    pos_++;
                }
            } else if (is_delimiter(c)) {
                break;
            } else {
                // Not a number, parse as unquoted string
                return Value(parse_unquoted_string(start));
            }
        }

        std::string num_str = input_.substr(start, pos_ - start);
        if (!has_digits) {
            // e.g. a lone '-' or an empty token: treat as an unquoted string so
            // we never hand an empty buffer to the numeric conversions.
            return Value(parse_unquoted_string(start));
        }

        if (has_decimal || has_exponent) {
            return Value(std::strtod(num_str.c_str(), nullptr));
        }

        // Integers that do not fit in int64 degrade to double rather than
        // throwing out_of_range. Values up to +/-2^53-1 (the JSON safe-integer
        // range the vectors exercise) stay exact as int64.
        errno = 0;
        char* end = nullptr;
        long long v = std::strtoll(num_str.c_str(), &end, 10);
        if (errno == ERANGE || end != num_str.c_str() + num_str.size()) {
            return Value(std::strtod(num_str.c_str(), nullptr));
        }
        return Value(static_cast<int64_t>(v));
    }

    std::string parse_unquoted_string(size_t start) {
        pos_ = start;
        while (pos_ < input_.length() && !is_delimiter(input_[pos_])) {
            pos_++;
        }
        return input_.substr(start, pos_ - start);
    }

    bool is_delimiter(char c) const {
        return c == ',' || c == ':' || c == '[' || c == ']' ||
               c == '{' || c == '}' || detail::is_space(c);
    }
};

// Public API functions

/**
 * Convert a value to BOOM LLM text format
 */
inline std::string stringify(const Value& value, const Options& options = Options()) {
    return Encoder(options).encode(value);
}

/**
 * Parse BOOM LLM text to a Value
 */
inline Value parse(const std::string& text) {
    return Decoder().decode(text);
}

/**
 * Compare JSON vs BOOM LLM text token counts
 */
inline TokenComparison compare_llm_tokens(const Value& value) {
    TokenComparison result;

    // Generate JSON (simple implementation)
    result.json = value_to_json(value);
    result.json_chars = result.json.length();

    // Generate LLM text
    result.boom_llm = stringify(value);
    result.boom_llm_chars = result.boom_llm.length();

    // Calculate savings
    int saved = static_cast<int>(result.json_chars) - static_cast<int>(result.boom_llm_chars);
    double pct = result.json_chars > 0 ? (saved * 100.0 / result.json_chars) : 0;
    std::ostringstream ss;
    ss.precision(1);
    ss << std::fixed << pct << "%";
    result.savings = ss.str();
    result.char_reduction = std::to_string(saved) + " chars saved";

    return result;
}

/**
 * Convert BOOM binary to LLM text format
 */
inline std::string boom_to_llm(const std::vector<uint8_t>& binary, const Options& options = Options()) {
    boom::Decoder decoder;
    Value decoded = decoder.decode(binary);
    return stringify(decoded, options);
}

/**
 * Compare all formats: JSON, BOOM Binary, BOOM LLM
 */
inline FormatComparison compare_all_formats(const Value& value) {
    FormatComparison result;

    // JSON
    result.json = value_to_json(value);
    result.json_bytes = result.json.length();
    result.json_chars = result.json.length();

    // BOOM Binary
    boom::Encoder encoder;
    result.boom_binary = encoder.encode(value);
    result.boom_binary_bytes = result.boom_binary.size();

    // BOOM LLM
    result.boom_llm = stringify(value);
    result.boom_llm_chars = result.boom_llm.length();

    // Calculate reductions
    std::ostringstream ss;
    ss.precision(1);

    double binary_pct = result.json_bytes > 0 ?
        ((result.json_bytes - result.boom_binary_bytes) * 100.0 / result.json_bytes) : 0;
    ss << std::fixed << binary_pct << "%";
    result.binary_reduction = ss.str();

    ss.str("");
    double llm_pct = result.json_chars > 0 ?
        ((result.json_chars - result.boom_llm_chars) * 100.0 / result.json_chars) : 0;
    ss << std::fixed << llm_pct << "%";
    result.llm_reduction = ss.str();

    result.combined_efficiency = "Binary: " + result.binary_reduction +
        " smaller, LLM: " + result.llm_reduction + " fewer chars";

    return result;
}

// Helper function: Value to JSON string
inline std::string value_to_json(const Value& value) {
    if (value.isNull()) return "null";
    if (value.isBool()) return value.get<bool>() ? "true" : "false";
    if (value.isInt()) return std::to_string(value.get<int64_t>());
    if (value.isUint()) return std::to_string(value.get<uint64_t>());
    if (value.isDouble()) {
        return detail::format_double(value.get<double>());
    }
    if (value.isString()) {
        std::string result = "\"";
        detail::append_escaped(result, value.get<std::string>());
        result += "\"";
        return result;
    }
    if (value.isArray()) {
        std::string result = "[";
        const Array& arr = value.get<Array>();
        for (size_t i = 0; i < arr.size(); ++i) {
            if (i > 0) result += ",";
            result += value_to_json(arr[i]);
        }
        result += "]";
        return result;
    }
    if (value.isObject()) {
        std::string result = "{";
        const Object& obj = value.get<Object>();
        bool first = true;
        for (const auto& [key, val] : obj) {
            if (!first) result += ",";
            first = false;
            result += "\"";
            detail::append_escaped(result, key);
            result += "\":" + value_to_json(val);
        }
        result += "}";
        return result;
    }
    return "null";
}

} // namespace llm
} // namespace boom

#endif // BOOM_LLM_HPP
