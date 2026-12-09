/**
 * BOOM - Binary Object Optimised Markup
 * A compact binary serialization format with string interning.
 *
 * Header-only C++ implementation
 * Performance: Faster than nlohmann/json for both encode and decode
 * Size: 40-70% smaller than JSON depending on data patterns
 */

#ifndef BOOM_HPP
#define BOOM_HPP

#include <cfloat>
#include <cmath>
#include <cstdint>
#include <cstring>
#include <map>   // not used here since Object stopped being a std::map, but
                 // boom_boomcast.hpp uses std::map and relies on this include
#include <memory>
#include <stdexcept>
#include <string>
#include <unordered_map>
#include <variant>
#include <vector>

// Include canonical dictionary (auto-generated from dictionary-v1.json)
#include "dictionary.hpp"
// Order-preserving object container (see the header for why not std::map)
#include "ordered_object.hpp"

namespace boom {

// Type markers
enum class Type : uint8_t {
    Null = 0x00,
    False = 0x01,
    True = 0x02,
    Int8 = 0x10,
    Int16 = 0x11,
    Int32 = 0x12,
    Int64 = 0x13,
    Uint8 = 0x14,
    Uint16 = 0x15,
    Uint32 = 0x16,
    Uint64 = 0x17,
    Varint = 0x18,
    Svarint = 0x19,
    Float32 = 0x20,
    Float64 = 0x21,
    String = 0x30,
    Binary = 0x31,
    Array = 0x40,
    Object = 0x50,
    Ref = 0x60,
    DictRef = 0x61,
    // Tabular formats
    Table = 0x70,
    NestedTable = 0x71,
    NestedObject = 0x72,
    // Column-major table - all values of each column together for better compression
    Columnar = 0x73,
    // RLE (Run-Length Encoding) for constant columns - value stored once instead of N times
    RleConst = 0x74,
    // Packed arrays - same type, no per-element markers
    PackedInt8 = 0x80,
    PackedInt16 = 0x81,
    PackedInt32 = 0x82,
    PackedFloat32 = 0x83,
    PackedFloat64 = 0x84,
    PackedBool = 0x85,
    // 0..255 integers (ffi 12800): emitted only when the array is all-integer, every value is
    // in 0..255 and at least one is > 127 (an int8-fitting array stays PackedInt8). 1 B/elem.
    PackedUint8 = 0x86
};

// Forward declarations
class Value;
using Array = std::vector<Value>;
using Binary = std::vector<uint8_t>;

// Object key order is SOURCE DOCUMENT order, and is part of the wire contract.
// This was std::map (key-SORTED) until 2026-09-02 - see ordered_object.hpp for
// what that cost and why the index inside BasicObject is load-bearing.
using Object = BasicObject<Value>;

// Value type using std::variant
class Value {
public:
    using Variant = std::variant<
        std::nullptr_t,
        bool,
        int64_t,
        uint64_t,
        double,
        std::string,
        Binary,
        Array,
        Object
    >;

    Value() : data_(nullptr) {}
    Value(std::nullptr_t) : data_(nullptr) {}
    Value(bool v) : data_(v) {}
    Value(int v) : data_(static_cast<int64_t>(v)) {}
    Value(int64_t v) : data_(v) {}
    Value(uint64_t v) : data_(v) {}
    Value(double v) : data_(v) {}
    Value(const char* v) : data_(std::string(v)) {}
    Value(const std::string& v) : data_(v) {}
    Value(std::string&& v) : data_(std::move(v)) {}
    Value(const Binary& v) : data_(v) {}
    Value(Binary&& v) : data_(std::move(v)) {}
    Value(const Array& v) : data_(v) {}
    Value(Array&& v) : data_(std::move(v)) {}
    Value(const Object& v) : data_(v) {}
    Value(Object&& v) : data_(std::move(v)) {}
    Value(std::initializer_list<Value> list) : data_(Array(list)) {}

    template<typename T>
    bool is() const { return std::holds_alternative<T>(data_); }

    template<typename T>
    T& get() { return std::get<T>(data_); }

    template<typename T>
    const T& get() const { return std::get<T>(data_); }

    bool isNull() const { return std::holds_alternative<std::nullptr_t>(data_); }
    bool isBool() const { return std::holds_alternative<bool>(data_); }
    bool isInt() const { return std::holds_alternative<int64_t>(data_); }
    bool isUint() const { return std::holds_alternative<uint64_t>(data_); }
    bool isDouble() const { return std::holds_alternative<double>(data_); }
    bool isString() const { return std::holds_alternative<std::string>(data_); }
    bool isBinary() const { return std::holds_alternative<Binary>(data_); }
    bool isArray() const { return std::holds_alternative<Array>(data_); }
    bool isObject() const { return std::holds_alternative<Object>(data_); }

    // Array access
    Value& operator[](size_t index) { return std::get<Array>(data_)[index]; }
    const Value& operator[](size_t index) const { return std::get<Array>(data_)[index]; }

    // Object access
    Value& operator[](const std::string& key) { return std::get<Object>(data_)[key]; }

    const Variant& variant() const { return data_; }
    Variant& variant() { return data_; }

private:
    Variant data_;
};

/**
 * Deep value equality - JSON semantics, so OBJECT KEY ORDER IS IGNORED (see
 * ordered_object.hpp). Order is part of the wire contract and must be asserted
 * on BYTES, never through this operator.
 *
 * Added alongside the ordered Object, because BasicObject::operator== needs a
 * comparable mapped type to instantiate. Numeric alternatives compare within
 * their own alternative only, matching the encoder's own valuesEqual(): an
 * int64 1 and a double 1.0 are different values, as they are on the wire.
 */
inline bool operator==(const Value& a, const Value& b) {
    if (a.variant().index() != b.variant().index()) return false;
    return std::visit([&b](auto&& arg) -> bool {
        using T = std::decay_t<decltype(arg)>;
        if constexpr (std::is_same_v<T, std::nullptr_t>) {
            return true;  // both alternatives are null
        } else {
            return arg == b.get<T>();
        }
    }, a.variant());
}

inline bool operator!=(const Value& a, const Value& b) { return !(a == b); }

// Exception type
class Exception : public std::runtime_error {
public:
    explicit Exception(const std::string& msg) : std::runtime_error(msg) {}
};

// ---------------------------------------------------------------------------
// Header byte 5 (the flag) is VERSION-QUALIFIED
// ---------------------------------------------------------------------------
//
// Only two header spellings introduce a Binary Object value tree at offset 6:
//
//   version 0x01 + flag 0x00  -> Binary Object
//   version 0x01 + flag 0x01  -> Binary Object whose strings use the 0x61
//                                DICT_REF marker into the shared dictionary
//                                (Ruby emits this by default)
//
// Everything else - Text LZ (version 0x02 + flag 0x01), streaming, Quantum,
// the deprecated HTML/CSS/JS Binary markers - is a different bitstream. Reading
// one as a value tree is the SILENT failure mode: a real textEncode(CSS) body
// (header 42 4F 4F 4D 01 11) decoded to `null` with exit status 0, which a
// caller cannot tell apart from "the document was null".

/** Human name of a BOOM header flag byte, for error messages. */
inline const char* flagDescription(uint8_t flag) {
    switch (flag) {
        case 0x00: return "Binary Object";
        case 0x01: return "Binary Object dictionary variant (version 0x01) / Text LZ (version 0x02)";
        case 0x03: return "Text Zlib (withdrawn)";
        case 0x04: return "Text stored";
        case 0x06: return "Stored Text";
        case 0x10: return "HTML Binary (deprecated)";
        case 0x11: return "CSS Binary (deprecated)";
        case 0x12: return "JS Binary (deprecated)";
        case 0x16: return "JSON LZ Turbo";
        case 0x25: return "Quantum JSON";
        case 0x26: return "Quantum BOOM Binary";
        case 0x81: return "Streaming Text LZ";
        default:   return "unknown";
    }
}

/** Two-digit lowercase hex with the 0x prefix, e.g. "0x11". */
inline std::string hexByte(uint8_t b) {
    static const char* digits = "0123456789abcdef";
    std::string out = "0x";
    out += digits[(b >> 4) & 0x0F];
    out += digits[b & 0x0F];
    return out;
}

/**
 * True when a 6-byte header introduces a Binary Object value tree at offset 6:
 * flag 0x00, or flag 0x01 at version 0x01 (the dictionary variant). Callers
 * MUST pass the version - branching on the flag alone is the bug this exists
 * to prevent.
 */
inline bool isBinaryObjectHeader(uint8_t version, uint8_t flag) {
    return version == 0x01 && (flag == 0x00 || flag == 0x01);
}

// Encode options
struct EncodeOptions {
    bool enableInterning = true;
    bool skipHeader = false;
    bool forCompression = false;  // Optimize for HTTP compression - uses columnar encoding
    int maxDepth = 64;
    bool useBuiltInDictionary = true;  // Use built-in shared dictionary for common strings
    bool strictBinaryMode = false;  // Only accept BOOM binary format (reject text/JSON)
};

// Binary Object decoder OUTPUT BUDGET (single source of truth: src/binary-object-limits.json, checked by
// scripts/check-bo-limits.mjs). Every materialised element - array element, object entry, packed element,
// table/columnar row and cell (RLE_CONST cells included) - is charged BEFORE it is allocated, against ONE
// running total per decode() of min(BO_HARD_CAP, BO_BUDGET_K x frame bytes).
inline constexpr uint64_t BO_BUDGET_K = 4096;
inline constexpr uint64_t BO_HARD_CAP = 16777216;

/** Elements a decoder charges for `v` (array elements + object entries, recursively). */
inline uint64_t boElementCount(const Value& v);
inline uint64_t boObjectCount(const Object& o) {
    uint64_t n = 0;
    for (const auto& kv : o) n += 1 + boElementCount(kv.second);
    return n;
}
inline uint64_t boElementCount(const Value& v) {
    uint64_t n = 0;
    if (v.isArray()) { const Array& a = v.get<Array>(); n += a.size(); for (const auto& x : a) n += boElementCount(x); }
    else if (v.isObject()) n += boObjectCount(v.get<Object>());
    return n;
}
/**
 * Upper bound on what a decoder charges for `v`, whatever the encoder chose: every element (array element,
 * object entry), plus ceil(bytes / 8) for every string occurrence - value OR key - and every binary, because
 * each may be emitted as a REF / DICT_REF (charged per resolution) or an RLE_CONST constant (charged per row).
 */
inline uint64_t boDecodeCost(const Value& v) {
    if (v.isString()) return (v.get<std::string>().size() + 7) / 8;
    if (v.isBinary()) return (v.get<Binary>().size() + 7) / 8;
    uint64_t n = 0;
    if (v.isArray()) { const Array& a = v.get<Array>(); n += a.size(); for (const auto& x : a) n += boDecodeCost(x); }
    else if (v.isObject()) { for (const auto& kv : v.get<Object>()) n += 1 + (kv.first.size() + 7) / 8 + boDecodeCost(kv.second); }
    return n;
}
/** min(BO_HARD_CAP, BO_BUDGET_K x frame bytes), overflow-safe. */
inline uint64_t boBudgetFor(uint64_t frameBytes) {
    return frameBytes > BO_HARD_CAP / BO_BUDGET_K ? BO_HARD_CAP : frameBytes * BO_BUDGET_K;
}
/**
 * Without COLUMNAR, a frame of L bytes cannot make a decoder charge more than 8L (bit-packed bools) plus L/2
 * two-byte REFs x ceil(L/8) units each; for L <= 16,000 that is <= 16.14 M, under hardCap and budgetK x L.
 */
inline constexpr uint64_t BO_REF_SAFE_FRAME = 16000;

// Encoder
class Encoder {
public:
    explicit Encoder(bool enableInterning = true, int maxDepth = 64)
        : enableInterning_(enableInterning), maxDepth_(maxDepth), depth_(0), stringCount_(0),
          forCompression_(false), skipHeader_(false), useBuiltInDictionary_(true),
          strictBinaryMode_(false) {
        // Pre-allocate buffer capacity for better performance
        buffer_.reserve(4096);
        // Pre-allocate string table capacity for O(1) lookups
        stringTable_.reserve(64);
    }

