/**
 * BOOM - order-preserving JSON object.
 *
 * ## Why this is not std::map
 *
 * `boom::Object` used to be `std::map<std::string, Value>`. std::map is
 * key-ORDERED, so the C++ reference encoder emitted object keys sorted and
 * destroyed document order at parse time:
 *
 *     input   {"zebra":1,"alpha":2,"middle":3}
 *     output  42 4f 4f 4d 01 00 50 03 30 05 "alpha" ... "middle" ... "zebra"
 *
 * That is the single most consequential encode divergence in the project,
 * because of who consumes this header: `plugins/native/boom_lz_ffi.cpp` builds
 * `libboom_lz` from it, and every server and proxy module calls
 * `boom_binary_encode()` through that library. The documented claim "all
 * servers produce byte-identical Binary Object output" stayed true - every
 * server agreed with every other server - while agreeing with NO SDK for any
 * object whose keys were not already alphabetical.
 *
 * It also blocked BOOM Micro: `docs/plans/BOOM-MICRO-CODEC-SPEC.md` §1 makes
 * object key order part of the wire contract, so a Micro port built on a sorted
 * container could never be byte-identical to the reference.
 *
 * Nothing caught it, because every cross-language harness compares the DECODED
 * VALUE: `pact/docker-matrix-test.js` deep-equals the parsed tree, and
 * `ci/wire-contract.mjs` says outright that object key order is not part of the
 * contract. C++ passed 256/256 while diverging on the wire.
 *
 * Swift (1d972c26) and Go (ca22e6f6) fixed the same class of bug with exactly
 * this shape. This is the third of the three.
 *
 * ## Representation
 *
 * An ordered vector of `(key, value)` pairs - the wire order - plus a key ->
 * position index. The index is load-bearing, not a nicety: `Encoder::encodeTable`
 * and `Encoder::encodeColumnar` look up every column key once per row, so a bare
 * vector would turn both into O(rows x cols^2).
 *
 * Two things keep the index from costing more than std::map did:
 *
 *  1. It is built LAZILY, once an object passes `kIndexThreshold` (8) keys.
 *     Below that a linear scan of a contiguous vector beats hashing, and the
 *     object costs ONE allocation where std::map cost one per key.
 *  2. When it is built it is a FLAT open-addressed table of entry indices
 *     (`std::vector<uint32_t>`), NOT a node-based hash map. std::unordered_map
 *     allocates a node per key, and that alone put the whole container BEHIND
 *     the std::map it replaced. Measured with examples/boom_bench.cpp, min of
 *     9-11 runs x 300 iterations, vs std::map = 100%:
 *
 *                        decode with unordered_map    decode with flat table
 *       small.json                 115%                        71%
 *       medium.json                 49%                        54%
 *       large.json                 106%                        48%
 *       tabular.json                44%                        40%
 *
 *     large.json is the case that decides it: 650 of its 808 objects have more
 *     than 8 keys, so the index is armed almost everywhere, and the node
 *     allocations made decoding SLOWER than std::map. The flat table is one
 *     allocation per indexed object and halves it instead. Encode is unchanged
 *     within noise (96-105%) - it walks `entries_` and never probes.
 *
 * The index invariant is narrow and lives in three places: `locate()` reads it,
 * `appendNew()` extends it, `rebuildIndex()` (re)builds it. `buckets_` empty
 * means "not indexed" - there is no separate flag to fall out of sync.
 *
 * Hashing never reaches the output: iteration is over `entries_`, so encoded
 * bytes do not depend on the hash function, its seed, or the probe order.
 *
 * Key order is the SOURCE DOCUMENT order. Every producer appends as it goes:
 * the JSON parsers in `boom_http.hpp` / `boom_llm.hpp` / `interop_encode.cpp`
 * append as they parse, and the decoder appends as it reads the wire. Assigning
 * to an existing key overwrites the value IN PLACE and keeps its original
 * position - JSON duplicate-key semantics, "last value wins, first position",
 * which is what JSON.parse does.
 *
 * ## Equality is order-INSENSITIVE
 *
 * `operator==` compares keys and values, not positions, matching JSON object
 * semantics and every other BOOM implementation's notion of value equality.
 * Order is part of the WIRE contract and is asserted on BYTES (see
 * `plugins/cpp/test/key_order_test.cpp`), never via `==`.
 *
 * ## Why a class template
 *
 * `Value` is incomplete at the point `Object` is declared (it is one of
 * `Value`'s own variant alternatives). A non-template class would have its
 * member function bodies compiled right there, against an incomplete `Value`.
 * As a template, member bodies are instantiated on first use - by which time
 * `Value` is complete - exactly the property `std::map` gave us for free.
 */

