/* make test-budget-split: primed_budget_split.h against the BUILT libboom_lz, every type mask 1..15.
 *   snapshots + hx + transient == boom_primed_server_cap_bytes2(m, 0, 0, 0, 0)
 *   warm_ws + warm_arena + hx  == cap2(m, 0, 0, 1, 0) - cap2(m, 0, 0, 0, 0)
 * Exit 0 only when all 60 equalities hold (+ one heavy thread at 64 KiB and 16 MiB). The mutant (-DBOOM_PRIMED_SPLIT_TEST_MUTANT, drops HX)
 * must exit non-zero; the Makefile target fails if it does not. */
#include <stdio.h>
#include "primed_budget_split.h"

extern int boom_ffi_version(void);
extern unsigned long long boom_primed_server_cap_bytes2(unsigned int type_mask, unsigned int heavy_threads,
                                                        unsigned long long heavy_max_stream, unsigned int light_threads,
                                                        unsigned long long light_max_stream);

int main(void)
{
    unsigned m;
    int bad = 0, ffi = boom_ffi_version();

    if (ffi < 13600) {
        printf("FAIL libboom_lz ffi %d < 13600: no boom_primed_server_cap_bytes2 to pin against\n", ffi);
        return 1;
    }
    for (m = 1; m <= 15; m++) {
        boom_primed_split_t s;
        unsigned long long z = boom_primed_server_cap_bytes2(m, 0, 0, 0, 0);
        unsigned long long l = boom_primed_server_cap_bytes2(m, 0, 0, 1, 0);
        uint64_t h0, h1;
        boom_primed_split(m, &s);
        h0 = s.snapshots + s.hx + s.transient;
        h1 = s.warm_ws + s.warm_arena + s.hx;
        if (z == 0 || h0 != z) { printf("FAIL mask %2u zero-thread: header %llu != cap2 %llu\n", m, (unsigned long long) h0, z); bad++; }
        if (l < z || h1 != l - z) { printf("FAIL mask %2u one light thread: header %llu != cap2 delta %llu\n", m, (unsigned long long) h1, l - z); bad++; }
        {
            static const unsigned long long lens[] = { 65536ULL, 16777216ULL };
            unsigned k;
            for (k = 0; k < 2; k++) {
                unsigned long long t = boom_primed_server_cap_bytes2(m, 1, lens[k], 0, 0);
                uint64_t th = boom_primed_thread_bytes(m, lens[k]) + s.hx;
                if (t < z || th != t - z) {
                    printf("FAIL mask %2u one heavy thread at %llu B: header %llu != cap2 delta %llu\n", m, lens[k],
                           (unsigned long long) th, t - z);
                    bad++;
                }
            }
        }
        printf("%s mask %2u: snapshots %llu MiB, hx %llu MiB, transient %llu MiB, warm ws %llu MiB + arena %llu MiB (cap2 zero %llu MiB)\n",
               (h0 == z && h1 == l - z) ? "ok  " : "FAIL", m,
               (unsigned long long) (s.snapshots >> 20), (unsigned long long) (s.hx >> 20), (unsigned long long) (s.transient >> 20),
               (unsigned long long) (s.warm_ws >> 20), (unsigned long long) (s.warm_arena >> 20), z >> 20);
    }
    printf("%s primed_budget_split.h vs libboom_lz ffi %d: %d mismatch(es) over masks 1..15\n", bad ? "FAIL" : "ok  ", ffi, bad);
    return bad ? 1 : 0;
}