    explicit Encoder(const EncodeOptions& options)
        : enableInterning_(options.forCompression ? false : options.enableInterning),
          maxDepth_(options.maxDepth), depth_(0), stringCount_(0),
          forCompression_(options.forCompression),
          skipHeader_(options.forCompression ? true : options.skipHeader),
          useBuiltInDictionary_(options.useBuiltInDictionary),
          strictBinaryMode_(options.strictBinaryMode) {
        buffer_.reserve(4096);
        stringTable_.reserve(64);
    }

    std::vector<uint8_t> encode(const Value& value) {
        buffer_.clear();
        stringTable_.clear();
        stringCount_ = 0;
        depth_ = 0;

        // Reserve capacity for typical payloads
        buffer_.reserve(4096);
        stringTable_.reserve(64);

        // Write header (unless skipped for compression)
        if (!skipHeader_) {
            writeHeader();
        }

        encodeValue(value);
        // keep decode(encode(x)) total: REFs to long strings can exceed the decoder output budget. Such a
        // frame is re-encoded with no interning and no shared dictionary, where the charge is the element count.
        if (buffer_.size() > BO_REF_SAFE_FRAME && boDecodeCost(value) > boBudgetFor(buffer_.size())) {
            const bool interning = enableInterning_, dict = useBuiltInDictionary_;
            enableInterning_ = false; useBuiltInDictionary_ = false;
            buffer_.clear(); stringTable_.clear(); stringCount_ = 0; depth_ = 0;
            if (!skipHeader_) writeHeader();
            encodeValue(value);
            enableInterning_ = interning; useBuiltInDictionary_ = dict;
            if (boElementCount(value) > boBudgetFor(buffer_.size())) {
                throw Exception("Binary Object: element count exceeds the decoder output budget even as a plain frame");
            }
        }
        return buffer_;
    }

    // True when every row has the SAME keys in the SAME order as rows[0]. TABLE and
    // COLUMNAR write ONE column order (row 0's) and every decoder rebuilds each row from
    // it, and key order is part of BOOM's value contract - so a row whose keys are in a
    // different order (npm dist.signatures: {sig,keyid} then {keyid,sig}) would decode
    // with row 0's order, a WRONG VALUE (JS/Go/Java 9ca03b37, Python). A row with a
    // missing or extra key would decode with the wrong keys altogether.
    static bool rowsShareKeyOrder(const std::vector<Object>& rows) {
        if (rows.empty()) return true;
        const Object& first = rows[0];
        for (size_t r = 1; r < rows.size(); r++) {
            const Object& row = rows[r];
            if (row.size() != first.size()) return false;
            auto a = first.begin();
            for (auto b = row.begin(); b != row.end(); ++a, ++b) {
                if (a->first != b->first) return false;
            }
        }
        return true;
    }

    // Encode an array of uniform objects using columnar format. Rows that do NOT share
    // row 0's ordered keys are encoded as a plain ARRAY of objects instead, so each keeps
    // its own key order (see rowsShareKeyOrder).
    std::vector<uint8_t> encodeColumnar(const std::vector<Object>& rows) {
        if (!rowsShareKeyOrder(rows)) return encode(Value(Array(rows.begin(), rows.end())));
        // decoders refuse rows with 0 columns: such rows are a plain ARRAY of empty objects
        if (!rows.empty() && rows[0].size() == 0) return encode(Value(Array(rows.begin(), rows.end())));
        buffer_.clear();
        stringTable_.clear();
        stringCount_ = 0;
        depth_ = 0;

        buffer_.reserve(4096);
        stringTable_.reserve(64);

        // Write header (unless skipped for compression)
        if (!skipHeader_) {
            writeHeader();
        }

        encodeColumnarData(rows);
        // keep decode(encode(x)) total: an RLE_CONST-heavy frame can exceed the decoder output budget, and
        // the decoder also charges RLE string/binary constants and REFs by their bytes (boDecodeCost)
        uint64_t elements = 0, cost = 0;
        for (const auto& r : rows) { elements += boObjectCount(r); for (const auto& kv : r) cost += 1 + (kv.first.size() + 7) / 8 + boDecodeCost(kv.second); }
        elements += rows.size();
        cost += rows.size();
        if (elements > BO_HARD_CAP) throw Exception("Binary Object: element count exceeds the decoder hard cap");
        if (cost > boBudgetFor(buffer_.size())) return encode(Value(Array(rows.begin(), rows.end())));
        return buffer_;
    }

    // Encode an array of uniform objects using row-major TABLE format. Same ordered-keys
    // rule as encodeColumnar: a non-uniform row set falls back to a plain ARRAY.
    std::vector<uint8_t> encodeTable(const std::vector<Object>& rows) {
        if (!rowsShareKeyOrder(rows)) return encode(Value(Array(rows.begin(), rows.end())));
        // decoders refuse rows with 0 columns: such rows are a plain ARRAY of empty objects
        if (!rows.empty() && rows[0].size() == 0) return encode(Value(Array(rows.begin(), rows.end())));
        buffer_.clear();
        stringTable_.clear();
        stringCount_ = 0;
        depth_ = 0;

        buffer_.reserve(4096);
        stringTable_.reserve(64);

        // Write header
        if (!skipHeader_) {
            writeHeader();
        }

        encodeTableData(rows);
        // keep decode(encode(x)) total: every row's copy of every key, and REFs to long strings, are charged
        // by the decoder (boDecodeCost bounds both); over budget -> a plain frame via encode()
        uint64_t elements = 0, cost = 0;
        for (const auto& r : rows) { elements += boObjectCount(r); for (const auto& kv : r) cost += 1 + (kv.first.size() + 7) / 8 + boDecodeCost(kv.second); }
        elements += rows.size();
        cost += rows.size();
        if (elements > BO_HARD_CAP) throw Exception("Binary Object: element count exceeds the decoder hard cap");
        if (cost > boBudgetFor(buffer_.size())) return encode(Value(Array(rows.begin(), rows.end())));
        return buffer_;
    }

private:
    /**
     * The 6-byte Binary Object header. Byte 5 is VERSION-QUALIFIED: at version
     * 0x01, flag 0x00 is a plain Binary Object and flag 0x01 is one whose
     * strings may use the 0x61 DICT_REF marker into the 299-word shared
     * dictionary (IETF draft SS3.3; isBinaryObjectHeader() accepts both).
     *
     * So the flag DECLARES WHETHER THE DICTIONARY IS IN USE FOR THIS ENCODE. It
     * was hardcoded to 0x00 at all three call sites until 2026-09-02, while
     * useBuiltInDictionary_ defaulted to true - so C++ emitted DICT_REF markers
     * in a payload whose header said it used no dictionary. pact/fixtures/
     * small.json came out with 8 of them under flag 0x00. Every decoder read it
     * anyway (both spellings are legal), which is why 256/256 never noticed, but
     * the header was lying and it was the last encoder still doing so: all 13
     * other implementations write 0x01 for the identical body.
     *
     * Intent, not observation: the flag says the dictionary is ENABLED, not that
     * a reference was actually emitted. Confirmed against the shipped SDK images
     * on a payload with zero dictionary hits - python 3.12, go 1.22, ruby 3.3
     * and swift 5.10 all still emit 42 4f 4f 4d 01 01. Matching that is what
     * makes C++ byte-identical to them rather than merely body-identical.
     */
    void writeHeader() {
        buffer_.push_back(0x42); // B
        buffer_.push_back(0x4F); // O
        buffer_.push_back(0x4F); // O
        buffer_.push_back(0x4D); // M
        buffer_.push_back(0x01); // Version
        buffer_.push_back(useBuiltInDictionary_ ? 0x01 : 0x00); // Flags
    }

