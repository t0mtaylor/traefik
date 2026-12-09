/*
 * cgroup_mem.h - the container memory limit (cgroup v2 / v1) and the flag-0x28 MEMORY BUDGET a
 * C server module sizes itself to. Plain C99, header-only (static inline), no server API, so
 * nginx, Apache and lighttpd read the limit and plan the budget with the SAME code.
 *
 * WHY (lead decision 2026-11-17): on M1, nginx with `worker_processes auto` (~10 workers) under
 * `docker run -m 2g` was OOM-killed (2 workers) once traffic arrived. The 0x28 snapshots are
 * shared copy-on-write (~869 MiB, type mask 15), but every worker also dirties a private copy of
 * the warm workspace (126-213 MiB after single requests), and every thread-pool encode lane holds
 * an arena plus body-sized buffers. The module now reads the limit in the parent BEFORE it loads
 * anything, computes
 *
 *     need = shared + master_anon + workers x (per_worker + per_worker_hx + per_worker_pool + cache)
 *            + lanes x per_lane + reserve
 *
 * and shrinks the per-worker cache, then the lanes, to fit. If not even ONE lane fits, 0x28 starts
 * OFF and the module says why, instead of being OOM-killed later.
 *
 *   uint64_t lim; const char *src;
 *   if (boom_cgroup_mem_limit(&lim, &src) == 1) ... limited to lim bytes (src = the file read)
 *
 * The terms (BOOM_MEM_MEAS_*) are MEASURED inputs, each naming its run; the table-derived ones come
 * from plugins/native/primed_budget_split.h. Where a measurement and a table bound disagree the
 * measurement wins (lead ruling 2026-11-22): the table's warm state (575 MiB) was NOT an upper bound
 * on a worker's growth (699 measured).
 */
#ifndef BOOM_CGROUP_MEM_H
#define BOOM_CGROUP_MEM_H

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define BOOM_MIB ((uint64_t) 1 << 20)

/* cgroup v2 (unified) and v1 (memory controller) limit files, relative to the root. */
#define BOOM_CGROUP_V2_MAX   "/sys/fs/cgroup/memory.max"
#define BOOM_CGROUP_V1_LIMIT "/sys/fs/cgroup/memory/memory.limit_in_bytes"
/* v1 reports "no limit" as PAGE_COUNTER_MAX x page size (9223372036854771712 on 4 KiB pages);
 * any value at or above this is treated as unlimited. */
#define BOOM_CGROUP_UNLIMITED_AT ((uint64_t) 1 << 60)

/* MEASURED terms (MiB), server-live-proof #52 (2026-11-22): nginx 1.27.3, libboom_lz ffi 13600, type
 * mask 15, the shipped conf (2 workers) at -m 4g, 4 small real 0x28 bodies on ONE keep-alive
 * connection (tools/ngx-mem-measure.sh). They replace the ffi-12600 BOOM_MEM_EST_* (869 shared /
 * 300 worker / 256 lane / 256 reserve), which #52 showed short: a 2 GiB container with 2 workers
 * reached cgroup current 2239 MiB after one worker served 4 requests.
 *   WORKER_MASTER  a worker's Private after traffic, WARM=master: 699 in #52, 248 in #55 - a
 *                  TWO-SAMPLE MAXIMUM, NOT an exhaustive bound. The spread is the config: #52 ran
 *                  with 2 encode slots, so two batch cache fills ran on a POOL thread (~451 of the
 *                  699); #55 had 1 slot, and with 1 slot no fill ever runs;
 *   WORKER_WORKER  the same, WARM=worker / prefault / off: 623 -> 854 (#52) / 628 (#55);
 *   WORKER_MARGIN  stated safety margin on either (a 4-body burst is not every workload);
 *   BASE_PER_PROC  everything else per nginx process: (idle anon 659 - warm 575 + current 1541 -
 *                  anon 659 - shmem 869) / 3 processes = 32.3 -> 33.
 * The snapshots (shmem 869 measured, 891 in the table) and the master's warm state come from the
 * generated table (plugins/native/primed_budget_split.h); the lane term is the table's one-thread
 * sum (arena at the collection ceiling + CM workspaces), a PROVISIONAL upper estimate until the
 * concurrent single-worker row measures it.
 * POOL-THREAD RESIDENCY (counted since 2026-11-22): a pool thread's 0x28 state is thread_local and
 * stays RESIDENT in its worker after a job until released. The slot semaphore bounds concurrency, not
 * residency. nginx releases after every pool job when release_size != 0 and <= the inline max (every
 * over-cap body and every fill), so per_worker_pool = 0 there; otherwise each worker counts
 * slots x one-thread bytes. Before this, a fill below release_size left ~451 MiB in its worker (#52)
 * and the plan under-counted by ~744 MiB at 4 GiB x 2 workers.
 * PER-THREAD TERM at ffi 13600: arena + ~118 MiB per CM v1 model the thread touched (an HTML-serving
 * thread touches all 4: ~575; CSS-only ~220); deep copies. Expected to SHRINK at ffi 13800 (copy-on-write
 * views, <= 3 per thread): re-measure then. */
