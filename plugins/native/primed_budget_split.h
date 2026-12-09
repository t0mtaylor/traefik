/* primed_budget_split.h - the 0x28 primed-model memory terms, SPLIT, from the generated table.
 *
 * boom_primed_server_cap_bytes2(mask, 0, 0, 0, 0) (ffi >= 13600) returns one sum:
 *   snapshots (PPMd + CM v1) + CM-HX snapshots + one build transient.
 * A server memory planner needs the parts separately: a process that never encodes or decodes
 * CM-HX (coders 3/4) never builds an HX snapshot, and the master's main thread keeps its WARM
 * state (one CM v1 workspace per CM model + one PPMd arena) for as long as it lives, which the
 * zero-thread cap does not count at all. This header computes the parts from the SAME generated
 * table (primed_budget_table.h, regenerated with the dictionary set) with the SAME arithmetic as
 * serverCapBytes2 / arenaResident in primed_ppmd_text.hpp. It is C so the server modules can
 * include it without a library call.
 *
 * It is a second copy of that arithmetic ON PURPOSE (no ffi 13600 export returns the parts), and
 * it is pinned: test_primed_budget_split.c (make test-budget-split) asserts, for every type mask
 * 1..15, that
 *   snapshots + hx + transient                == boom_primed_server_cap_bytes2(m, 0, 0, 0, 0)
 *   warm_ws + warm_arena + hx                 == cap2(m, 0, 0, 1, 0) - cap2(m, 0, 0, 0, 0)
 * against the BUILT library, so either side changing turns it red. Superseded by the four-way
 * split export requested for cap3; delete this header when that lands.
 */
#ifndef BOOM_PRIMED_BUDGET_SPLIT_H
#define BOOM_PRIMED_BUDGET_SPLIT_H
#include <stdint.h>
#include "primed_budget_table.h"

typedef struct {
    uint64_t snapshots;   /* PPMd + CM v1 snapshots in the mask (built by the prime, shared copy-on-write) */
    uint64_t hx;          /* CM-HX snapshots in the mask (built lazily, only by a coder-3/4 encode or decode) */
    uint64_t transient;   /* one build transient: the largest arenaResident(memMiB, 0) of a PPMd entry */
    uint64_t warm_ws;     /* one thread's CM v1 workspaces: one per CM v1 model in the mask */
    uint64_t warm_arena;  /* one thread's PPMd arena at stream length 0 (== transient) */
} boom_primed_split_t;

/* arenaResident(memMiB, streamLen) of primed_ppmd_text.hpp: min(arena, base + growth x len). */
static inline uint64_t
boom_primed_arena_resident_bytes(unsigned mem_mib, uint64_t stream_len)
{
    unsigned i;
    for (i = 0; i < BOOM_PRIMED_ARENA_RESIDENT_N; i++) {
        const boom_primed_arena_resident *r = &BOOM_PRIMED_ARENA_RESIDENT[i];
        if (r->mem_mib == mem_mib) {
            uint64_t arena = (uint64_t) mem_mib << 20, base = r->resident_base, g = r->growth_per_byte, v;
            if (stream_len && g && stream_len > (arena - (base < arena ? base : arena)) / g) {
                return arena;
            }
            v = base + g * stream_len;
            return v < arena ? v : arena;
        }
    }
    return (uint64_t) mem_mib << 20;   /* not in the table: the virtual size, as the library does */
}

static inline void
boom_primed_split(unsigned type_mask, boom_primed_split_t *o)
{
    unsigned i;
    o->snapshots = o->hx = o->transient = o->warm_ws = o->warm_arena = 0;
    for (i = 0; i < BOOM_PRIMED_CHARGES_N; i++) {
        const boom_primed_charge *c = &BOOM_PRIMED_CHARGES[i];
        if (!(c->type_bits & type_mask)) {
            continue;
        }
        if (c->kind == BOOM_PRIMED_KIND_PPMD) {
            uint64_t t0 = boom_primed_arena_resident_bytes((unsigned) (c->arena >> 20), 0);
            o->snapshots += c->bytes;
            if (t0 > o->transient) {
                o->transient = t0;
            }
        } else if (c->kind == BOOM_PRIMED_KIND_CM_V1) {
            o->snapshots += c->bytes;
            o->warm_ws += c->bytes;
        } else {
#ifndef BOOM_PRIMED_SPLIT_TEST_MUTANT   /* TEST ONLY: the mutant drops HX; make test-budget-split must go red */
            o->hx += c->bytes;
#endif
        }
    }
    o->warm_arena = o->transient;
}

/* One 0x28 encode THREAD (a pool / lane thread, or the main thread) at stream length `stream_len`:
 * its PPMd arena (the largest arenaResident(memMiB, stream_len) in the mask) + one CM v1 workspace per
 * CM model in the mask. Excludes CM-HX workspaces (a server that never encodes coders 3/4 never makes
 * one). Pinned: boom_primed_thread_bytes(m, L) + hx == cap2(m, 1, L, 0, 0) - cap2(m, 0, 0, 0, 0). */
static inline uint64_t
boom_primed_thread_bytes(unsigned type_mask, uint64_t stream_len)
{
    boom_primed_split_t s;
    uint64_t arena = 0;
    unsigned i;
    for (i = 0; i < BOOM_PRIMED_CHARGES_N; i++) {
        const boom_primed_charge *c = &BOOM_PRIMED_CHARGES[i];
        if ((c->type_bits & type_mask) && c->kind == BOOM_PRIMED_KIND_PPMD) {
            uint64_t a = boom_primed_arena_resident_bytes((unsigned) (c->arena >> 20), stream_len);
            if (a > arena) {
                arena = a;
            }
        }
    }
    boom_primed_split(type_mask, &s);
    return arena + s.warm_ws;
}

#endif /* BOOM_PRIMED_BUDGET_SPLIT_H */