    void encodeValue(const Value& value) {
        std::visit([this](auto&& arg) {
            using T = std::decay_t<decltype(arg)>;
            if constexpr (std::is_same_v<T, std::nullptr_t>) {
                buffer_.push_back(static_cast<uint8_t>(Type::Null));
            } else if constexpr (std::is_same_v<T, bool>) {
                buffer_.push_back(static_cast<uint8_t>(arg ? Type::True : Type::False));
            } else if constexpr (std::is_same_v<T, int64_t>) {
                encodeInt(arg);
            } else if constexpr (std::is_same_v<T, uint64_t>) {
                encodeUint(arg);
            } else if constexpr (std::is_same_v<T, double>) {
                buffer_.push_back(static_cast<uint8_t>(Type::Float64));
                uint64_t bits;
                std::memcpy(&bits, &arg, sizeof(bits));
                writeLE64(bits);
            } else if constexpr (std::is_same_v<T, std::string>) {
                encodeString(arg);
            } else if constexpr (std::is_same_v<T, Binary>) {
                buffer_.push_back(static_cast<uint8_t>(Type::Binary));
                encodeVarint(arg.size());
                buffer_.insert(buffer_.end(), arg.begin(), arg.end());
            } else if constexpr (std::is_same_v<T, Array>) {
                encodeArray(arg);
            } else if constexpr (std::is_same_v<T, Object>) {
                encodeObject(arg);
            }
        }, value.variant());
    }

    void encodeInt(int64_t v) {
        if (v >= -128 && v <= 127) {
            buffer_.push_back(static_cast<uint8_t>(Type::Int8));
            buffer_.push_back(static_cast<uint8_t>(v));
        } else if (v >= -32768 && v <= 32767) {
            buffer_.push_back(static_cast<uint8_t>(Type::Int16));
            writeLE16(static_cast<uint16_t>(v));
        } else if (v >= INT32_MIN && v <= INT32_MAX) {
            buffer_.push_back(static_cast<uint8_t>(Type::Int32));
            writeLE32(static_cast<uint32_t>(v));
        } else {
            buffer_.push_back(static_cast<uint8_t>(Type::Int64));
            writeLE64(static_cast<uint64_t>(v));
        }
    }

    void encodeUint(uint64_t v) {
        if (v <= 255) {
            buffer_.push_back(static_cast<uint8_t>(Type::Uint8));
            buffer_.push_back(static_cast<uint8_t>(v));
        } else if (v <= 65535) {
            buffer_.push_back(static_cast<uint8_t>(Type::Uint16));
            writeLE16(static_cast<uint16_t>(v));
        } else if (v <= UINT32_MAX) {
            buffer_.push_back(static_cast<uint8_t>(Type::Uint32));
            writeLE32(static_cast<uint32_t>(v));
        } else {
            buffer_.push_back(static_cast<uint8_t>(Type::Uint64));
            writeLE64(v);
        }
    }

    void encodeString(const std::string& s) {
        // Check built-in dictionary first (if enabled)
        if (useBuiltInDictionary_) {
            const auto& dictLookup = getDictionaryLookup();
            auto dictIt = dictLookup.find(s);
            if (dictIt != dictLookup.end()) {
                buffer_.push_back(static_cast<uint8_t>(Type::DictRef));
                encodeVarint(dictIt->second);
                return;
            }
        }

        // Then check local interning table
        if (enableInterning_) {
            auto it = stringTable_.find(s);
            if (it != stringTable_.end()) {
                buffer_.push_back(static_cast<uint8_t>(Type::Ref));
                encodeVarint(it->second);
                return;
            }
            stringTable_[s] = stringCount_++;
        }

        buffer_.push_back(static_cast<uint8_t>(Type::String));
        encodeVarint(s.size());
        buffer_.insert(buffer_.end(), s.begin(), s.end());
    }

    void encodeArray(const Array& arr) {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        if (tryEncodePackedArray(arr)) {
            --depth_;
            return;
        }

        buffer_.push_back(static_cast<uint8_t>(Type::Array));
        encodeVarint(arr.size());

        for (const auto& item : arr) {
            encodeValue(item);
        }

        --depth_;
    }

    // ------------------------------------------------------------------
    // Packed-array selection (mirrors the JS reference, src/core.ts encodeValue)
    // ------------------------------------------------------------------

    // Minimum length for packed encoding: below this the marker savings
    // don't pay for the extra scan (same threshold as the JS encoder).
    static constexpr size_t kPackedArrayMinLength = 4;

    // Numeric view of a Value. Returns false for non-numeric values.
    static bool numericAsDouble(const Value& v, double& out) {
        if (v.isInt()) { out = static_cast<double>(v.get<int64_t>()); return true; }
        if (v.isUint()) { out = static_cast<double>(v.get<uint64_t>()); return true; }
        if (v.isDouble()) { out = v.get<double>(); return true; }
        return false;
    }

    // Integer-valued test (JS `Number.isInteger`): int/uint always; doubles
    // only when finite and whole. Infinity and NaN are not integers.
    static bool isIntegerValued(const Value& v) {
        if (v.isInt() || v.isUint()) return true;
        double d = v.get<double>();
        return std::isfinite(d) && d == std::floor(d);
    }

    // Integer whose exact double representation is guaranteed (|n| <= 2^53).
    static bool isDoubleExactInteger(const Value& v) {
        if (v.isInt()) {
            int64_t n = v.get<int64_t>();
            return n >= -9007199254740992LL && n <= 9007199254740992LL;
        }
        if (v.isUint()) return v.get<uint64_t>() <= 9007199254740992ULL;
        return true;  // a double is trivially its own representation
    }

    // float32-exact test (JS `Math.fround(x) === x`): true iff the value
    // survives a double -> float -> double round-trip bit-for-bit.
    //   NaN            -> false (never equal to itself)
    //   +/-Infinity    -> true
    //   -0.0           -> true
    //   f32 denormals  -> false (e.g. 1e-45 does not round-trip)
    // Out-of-range double -> float conversion is UB in C++, so magnitudes
    // above FLT_MAX are rejected before the cast (they cannot round-trip anyway).
    static bool isFloat32Exact(double d) {
        if (std::isnan(d)) return false;
        if (std::isinf(d)) return true;
        if (std::fabs(d) > static_cast<double>(FLT_MAX)) return false;
        return static_cast<double>(static_cast<float>(d)) == d;
    }

    static int64_t integerValue(const Value& v) {
        if (v.isInt()) return v.get<int64_t>();
        if (v.isUint()) return static_cast<int64_t>(v.get<uint64_t>());
        return static_cast<int64_t>(v.get<double>());  // caller guarantees int32 range
    }

    // Emit a homogeneous primitive array in packed form. Precedence (same as JS):
    //   all bool                                  -> PACKED_BOOL   (0x85, 8 per byte)
    //   all integer-valued, int8 range            -> PACKED_INT8   (0x80)
    //   all integer-valued, 0..255                -> PACKED_UINT8  (0x86; int8 is tried first,
    //                                                so this fires only when some value > 127)
    //   all integer-valued, int16 range           -> PACKED_INT16  (0x81)
    //   all integer-valued, int32 range           -> PACKED_INT32  (0x82)
    //   not all integer, every element f32-exact  -> PACKED_FLOAT32 (0x83, lossless)
    //   otherwise                                 -> PACKED_FLOAT64 (0x84)
    // Returns false (nothing written) when the array is not packable; the
    // caller then falls back to the generic ARRAY encoding. Integer arrays
    // outside int32 range containing values above 2^53 are NOT packed so the
    // C++ API never loses precision through the float64 fallback.
    bool tryEncodePackedArray(const Array& arr) {
        const size_t len = arr.size();
        if (len < kPackedArrayMinLength) return false;

        const Value& first = arr[0];

        if (first.isBool()) {
            for (const auto& v : arr) {
                if (!v.isBool()) return false;
            }
            buffer_.push_back(static_cast<uint8_t>(Type::PackedBool));
            encodeVarint(len);
            for (size_t base = 0; base < len; base += 8) {
                uint8_t byte = 0;
                for (size_t bit = 0; bit < 8 && base + bit < len; ++bit) {
                    if (arr[base + bit].get<bool>()) byte |= static_cast<uint8_t>(1u << bit);
                }
                buffer_.push_back(byte);
            }
            return true;
        }

        double minVal = 0.0, maxVal = 0.0;
        if (!numericAsDouble(first, minVal)) return false;
        maxVal = minVal;

        bool allInt = true, allF32 = true, allDoubleExact = true;
        for (const auto& v : arr) {
            double d;
            if (!numericAsDouble(v, d)) return false;
            if (d < minVal) minVal = d;
            if (d > maxVal) maxVal = d;
            if (allInt && !isIntegerValued(v)) allInt = false;
            if (allF32 && !isFloat32Exact(d)) allF32 = false;
            if (allDoubleExact && !isDoubleExactInteger(v)) allDoubleExact = false;
        }

        if (allInt && minVal >= -128 && maxVal <= 127) {
            buffer_.push_back(static_cast<uint8_t>(Type::PackedInt8));
            encodeVarint(len);
            for (const auto& v : arr) {
                buffer_.push_back(static_cast<uint8_t>(static_cast<int8_t>(integerValue(v))));
            }
            return true;
        }
        if (allInt && minVal >= 0 && maxVal <= 255) {
            buffer_.push_back(static_cast<uint8_t>(Type::PackedUint8));
            encodeVarint(len);
            for (const auto& v : arr) {
                buffer_.push_back(static_cast<uint8_t>(integerValue(v)));
            }
            return true;
        }
        if (allInt && minVal >= -32768 && maxVal <= 32767) {
            buffer_.push_back(static_cast<uint8_t>(Type::PackedInt16));
            encodeVarint(len);
            for (const auto& v : arr) {
                writeLE16(static_cast<uint16_t>(static_cast<int16_t>(integerValue(v))));
            }
            return true;
        }
        if (allInt && minVal >= static_cast<double>(INT32_MIN) && maxVal <= static_cast<double>(INT32_MAX)) {
            buffer_.push_back(static_cast<uint8_t>(Type::PackedInt32));
            encodeVarint(len);
            for (const auto& v : arr) {
                writeLE32(static_cast<uint32_t>(static_cast<int32_t>(integerValue(v))));
            }
            return true;
        }
        if (!allInt && allF32) {
            buffer_.push_back(static_cast<uint8_t>(Type::PackedFloat32));
            encodeVarint(len);
            for (const auto& v : arr) {
                double d = 0.0;  // validated numeric by the classification pass above
                numericAsDouble(v, d);
                float f = static_cast<float>(d);
                uint32_t bits;
                std::memcpy(&bits, &f, sizeof(bits));
                writeLE32(bits);
            }
            return true;
        }
        if (!allDoubleExact) return false;  // int64/uint64 beyond 2^53: keep exact generic encoding

        buffer_.push_back(static_cast<uint8_t>(Type::PackedFloat64));
        encodeVarint(len);
        for (const auto& v : arr) {
            double d = 0.0;  // validated numeric by the classification pass above
            numericAsDouble(v, d);
            uint64_t bits;
            std::memcpy(&bits, &d, sizeof(bits));
            writeLE64(bits);
        }
        return true;
    }

