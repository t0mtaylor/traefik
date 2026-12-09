#ifndef BOOM_BOOMCAST_HPP
#define BOOM_BOOMCAST_HPP

/**
 * BOOMCast - Binary Podcast Feed Format
 *
 * C++ port of the reference implementation in src/boomcast.ts. A BOOMCast
 * document is a plain BOOM object `{ boomcast: { version, feed } }` and is
 * transported as BOOM Binary (flag 0x00), so any BOOM decoder can read it.
 *
 * This header provides:
 *   - create / encode_boomcast / decode_boomcast
 *   - from_rss / to_rss     (RSS 2.0 + iTunes + Podcast 2.0 namespaces)
 *   - validate / get_info / compare_sizes
 *   - add_extension / get_extension
 *   - to_json               (JSON view, JSON.stringify-compatible layout)
 *
 * Field defaults, the RSS mapping, validation messages and the RSS output
 * layout follow src/boomcast.ts so every language produces the same document
 * for the same input. Deliberate differences from the JS reference:
 *   - XML entities in element text / attribute values are decoded (the JS
 *     port leaves `&amp;` verbatim).
 *   - <itunes:image href> is honoured even when the feed has no <image> block.
 *   - <itunes:type>, <podcast:funding> and <atom:link rel="self"> are imported
 *     (to_rss already emits them, so RSS -> BOOMCast -> RSS is symmetric).
 *
 * No std::regex: libstdc++'s regex is recursive and overflows the stack on
 * multi-megabyte feeds, so the RSS reader is a small linear tag scanner.
 */

#include "boom.hpp"

#include <algorithm>
#include <cctype>
#include <chrono>
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <optional>
#include <random>
#include <stdexcept>
#include <string>
#include <vector>