#ifndef BOOM_ORDERED_OBJECT_HPP
#define BOOM_ORDERED_OBJECT_HPP

#include <cstddef>
#include <cstdint>
#include <functional>
#include <initializer_list>
#include <stdexcept>
#include <string>
#include <utility>
#include <vector>

namespace boom {

/**
 * Insertion-ordered string-keyed map. Keys are unique; iteration yields them in
 * the order they were first inserted.
 *
 * The interface is the subset of `std::map`'s that BOOM used, so consumers that
 * only ever did `obj[key]`, `find`/`end`, `at`, `count`, `erase`, `size`,
 * `empty` and range-for keep compiling unchanged. Two deliberate differences
 * from std::map are documented on the members: iteration order, and iterator
 * invalidation (`value_type` is `pair<std::string, V>`, not
 * `pair<const std::string, V>`, because the entries live in a vector).
 */
template <typename V>
class BasicObject {
public:
    using key_type = std::string;
    using mapped_type = V;
    using value_type = std::pair<std::string, V>;
    using entries_type = std::vector<value_type>;
    using iterator = typename entries_type::iterator;
    using const_iterator = typename entries_type::const_iterator;
    using reverse_iterator = typename entries_type::reverse_iterator;
    using const_reverse_iterator = typename entries_type::const_reverse_iterator;
    using size_type = std::size_t;
    using reference = value_type&;
    using const_reference = const value_type&;

    // --- construction -----------------------------------------------------

    BasicObject() = default;

    /**
     * Ordered pairs, in the order written. A repeated key keeps its first
     * position and takes the last value, like JSON.parse.
     */
    BasicObject(std::initializer_list<value_type> init) {
        entries_.reserve(init.size());
        for (const value_type& kv : init) {
            set(kv.first, kv.second);
        }
    }

    template <typename InputIt>
    BasicObject(InputIt first, InputIt last) {
        for (; first != last; ++first) {
            set(first->first, first->second);
        }
    }

    // --- size -------------------------------------------------------------

    size_type size() const noexcept { return entries_.size(); }
    bool empty() const noexcept { return entries_.empty(); }

    void clear() noexcept {
        entries_.clear();
        buckets_.clear();
    }

    /** Sizes the entry vector. The index is sized when (and if) it is armed. */
    void reserve(size_type n) {
        entries_.reserve(n);
    }

    // --- iteration (WIRE ORDER) -------------------------------------------

    iterator begin() noexcept { return entries_.begin(); }
    iterator end() noexcept { return entries_.end(); }
    const_iterator begin() const noexcept { return entries_.begin(); }
    const_iterator end() const noexcept { return entries_.end(); }
    const_iterator cbegin() const noexcept { return entries_.cbegin(); }
    const_iterator cend() const noexcept { return entries_.cend(); }
    reverse_iterator rbegin() noexcept { return entries_.rbegin(); }
    reverse_iterator rend() noexcept { return entries_.rend(); }
    const_reverse_iterator rbegin() const noexcept { return entries_.rbegin(); }
    const_reverse_iterator rend() const noexcept { return entries_.rend(); }

    /** Positional access in wire order. Undefined behaviour past `size()`. */
    reference at_index(size_type i) { return entries_[i]; }
    const_reference at_index(size_type i) const { return entries_[i]; }

    /** Keys in wire order. */
    std::vector<std::string> keys() const {
        std::vector<std::string> out;
        out.reserve(entries_.size());
        for (const value_type& kv : entries_) out.push_back(kv.first);
        return out;
    }