    void encodeObject(const Object& obj) {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        buffer_.push_back(static_cast<uint8_t>(Type::Object));
        encodeVarint(obj.size());

        for (const auto& [key, value] : obj) {
            encodeString(key);
            encodeValue(value);
        }

        --depth_;
    }

    void encodeVarint(uint64_t v) {
        while (v >= 0x80) {
            buffer_.push_back(static_cast<uint8_t>((v & 0x7F) | 0x80));
            v >>= 7;
        }
        buffer_.push_back(static_cast<uint8_t>(v));
    }

    void writeLE16(uint16_t v) {
        buffer_.push_back(v & 0xFF);
        buffer_.push_back((v >> 8) & 0xFF);
    }

    void writeLE32(uint32_t v) {
        buffer_.push_back(v & 0xFF);
        buffer_.push_back((v >> 8) & 0xFF);
        buffer_.push_back((v >> 16) & 0xFF);
        buffer_.push_back((v >> 24) & 0xFF);
    }

    void writeLE64(uint64_t v) {
        for (int i = 0; i < 8; ++i) {
            buffer_.push_back((v >> (i * 8)) & 0xFF);
        }
    }

    // Helper to write a string without type marker (compact format for columnar)
    void writeCompactString(const std::string& s) {
        encodeVarint(s.size());
        buffer_.insert(buffer_.end(), s.begin(), s.end());
    }

    // Column type detection helper
    enum class ColumnType {
        Bool,
        Int8,
        Int16,
        Int32,
        Float64,
        String,
        Mixed
    };

    struct ColumnInfo {
        ColumnType type;
        bool isConstant;
        size_t constantValueIndex;  // Index into first row if constant
    };

    // Check if two values are equal (for constant column detection)
    bool valuesEqual(const Value& a, const Value& b) const {
        if (a.variant().index() != b.variant().index()) return false;
        return std::visit([&b](auto&& arg) -> bool {
            using T = std::decay_t<decltype(arg)>;
            if constexpr (std::is_same_v<T, std::nullptr_t>) {
                return b.isNull();
            } else if constexpr (std::is_same_v<T, bool>) {
                return b.isBool() && arg == b.get<bool>();
            } else if constexpr (std::is_same_v<T, int64_t>) {
                return b.isInt() && arg == b.get<int64_t>();
            } else if constexpr (std::is_same_v<T, uint64_t>) {
                return b.isUint() && arg == b.get<uint64_t>();
            } else if constexpr (std::is_same_v<T, double>) {
                return b.isDouble() && arg == b.get<double>();
            } else if constexpr (std::is_same_v<T, std::string>) {
                return b.isString() && arg == b.get<std::string>();
            } else if constexpr (std::is_same_v<T, Binary>) {
                return b.isBinary() && arg == b.get<Binary>();
            } else {
                // Arrays and Objects - compare by deep equality
                return false;  // Simplified: don't treat complex types as constant
            }
        }, a.variant());
    }

    // Analyze columns for type and constancy
    std::vector<ColumnInfo> analyzeColumns(const std::vector<Object>& rows,
                                            const std::vector<std::string>& keys) {
        std::vector<ColumnInfo> infos;
        infos.reserve(keys.size());

        for (size_t colIdx = 0; colIdx < keys.size(); ++colIdx) {
            const std::string& key = keys[colIdx];
            bool allBool = true, allInt8 = true, allInt16 = true, allInt32 = true;
            bool allFloat = true, allString = true;
            bool isConstant = true;

            const Value* firstVal = nullptr;
            auto firstIt = rows[0].find(key);
            if (firstIt != rows[0].end()) {
                firstVal = &(firstIt->second);
            }

            for (const auto& row : rows) {
                auto it = row.find(key);
                if (it == row.end()) {
                    // Missing key - treat as mixed
                    allBool = allInt8 = allInt16 = allInt32 = allFloat = allString = false;
                    isConstant = false;
                    continue;
                }
                const Value& val = it->second;

                // Check for constant. Encoders emit RLE_CONST for SCALARS only (src/binary-object-limits.json):
                // a container constant is copied into every row, and decoders charge it rows x its cost.
                // valuesEqual already returns false for arrays/objects; this states the rule explicitly.
                if (isConstant && (val.isArray() || val.isObject())) isConstant = false;
                if (isConstant && firstVal && !valuesEqual(*firstVal, val)) {
                    isConstant = false;
                }

                if (!val.isBool()) allBool = false;
                if (!val.isString()) allString = false;
                if (!val.isInt() && !val.isUint()) {
                    allInt8 = allInt16 = allInt32 = false;
                } else if (val.isInt()) {
                    int64_t v = val.get<int64_t>();
                    if (v < -128 || v > 127) allInt8 = false;
                    if (v < -32768 || v > 32767) allInt16 = false;
                    if (v < INT32_MIN || v > INT32_MAX) allInt32 = false;
                } else if (val.isUint()) {
                    uint64_t v = val.get<uint64_t>();
                    if (v > 127) allInt8 = false;
                    if (v > 32767) allInt16 = false;
                    if (v > INT32_MAX) allInt32 = false;
                }
                if (!val.isDouble() && !val.isInt() && !val.isUint()) {
                    allFloat = false;
                }
            }

            ColumnInfo info;
            // Only use RLE if more than 1 row
            info.isConstant = isConstant && rows.size() > 1;
            info.constantValueIndex = colIdx;

            if (allBool) info.type = ColumnType::Bool;
            else if (allInt8) info.type = ColumnType::Int8;
            else if (allInt16) info.type = ColumnType::Int16;
            else if (allInt32) info.type = ColumnType::Int32;
            else if (allFloat) info.type = ColumnType::Float64;
            else if (allString) info.type = ColumnType::String;
            else info.type = ColumnType::Mixed;

            infos.push_back(info);
        }

        return infos;
    }

    // Get type marker for column type
    uint8_t getColumnTypeMarker(const ColumnInfo& info) {
        if (info.isConstant) {
            return static_cast<uint8_t>(Type::RleConst);
        }
        switch (info.type) {
            case ColumnType::Bool: return static_cast<uint8_t>(Type::PackedBool);
            case ColumnType::Int8: return static_cast<uint8_t>(Type::PackedInt8);
            case ColumnType::Int16: return static_cast<uint8_t>(Type::PackedInt16);
            case ColumnType::Int32: return static_cast<uint8_t>(Type::PackedInt32);
            case ColumnType::Float64: return static_cast<uint8_t>(Type::PackedFloat64);
            case ColumnType::String: return static_cast<uint8_t>(Type::String);
            default: return static_cast<uint8_t>(Type::Array);  // Mixed uses generic encoding
        }
    }

