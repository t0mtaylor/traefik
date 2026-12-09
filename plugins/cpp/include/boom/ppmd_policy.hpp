/**
 * BOOM PPMd Text (flag 0x1B) INLINE-ENCODE DoS POLICY — single source of truth.
 *
 * The server/proxy fleet (nginx, Apache, lighttpd, LiteSpeed, Varnish) runs the
 * PPMd var.H encoder INLINE in the request path. Two DoS policies bound that,
 * and before 2026-11-12 each of the five carried its OWN copy of both — five
 * copies of one policy. This header is the one definition they now share:
 *
 *   1. memcode_for(len): scale the PPMd model arena to the body, so peak
 *      allocation tracks the body instead of a fixed 64 MiB per request. The
 *      smallest memCode (0..3 -> 16/32/64/128 MiB) whose arena is >= ~8x len.
 *      For the <=256 KiB inline band (the only band offered to PPMd) this is
 *      ALWAYS 0 (16 MiB), byte-identical to the former fixed memCode 2 on the
 *      real >=10 KB corpus, so the compression ratio and the brotli win are
 *      unchanged. The whole fleet uses this one mapping, so the emitted frame
 *      (params byte included) stays byte-identical across servers.
 *
 *   2. a PER-PROCESS concurrency gate: each inline encode holds a model arena,
 *      so N simultaneous encodes would sum to N*arena. The gate caps the number
 *      in flight (default 2); over the cap try_acquire() returns false and the
 *      caller keeps its next-smallest candidate (streaming-lz). ONE counter per
 *      process — a multi-process server (apache prefork, litespeed workers) has
 *      one counter per worker. A cross-process bound would need shared memory
 *      and is deliberately OUT OF SCOPE.
 *
 * HOW THE FIVE REACH THIS ONE DEFINITION. The four C server modules compile the
 * BOOM headers directly (header-only C++; they do NOT link libboom_lz.so), so
 * their C++ wrappers call boom::ppmd::* here. Varnish links libboom_lz.so, so it
 * calls the C ABI re-exports boom_ppmd_memcode_for / boom_ppmd_gate_try_acquire /
 * boom_ppmd_gate_release (plugins/native/boom_lz_ffi.cpp, boom_ffi_version
 * 12000), which forward to this header. Either way there is exactly one source
 * definition of each policy.
 */
#ifndef BOOM_PPMD_POLICY_HPP
#define BOOM_PPMD_POLICY_HPP

#include <atomic>
#include <cstddef>

namespace boom {
namespace ppmd {

// memCode 0..3 -> {16,32,64,128} MiB model arena, in BYTES. Shared by the
// encoder (mem_size passed to ppmd7_encode_alloc) and the frozen params byte.
inline unsigned mem_size_bytes(int memCode) {
    static const unsigned MIB[4] = { 16u, 32u, 64u, 128u };
    return MIB[memCode & 0x03] << 20;
}

// Smallest memCode whose arena is >= ~8x len. See the file header for why this
// is memCode 0 for every body the servers actually offer to PPMd (<=256 KiB).
inline int memcode_for(std::size_t len) {
    if (len <= static_cast<std::size_t>(2u << 20)) return 0;   // 16 MiB >= 8*len
    if (len <= static_cast<std::size_t>(4u << 20)) return 1;   // 32 MiB
    if (len <= static_cast<std::size_t>(8u << 20)) return 2;   // 64 MiB
    return 3;                                                   // 128 MiB
}

#ifndef BOOM_PPMD_MAX_CONCURRENT
#define BOOM_PPMD_MAX_CONCURRENT 2
#endif

// One atomic counter per process (function-local static => a single instance
// across every translation unit that includes this header within one module /
// one loaded .so).
inline std::atomic<int>& gate_counter() {
    static std::atomic<int> active{0};
    return active;
}

// try_acquire: returns true when the caller is admitted (and has been counted;
// it MUST pair with exactly one release). Returns false when over the cap — in
// which case the count is already balanced, so the caller does NOT release.
inline bool gate_try_acquire() {
    if (gate_counter().fetch_add(1, std::memory_order_acq_rel) < BOOM_PPMD_MAX_CONCURRENT) {
        return true;
    }
    gate_counter().fetch_sub(1, std::memory_order_acq_rel);
    return false;
}

inline void gate_release() {
    gate_counter().fetch_sub(1, std::memory_order_acq_rel);
}

// RAII admission guard for the C++ wrappers: ok == admitted. Releases exactly
// when it acquired, so a declined guard is a no-op at scope exit.
struct GateGuard {
    bool ok;
    GateGuard() : ok(gate_try_acquire()) {}
    ~GateGuard() { if (ok) gate_release(); }
    GateGuard(const GateGuard&) = delete;
    GateGuard& operator=(const GateGuard&) = delete;
};

}  // namespace ppmd
}  // namespace boom

#endif  // BOOM_PPMD_POLICY_HPP