    // --- lookup -----------------------------------------------------------

    /** O(1) average once indexed; a linear scan of at most 8 entries below that. */
    iterator find(const std::string& key) {
        const size_type at = locate(key);
        return at == npos ? entries_.end() : entries_.begin() + static_cast<std::ptrdiff_t>(at);
    }

    const_iterator find(const std::string& key) const {
        const size_type at = locate(key);
        return at == npos ? entries_.end() : entries_.begin() + static_cast<std::ptrdiff_t>(at);
    }

    size_type count(const std::string& key) const { return locate(key) == npos ? 0 : 1; }
    bool contains(const std::string& key) const { return locate(key) != npos; }

    V& at(const std::string& key) {
        const size_type at_ = locate(key);
        if (at_ == npos) throw std::out_of_range("boom::Object::at: no such key '" + key + "'");
        return entries_[at_].second;
    }

    const V& at(const std::string& key) const {
        const size_type at_ = locate(key);
        if (at_ == npos) throw std::out_of_range("boom::Object::at: no such key '" + key + "'");
        return entries_[at_].second;
    }

    // --- mutation ---------------------------------------------------------

    /**
     * Reference to the value under `key`, default-constructing and APPENDING
     * the entry when the key is new. An existing key keeps its position.
     *
     * NOTE (differs from std::map): this can reallocate, so any previously
     * obtained iterator, pointer or reference into this object is invalidated
     * by an insertion - the same rule as std::vector.
     */
    V& operator[](const std::string& key) {
        const size_type at = locate(key);
        if (at != npos) return entries_[at].second;
        appendNew(key, V());
        return entries_.back().second;
    }

    /** Assign, appending on first sight of the key. Returns *this for chaining. */
    BasicObject& set(const std::string& key, const V& value) {
        const size_type at = locate(key);
        if (at != npos) entries_[at].second = value;
        else appendNew(key, value);
        return *this;
    }

    BasicObject& set(const std::string& key, V&& value) {
        const size_type at = locate(key);
        if (at != npos) entries_[at].second = std::move(value);
        else appendNew(key, std::move(value));
        return *this;
    }

    /**
     * std::map-shaped insert: does NOT overwrite an existing key. `second` is
     * true when the entry was appended.
     */
    std::pair<iterator, bool> insert(const value_type& kv) {
        const size_type at = locate(kv.first);
        if (at != npos) return {entries_.begin() + static_cast<std::ptrdiff_t>(at), false};
        appendNew(kv.first, kv.second);
        return {entries_.end() - 1, true};
    }

    template <typename K, typename T>
    std::pair<iterator, bool> emplace(K&& key, T&& value) {
        std::string k(std::forward<K>(key));
        const size_type at = locate(k);
        if (at != npos) return {entries_.begin() + static_cast<std::ptrdiff_t>(at), false};
        appendNew(std::move(k), V(std::forward<T>(value)));
        return {entries_.end() - 1, true};
    }

    /** Overwrites an existing key in place, keeping its position. */
    std::pair<iterator, bool> insert_or_assign(const std::string& key, const V& value) {
        const size_type at = locate(key);
        if (at != npos) {
            entries_[at].second = value;
            return {entries_.begin() + static_cast<std::ptrdiff_t>(at), false};
        }
        appendNew(key, value);
        return {entries_.end() - 1, true};
    }

    /** Removes `key`, preserving the order of what remains. O(n). */
    size_type erase(const std::string& key) {
        const size_type at = locate(key);
        if (at == npos) return 0;
        eraseAt(at);
        return 1;
    }

    iterator erase(const_iterator pos) {
        auto offset = static_cast<size_type>(pos - entries_.cbegin());
        eraseAt(offset);
        return entries_.begin() + static_cast<std::ptrdiff_t>(offset);
    }

private:
    /**
     * Objects up to this many keys are searched linearly and carry no index at
     * all. JSON objects are overwhelmingly this small, and a scan of a
     * contiguous vector wins there on both time and allocations; wide rows
     * (the encodeTable / encodeColumnar case) cross the line and get O(1).
     */
    static constexpr size_type kIndexThreshold = 8;
    static constexpr size_type npos = static_cast<size_type>(-1);