    // Encode columnar data
    void encodeColumnarData(const std::vector<Object>& rows) {
        if (rows.empty()) {
            // Empty table - use COLUMNAR marker with 0 rows
            buffer_.push_back(static_cast<uint8_t>(Type::Columnar));
            encodeVarint(0);  // row count
            encodeVarint(0);  // col count
            return;
        }

        // Get column names from first row
        std::vector<std::string> keys;
        keys.reserve(rows[0].size());
        for (const auto& [key, val] : rows[0]) {
            keys.push_back(key);
        }

        // COLUMNAR marker
        buffer_.push_back(static_cast<uint8_t>(Type::Columnar));

        // Number of rows
        encodeVarint(rows.size());

        // Number of columns
        encodeVarint(keys.size());

        // Column names - compact encoding (no type marker, just length + bytes)
        for (const auto& key : keys) {
            writeCompactString(key);
        }

        // Analyze column types
        auto columnInfos = analyzeColumns(rows, keys);

        // Encode column type markers
        for (const auto& info : columnInfos) {
            buffer_.push_back(getColumnTypeMarker(info));
        }

        // COLUMN-MAJOR: Encode all values column by column
        for (size_t colIdx = 0; colIdx < keys.size(); ++colIdx) {
            const std::string& key = keys[colIdx];
            const ColumnInfo& info = columnInfos[colIdx];

            // RLE for constant columns: encode value ONCE instead of N times
            if (info.isConstant) {
                auto it = rows[0].find(key);
                if (it != rows[0].end()) {
                    encodeValue(it->second);
                } else {
                    encodeValue(nullptr);
                }
                continue;
            }

            switch (info.type) {
                case ColumnType::Bool: {
                    // Bit-pack all booleans in this column
                    for (size_t i = 0; i < rows.size(); i += 8) {
                        uint8_t byte = 0;
                        for (size_t j = 0; j < 8 && i + j < rows.size(); ++j) {
                            auto it = rows[i + j].find(key);
                            if (it != rows[i + j].end() && it->second.isBool() &&
                                it->second.get<bool>()) {
                                byte |= (1 << j);
                            }
                        }
                        buffer_.push_back(byte);
                    }
                    break;
                }
                case ColumnType::Int8: {
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        int8_t v = 0;
                        if (it != row.end()) {
                            if (it->second.isInt()) v = static_cast<int8_t>(it->second.get<int64_t>());
                            else if (it->second.isUint()) v = static_cast<int8_t>(it->second.get<uint64_t>());
                        }
                        buffer_.push_back(static_cast<uint8_t>(v));
                    }
                    break;
                }
                case ColumnType::Int16: {
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        int16_t v = 0;
                        if (it != row.end()) {
                            if (it->second.isInt()) v = static_cast<int16_t>(it->second.get<int64_t>());
                            else if (it->second.isUint()) v = static_cast<int16_t>(it->second.get<uint64_t>());
                        }
                        writeLE16(static_cast<uint16_t>(v));
                    }
                    break;
                }
                case ColumnType::Int32: {
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        int32_t v = 0;
                        if (it != row.end()) {
                            if (it->second.isInt()) v = static_cast<int32_t>(it->second.get<int64_t>());
                            else if (it->second.isUint()) v = static_cast<int32_t>(it->second.get<uint64_t>());
                        }
                        writeLE32(static_cast<uint32_t>(v));
                    }
                    break;
                }
                case ColumnType::Float64: {
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        double v = 0.0;
                        if (it != row.end()) {
                            if (it->second.isDouble()) v = it->second.get<double>();
                            else if (it->second.isInt()) v = static_cast<double>(it->second.get<int64_t>());
                            else if (it->second.isUint()) v = static_cast<double>(it->second.get<uint64_t>());
                        }
                        uint64_t bits;
                        std::memcpy(&bits, &v, sizeof(bits));
                        writeLE64(bits);
                    }
                    break;
                }
                case ColumnType::String: {
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        if (it != row.end() && it->second.isString()) {
                            encodeString(it->second.get<std::string>());
                        } else {
                            encodeString("");
                        }
                    }
                    break;
                }
                default: {
                    // Mixed type - encode normally
                    for (const auto& row : rows) {
                        auto it = row.find(key);
                        if (it != row.end()) {
                            encodeValue(it->second);
                        } else {
                            encodeValue(nullptr);
                        }
                    }
                    break;
                }
            }
        }
    }

    // Encode TABLE format data (row-major)
    void encodeTableData(const std::vector<Object>& rows) {
        if (rows.empty()) {
            // Empty table - use TABLE marker with 0 rows
            buffer_.push_back(static_cast<uint8_t>(Type::Table));
            encodeVarint(0);  // row count
            encodeVarint(0);  // col count
            return;
        }

        // Get column names from first row
        std::vector<std::string> keys;
        keys.reserve(rows[0].size());
        for (const auto& [key, val] : rows[0]) {
            keys.push_back(key);
        }

        // TABLE marker
        buffer_.push_back(static_cast<uint8_t>(Type::Table));

        // Number of rows
        encodeVarint(rows.size());

        // Number of columns
        encodeVarint(keys.size());

        // Column names (with type markers - STRING/REF/DICT_REF)
        for (const auto& key : keys) {
            encodeString(key);
        }

        // Analyze column types (without constant detection - TABLE doesn't use RLE)
        std::vector<ColumnType> columnTypes;
        columnTypes.reserve(keys.size());

        for (const auto& key : keys) {
            bool allBool = true, allInt8 = true, allInt16 = true, allInt32 = true;
            bool allFloat = true, allString = true;

            for (const auto& row : rows) {
                auto it = row.find(key);
                if (it == row.end()) {
                    allBool = allInt8 = allInt16 = allInt32 = allFloat = allString = false;
                    break;
                }

                const Value& val = it->second;
                if (!val.isBool()) allBool = false;
                if (!val.isString()) allString = false;

                if (val.isInt()) {
                    int64_t n = val.get<int64_t>();
                    if (n < -128 || n > 127) allInt8 = false;
                    if (n < -32768 || n > 32767) allInt16 = false;
                    if (n < INT32_MIN || n > INT32_MAX) allInt32 = false;
                } else if (val.isUint()) {
                    uint64_t n = val.get<uint64_t>();
                    if (n > 127) allInt8 = false;
                    if (n > 32767) allInt16 = false;
                    if (n > INT32_MAX) allInt32 = false;
                } else if (val.isDouble()) {
                    double d = val.get<double>();
                    if (d != std::floor(d)) {
                        allInt8 = allInt16 = allInt32 = false;
                    } else {
                        int64_t n = static_cast<int64_t>(d);
                        if (n < -128 || n > 127) allInt8 = false;
                        if (n < -32768 || n > 32767) allInt16 = false;
                        if (n < INT32_MIN || n > INT32_MAX) allInt32 = false;
                    }
                } else {
                    allInt8 = allInt16 = allInt32 = allFloat = false;
                }
            }

            ColumnType colType;
            if (allBool) colType = ColumnType::Bool;
            else if (allInt8) colType = ColumnType::Int8;
            else if (allInt16) colType = ColumnType::Int16;
            else if (allInt32) colType = ColumnType::Int32;
            else if (allFloat) colType = ColumnType::Float64;
            else if (allString) colType = ColumnType::String;
            else colType = ColumnType::Mixed;

            columnTypes.push_back(colType);
        }

        // Write column type markers
        for (const auto& colType : columnTypes) {
            uint8_t typeMarker;
            switch (colType) {
                case ColumnType::Bool: typeMarker = static_cast<uint8_t>(Type::PackedBool); break;
                case ColumnType::Int8: typeMarker = static_cast<uint8_t>(Type::PackedInt8); break;
                case ColumnType::Int16: typeMarker = static_cast<uint8_t>(Type::PackedInt16); break;
                case ColumnType::Int32: typeMarker = static_cast<uint8_t>(Type::PackedInt32); break;
                case ColumnType::Float64: typeMarker = static_cast<uint8_t>(Type::PackedFloat64); break;
                case ColumnType::String: typeMarker = static_cast<uint8_t>(Type::String); break;
                default: typeMarker = static_cast<uint8_t>(Type::Array); break;
            }
            buffer_.push_back(typeMarker);
        }

        // ROW-MAJOR: Encode all values row by row
        for (const auto& row : rows) {
            for (size_t colIdx = 0; colIdx < keys.size(); ++colIdx) {
                const std::string& key = keys[colIdx];
                const ColumnType& colType = columnTypes[colIdx];

                auto it = row.find(key);
                if (it == row.end()) {
                    // Missing value - encode default
                    encodeValue(nullptr);
                    continue;
                }

                const Value& val = it->second;

                switch (colType) {
                    case ColumnType::Bool:
                        buffer_.push_back(val.isBool() && val.get<bool>() ? 1 : 0);
                        break;
                    case ColumnType::Int8: {
                        int8_t n = 0;
                        if (val.isInt()) n = static_cast<int8_t>(val.get<int64_t>());
                        else if (val.isUint()) n = static_cast<int8_t>(val.get<uint64_t>());
                        else if (val.isDouble()) n = static_cast<int8_t>(val.get<double>());
                        buffer_.push_back(static_cast<uint8_t>(n));
                        break;
                    }
                    case ColumnType::Int16: {
                        int16_t n = 0;
                        if (val.isInt()) n = static_cast<int16_t>(val.get<int64_t>());
                        else if (val.isUint()) n = static_cast<int16_t>(val.get<uint64_t>());
                        else if (val.isDouble()) n = static_cast<int16_t>(val.get<double>());
                        writeLE16(static_cast<uint16_t>(n));
                        break;
                    }
                    case ColumnType::Int32: {
                        int32_t n = 0;
                        if (val.isInt()) n = static_cast<int32_t>(val.get<int64_t>());
                        else if (val.isUint()) n = static_cast<int32_t>(val.get<uint64_t>());
                        else if (val.isDouble()) n = static_cast<int32_t>(val.get<double>());
                        writeLE32(static_cast<uint32_t>(n));
                        break;
                    }
                    case ColumnType::Float64: {
                        double d = 0.0;
                        if (val.isDouble()) d = val.get<double>();
                        else if (val.isInt()) d = static_cast<double>(val.get<int64_t>());
                        else if (val.isUint()) d = static_cast<double>(val.get<uint64_t>());
                        uint64_t bits;
                        std::memcpy(&bits, &d, sizeof(bits));
                        writeLE64(bits);
                        break;
                    }
                    case ColumnType::String:
                        if (val.isString()) {
                            encodeString(val.get<std::string>());
                        } else {
                            encodeString("");
                        }
                        break;
                    default:
                        // Mixed type - encode with full type markers
                        encodeValue(val);
                        break;
                }
            }
        }
    }

    std::vector<uint8_t> buffer_;
    // Use unordered_map for O(1) average lookup instead of O(log n) with std::map
    std::unordered_map<std::string, size_t> stringTable_;
    bool enableInterning_;
    int maxDepth_;
    int depth_;
    size_t stringCount_;
    bool forCompression_;
    bool skipHeader_;
    bool useBuiltInDictionary_;
    bool strictBinaryMode_;
};