#define BOOM_MEM_MEAS_WORKER_MASTER_MIB  699
#define BOOM_MEM_MEAS_WORKER_WORKER_MIB  854
#define BOOM_MEM_WORKER_MARGIN_MIB        64
#define BOOM_MEM_MEAS_BASE_PER_PROC_MIB   33

/* Parse one limit file: 1 = a limit (*out set), 0 = "max" / unlimited / unreadable. */
static inline int
boom_cgroup_read_limit_file(const char *path, uint64_t *out)
{
    char                buf[64];
    size_t              n;
    FILE               *f;
    char               *end;
    unsigned long long  v;

    f = fopen(path, "r");
    if (f == NULL) {
        return 0;
    }
    n = fread(buf, 1, sizeof(buf) - 1, f);
    fclose(f);
    buf[n] = '\0';
    while (n > 0 && (buf[n - 1] == '\n' || buf[n - 1] == ' ' || buf[n - 1] == '\t')) {
        buf[--n] = '\0';
    }
    if (n == 0) {
        return 0;
    }
    /* "max" (v2 unlimited) and any other non-number stop strtoull before the end; a negative
     * number wraps past the unlimited sentinel. */
    v = strtoull(buf, &end, 10);
    if (*end != '\0' || v == 0 || (uint64_t) v >= BOOM_CGROUP_UNLIMITED_AT) {
        return 0;
    }
    *out = (uint64_t) v;
    return 1;
}

/**
 * The memory limit under `root` ("" for the real filesystem; a directory for tests): cgroup v2
 * first, then v1. Returns 1 with *limit set and *source naming the file, or 0 when there is no
 * limit ("max", absent or unreadable) with *source "none".
 */
static inline int
boom_cgroup_mem_limit_at(const char *root, uint64_t *limit, const char **source)
{
    char  path[4096];

    *limit = 0;
    *source = "none";
    snprintf(path, sizeof(path), "%s%s", root, BOOM_CGROUP_V2_MAX);
    if (boom_cgroup_read_limit_file(path, limit)) {
        *source = BOOM_CGROUP_V2_MAX;
        return 1;
    }
    snprintf(path, sizeof(path), "%s%s", root, BOOM_CGROUP_V1_LIMIT);
    if (boom_cgroup_read_limit_file(path, limit)) {
        *source = BOOM_CGROUP_V1_LIMIT;
        return 1;
    }
    *limit = 0;
    return 0;
}

static inline int
boom_cgroup_mem_limit(uint64_t *limit, const char **source)
{
    return boom_cgroup_mem_limit_at("", limit, source);
}