namespace boom {
namespace boomcast {

// Document version written by create() / from_rss(). Matches the spec, the
// pact/fixtures/boomcast/*.json fixtures and every other language port.
constexpr const char* VERSION = "1.0";
constexpr const char* MIME_TYPE_FEED = "application/x-boomcast";
constexpr const char* MIME_TYPE_EPISODE = "application/x-boomcast+episode";
constexpr const char* FILE_EXT_FEED = ".boomcast";
constexpr const char* FILE_EXT_EPISODE = ".boomep";

/** Result of validate(). `valid` is true iff `errors` is empty. */
struct ValidationResult {
    bool valid = true;
    std::vector<std::string> errors;
    std::vector<std::string> warnings;
};

/** Feature flags reported by get_info() (mirrors `info().features` in JS). */
struct BoomCastFeatures {
    bool has_chapters = false;
    bool has_transcripts = false;
    bool has_ad_markers = false;
    bool has_clips = false;
    bool has_live_episodes = false;
    bool has_tiers = false;
    bool has_value4value = false;
    bool has_social = false;
    bool has_platforms = false;
    bool has_extensions = false;
};

/** Summary returned by get_info(). */
struct BoomCastInfo {
    std::string version;
    std::string title;
    std::string author;
    size_t episode_count = 0;
    int64_t total_duration = 0;
    BoomCastFeatures features;
    std::vector<std::string> extensions;  // extension namespaces, sorted
};

/** Size comparison between the RSS rendering and the BOOM binary. */
struct SizeComparison {
    size_t rss_size = 0;
    size_t boomcast_size = 0;
    int64_t savings = 0;
    double savings_percent = 0.0;
};

namespace detail {

// ---------------------------------------------------------------------------
// Value helpers
// ---------------------------------------------------------------------------

inline const Value* field(const Object& obj, const std::string& key) {
    auto it = obj.find(key);
    return it == obj.end() ? nullptr : &it->second;
}

inline const Object* object_at(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return (v && v->isObject()) ? &v->get<Object>() : nullptr;
}

inline Object* mutable_object_at(Object& obj, const std::string& key) {
    auto it = obj.find(key);
    return (it != obj.end() && it->second.isObject()) ? &it->second.get<Object>() : nullptr;
}

inline const Array* array_at(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return (v && v->isArray()) ? &v->get<Array>() : nullptr;
}

inline std::string string_at(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return (v && v->isString()) ? v->get<std::string>() : std::string();
}

inline bool has_text(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return v && v->isString() && !v->get<std::string>().empty();
}

inline bool is_number(const Value& v) {
    return v.isInt() || v.isUint() || v.isDouble();
}

/** JavaScript truthiness for the types a BOOM Value can hold. */
inline bool truthy(const Value& v) {
    if (v.isNull()) return false;
    if (v.isBool()) return v.get<bool>();
    if (v.isInt()) return v.get<int64_t>() != 0;
    if (v.isUint()) return v.get<uint64_t>() != 0;
    if (v.isDouble()) {
        double d = v.get<double>();
        return d != 0.0 && !std::isnan(d);
    }
    if (v.isString()) return !v.get<std::string>().empty();
    return true;  // binary / array / object
}

inline bool truthy_at(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return v && truthy(*v);
}

inline int64_t int_at(const Object& obj, const std::string& key, int64_t fallback = 0) {
    const Value* v = field(obj, key);
    if (!v) return fallback;
    if (v->isInt()) return v->get<int64_t>();
    if (v->isUint()) return static_cast<int64_t>(v->get<uint64_t>());
    if (v->isDouble()) return static_cast<int64_t>(v->get<double>());
    return fallback;
}

/** Shortest round-trip decimal rendering, formatted like JavaScript's Number#toString. */
inline std::string double_to_string(double d) {
    if (std::isnan(d)) return "NaN";
    if (std::isinf(d)) return d < 0 ? "-Infinity" : "Infinity";
    if (d == 0.0) return "0";
    char buf[32];
    if (d == std::floor(d) && std::fabs(d) < 1e21) {
        std::snprintf(buf, sizeof(buf), "%.0f", d);
        return buf;
    }
    for (int precision = 15; precision <= 17; ++precision) {
        std::snprintf(buf, sizeof(buf), "%.*g", precision, d);
        if (std::strtod(buf, nullptr) == d) break;
    }
    std::string s(buf);
    // "1.5e-07" -> "1.5e-7" (JS never zero-pads the exponent)
    size_t e = s.find('e');
    if (e != std::string::npos && e + 2 < s.size() && s[e + 2] == '0' && e + 3 < s.size()) {
        s.erase(e + 2, 1);
    }
    return s;
}

/** Text form of a scalar, as JS string interpolation would render it. */
inline std::string number_to_string(const Value& v) {
    if (v.isInt()) return std::to_string(v.get<int64_t>());
    if (v.isUint()) return std::to_string(v.get<uint64_t>());
    if (v.isDouble()) return double_to_string(v.get<double>());
    return "0";
}

// ---------------------------------------------------------------------------
// JSON writer (JSON.stringify(value, null, indent) layout)
// ---------------------------------------------------------------------------

inline void json_escape(std::string& out, const std::string& s) {
    static const char* const hex = "0123456789abcdef";
    for (unsigned char c : s) {
        switch (c) {
            case '"': out += "\\\""; break;
            case '\\': out += "\\\\"; break;
            case '\b': out += "\\b"; break;
            case '\f': out += "\\f"; break;
            case '\n': out += "\\n"; break;
            case '\r': out += "\\r"; break;
            case '\t': out += "\\t"; break;
            default:
                if (c < 0x20) {
                    out += "\\u00";
                    out += hex[c >> 4];
                    out += hex[c & 0x0F];
                } else {
                    out += static_cast<char>(c);
                }
        }
    }
}

inline void write_json(std::string& out, const Value& v, int indent, int depth) {
    auto newline = [&](int d) {
        if (indent > 0) {
            out += '\n';
            out.append(static_cast<size_t>(indent) * static_cast<size_t>(d), ' ');
        }
    };

    if (v.isNull()) { out += "null"; return; }
    if (v.isBool()) { out += v.get<bool>() ? "true" : "false"; return; }
    if (v.isInt() || v.isUint()) { out += number_to_string(v); return; }
    if (v.isDouble()) {
        double d = v.get<double>();
        out += (std::isnan(d) || std::isinf(d)) ? "null" : double_to_string(d);
        return;
    }
    if (v.isString()) {
        out += '"';
        json_escape(out, v.get<std::string>());
        out += '"';
        return;
    }
    if (v.isBinary()) {
        // JSON has no binary type: emit the bytes as an integer array.
        const Binary& b = v.get<Binary>();
        out += '[';
        for (size_t i = 0; i < b.size(); ++i) {
            if (i) out += ',';
            out += std::to_string(static_cast<unsigned>(b[i]));
        }
        out += ']';
        return;
    }
    if (v.isArray()) {
        const Array& arr = v.get<Array>();
        if (arr.empty()) { out += "[]"; return; }
        out += '[';
        for (size_t i = 0; i < arr.size(); ++i) {
            if (i) out += ',';
            newline(depth + 1);
            write_json(out, arr[i], indent, depth + 1);
        }
        newline(depth);
        out += ']';
        return;
    }
    if (v.isObject()) {
        const Object& obj = v.get<Object>();
        if (obj.empty()) { out += "{}"; return; }
        out += '{';
        bool first = true;
        for (const auto& kv : obj) {
            if (!first) out += ',';
            first = false;
            newline(depth + 1);
            out += '"';
            json_escape(out, kv.first);
            out += '"';
            out += indent > 0 ? ": " : ":";
            write_json(out, kv.second, indent, depth + 1);
        }
        newline(depth);
        out += '}';
        return;
    }
    out += "null";
}

// ---------------------------------------------------------------------------
// XML text helpers
// ---------------------------------------------------------------------------

inline std::string trim(const std::string& s) {
    size_t b = s.find_first_not_of(" \t\r\n");
    if (b == std::string::npos) return std::string();
    size_t e = s.find_last_not_of(" \t\r\n");
    return s.substr(b, e - b + 1);
}

inline std::string to_lower(std::string s) {
    for (char& c : s) c = static_cast<char>(std::tolower(static_cast<unsigned char>(c)));
    return s;
}

inline bool iequals_at(const std::string& s, size_t pos, const std::string& needle) {
    if (pos + needle.size() > s.size()) return false;
    for (size_t i = 0; i < needle.size(); ++i) {
        if (std::tolower(static_cast<unsigned char>(s[pos + i])) !=
            std::tolower(static_cast<unsigned char>(needle[i]))) {
            return false;
        }
    }
    return true;
}

/** Case-insensitive (ASCII) substring search. */
inline size_t ifind(const std::string& s, const std::string& needle, size_t from = 0) {
    if (needle.empty()) return from <= s.size() ? from : std::string::npos;
    if (s.size() < needle.size()) return std::string::npos;
    const int first = std::tolower(static_cast<unsigned char>(needle[0]));
    for (size_t i = from; i + needle.size() <= s.size(); ++i) {
        if (std::tolower(static_cast<unsigned char>(s[i])) == first && iequals_at(s, i, needle)) {
            return i;
        }
    }
    return std::string::npos;
}

inline std::string escape_xml(const std::string& s) {
    std::string out;
    out.reserve(s.size() + s.size() / 8);
    for (char c : s) {
        switch (c) {
            case '&': out += "&amp;"; break;
            case '<': out += "&lt;"; break;
            case '>': out += "&gt;"; break;
            case '"': out += "&quot;"; break;
            case '\'': out += "&#39;"; break;
            default: out += c;
        }
    }
    return out;
}

/** Wraps text in a CDATA section, splitting any embedded "]]>" so the output stays well-formed. */
inline std::string cdata(const std::string& s) {
    std::string out = "<![CDATA[";
    size_t pos = 0;
    while (true) {
        size_t hit = s.find("]]>", pos);
        if (hit == std::string::npos) {
            out.append(s, pos, std::string::npos);
            break;
        }
        out.append(s, pos, hit - pos);
        out += "]]]]><![CDATA[>";
        pos = hit + 3;
    }
    out += "]]>";
    return out;
}

inline void append_utf8(std::string& out, unsigned long cp) {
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

/** Decodes the five XML entities plus numeric character references. Unknown entities are kept verbatim. */
inline std::string decode_entities(const std::string& s) {
    if (s.find('&') == std::string::npos) return s;
    std::string out;
    out.reserve(s.size());
    size_t i = 0;
    while (i < s.size()) {
        if (s[i] != '&') { out += s[i++]; continue; }
        size_t semi = s.find(';', i);
        if (semi == std::string::npos || semi - i > 10) { out += s[i++]; continue; }
        const std::string ent = s.substr(i + 1, semi - i - 1);
        if (ent == "amp") out += '&';
        else if (ent == "lt") out += '<';
        else if (ent == "gt") out += '>';
        else if (ent == "quot") out += '"';
        else if (ent == "apos") out += '\'';
        else if (ent.size() > 1 && ent[0] == '#') {
            char* end = nullptr;
            unsigned long cp = 0;
            if (ent[1] == 'x' || ent[1] == 'X') {
                if (ent.size() > 2) cp = std::strtoul(ent.c_str() + 2, &end, 16);
            } else {
                cp = std::strtoul(ent.c_str() + 1, &end, 10);
            }
            if (!end || *end != '\0' || cp > 0x10FFFF) { out += s[i++]; continue; }
            append_utf8(out, cp);
        } else {
            out += s[i++];
            continue;
        }
        i = semi + 1;
    }
    return out;
}

/** Element text: trimmed, CDATA sections unwrapped verbatim, everything else entity-decoded. */
inline std::string element_text(const std::string& inner) {
    const std::string t = trim(inner);
    std::string out;
    size_t pos = 0;
    while (pos < t.size()) {
        size_t start = t.find("<![CDATA[", pos);
        if (start == std::string::npos) {
            out += decode_entities(t.substr(pos));
            break;
        }
        out += decode_entities(t.substr(pos, start - pos));
        size_t end = t.find("]]>", start + 9);
        if (end == std::string::npos) {
            out += t.substr(start + 9);
            break;
        }
        out += t.substr(start + 9, end - start - 9);
        pos = end + 3;
    }
    return out;
}

// ---------------------------------------------------------------------------
// Minimal XML element scanner (linear, case-insensitive, no recursion)
// ---------------------------------------------------------------------------

struct Element {
    std::string open_tag;      // "<tag attr=...>" or "<tag .../>"
    std::string inner;         // content between open and close tag (empty when self-closing)
    size_t end = 0;            // index just past the element
    bool self_closing = false;
};

inline bool is_name_end(char c) {
    return c == '>' || c == '/' || c == ' ' || c == '\t' || c == '\n' || c == '\r';
}

/** Locates the first "<tag ...>" open tag at or after `from`. Returns [start, end) of the open tag. */
inline bool find_open_tag(const std::string& xml, const std::string& tag, size_t from,
                          size_t& start, size_t& end) {
    const std::string open = "<" + tag;
    size_t pos = from;
    while ((pos = ifind(xml, open, pos)) != std::string::npos) {
        size_t name_end = pos + open.size();
        if (name_end < xml.size() && !is_name_end(xml[name_end])) {  // "<titles" is not "<title"
            pos = name_end;
            continue;
        }
        size_t gt = xml.find('>', name_end);
        if (gt == std::string::npos) return false;
        start = pos;
        end = gt + 1;
        return true;
    }
    return false;
}

/** Locates the first complete element "<tag ...>...</tag>" (or "<tag .../>") at or after `from`. */
inline bool find_element(const std::string& xml, const std::string& tag, size_t from, Element& out) {
    size_t start = 0, open_end = 0;
    if (!find_open_tag(xml, tag, from, start, open_end)) return false;
    out.open_tag = xml.substr(start, open_end - start);
    out.self_closing = open_end >= 2 && xml[open_end - 2] == '/';
    if (out.self_closing) {
        out.inner.clear();
        out.end = open_end;
        return true;
    }
    const std::string close = "</" + tag;
    size_t cpos = open_end;
    while ((cpos = ifind(xml, close, cpos)) != std::string::npos) {
        size_t cend = cpos + close.size();
        if (cend < xml.size() && !is_name_end(xml[cend])) {  // "</titles>"
            cpos = cend;
            continue;
        }
        size_t cgt = xml.find('>', cend);
        if (cgt == std::string::npos) return false;
        out.inner = xml.substr(open_end, cpos - open_end);
        out.end = cgt + 1;
        return true;
    }
    return false;  // unterminated element: treated as absent, like the JS reference
}

/** Text of the first <tag>...</tag>, or "" when absent. */
inline std::string tag_text(const std::string& xml, const std::string& tag) {
    Element el;
    return find_element(xml, tag, 0, el) ? element_text(el.inner) : std::string();
}

/** Value of `attr` inside an open tag, entity-decoded, or "" when absent. */
inline std::string attr_of(const std::string& open_tag, const std::string& attr) {
    size_t pos = 0;
    while ((pos = ifind(open_tag, attr, pos)) != std::string::npos) {
        const bool boundary = pos > 0 && std::isspace(static_cast<unsigned char>(open_tag[pos - 1]));
        size_t p = pos + attr.size();
        while (p < open_tag.size() && std::isspace(static_cast<unsigned char>(open_tag[p]))) ++p;
        if (!boundary || p >= open_tag.size() || open_tag[p] != '=') { ++pos; continue; }
        ++p;
        while (p < open_tag.size() && std::isspace(static_cast<unsigned char>(open_tag[p]))) ++p;
        if (p >= open_tag.size() || (open_tag[p] != '"' && open_tag[p] != '\'')) { ++pos; continue; }
        const char quote = open_tag[p];
        size_t close = open_tag.find(quote, p + 1);
        if (close == std::string::npos) return std::string();
        return decode_entities(open_tag.substr(p + 1, close - p - 1));
    }
    return std::string();
}

/** Attribute of the first <tag ...> open tag (self-closing or not), or "". */
inline std::string tag_attr(const std::string& xml, const std::string& tag, const std::string& attr) {
    size_t start = 0, end = 0;
    if (!find_open_tag(xml, tag, 0, start, end)) return std::string();
    return attr_of(xml.substr(start, end - start), attr);
}

// ---------------------------------------------------------------------------
// Dates: RFC 2822 (RSS pubDate) / ISO 8601 <-> epoch milliseconds (UTC)
// ---------------------------------------------------------------------------

inline int64_t floor_div(int64_t a, int64_t b) {
    return a / b - ((a % b != 0) && ((a < 0) != (b < 0)) ? 1 : 0);
}

// Howard Hinnant's proleptic-Gregorian day arithmetic.
inline int64_t days_from_civil(int64_t y, unsigned m, unsigned d) {
    y -= m <= 2;
    const int64_t era = (y >= 0 ? y : y - 399) / 400;
    const unsigned yoe = static_cast<unsigned>(y - era * 400);
    const unsigned doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
    const unsigned doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return era * 146097 + static_cast<int64_t>(doe) - 719468;
}

inline void civil_from_days(int64_t z, int64_t& y, unsigned& m, unsigned& d) {
    z += 719468;
    const int64_t era = (z >= 0 ? z : z - 146096) / 146097;
    const unsigned doe = static_cast<unsigned>(z - era * 146097);
    const unsigned yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    y = static_cast<int64_t>(yoe) + era * 400;
    const unsigned doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    const unsigned mp = (5 * doy + 2) / 153;
    d = doy - (153 * mp + 2) / 5 + 1;
    m = mp < 10 ? mp + 3 : mp - 9;
    y += m <= 2;
}

inline unsigned weekday_from_days(int64_t z) {  // 0 = Sunday
    return static_cast<unsigned>(z >= -4 ? (z + 4) % 7 : (z + 5) % 7 + 6);
}

inline const char* weekday_name(unsigned i) {
    static const char* const names[7] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
    return names[i % 7];
}

inline const char* month_name(unsigned m) {  // 1..12
    static const char* const names[12] = {"Jan", "Feb", "Mar", "Apr", "May", "Jun",
                                          "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"};
    return names[(m - 1) % 12];
}

inline unsigned month_from_name(const std::string& s) {  // 0 when unknown
    if (s.size() < 3) return 0;
    const std::string key = to_lower(s.substr(0, 3));
    for (unsigned m = 1; m <= 12; ++m) {
        if (key == to_lower(month_name(m))) return m;
    }
    return 0;
}

/** JavaScript parseInt(): optional sign + leading decimal digits; nullopt when there are none. */
inline std::optional<int64_t> parse_int(const std::string& raw) {
    const std::string s = trim(raw);
    size_t i = 0;
    bool neg = false;
    if (i < s.size() && (s[i] == '+' || s[i] == '-')) { neg = s[i] == '-'; ++i; }
    if (i >= s.size() || !std::isdigit(static_cast<unsigned char>(s[i]))) return std::nullopt;
    int64_t v = 0;
    for (; i < s.size() && std::isdigit(static_cast<unsigned char>(s[i])); ++i) {
        if (v > (INT64_MAX - 9) / 10) return std::nullopt;
        v = v * 10 + (s[i] - '0');
    }
    return neg ? -v : v;
}

inline bool all_digits(const std::string& s) {
    if (s.empty()) return false;
    for (char c : s) if (!std::isdigit(static_cast<unsigned char>(c))) return false;
    return true;
}

inline std::vector<std::string> split(const std::string& s, char sep) {
    std::vector<std::string> out;
    size_t start = 0;
    while (true) {
        size_t hit = s.find(sep, start);
        if (hit == std::string::npos) { out.push_back(s.substr(start)); break; }
        out.push_back(s.substr(start, hit - start));
        start = hit + 1;
    }
    return out;
}

inline int64_t civil_to_epoch_ms(int64_t y, unsigned mo, unsigned d, int64_t h, int64_t mi,
                                 int64_t s, int64_t ms, int64_t tz_offset_minutes) {
    const int64_t seconds = days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + s -
                            tz_offset_minutes * 60;
    return seconds * 1000 + ms;
}

/** Timezone token of an RFC 2822 date -> offset in minutes ("+0100", "GMT", "EST", ...). */
inline int64_t tz_offset_minutes(const std::string& tok) {
    if (tok.size() == 5 && (tok[0] == '+' || tok[0] == '-') && all_digits(tok.substr(1))) {
        const int64_t hh = (tok[1] - '0') * 10 + (tok[2] - '0');
        const int64_t mm = (tok[3] - '0') * 10 + (tok[4] - '0');
        return (tok[0] == '-' ? -1 : 1) * (hh * 60 + mm);
    }
    static const struct { const char* name; int offset; } zones[] = {
        {"GMT", 0}, {"UT", 0}, {"UTC", 0}, {"Z", 0},
        {"EST", -5}, {"EDT", -4}, {"CST", -6}, {"CDT", -5},
        {"MST", -7}, {"MDT", -6}, {"PST", -8}, {"PDT", -7},
    };
    const std::string upper = [&] { std::string u = tok; for (char& c : u) c = static_cast<char>(std::toupper(static_cast<unsigned char>(c))); return u; }();
    for (const auto& z : zones) {
        if (upper == z.name) return static_cast<int64_t>(z.offset) * 60;
    }
    return 0;
}

/** "Mon, 15 Jan 2024 10:00:00 +0000" (RFC 2822 / RSS pubDate). */
inline bool parse_rfc2822(const std::string& input, int64_t& epoch_ms) {
    std::vector<std::string> tok;
    for (std::string part : split(input, ' ')) {
        while (!part.empty() && (part.back() == ',' || part.back() == '\t' || part.back() == '\r' || part.back() == '\n')) part.pop_back();
        if (!part.empty()) tok.push_back(part);
    }
    size_t i = 0;
    if (!tok.empty() && month_from_name(tok[0]) == 0 && !std::isdigit(static_cast<unsigned char>(tok[0][0]))) ++i;  // weekday
    if (tok.size() < i + 4) return false;

    unsigned month = 0;
    std::optional<int64_t> day;
    if (month_from_name(tok[i]) != 0 && all_digits(tok[i + 1])) {  // "Jan 15 2024"
        month = month_from_name(tok[i]);
        day = parse_int(tok[i + 1]);
    } else {                                                        // "15 Jan 2024"
        day = parse_int(tok[i]);
        month = month_from_name(tok[i + 1]);
    }
    if (month == 0 || !day || *day < 1 || *day > 31) return false;

    if (!all_digits(tok[i + 2])) return false;
    int64_t year = *parse_int(tok[i + 2]);
    if (tok[i + 2].size() <= 2) year += year < 50 ? 2000 : 1900;

    const std::vector<std::string> hms = split(tok[i + 3], ':');
    if (hms.size() < 2 || hms.size() > 3) return false;
    for (const auto& p : hms) if (!all_digits(p)) return false;
    const int64_t h = *parse_int(hms[0]);
    const int64_t mi = *parse_int(hms[1]);
    const int64_t s = hms.size() == 3 ? *parse_int(hms[2]) : 0;
    if (h > 23 || mi > 59 || s > 60) return false;

    const int64_t tz = tok.size() > i + 4 ? tz_offset_minutes(tok[i + 4]) : 0;
    epoch_ms = civil_to_epoch_ms(year, month, static_cast<unsigned>(*day), h, mi, s, 0, tz);
    return true;
}

/** "2024-01-15T10:00:00Z", "2024-01-15T10:00:00.250+01:00", "2024-01-15". Missing zone = UTC. */
inline bool parse_iso8601(const std::string& s, int64_t& epoch_ms) {
    auto digits = [&](size_t pos, size_t n, int64_t& out) {
        if (pos + n > s.size()) return false;
        out = 0;
        for (size_t k = 0; k < n; ++k) {
            if (!std::isdigit(static_cast<unsigned char>(s[pos + k]))) return false;
            out = out * 10 + (s[pos + k] - '0');
        }
        return true;
    };
    int64_t y = 0, mo = 0, d = 0, h = 0, mi = 0, sec = 0, ms = 0, tz = 0;
    if (!digits(0, 4, y) || s.size() < 10 || s[4] != '-' || !digits(5, 2, mo) || s[7] != '-' || !digits(8, 2, d)) return false;
    size_t pos = 10;
    if (pos < s.size() && (s[pos] == 'T' || s[pos] == 't' || s[pos] == ' ')) {
        ++pos;
        if (!digits(pos, 2, h) || pos + 2 >= s.size() || s[pos + 2] != ':' || !digits(pos + 3, 2, mi)) return false;
        pos += 5;
        if (pos < s.size() && s[pos] == ':') {
            if (!digits(pos + 1, 2, sec)) return false;
            pos += 3;
            if (pos < s.size() && s[pos] == '.') {
                ++pos;
                size_t nd = 0;
                int64_t frac = 0;
                while (pos < s.size() && std::isdigit(static_cast<unsigned char>(s[pos]))) {
                    if (nd < 3) frac = frac * 10 + (s[pos] - '0');
                    ++nd; ++pos;
                }
                if (nd == 0) return false;
                while (nd < 3) { frac *= 10; ++nd; }
                ms = frac;
            }
        }
    }
    if (pos < s.size()) {
        if (s[pos] == 'Z' || s[pos] == 'z') {
            ++pos;
        } else if (s[pos] == '+' || s[pos] == '-') {
            const int sign = s[pos] == '-' ? -1 : 1;
            int64_t th = 0, tm = 0;
            if (!digits(pos + 1, 2, th)) return false;
            pos += 3;
            if (pos < s.size() && s[pos] == ':') ++pos;
            if (digits(pos, 2, tm)) pos += 2;
            tz = sign * (th * 60 + tm);
        }
    }
    if (pos != s.size()) return false;
    if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || sec > 60) return false;
    epoch_ms = civil_to_epoch_ms(y, static_cast<unsigned>(mo), static_cast<unsigned>(d), h, mi, sec, ms, tz);
    return true;
}

/** Accepts ISO 8601 or RFC 2822; false when unparsable. */
inline bool parse_date(const std::string& raw, int64_t& epoch_ms) {
    const std::string s = trim(raw);
    if (s.empty()) return false;
    if (s.size() >= 10 && s[4] == '-' && std::isdigit(static_cast<unsigned char>(s[0]))) {
        return parse_iso8601(s, epoch_ms);
    }
    return parse_rfc2822(s, epoch_ms);
}

struct CivilTime {
    int64_t year = 0;
    unsigned month = 1, day = 1, hour = 0, minute = 0, second = 0, millis = 0, weekday = 0;
};

inline CivilTime civil_time(int64_t epoch_ms) {
    CivilTime t;
    const int64_t secs = floor_div(epoch_ms, 1000);
    t.millis = static_cast<unsigned>(epoch_ms - secs * 1000);
    const int64_t days = floor_div(secs, 86400);
    const int64_t sod = secs - days * 86400;
    civil_from_days(days, t.year, t.month, t.day);
    t.hour = static_cast<unsigned>(sod / 3600);
    t.minute = static_cast<unsigned>((sod % 3600) / 60);
    t.second = static_cast<unsigned>(sod % 60);
    t.weekday = weekday_from_days(days);
    return t;
}

/** "2024-01-15T10:00:00.000Z" (Date#toISOString). */
inline std::string format_iso8601(int64_t epoch_ms) {
    const CivilTime t = civil_time(epoch_ms);
    char buf[40];
    std::snprintf(buf, sizeof(buf), "%04lld-%02u-%02uT%02u:%02u:%02u.%03uZ",
                  static_cast<long long>(t.year), t.month, t.day, t.hour, t.minute, t.second, t.millis);
    return buf;
}

/** "Mon, 15 Jan 2024 10:00:00 GMT" (Date#toUTCString). */
inline std::string format_rfc1123(int64_t epoch_ms) {
    const CivilTime t = civil_time(epoch_ms);
    char buf[48];
    std::snprintf(buf, sizeof(buf), "%s, %02u %s %04lld %02u:%02u:%02u GMT",
                  weekday_name(t.weekday), t.day, month_name(t.month),
                  static_cast<long long>(t.year), t.hour, t.minute, t.second);
    return buf;
}

inline int64_t now_ms() {
    using namespace std::chrono;
    return static_cast<int64_t>(duration_cast<milliseconds>(system_clock::now().time_since_epoch()).count());
}

// ---------------------------------------------------------------------------
// Durations, identifiers
// ---------------------------------------------------------------------------

/** "1:30:00" -> 5400, "45:30" -> 2730, "300" -> 300; anything else -> 0 (JS reference rules). */
inline int64_t parse_duration(const std::string& raw) {
    const std::string s = trim(raw);
    if (s.empty()) return 0;
    if (s.find(':') == std::string::npos) return parse_int(s).value_or(0);
    std::vector<int64_t> parts;
    for (const auto& p : split(s, ':')) parts.push_back(parse_int(p).value_or(0));
    if (parts.size() == 3) return parts[0] * 3600 + parts[1] * 60 + parts[2];
    if (parts.size() == 2) return parts[0] * 60 + parts[1];
    return 0;
}

/** 5400 -> "1:30:00", 2730 -> "45:30". */
inline std::string format_duration(int64_t seconds) {
    const int64_t h = seconds / 3600;
    const int64_t m = (seconds % 3600) / 60;
    const int64_t s = seconds % 60;
    char buf[48];
    if (h > 0) {
        std::snprintf(buf, sizeof(buf), "%lld:%02lld:%02lld", static_cast<long long>(h),
                      static_cast<long long>(m), static_cast<long long>(s));
    } else {
        std::snprintf(buf, sizeof(buf), "%lld:%02lld", static_cast<long long>(m), static_cast<long long>(s));
    }
    return buf;
}

inline std::string base36(uint64_t v) {
    static const char* const digits = "0123456789abcdefghijklmnopqrstuvwxyz";
    if (v == 0) return "0";
    std::string s;
    while (v) { s += digits[v % 36]; v /= 36; }
    std::reverse(s.begin(), s.end());
    return s;
}

/** "bc-<time36>-<9 random base36 chars>", the same shape as the JS reference generateId(). */
inline std::string generate_id() {
    static const char* const digits = "0123456789abcdefghijklmnopqrstuvwxyz";
    thread_local std::mt19937_64 rng{std::random_device{}()};
    std::uniform_int_distribution<int> dist(0, 35);
    std::string id = "bc-" + base36(static_cast<uint64_t>(now_ms())) + "-";
    for (int i = 0; i < 9; ++i) id += digits[dist(rng)];
    return id;
}

// ---------------------------------------------------------------------------
// Document navigation
// ---------------------------------------------------------------------------

inline const Object* boomcast_of(const Value& doc) {
    return doc.isObject() ? object_at(doc.get<Object>(), "boomcast") : nullptr;
}

inline const Object* feed_of(const Value& doc) {
    const Object* bc = boomcast_of(doc);
    return bc ? object_at(*bc, "feed") : nullptr;
}

inline Object* mutable_feed_of(Value& doc) {
    if (!doc.isObject()) return nullptr;
    Object* bc = mutable_object_at(doc.get<Object>(), "boomcast");
    return bc ? mutable_object_at(*bc, "feed") : nullptr;
}

/** Text rendering of a scalar for XML attributes/elements (strings are escaped). */
inline std::string value_text(const Value& v) {
    if (v.isString()) return escape_xml(v.get<std::string>());
    if (is_number(v)) return number_to_string(v);
    if (v.isBool()) return v.get<bool>() ? "true" : "false";
    if (v.isNull()) return "null";
    return std::string();
}

inline std::string value_text_at(const Object& obj, const std::string& key) {
    const Value* v = field(obj, key);
    return v ? value_text(*v) : std::string();
}

inline bool is_true_word(const std::string& s) {
    const std::string l = to_lower(trim(s));
    return l == "true" || l == "yes";
}

} // namespace detail

// ===========================================================================
// Public API
// ===========================================================================

/**
 * JSON rendering of any BOOM Value. `indent` of 0 gives compact output; 2
 * gives the same layout as JSON.stringify(value, null, 2). Object keys are
 * emitted in DOCUMENT order, matching JSON.stringify - so the output is a
 * faithful round-trip, NOT a canonical form. (It sorted until 2026-09-02, when
 * boom::Object stopped being a std::map; if you need a canonical form for
 * structural comparison, sort the keys yourself.)
 */
inline std::string to_json(const Value& value, int indent = 0) {
    std::string out;
    detail::write_json(out, value, indent, 0);
    return out;
}

/**
 * Creates a BOOMCast document. `options` may carry any BOOMCastFeed field
 * (see src/boomcast.ts); defaults match the JS reference: id (generated),
 * description "", language "en", image {url: ""}, categories [], explicit
 * false, episodes [], updated_at (now). Optional fields are copied only when
 * truthy, except complete/block/locked which are copied whenever present.
 */
inline Value create(const std::string& title, const std::string& author, const Object& options = Object()) {
    using namespace detail;
    Object feed;

    feed["id"] = has_text(options, "id") ? string_at(options, "id") : generate_id();
    feed["title"] = title;
    feed["description"] = string_at(options, "description");
    feed["author"] = author;
    feed["language"] = has_text(options, "language") ? string_at(options, "language") : std::string("en");

    if (const Object* image = object_at(options, "image")) {
        feed["image"] = *image;
    } else {
        feed["image"] = Object{{"url", Value(std::string())}};
    }
    if (const Array* categories = array_at(options, "categories")) {
        feed["categories"] = *categories;
    } else {
        feed["categories"] = Array();
    }
    feed["explicit"] = truthy_at(options, "explicit");
    if (const Array* episodes = array_at(options, "episodes")) {
        feed["episodes"] = *episodes;
    } else {
        feed["episodes"] = Array();
    }

    static const char* const truthy_fields[] = {
        "link", "feed_url", "copyright", "owner", "type", "funding", "license", "guid",
        "social", "platforms", "monetization", "value4value", "tiers", "promos", "persons",
        "trailer", "network", "publisher", "extensions"
    };
    for (const char* key : truthy_fields) {
        const Value* v = field(options, key);
        if (v && truthy(*v)) feed[key] = *v;
    }
    static const char* const defined_fields[] = {"complete", "block", "locked"};
    for (const char* key : defined_fields) {
        if (const Value* v = field(options, key)) feed[key] = *v;
    }

    feed["updated_at"] = has_text(options, "updated_at") ? string_at(options, "updated_at")
                                                          : format_iso8601(now_ms());

    Object boomcast;
    boomcast["version"] = std::string(VERSION);
    boomcast["feed"] = std::move(feed);
    return Object{{"boomcast", Value(std::move(boomcast))}};
}

/** Encodes a BOOMCast document to BOOM binary (flag 0x00). */
inline std::vector<uint8_t> encode_boomcast(const Value& doc) {
    if (!detail::boomcast_of(doc)) {
        throw std::runtime_error("Invalid BOOMCast document: missing boomcast wrapper");
    }
    return encode(doc);
}

/** Decodes BOOM binary produced by any BOOMCast encoder. */
inline Value decode_boomcast(const std::vector<uint8_t>& data) {
    Value doc = decode(data);
    if (!detail::boomcast_of(doc)) {
        throw std::runtime_error("Invalid BOOMCast format: missing boomcast wrapper");
    }
    return doc;
}

inline Value decode_boomcast(const uint8_t* data, size_t size) {
    return decode_boomcast(std::vector<uint8_t>(data, data + size));
}

/**
 * Parses an RSS 2.0 podcast feed (iTunes + Podcast 2.0 namespaces) into a
 * BOOMCast document. Episode ids are "ep-1", "ep-2", ... in feed order;
 * pubDate becomes an ISO 8601 UTC published_at.
 */
inline Value from_rss(const std::string& xml) {
    using namespace detail;

    Element channel_el;
    if (!find_element(xml, "channel", 0, channel_el)) {
        throw std::runtime_error("Invalid RSS: no channel found");
    }
    const std::string& channel = channel_el.inner;

    // Channel-level lookups only consider the part before the first <item>, so
    // an episode's <itunes:image> can never masquerade as the feed artwork.
    size_t first_item = 0, first_item_end = 0;
    const std::string head = find_open_tag(channel, "item", 0, first_item, first_item_end)
                                 ? channel.substr(0, first_item)
                                 : channel;

    const std::string title = tag_text(head, "title");
    std::string author = tag_text(head, "itunes:author");
    if (author.empty()) author = tag_text(head, "author");

    Object options;
    options["description"] = tag_text(head, "description");
    options["language"] = tag_text(head, "language");
    options["link"] = tag_text(head, "link");
    options["copyright"] = tag_text(head, "copyright");
    options["explicit"] = is_true_word(tag_text(head, "itunes:explicit"));

    std::string image_url = tag_attr(head, "itunes:image", "href");
    if (image_url.empty()) {
        Element image_el;
        if (find_element(head, "image", 0, image_el)) image_url = tag_text(image_el.inner, "url");
    }
    options["image"] = Object{{"url", Value(image_url)}};

    Array categories;
    {
        size_t pos = 0;
        Element cat_el;
        while (find_element(head, "itunes:category", pos, cat_el)) {
            Object cat;
            cat["primary"] = attr_of(cat_el.open_tag, "text");
            if (!cat_el.self_closing) {
                const std::string sub = tag_attr(cat_el.inner, "itunes:category", "text");
                if (!sub.empty()) cat["sub"] = sub;
            }
            categories.push_back(std::move(cat));
            pos = cat_el.end;
        }
    }
    options["categories"] = std::move(categories);

    Element owner_el;
    if (find_element(head, "itunes:owner", 0, owner_el)) {
        options["owner"] = Object{
            {"name", Value(tag_text(owner_el.inner, "itunes:name"))},
            {"email", Value(tag_text(owner_el.inner, "itunes:email"))}
        };
    }

    const std::string feed_type = to_lower(tag_text(head, "itunes:type"));
    if (feed_type == "episodic" || feed_type == "serial") options["type"] = feed_type;

    Element funding_el;
    if (find_element(head, "podcast:funding", 0, funding_el)) {
        options["funding"] = Object{
            {"url", Value(attr_of(funding_el.open_tag, "url"))},
            {"text", Value(element_text(funding_el.inner))}
        };
    }

    {
        size_t pos = 0, start = 0, end = 0;
        while (find_open_tag(head, "atom:link", pos, start, end)) {
            const std::string open = head.substr(start, end - start);
            if (to_lower(attr_of(open, "rel")) == "self") {
                const std::string href = attr_of(open, "href");
                if (!href.empty()) options["feed_url"] = href;
                break;
            }
            pos = end;
        }
    }

    Array episodes;
    {
        size_t pos = 0;
        Element item_el;
        while (find_element(channel, "item", pos, item_el)) {
            const std::string& item = item_el.inner;
            pos = item_el.end;

            Object ep;
            ep["id"] = "ep-" + std::to_string(episodes.size() + 1);
            std::string guid = tag_text(item, "guid");
            ep["guid"] = guid.empty() ? generate_id() : guid;
            ep["title"] = tag_text(item, "title");
            ep["description"] = tag_text(item, "description");

            int64_t published_ms = 0;
            ep["published_at"] = parse_date(tag_text(item, "pubDate"), published_ms)
                                     ? format_iso8601(published_ms)
                                     : format_iso8601(now_ms());
            ep["duration"] = parse_duration(tag_text(item, "itunes:duration"));
            ep["explicit"] = is_true_word(tag_text(item, "itunes:explicit"));

            const std::string ep_type = tag_text(item, "itunes:episodeType");
            ep["episode_type"] = (ep_type == "trailer" || ep_type == "bonus") ? ep_type : std::string("full");

            Array enclosures;
            size_t enc_start = 0, enc_end = 0;
            if (find_open_tag(item, "enclosure", 0, enc_start, enc_end)) {
                const std::string open = item.substr(enc_start, enc_end - enc_start);
                Object enc;
                const std::string type = attr_of(open, "type");
                enc["type"] = type.empty() ? std::string("audio/mpeg") : type;
                enc["url"] = attr_of(open, "url");
                enc["default"] = true;
                if (auto length = parse_int(attr_of(open, "length"))) enc["length"] = *length;
                enclosures.push_back(std::move(enc));
            }
            ep["enclosures"] = std::move(enclosures);

            const std::string content = tag_text(item, "content:encoded");
            if (!content.empty()) ep["content_html"] = content;
            if (auto season = parse_int(tag_text(item, "itunes:season"))) ep["season"] = *season;
            if (auto number = parse_int(tag_text(item, "itunes:episode"))) ep["episode"] = *number;
            const std::string ep_image = tag_attr(item, "itunes:image", "href");
            if (!ep_image.empty()) ep["image"] = Object{{"url", Value(ep_image)}};

            episodes.push_back(std::move(ep));
        }
    }
    options["episodes"] = std::move(episodes);

    return create(title, author, options);
}

/**
 * Renders a BOOMCast document as RSS 2.0 with iTunes, content, atom and
 * Podcast 2.0 namespaces. Output is byte-identical to the JS reference toRSS()
 * for the same document. BOOMCast-only features (chapters, transcripts,
 * tiers, clips, live, ...) have no RSS equivalent and are summarised or
 * omitted.
 */
inline std::string to_rss(const Value& doc) {
    using namespace detail;

    const Object* feed_ptr = feed_of(doc);
    if (!feed_ptr) throw std::runtime_error("Invalid BOOMCast document: missing boomcast.feed");
    const Object& feed = *feed_ptr;

    const std::string title = string_at(feed, "title");
    const std::string link = string_at(feed, "link");

    std::string rss;
    rss.reserve(4096);
    rss += "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n"
           "<rss version=\"2.0\"\n"
           "  xmlns:itunes=\"http://www.itunes.com/dtds/podcast-1.0.dtd\"\n"
           "  xmlns:content=\"http://purl.org/rss/1.0/modules/content/\"\n"
           "  xmlns:atom=\"http://www.w3.org/2005/Atom\"\n"
           "  xmlns:podcast=\"https://podcastindex.org/namespace/1.0\">\n"
           "<channel>\n";
    rss += "  <title>" + cdata(title) + "</title>\n";
    rss += "  <description>" + cdata(string_at(feed, "description")) + "</description>\n";
    rss += "  <language>" + escape_xml(string_at(feed, "language")) + "</language>\n";
    rss += "  <itunes:author>" + escape_xml(string_at(feed, "author")) + "</itunes:author>\n";
    rss += std::string("  <itunes:explicit>") + (truthy_at(feed, "explicit") ? "true" : "false") + "</itunes:explicit>";

    if (!link.empty()) rss += "\n  <link>" + escape_xml(link) + "</link>";
    if (has_text(feed, "feed_url")) {
        rss += "\n  <atom:link href=\"" + escape_xml(string_at(feed, "feed_url")) +
               "\" rel=\"self\" type=\"application/rss+xml\"/>";
    }
    if (has_text(feed, "copyright")) {
        rss += "\n  <copyright>" + escape_xml(string_at(feed, "copyright")) + "</copyright>";
    }

    if (const Object* image = object_at(feed, "image")) {
        if (has_text(*image, "url")) {
            const std::string url = escape_xml(string_at(*image, "url"));
            rss += "\n  <itunes:image href=\"" + url + "\"/>";
            rss += "\n  <image>\n    <url>" + url + "</url>\n    <title>" + cdata(title) +
                   "</title>\n    <link>" + escape_xml(link) + "</link>\n  </image>";
        }
    }

    if (const Object* owner = object_at(feed, "owner")) {
        rss += "\n  <itunes:owner>\n    <itunes:name>" + escape_xml(string_at(*owner, "name")) +
               "</itunes:name>\n    <itunes:email>" + escape_xml(string_at(*owner, "email")) +
               "</itunes:email>\n  </itunes:owner>";
    }

    if (const Array* categories = array_at(feed, "categories")) {
        for (const Value& cat_value : *categories) {
            if (!cat_value.isObject()) continue;
            const Object& cat = cat_value.get<Object>();
            const std::string primary = escape_xml(string_at(cat, "primary"));
            if (has_text(cat, "sub")) {
                rss += "\n  <itunes:category text=\"" + primary + "\">\n    <itunes:category text=\"" +
                       escape_xml(string_at(cat, "sub")) + "\"/>\n  </itunes:category>";
            } else {
                rss += "\n  <itunes:category text=\"" + primary + "\"/>";
            }
        }
    }

    if (has_text(feed, "type")) rss += "\n  <itunes:type>" + escape_xml(string_at(feed, "type")) + "</itunes:type>";
    if (truthy_at(feed, "complete")) rss += "\n  <itunes:complete>Yes</itunes:complete>";
    if (truthy_at(feed, "block")) rss += "\n  <itunes:block>Yes</itunes:block>";

    if (const Object* funding = object_at(feed, "funding")) {
        rss += "\n  <podcast:funding url=\"" + escape_xml(string_at(*funding, "url")) + "\">" +
               escape_xml(string_at(*funding, "text")) + "</podcast:funding>";
    }

    if (const Object* v4v = object_at(feed, "value4value")) {
        rss += "\n  <podcast:value type=\"" + value_text_at(*v4v, "type") + "\" method=\"" +
               value_text_at(*v4v, "method") + "\"";
        if (truthy_at(*v4v, "suggested_amount")) {
            rss += " suggested=\"" + value_text_at(*v4v, "suggested_amount") + "\"";
        }
        rss += ">";
        if (const Array* recipients = array_at(*v4v, "recipients")) {
            for (const Value& r_value : *recipients) {
                if (!r_value.isObject()) continue;
                const Object& r = r_value.get<Object>();
                rss += "\n    <podcast:valueRecipient name=\"" + value_text_at(r, "name") + "\" type=\"" +
                       value_text_at(r, "type") + "\" address=\"" + value_text_at(r, "address") +
                       "\" split=\"" + value_text_at(r, "split") + "\"" +
                       (truthy_at(r, "fee") ? " fee=\"true\"" : "") + "/>";
            }
        }
        rss += "\n  </podcast:value>";
    }

    if (const Array* episodes = array_at(feed, "episodes")) {
        for (const Value& ep_value : *episodes) {
            if (!ep_value.isObject()) continue;
            const Object& ep = ep_value.get<Object>();

            const std::string published_at = string_at(ep, "published_at");
            int64_t published_ms = 0;
            const std::string pub_date = parse_date(published_at, published_ms)
                                             ? format_rfc1123(published_ms)
                                             : escape_xml(published_at);

            rss += "\n  <item>\n    <title>" + cdata(string_at(ep, "title")) + "</title>";
            rss += "\n    <guid isPermaLink=\"false\">" + escape_xml(string_at(ep, "guid")) + "</guid>";
            rss += "\n    <pubDate>" + pub_date + "</pubDate>";

            if (has_text(ep, "description")) {
                rss += "\n    <description>" + cdata(string_at(ep, "description")) + "</description>";
            }
            if (has_text(ep, "content_html")) {
                rss += "\n    <content:encoded>" + cdata(string_at(ep, "content_html")) + "</content:encoded>";
            }

            rss += "\n    <itunes:duration>" + format_duration(int_at(ep, "duration")) + "</itunes:duration>";
            rss += std::string("\n    <itunes:explicit>") + (truthy_at(ep, "explicit") ? "true" : "false") + "</itunes:explicit>";

            if (has_text(ep, "episode_type")) {
                rss += "\n    <itunes:episodeType>" + escape_xml(string_at(ep, "episode_type")) + "</itunes:episodeType>";
            }
            if (truthy_at(ep, "season")) rss += "\n    <itunes:season>" + value_text_at(ep, "season") + "</itunes:season>";
            if (truthy_at(ep, "episode")) rss += "\n    <itunes:episode>" + value_text_at(ep, "episode") + "</itunes:episode>";

            if (const Object* image = object_at(ep, "image")) {
                if (has_text(*image, "url")) {
                    rss += "\n    <itunes:image href=\"" + escape_xml(string_at(*image, "url")) + "\"/>";
                }
            }

            if (const Array* enclosures = array_at(ep, "enclosures")) {
                const Object* chosen = nullptr;
                for (const Value& e : *enclosures) {
                    if (!e.isObject()) continue;
                    if (!chosen) chosen = &e.get<Object>();
                    if (truthy_at(e.get<Object>(), "default")) { chosen = &e.get<Object>(); break; }
                }
                if (chosen) {
                    rss += "\n    <enclosure url=\"" + escape_xml(string_at(*chosen, "url")) + "\" type=\"" +
                           escape_xml(string_at(*chosen, "type")) + "\" length=\"" +
                           (truthy_at(*chosen, "length") ? value_text_at(*chosen, "length") : std::string("0")) + "\"/>";
                }
            }

            if (const Array* chapters = array_at(ep, "chapters")) {
                if (!chapters->empty()) rss += "\n    <podcast:chapters url=\"\" type=\"application/json+chapters\"/>";
            }
            if (truthy_at(ep, "transcript")) {
                const Object* transcript = object_at(ep, "transcript");
                const std::string language = transcript ? string_at(*transcript, "language") : std::string();
                rss += "\n    <podcast:transcript url=\"\" type=\"application/json\" language=\"" +
                       escape_xml(language) + "\"/>";
            }
            if (const Object* soundbite = object_at(ep, "soundbite")) {
                rss += "\n    <podcast:soundbite startTime=\"" + value_text_at(*soundbite, "start") +
                       "\" duration=\"" + value_text_at(*soundbite, "duration") + "\"";
                if (has_text(*soundbite, "title")) {
                    rss += " title=\"" + escape_xml(string_at(*soundbite, "title")) + "\"";
                }
                rss += "/>";
            }

            rss += "\n  </item>";
        }
    }

    rss += "\n</channel>\n</rss>";
    return rss;
}

/**
 * Validates a BOOMCast document. Messages match the JS reference so tooling
 * can compare validator output across languages.
 */
inline ValidationResult validate(const Value& doc) {
    using namespace detail;
    ValidationResult result;

    const Object* bc = boomcast_of(doc);
    if (!bc) {
        result.errors.push_back("Missing boomcast wrapper");
        result.valid = false;
        return result;
    }
    if (!has_text(*bc, "version")) result.errors.push_back("Missing version");

    const Object* feed = object_at(*bc, "feed");
    if (!feed) {
        result.errors.push_back("Missing feed");
        result.valid = false;
        return result;
    }

    if (!has_text(*feed, "title")) result.errors.push_back("Missing feed.title");
    if (!has_text(*feed, "author")) result.errors.push_back("Missing feed.author");
    if (!has_text(*feed, "language")) result.errors.push_back("Missing feed.language");

    const Object* image = object_at(*feed, "image");
    if (!image || !has_text(*image, "url")) {
        result.warnings.push_back("Missing feed.image - recommended for podcast directories");
    }
    if (!has_text(*feed, "description")) {
        result.warnings.push_back("Missing feed.description - recommended for discoverability");
    }
    const Array* categories = array_at(*feed, "categories");
    if (!categories || categories->empty()) {
        result.warnings.push_back("No categories - recommended for podcast directories");
    }

    const Array* tiers = array_at(*feed, "tiers");
    if (const Array* episodes = array_at(*feed, "episodes")) {
        for (size_t i = 0; i < episodes->size(); ++i) {
            const std::string prefix = "Episode " + std::to_string(i) + ": ";
            if (!(*episodes)[i].isObject()) {
                result.errors.push_back(prefix + "not an object");
                continue;
            }
            const Object& ep = (*episodes)[i].get<Object>();
            if (!has_text(ep, "id")) result.errors.push_back(prefix + "missing id");
            if (!has_text(ep, "guid")) result.errors.push_back(prefix + "missing guid");
            if (!has_text(ep, "title")) result.errors.push_back(prefix + "missing title");
            if (!has_text(ep, "published_at")) result.errors.push_back(prefix + "missing published_at");
            const Value* duration = field(ep, "duration");
            if (!duration || !is_number(*duration)) result.errors.push_back(prefix + "missing or invalid duration");
            const Array* enclosures = array_at(ep, "enclosures");
            if (!enclosures || enclosures->empty()) result.errors.push_back(prefix + "no enclosures");

            if (has_text(ep, "tier") && tiers) {
                const std::string tier = string_at(ep, "tier");
                const bool known = std::any_of(tiers->begin(), tiers->end(), [&](const Value& t) {
                    return t.isObject() && string_at(t.get<Object>(), "id") == tier;
                });
                if (!known) result.warnings.push_back(prefix + "references unknown tier \"" + tier + "\"");
            }
        }
    }

    if (const Value* extensions = field(*feed, "extensions")) {
        if (extensions->isObject()) {
            for (const auto& kv : extensions->get<Object>()) {
                if (!kv.second.isObject()) {
                    result.warnings.push_back("Extension \"" + kv.first + "\": should be an object");
                }
            }
        } else {
            result.warnings.push_back("feed.extensions should be an object keyed by namespace");
        }
    }

    result.valid = result.errors.empty();
    return result;
}

/** Summarises a BOOMCast document (mirrors `info()` in the JS reference). */
inline BoomCastInfo get_info(const Value& doc) {
    using namespace detail;
    BoomCastInfo info;
    info.version = VERSION;

    const Object* bc = boomcast_of(doc);
    if (!bc) return info;
    if (has_text(*bc, "version")) info.version = string_at(*bc, "version");

    const Object* feed = object_at(*bc, "feed");
    if (!feed) return info;

    info.title = string_at(*feed, "title");
    info.author = string_at(*feed, "author");

    if (const Array* episodes = array_at(*feed, "episodes")) {
        info.episode_count = episodes->size();
        for (const Value& ep_value : *episodes) {
            if (!ep_value.isObject()) continue;
            const Object& ep = ep_value.get<Object>();
            info.total_duration += int_at(ep, "duration");
            auto non_empty_array = [&](const char* key) {
                const Array* arr = array_at(ep, key);
                return arr && !arr->empty();
            };
            if (non_empty_array("chapters")) info.features.has_chapters = true;
            if (truthy_at(ep, "transcript")) info.features.has_transcripts = true;
            if (non_empty_array("ad_markers")) info.features.has_ad_markers = true;
            if (non_empty_array("clips")) info.features.has_clips = true;
            if (truthy_at(ep, "live")) info.features.has_live_episodes = true;
        }
    }

    const Array* tiers = array_at(*feed, "tiers");
    info.features.has_tiers = tiers && !tiers->empty();
    info.features.has_value4value = truthy_at(*feed, "value4value");
    info.features.has_social = truthy_at(*feed, "social");
    info.features.has_platforms = truthy_at(*feed, "platforms");

    if (const Object* extensions = object_at(*feed, "extensions")) {
        for (const auto& kv : *extensions) info.extensions.push_back(kv.first);
    }
    info.features.has_extensions = !info.extensions.empty();
    return info;
}

/** RSS rendering size vs BOOM binary size for the same document. */
inline SizeComparison compare_sizes(const Value& doc) {
    SizeComparison result;
    result.rss_size = to_rss(doc).size();
    result.boomcast_size = encode_boomcast(doc).size();
    result.savings = static_cast<int64_t>(result.rss_size) - static_cast<int64_t>(result.boomcast_size);
    result.savings_percent = result.rss_size > 0
                                 ? static_cast<double>(result.savings) * 100.0 / static_cast<double>(result.rss_size)
                                 : 0.0;
    return result;
}

/**
 * Sets `feed.extensions[namespace] = data`, creating the extensions object
 * when absent. Returns false when `doc` is not a BOOMCast document.
 */
inline bool add_extension(Value& doc, const std::string& ns, const Object& data) {
    Object* feed = detail::mutable_feed_of(doc);
    if (!feed) return false;
    Value& extensions = (*feed)["extensions"];
    if (!extensions.isObject()) extensions = Object();
    extensions.get<Object>()[ns] = data;
    return true;
}

/** Returns `feed.extensions[namespace]` when present and an object. */
inline std::optional<Object> get_extension(const Value& doc, const std::string& ns) {
    const Object* feed = detail::feed_of(doc);
    if (!feed) return std::nullopt;
    const Object* extensions = detail::object_at(*feed, "extensions");
    if (!extensions) return std::nullopt;
    const Object* data = detail::object_at(*extensions, ns);
    if (!data) return std::nullopt;
    return *data;
}

/** JSON-shaped view of a ValidationResult: {valid, errors, warnings}. */
inline Value to_value(const ValidationResult& result) {
    Array errors, warnings;
    for (const auto& e : result.errors) errors.push_back(e);
    for (const auto& w : result.warnings) warnings.push_back(w);
    Object out;
    out["valid"] = result.valid;
    out["errors"] = std::move(errors);
    out["warnings"] = std::move(warnings);
    return out;
}

/** JSON-shaped view of BoomCastInfo with the same keys as the JS `info()` result. */
inline Value to_value(const BoomCastInfo& info) {
    Object features;
    features["hasChapters"] = info.features.has_chapters;
    features["hasTranscripts"] = info.features.has_transcripts;
    features["hasAdMarkers"] = info.features.has_ad_markers;
    features["hasClips"] = info.features.has_clips;
    features["hasLiveEpisodes"] = info.features.has_live_episodes;
    features["hasTiers"] = info.features.has_tiers;
    features["hasValue4Value"] = info.features.has_value4value;
    features["hasSocial"] = info.features.has_social;
    features["hasPlatforms"] = info.features.has_platforms;
    features["hasExtensions"] = info.features.has_extensions;

    Array extensions;
    for (const auto& ns : info.extensions) extensions.push_back(ns);

    Object out;
    out["version"] = info.version;
    out["title"] = info.title;
    out["author"] = info.author;
    out["episodeCount"] = static_cast<int64_t>(info.episode_count);
    out["totalDuration"] = info.total_duration;
    out["features"] = std::move(features);
    out["extensions"] = std::move(extensions);
    return out;
}

} // namespace boomcast
} // namespace boom

#endif // BOOM_BOOMCAST_HPP