// Decoder
class Decoder {
public:
    explicit Decoder(int maxDepth = 64) : maxDepth_(maxDepth), depth_(0), pos_(0) {}

    Value decode(const std::vector<uint8_t>& data) {
        return decode(data.data(), data.size());
    }

    Value decode(const uint8_t* data, size_t size) {
        if (size < 6) {
            throw Exception("Buffer too short");
        }

        // Verify magic bytes
        if (data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D) {
            throw Exception("Invalid magic bytes");
        }

        // Byte 5 is VERSION-QUALIFIED: only (0x01, 0x00) and (0x01, 0x01) carry
        // a value tree at offset 6. Refuse everything else by name rather than
        // parsing another format's bitstream as values (which yielded `null`
        // and exit 0 for a real textEncode(CSS) body, header 01 11).
        if (!isBinaryObjectHeader(data[4], data[5])) {
            if (data[4] != 0x01) {
                throw Exception("Unsupported version " + hexByte(data[4]) + " (flag " + hexByte(data[5]) +
                                ", " + flagDescription(data[5]) + ") for the Binary Object decoder: only "
                                "version 0x01 flag 0x00 (and the 0x01 dictionary variant) carry a value tree");
            }
            throw Exception("Unsupported BOOM flag " + hexByte(data[5]) + " (version " + hexByte(data[4]) +
                            ", " + flagDescription(data[5]) + ") for the Binary Object decoder: only "
                            "flag 0x00 (and the 0x01 dictionary variant) carry a value tree");
        }

        buffer_ = data;
        size_ = size;
        pos_ = 6;
        stringTable_.clear();
        depth_ = 0;
        budgetLeft_ = size > BO_HARD_CAP / BO_BUDGET_K ? BO_HARD_CAP : static_cast<uint64_t>(size) * BO_BUDGET_K;

        return decodeValue();
    }

private:
    Value decodeValue() {
        if (pos_ >= size_) {
            throw Exception("Unexpected end of buffer");
        }

        Type type = static_cast<Type>(buffer_[pos_++]);

        switch (type) {
            case Type::Null:
                return nullptr;
            case Type::False:
                return false;
            case Type::True:
                return true;
            case Type::Int8:
                return static_cast<int64_t>(static_cast<int8_t>(readU8()));
            case Type::Int16:
                return static_cast<int64_t>(static_cast<int16_t>(readLE16()));
            case Type::Int32:
                return static_cast<int64_t>(static_cast<int32_t>(readLE32()));
            case Type::Int64:
                return static_cast<int64_t>(readLE64());
            case Type::Uint8:
                return static_cast<uint64_t>(readU8());
            case Type::Uint16:
                return static_cast<uint64_t>(readLE16());
            case Type::Uint32:
                return static_cast<uint64_t>(readLE32());
            case Type::Uint64:
                return readLE64();
            case Type::Varint:
                return static_cast<int64_t>(decodeVarint());
            case Type::Svarint: {
                uint64_t v = decodeVarint();
                return static_cast<int64_t>((v >> 1) ^ -(v & 1));
            }
            case Type::Float32: {
                uint32_t bits = readLE32();
                float f;
                std::memcpy(&f, &bits, sizeof(f));
                return static_cast<double>(f);
            }
            case Type::Float64: {
                uint64_t bits = readLE64();
                double d;
                std::memcpy(&d, &bits, sizeof(d));
                return d;
            }
            case Type::String:
                return decodeString();
            case Type::Binary:
                return decodeBinary();
            case Type::Array:
                return decodeArray();
            case Type::Object:
                return decodeObject();
            case Type::Ref: {
                uint64_t idx = decodeVarint();
                if (idx >= stringTable_.size()) {
                    throw Exception("Invalid string reference");
                }
                chargeBytes(stringTable_[idx].size(), "REF");
                return stringTable_[idx];
            }
            case Type::DictRef: {
                uint64_t idx = decodeVarint();
                if (idx >= getBoomDictionaryV1().size()) {
                    throw Exception("Invalid dictionary reference");
                }
                chargeBytes(getBoomDictionaryV1()[idx].size(), "DICT_REF");
                return getBoomDictionaryV1()[idx];
            }
            case Type::Table:
                return decodeTable();
            case Type::Columnar:
                return decodeColumnar();
            case Type::PackedBool:
                return decodePackedBool();
            case Type::PackedInt8:
                return decodePackedInt8();
            case Type::PackedUint8:
                return decodePackedUint8();
            case Type::PackedInt16:
                return decodePackedInt16();
            case Type::PackedInt32:
                return decodePackedInt32();
            case Type::PackedFloat32:
                return decodePackedFloat32();
            case Type::PackedFloat64:
                return decodePackedFloat64();
            default:
                throw Exception("Unknown type marker");
        }
    }

    std::string decodeString() {
        uint64_t length = decodeVarint();
        if (length > size_ - pos_) {  // not pos_ + length: a 64-bit length would wrap
            throw Exception("Buffer overflow");
        }

        std::string s(reinterpret_cast<const char*>(buffer_ + pos_), length);
        pos_ += length;
        stringTable_.push_back(s);
        return s;
    }

    Binary decodeBinary() {
        uint64_t length = decodeVarint();
        if (length > size_ - pos_) {  // not pos_ + length: a 64-bit length would wrap
            throw Exception("Buffer overflow");
        }

        Binary data(buffer_ + pos_, buffer_ + pos_ + length);
        pos_ += length;
        return data;
    }

    Array decodeArray() {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        uint64_t length = decodeVarint();
        // every element takes at least one byte (its type marker): a declared length above the
        // remaining bytes is a truncated or hostile frame, refused before reserve() allocates.
        needPacked("ARRAY", length, 1);
        charge(length, "ARRAY");
        Array arr;
        arr.reserve(length);

        for (uint64_t i = 0; i < length; ++i) {
            arr.push_back(decodeValue());
        }

        --depth_;
        return arr;
    }

    Object decodeObject() {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        uint64_t length = decodeVarint();
        charge(length, "OBJECT");
        Object obj;
        // Pre-size from the declared entry count, but never trust it: the
        // cheapest possible entry is 2 bytes on the wire (key marker + value
        // marker), so the remaining buffer caps how many can really follow. A
        // hostile varint would otherwise reserve gigabytes before the first
        // read failed. (Go capped the same hint in 28071be7.)
        if (length > 0 && pos_ < size_) {
            const uint64_t maxPossible = static_cast<uint64_t>(size_ - pos_) / 2 + 1;
            obj.reserve(static_cast<size_t>(length < maxPossible ? length : maxPossible));
        }

        for (uint64_t i = 0; i < length; ++i) {
            Type keyType = static_cast<Type>(readU8());
            std::string key;

            if (keyType == Type::String) {
                key = decodeString();
            } else if (keyType == Type::Ref) {
                uint64_t idx = decodeVarint();
                if (idx >= stringTable_.size()) {
                    throw Exception("Invalid string reference");
                }
                chargeBytes(stringTable_[idx].size(), "REF");
                key = stringTable_[idx];
            } else if (keyType == Type::DictRef) {
                uint64_t idx = decodeVarint();
                if (idx >= getBoomDictionaryV1().size()) {
                    throw Exception("Invalid dictionary reference");
                }
                chargeBytes(getBoomDictionaryV1()[idx].size(), "DICT_REF");
                key = getBoomDictionaryV1()[idx];
            } else {
                throw Exception("Invalid key type");
            }

            obj[key] = decodeValue();
        }

        --depth_;
        return obj;
    }

    uint64_t decodeVarint() {
        uint64_t result = 0;
        int shift = 0;

        while (true) {
            if (pos_ >= size_) {
                throw Exception("Unexpected end of buffer");
            }
            uint8_t b = buffer_[pos_++];
            result |= static_cast<uint64_t>(b & 0x7F) << shift;
            if ((b & 0x80) == 0) {
                break;
            }
            shift += 7;
        }

        return result;
    }

    // Every fixed-width read is bounded by the bytes that remain (2026-11-17 security fix: the
    // packed-array readers used to read PAST THE END of a truncated frame). Written as
    // n > size_ - pos_ so a huge n cannot wrap the comparison.
    void need(size_t n) const {
        if (pos_ > size_ || n > size_ - pos_) {
            throw Exception("Buffer overflow: need " + std::to_string(n) + " byte(s), " +
                            std::to_string(pos_ > size_ ? 0 : size_ - pos_) + " remain");
        }
    }

    // A packed array of `count` elements of `width` bytes (width 0 = bit-packed bool) must fit in
    // the remaining bytes, checked BEFORE reserve(): a 15-byte frame declaring 2^32-1 elements
    // must neither allocate from the count nor read past the end.
    void needPacked(const char* what, uint64_t count, uint64_t width) const {
        const uint64_t remaining = pos_ > size_ ? 0 : static_cast<uint64_t>(size_ - pos_);
        const uint64_t bytes = width == 0 ? (count / 8 + (count % 8 != 0)) : count;
        if (width > 1 ? count > remaining / width : bytes > remaining) {
            throw Exception(std::string(what) + " count " + std::to_string(count) + " exceeds the " +
                            std::to_string(remaining) + " remaining byte(s)");
        }
    }