/* The budget's inputs, all in bytes (0 limit = unlimited). */
typedef struct {
    uint64_t  limit;        /* the cgroup limit, 0 = unlimited */
    uint64_t  shared;       /* shared by every process (the 0x28 snapshots, shmem) */
    uint64_t  master_anon;  /* the parent's own resident state every worker inherits copy-on-write
                               (the master's warm workspaces + arena; 0 when it does not warm) */
    uint64_t  per_worker;   /* private per worker AFTER traffic, excluding its encode-once cache */
    uint64_t  per_worker_hx;/* per-worker lazy CM-HX workspaces (0 where nothing encodes coders 3/4) */
    uint64_t  per_worker_pool; /* per-worker RESIDENT pool-thread 0x28 state between jobs (0 when every
                                  pool job releases its thread) */
    uint64_t  per_lane;     /* one encode lane: arena + body + frame */
    uint64_t  cache_want;   /* the configured encode-once cache, per worker */
    uint64_t  reserve;      /* everything else */
    unsigned  workers;      /* worker processes (>= 1) */
    unsigned  lanes_want;   /* configured concurrent encode lanes, ALL workers (>= 1) */
} boom_mem_plan_in_t;

/* The plan. `why` is a static string:
 *   "unlimited"     no limit: everything as configured;
 *   "fits"          everything as configured fits;
 *   "reduced-cache" every lane fits, the per-worker cache is shrunk to fit;
 *   "reduced-lanes" fewer lanes (and possibly no cache) fit, at least one;
 *   "no-lane-fits"  not even one lane fits: 0x28 OFF. */
typedef struct {
    int         ppt_on;
    unsigned    lanes;
    uint64_t    cache;      /* per worker */
    uint64_t    need;       /* the total the plan commits to */
    const char *why;
} boom_mem_plan_t;

static inline void
boom_mem_plan(const boom_mem_plan_in_t *in, boom_mem_plan_t *out)
{
    uint64_t  workers = in->workers ? in->workers : 1;
    uint64_t  lanes = in->lanes_want ? in->lanes_want : 1;
#ifndef BOOM_MEM_TEST_MUTANT_NO_MASTER_ANON   /* TEST ONLY: make test-nginx-mem-plan's mutant drops it */
#ifndef BOOM_MEM_TEST_MUTANT_NO_POOL    /* TEST ONLY: the second mutant drops pool residency */
    uint64_t  pool = in->per_worker_pool;
#else
    uint64_t  pool = 0;
#endif
    uint64_t  fixed = in->shared + in->master_anon
                      + workers * (in->per_worker + in->per_worker_hx + pool) + in->reserve;
#else
    uint64_t  fixed = in->shared + workers * (in->per_worker + in->per_worker_hx + in->per_worker_pool)
                      + in->reserve;
#endif
    uint64_t  avail, fit;

    out->ppt_on = 1;
    out->lanes = (unsigned) lanes;
    out->cache = in->cache_want;
    out->need = fixed + lanes * in->per_lane + workers * in->cache_want;
    if (in->limit == 0) {
        out->why = "unlimited";
        return;
    }
    if (out->need <= in->limit) {
        out->why = "fits";
        return;
    }
    if (fixed + in->per_lane > in->limit) {
        out->ppt_on = 0;
        out->lanes = 0;
        out->cache = 0;
        out->need = fixed + in->per_lane;   /* what one lane would have needed */
        out->why = "no-lane-fits";
        return;
    }
    avail = in->limit - fixed;
    if (avail >= lanes * in->per_lane) {
        fit = (avail - lanes * in->per_lane) / workers;
        out->cache = fit < in->cache_want ? fit : in->cache_want;
        out->why = "reduced-cache";
    } else {
        lanes = in->per_lane ? avail / in->per_lane : lanes;
        if (lanes < 1) {
            lanes = 1;
        }
        fit = (avail - lanes * in->per_lane) / workers;
        out->lanes = (unsigned) lanes;
        out->cache = fit < in->cache_want ? fit : in->cache_want;
        out->why = "reduced-lanes";
    }
    out->need = fixed + (uint64_t) out->lanes * in->per_lane + workers * out->cache;
}

#endif /* BOOM_CGROUP_MEM_H */