    /** Free slot in `buckets_`. Also the cap on how many entries can be indexed. */
    static constexpr std::uint32_t kEmptySlot = 0xFFFFFFFFu;

    static size_type hashKey(const std::string& key) {
        return std::hash<std::string>{}(key);
    }

    /** Position of `key`, or npos. The ONE place the index invariant is read. */
    size_type locate(const std::string& key) const {
        if (buckets_.empty()) {
            for (size_type i = 0; i < entries_.size(); ++i) {
                if (entries_[i].first == key) return i;
            }
            return npos;
        }
        const size_type mask = buckets_.size() - 1;
        size_type slot = hashKey(key) & mask;
        for (;;) {
            const std::uint32_t entry = buckets_[slot];
            if (entry == kEmptySlot) return npos;
            if (entries_[entry].first == key) return entry;
            slot = (slot + 1) & mask;
        }
    }

    /** Appends a key known to be absent, arming the index once it is worth it. */
    template <typename K, typename T>
    void appendNew(K&& key, T&& value) {
        entries_.emplace_back(std::forward<K>(key), std::forward<T>(value));
        if (entries_.size() >= static_cast<size_type>(kEmptySlot)) {
            // Absurd, and unreachable with any real document, but an entry
            // index must fit in the bucket word - so stop indexing rather than
            // truncate one and return the wrong entry.
            buckets_.clear();
            return;
        }
        if (!buckets_.empty()) {
            if (entries_.size() * 2 > buckets_.size()) rebuildIndex();       // keep load < 0.5
            else bucketInsert(static_cast<std::uint32_t>(entries_.size() - 1));
        } else if (entries_.size() > kIndexThreshold) {
            rebuildIndex();
        }
    }

    /** Places one entry index into an already-sized `buckets_`. */
    void bucketInsert(std::uint32_t entry) {
        const size_type mask = buckets_.size() - 1;
        size_type slot = hashKey(entries_[entry].first) & mask;
        while (buckets_[slot] != kEmptySlot) slot = (slot + 1) & mask;
        buckets_[slot] = entry;
    }

    /** (Re)builds the flat index from `entries_`. One allocation, no nodes. */
    void rebuildIndex() {
        size_type capacity = 16;
        while (capacity < entries_.size() * 2) capacity <<= 1;
        buckets_.assign(capacity, kEmptySlot);
        for (size_type i = 0; i < entries_.size(); ++i) bucketInsert(static_cast<std::uint32_t>(i));
    }

    void eraseAt(size_type offset) {
        entries_.erase(entries_.begin() + static_cast<std::ptrdiff_t>(offset));
        // Every later entry shifted down, so every stored index is stale.
        // Erase is rare (BOOMCast field removal); rebuilding is the cheap way
        // to be certain the index still points where it says it does.
        if (!buckets_.empty()) rebuildIndex();
    }

    entries_type entries_;
    /** Open-addressed entry indices; EMPTY when the object is not indexed. */
    std::vector<std::uint32_t> buckets_;
};

/**
 * Order-INSENSITIVE, on purpose: two objects with the same entries in a
 * different order are equal, which is JSON value semantics and matches what
 * every cross-language harness in this repo asserts. Wire order is asserted on
 * bytes, never here. Keys are unique, so equal sizes plus a hit for every
 * left-hand key implies the reverse too.
 */
template <typename V>
inline bool operator==(const BasicObject<V>& a, const BasicObject<V>& b) {
    if (a.size() != b.size()) return false;
    for (const auto& kv : a) {
        auto it = b.find(kv.first);
        if (it == b.end() || !(it->second == kv.second)) return false;
    }
    return true;
}

template <typename V>
inline bool operator!=(const BasicObject<V>& a, const BasicObject<V>& b) {
    return !(a == b);
}

} // namespace boom

#endif // BOOM_ORDERED_OBJECT_HPP