    void charge(uint64_t n, const char* what) {
        if (n > budgetLeft_) {
            throw Exception(std::string("Binary Object output budget exceeded: ") + what + " declares " +
                            std::to_string(n) + " element(s), " + std::to_string(budgetLeft_) + " left");
        }
        budgetLeft_ -= n;
    }
    void chargeTable(uint64_t rows, uint64_t cols, const char* what) {
        if (cols == 0 && rows > 0) {
            throw Exception(std::string("Binary Object ") + what + ": " + std::to_string(rows) +
                            " row(s) with 0 columns (no encoder emits this; refused)");
        }
        if (rows > budgetLeft_ / (cols + 1)) {
            throw Exception(std::string("Binary Object output budget exceeded: ") + what + " " + std::to_string(rows) +
                            " row(s) x (" + std::to_string(cols) + " + 1), " + std::to_string(budgetLeft_) + " left");
        }
        budgetLeft_ -= rows * (cols + 1);
    }
    /**
     * Every TABLE/COLUMNAR row gets its own copy of every column key: charge rows x sum ceil(keyBytes / 8),
     * overflow-safely, once the keys are parsed and BEFORE any row is built.
     */
    void chargeRowKeys(uint64_t rows, const std::vector<std::string>& keys, const char* what) {
        uint64_t units = 0;
        for (const auto& k : keys) units += (k.size() + 7) / 8;  // keys are bounded by the frame: no overflow
        if (units == 0 || rows == 0) return;
        if (rows > budgetLeft_ / units) {
            throw Exception(std::string("Binary Object output budget exceeded: ") + what + " " + std::to_string(rows) +
                            " row(s) x " + std::to_string(units) + " unit(s) of key bytes, " + std::to_string(budgetLeft_) + " left");
        }
        budgetLeft_ -= rows * units;
    }
    /** A string materialised again from REF / DICT_REF is a COPY: it costs ceil(bytes / 8) units. */
    void chargeBytes(uint64_t bytes, const char* what) {
        const uint64_t units = (bytes + 7) / 8;
        if (units > budgetLeft_) {
            throw Exception(std::string("Binary Object output budget exceeded: ") + what + " to a " + std::to_string(bytes) +
                            "-byte string costs " + std::to_string(units) + " unit(s), " + std::to_string(budgetLeft_) + " left");
        }
        budgetLeft_ -= units;
    }
    /**
     * RLE_CONST copies one constant into every row: charged rows x boDecodeCost(constant) (elements +
     * ceil(bytes / 8) per string/binary/key; a scalar costs 0), overflow-safely, BEFORE the copy loop.
     * A container constant is ACCEPTED (accept-old: the Python/Go/Java/Rust encoders emitted them before
     * 2026-11-21) and bounded by this charge; no encoder emits one any more.
     */
    void chargeRleConst(uint64_t rows, const Value& v) {
        const uint64_t units = boDecodeCost(v);
        if (units == 0 || rows == 0) return;
        if (rows > budgetLeft_ / units) {
            throw Exception(std::string("Binary Object output budget exceeded: COLUMNAR RLE_CONST ") + std::to_string(rows) +
                            " row(s) x " + std::to_string(units) + " unit(s) per copy of the constant, " +
                            std::to_string(budgetLeft_) + " left");
        }
        budgetLeft_ -= rows * units;
    }

    uint16_t readLE16() {
        need(2);
        uint16_t v = buffer_[pos_] | (buffer_[pos_ + 1] << 8);
        pos_ += 2;
        return v;
    }

    uint32_t readLE32() {
        need(4);
        uint32_t v = buffer_[pos_] | (buffer_[pos_ + 1] << 8) |
                     (buffer_[pos_ + 2] << 16) | (buffer_[pos_ + 3] << 24);
        pos_ += 4;
        return v;
    }

    uint64_t readLE64() {
        need(8);
        uint64_t v = 0;
        for (int i = 0; i < 8; ++i) {
            v |= static_cast<uint64_t>(buffer_[pos_ + i]) << (i * 8);
        }
        pos_ += 8;
        return v;
    }

    // Read compact string (no type marker, just length + bytes)
    std::string readCompactString() {
        uint64_t length = decodeVarint();
        if (length > size_ - pos_) {  // not pos_ + length: a 64-bit length would wrap
            throw Exception("Buffer overflow");
        }
        std::string s(reinterpret_cast<const char*>(buffer_ + pos_), length);
        pos_ += length;
        return s;
    }

    // Read a single int8
    // One bounded byte (every raw buffer_[pos_++] that has no check of its own goes through this).
    uint8_t readU8() {
        need(1);
        return buffer_[pos_++];
    }

    int8_t readInt8() {
        need(1);
        return static_cast<int8_t>(buffer_[pos_++]);
    }

    // Read a single float32
    float readFloat32() {
        uint32_t bits = readLE32();
        float f;
        std::memcpy(&f, &bits, sizeof(f));
        return f;
    }

    // Read a single float64
    double readFloat64() {
        uint64_t bits = readLE64();
        double d;
        std::memcpy(&d, &bits, sizeof(d));
        return d;
    }

    // Decode TABLE format (0x70) - row-major with shared schema
    Value decodeTable() {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        uint64_t rowCount = decodeVarint();
        uint64_t colCount = decodeVarint();
        // column names + types each take >= 1 byte; rows + cells are charged BEFORE anything is built
        needPacked("TABLE/COLUMNAR columns", colCount, 1);
        chargeTable(rowCount, colCount, "TABLE/COLUMNAR");
        // NOTE: the keys, types and nested schemas are read even when rowCount == 0. Returning early (as this
        // did until 2026-11-21) left them unconsumed, so every value after an empty TABLE was misparsed.

        // Read column names (STRING / REF / DICT_REF)
        std::vector<std::string> keys;
        keys.reserve(colCount);
        for (uint64_t i = 0; i < colCount; ++i) keys.push_back(readTableKey("Invalid column name type"));

        // Read column type markers; a NESTED_OBJECT (0x72) column carries its schema right after its marker:
        // varint nestedCount, nestedCount keys, nestedCount types (the JS reference layout, src/core.ts).
        std::vector<uint8_t> colTypes;
        std::vector<std::vector<std::string>> nestedKeys(colCount);
        std::vector<std::vector<uint8_t>> nestedTypes(colCount);
        colTypes.reserve(colCount);
        for (uint64_t i = 0; i < colCount; ++i) {
            const uint8_t t = readU8();
            colTypes.push_back(t);
            if (t == static_cast<uint8_t>(Type::NestedObject)) {
                const uint64_t n = decodeVarint();
                needPacked("NESTED_OBJECT keys", n, 2);  // each nested key >= 1 byte, each type 1 byte
                for (uint64_t j = 0; j < n; ++j) nestedKeys[i].push_back(readTableKey("Invalid nested key type"));
                for (uint64_t j = 0; j < n; ++j) {
                    const uint8_t nt = readU8();
                    if (nt == static_cast<uint8_t>(Type::NestedObject)) throw Exception("Binary Object TABLE: NESTED_OBJECT inside a NESTED_OBJECT column (refused)");
                    nestedTypes[i].push_back(nt);
                }
            }
        }
        // every row owns a copy of every key and every NESTED_OBJECT key: charged BEFORE any row is built
        chargeRowKeys(rowCount, keys, "TABLE keys");
        for (uint64_t i = 0; i < colCount; ++i) if (!nestedKeys[i].empty()) chargeRowKeys(rowCount, nestedKeys[i], "NESTED_OBJECT keys");

        // Read values row by row
        Array result;
        result.reserve(rowCount);

        for (uint64_t r = 0; r < rowCount; ++r) {
            Object obj;
            for (uint64_t c = 0; c < colCount; ++c) {
                const std::string& key = keys[c];
                const uint8_t colType = colTypes[c];
                if (colType == static_cast<uint8_t>(Type::NestedTable)) {
                    // NESTED_TABLE (0x71): varint itemCount, then itemCount tagged values
                    const uint64_t items = decodeVarint();
                    needPacked("NESTED_TABLE items", items, 1);
                    charge(items, "NESTED_TABLE");
                    Array nested;
                    nested.reserve(items);
                    for (uint64_t j = 0; j < items; ++j) nested.push_back(decodeValue());
                    obj[key] = Value(std::move(nested));
                } else if (colType == static_cast<uint8_t>(Type::NestedObject)) {
                    charge(nestedKeys[c].size(), "NESTED_OBJECT");
                    Object nested;
                    for (size_t j = 0; j < nestedKeys[c].size(); ++j) nested[nestedKeys[c][j]] = readTableCell(nestedTypes[c][j]);
                    obj[key] = Value(std::move(nested));
                } else {
                    obj[key] = readTableCell(colType);
                }
            }
            result.push_back(std::move(obj));
        }

        --depth_;
        return result;
    }

    /** One raw little-endian float32 (a 0x83 TABLE cell / COLUMNAR element), widened to double. */
    double readRawFloat32() {
        const uint32_t bits = readLE32();
        float f;
        std::memcpy(&f, &bits, sizeof(f));
        return static_cast<double>(f);
    }

    /** A TABLE column name or NESTED_OBJECT key: STRING, REF or DICT_REF (index checked, bytes charged). */
    std::string readTableKey(const char* invalid) {
        const Type keyType = static_cast<Type>(readU8());
        if (keyType == Type::String) return decodeString();
        if (keyType == Type::Ref) {
            const uint64_t idx = decodeVarint();
            if (idx >= stringTable_.size()) throw Exception("Invalid string reference");
            chargeBytes(stringTable_[idx].size(), "REF");
            return stringTable_[idx];
        }
        if (keyType == Type::DictRef) {
            const uint64_t idx = decodeVarint();
            if (idx >= getBoomDictionaryV1().size()) throw Exception("Invalid dictionary reference");
            chargeBytes(getBoomDictionaryV1()[idx].size(), "DICT_REF");
            return getBoomDictionaryV1()[idx];
        }
        throw Exception(invalid);
    }

    /** One TABLE cell (or NESTED_OBJECT field) of column type `t`: the JS reference's cell switch. */
    Value readTableCell(uint8_t t) {
        switch (t) {
            case static_cast<uint8_t>(Type::PackedBool): return Value(readU8() != 0);
            case static_cast<uint8_t>(Type::PackedInt8): return Value(static_cast<int64_t>(readInt8()));
            case static_cast<uint8_t>(Type::PackedInt16): return Value(static_cast<int64_t>(static_cast<int16_t>(readLE16())));
            case static_cast<uint8_t>(Type::PackedInt32): return Value(static_cast<int64_t>(static_cast<int32_t>(readLE32())));
            case static_cast<uint8_t>(Type::PackedFloat64): return Value(readFloat64());
            // raw-cell column types (normative, SPECIFICATION.md "Column types"): 4-byte f32 LE / 1-byte u8
            case static_cast<uint8_t>(Type::PackedFloat32): return Value(readRawFloat32());
            case static_cast<uint8_t>(Type::PackedUint8): return Value(static_cast<int64_t>(readU8()));
            case static_cast<uint8_t>(Type::String): return Value(readTableKey("Invalid string type in table"));
            default: return decodeValue();  // mixed / generic column: a tagged value
        }
    }

    // Decode columnar format - returns an array of objects
    Value decodeColumnar() {
        if (++depth_ > maxDepth_) {
            throw Exception("Maximum nesting depth exceeded");
        }

        uint64_t rowCount = decodeVarint();
        uint64_t colCount = decodeVarint();
        // column names + types each take >= 1 byte; rows + cells are charged BEFORE anything is built
        needPacked("TABLE/COLUMNAR columns", colCount, 1);
        chargeTable(rowCount, colCount, "TABLE/COLUMNAR");

        // Read column names - compact format (no type marker, just length + bytes)
        std::vector<std::string> keys;
        keys.reserve(colCount);
        for (uint64_t i = 0; i < colCount; ++i) {
            keys.push_back(readCompactString());
        }
        chargeRowKeys(rowCount, keys, "COLUMNAR keys");

        // Read column type markers
        std::vector<uint8_t> colTypes;
        colTypes.reserve(colCount);
        for (uint64_t i = 0; i < colCount; ++i) {
            colTypes.push_back(readU8());
        }

        // Initialize empty rows
        std::vector<Object> rows;
        rows.resize(rowCount);

        // COLUMN-MAJOR: Read all values for each column
        for (uint64_t c = 0; c < colCount; ++c) {
            const std::string& key = keys[c];
            uint8_t colType = colTypes[c];

            switch (colType) {
                case static_cast<uint8_t>(Type::RleConst): {
                    // Constant column - single value replicated to all rows
                    Value constValue = decodeValue();
                    chargeRleConst(rowCount, constValue);
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = constValue;
                    }
                    break;
                }
                case static_cast<uint8_t>(Type::PackedBool): {
                    // Bit-packed booleans
                    for (uint64_t i = 0; i < rowCount; i += 8) {
                        uint8_t byte = readU8();
                        for (uint64_t j = 0; j < 8 && i + j < rowCount; ++j) {
                            rows[i + j][key] = ((byte & (1 << j)) != 0);
                        }
                    }
                    break;
                }
                case static_cast<uint8_t>(Type::PackedInt8): {
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = static_cast<int64_t>(readInt8());
                    }
                    break;
                }
                case static_cast<uint8_t>(Type::PackedInt16): {
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = static_cast<int64_t>(static_cast<int16_t>(readLE16()));
                    }
                    break;
                }
                case static_cast<uint8_t>(Type::PackedInt32): {
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = static_cast<int64_t>(static_cast<int32_t>(readLE32()));
                    }
                    break;
                }
                case static_cast<uint8_t>(Type::PackedFloat64): {
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = readFloat64();
                    }
                    break;
                }
                // raw-cell column types (normative, SPECIFICATION.md "Column types"): rows x f32 LE / rows x u8
                case static_cast<uint8_t>(Type::PackedFloat32): {
                    for (uint64_t r = 0; r < rowCount; ++r) rows[r][key] = readRawFloat32();
                    break;
                }
                case static_cast<uint8_t>(Type::PackedUint8): {
                    for (uint64_t r = 0; r < rowCount; ++r) rows[r][key] = static_cast<int64_t>(readU8());
                    break;
                }
                case static_cast<uint8_t>(Type::String): {
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        Type strType = static_cast<Type>(readU8());
                        if (strType == Type::String) {
                            rows[r][key] = decodeString();
                        } else if (strType == Type::Ref) {
                            uint64_t idx = decodeVarint();
                            if (idx >= stringTable_.size()) {
                                throw Exception("Invalid string reference");
                            }
                            chargeBytes(stringTable_[idx].size(), "REF");
                            rows[r][key] = stringTable_[idx];
                        } else if (strType == Type::DictRef) {
                            uint64_t idx = decodeVarint();
                            if (idx >= getBoomDictionaryV1().size()) {
                                throw Exception("Invalid dictionary reference");
                            }
                            chargeBytes(getBoomDictionaryV1()[idx].size(), "DICT_REF");
                            rows[r][key] = getBoomDictionaryV1()[idx];
                        } else {
                            throw Exception("Invalid string type in columnar");
                        }
                    }
                    break;
                }
                default: {
                    // Mixed type - decode normally
                    for (uint64_t r = 0; r < rowCount; ++r) {
                        rows[r][key] = decodeValue();
                    }
                    break;
                }
            }
        }

        // Convert vector<Object> to Array
        Array result;
        result.reserve(rowCount);
        for (auto& row : rows) {
            result.push_back(std::move(row));
        }

        --depth_;
        return result;
    }

    // Decode packed bool array
    Value decodePackedBool() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_BOOL", count, 0);
        charge(count, "PACKED_BOOL");
        Array result;
        result.reserve(count);

        size_t byteCount = (count + 7) / 8;
        for (size_t i = 0; i < byteCount; ++i) {
            need(1);
            uint8_t byte = buffer_[pos_++];
            for (size_t j = 0; j < 8 && result.size() < count; ++j) {
                result.push_back(((byte & (1 << j)) != 0));
            }
        }

        return result;
    }

    // Decode packed int8 array
    Value decodePackedInt8() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_INT8", count, 1);
        charge(count, "PACKED_INT8");
        Array result;
        result.reserve(count);

        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(static_cast<int64_t>(readInt8()));
        }

        return result;
    }

    // Decode packed uint8 array (0x86). Amplification bound: 1 byte per element, so a
    // declared count larger than the bytes that actually remain is refused BEFORE the
    // reserve() - a 15-byte hostile frame declaring 2^32-1 elements must not allocate.
    Value decodePackedUint8() {
        uint64_t count = decodeVarint();
        const uint64_t remaining = static_cast<uint64_t>(size_ - pos_);
        if (count > remaining) {
            throw Exception("PACKED_UINT8 count " + std::to_string(count) + " exceeds the " +
                            std::to_string(remaining) + " remaining byte(s)");
        }
        charge(count, "PACKED_UINT8");
        Array result;
        result.reserve(static_cast<size_t>(count));
        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(static_cast<int64_t>(buffer_[pos_++]));
        }
        return result;
    }

    // Decode packed int16 array
    Value decodePackedInt16() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_INT16", count, 2);
        charge(count, "PACKED_INT16");
        Array result;
        result.reserve(count);

        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(static_cast<int64_t>(static_cast<int16_t>(readLE16())));
        }

        return result;
    }

    // Decode packed int32 array
    Value decodePackedInt32() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_INT32", count, 4);
        charge(count, "PACKED_INT32");
        Array result;
        result.reserve(count);

        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(static_cast<int64_t>(static_cast<int32_t>(readLE32())));
        }

        return result;
    }

    // Decode packed float32 array
    Value decodePackedFloat32() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_FLOAT32", count, 4);
        charge(count, "PACKED_FLOAT32");
        Array result;
        result.reserve(count);

        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(static_cast<double>(readFloat32()));
        }

        return result;
    }

    // Decode packed float64 array
    Value decodePackedFloat64() {
        uint64_t count = decodeVarint();
        needPacked("PACKED_FLOAT64", count, 8);
        charge(count, "PACKED_FLOAT64");
        Array result;
        result.reserve(count);

        for (uint64_t i = 0; i < count; ++i) {
            result.push_back(readFloat64());
        }

        return result;
    }

    int maxDepth_;
    int depth_;
    uint64_t budgetLeft_ = 0;
    size_t pos_;
    const uint8_t* buffer_;
    size_t size_;
    std::vector<std::string> stringTable_;
};

// Convenience functions
inline std::vector<uint8_t> encode(const Value& value, bool enableInterning = true) {
    return Encoder(enableInterning).encode(value);
}

inline std::vector<uint8_t> encode(const Value& value, const EncodeOptions& options) {
    return Encoder(options).encode(value);
}

// Encode an array of uniform objects using columnar format
inline std::vector<uint8_t> encodeColumnar(const std::vector<Object>& rows, bool enableInterning = true) {
    return Encoder(enableInterning).encodeColumnar(rows);
}

inline std::vector<uint8_t> encodeColumnar(const std::vector<Object>& rows, const EncodeOptions& options) {
    return Encoder(options).encodeColumnar(rows);
}

// Encode an array of uniform objects using row-major TABLE format
inline std::vector<uint8_t> encodeTable(const std::vector<Object>& rows, bool enableInterning = true) {
    return Encoder(enableInterning).encodeTable(rows);
}

inline std::vector<uint8_t> encodeTable(const std::vector<Object>& rows, const EncodeOptions& options) {
    return Encoder(options).encodeTable(rows);
}

inline Value decode(const std::vector<uint8_t>& data) {
    return Decoder().decode(data);
}

inline Value decode(const uint8_t* data, size_t size) {
    return Decoder().decode(data, size);
}

inline bool isValid(const std::vector<uint8_t>& data) {
    return data.size() >= 6 &&
           data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D;
}

} // namespace boom

#endif // BOOM_HPP
