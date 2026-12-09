/*
 * boom_tcache.h - the encode-once cache for routed web-text frames (flag 0x28 and its
 * fallbacks), as plain C with no server dependency so it is unit-testable on its own
 * (integrations/servers/nginx/unit/boom_tcache_test.c). SHARED by the C server modules
 * (moved here from integrations/servers/nginx/src on 2026-11-17): included by exactly one
 * translation unit of each (ngx_http_boom_filter_module.c, Apache's mod_boom.c); everything
 * is static.
 *
 * NOT THREAD-SAFE, by design: one instance per process, and the caller serialises every call.
 * nginx: one per worker, used only from the worker's event-loop thread (a thread pool result
 * is inserted from the completion handler, never from the pool thread). Apache (threaded
 * MPMs): one per child process, every call under the child's cache mutex.
 *
 * WHAT AN ENTRY IS KEYED ON, and why each part is there:
 *   - sha256 of the body (32 bytes) and the body length. A hit compares ALL 32 bytes and the
 *     length; there is no truncated-hash or length-only shortcut.
 *   - a SCOPE string the caller builds from SERVER-SIDE identities only (virtual server,
 *     location, 0x28 type, the response's ETag / Last-Modified). An entry is never shared
 *     across virtual servers or locations, so one tenant cannot learn whether another
 *     tenant's body was served (cache-oracle fix). RULE FOR EVERY USER OF THIS CACHE: never
 *     put a raw request header (Host included) into the scope - each distinct client value
 *     would create a new entry, evict real ones and force a fresh encode per request.
 *
 * HASH-FLOODING RESISTANCE:
 *   - the bucket comes from the already-computed sha256, mixed with a per-process random
 *     secret (splitmix64), never from attacker-chosen strings such as the URI or ETag; a
 *     client cannot aim bodies at one bucket without knowing the secret;
 *   - every bucket chain is capped (max_chain): inserting into a full chain first evicts
 *     that chain's least recently used entry, so a chain can never grow past the cap;
 *   - the number of entries is capped (max_entries) as well as their bytes (cap);
 *   - bucket chains are doubly linked (hprev), so unlink is O(1).
 */
#ifndef BOOM_TCACHE_H
#define BOOM_TCACHE_H

#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#define BOOM_TCACHE_BUCKETS      4096   /* power of 2 */
#define BOOM_TCACHE_MAX_CHAIN    8
#define BOOM_TCACHE_MAX_ENTRIES  16384

typedef struct boom_tcache_entry_s  boom_tcache_entry_t;

struct boom_tcache_entry_s {
    boom_tcache_entry_t  *hprev;     /* bucket chain, doubly linked */
    boom_tcache_entry_t  *hnext;
    boom_tcache_entry_t  *lprev;     /* LRU list: head = most recently used */
    boom_tcache_entry_t  *lnext;
    uint64_t              tick;      /* last use, for the per-chain LRU on overflow */
    uint32_t              bucket;
    uint8_t               sha[32];
    size_t                body_len;
    size_t                scope_len;
    unsigned char        *scope;     /* stored right after the struct */
    unsigned char        *frame;
    size_t                frame_len;
    size_t                cost;
    const char           *engine;    /* static string owned by the caller */
    unsigned              fallback;  /* caller's fallback cause code */
    unsigned              streaming;
    /* CACHE-FILL state (the caller's code; 0 = none). insert() resets it to 0; the caller
     * sets it with boom_tcache_set_fill(). The cache itself never reads it. */
    unsigned              fill;
    int64_t               fill_dec_us;    /* measured decode of the batch frame, -1 = none */
    int64_t               fill_budget_us; /* the rule's decode budget, -1 = none */
    size_t                fill_other_len; /* size of the frame NOT stored, 0 = none */
};

typedef struct {
    boom_tcache_entry_t  *buckets[BOOM_TCACHE_BUCKETS];
    unsigned              chain[BOOM_TCACHE_BUCKETS];
    boom_tcache_entry_t  *head;
    boom_tcache_entry_t  *tail;
    size_t                bytes;
    size_t                cap;          /* byte cap; 0 = cache off */
    size_t                entries;
    size_t                max_entries;
    unsigned              max_chain;
    uint64_t              secret;
    uint64_t              tick;
    uint64_t              hits, misses, evictions, chain_evictions;
} boom_tcache_t;

static uint64_t
boom_tcache_mix(uint64_t x)
{
    x += 0x9e3779b97f4a7c15ULL;
    x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9ULL;
    x = (x ^ (x >> 27)) * 0x94d049bb133111ebULL;
    return x ^ (x >> 31);
}

static void
boom_tcache_init(boom_tcache_t *c, size_t cap, uint64_t secret)
{
    memset(c, 0, sizeof(*c));
    c->cap = cap;
    c->max_entries = BOOM_TCACHE_MAX_ENTRIES;
    c->max_chain = BOOM_TCACHE_MAX_CHAIN;
    c->secret = secret;
}

/** Bucket of a body: from its sha256 and the per-process secret only. */
static uint32_t
boom_tcache_bucket(const boom_tcache_t *c, const uint8_t sha[32])
{
    uint64_t v = 0;
    int      i;

    for (i = 0; i < 8; i++) {
        v = (v << 8) | sha[i];
    }
    return (uint32_t) (boom_tcache_mix(v ^ c->secret) & (BOOM_TCACHE_BUCKETS - 1));
}

static void
boom_tcache_remove(boom_tcache_t *c, boom_tcache_entry_t *e)
{
    if (e->hprev) {
        e->hprev->hnext = e->hnext;
    } else {
        c->buckets[e->bucket] = e->hnext;
    }
    if (e->hnext) {
        e->hnext->hprev = e->hprev;
    }
    c->chain[e->bucket]--;

    if (e->lprev) {
        e->lprev->lnext = e->lnext;
    } else {
        c->head = e->lnext;
    }
    if (e->lnext) {
        e->lnext->lprev = e->lprev;
    } else {
        c->tail = e->lprev;
    }
    c->bytes -= e->cost;
    c->entries--;
    free(e->frame);
    free(e);
}

static int
boom_tcache_same(const boom_tcache_entry_t *e, const uint8_t sha[32], size_t body_len,
    const unsigned char *scope, size_t scope_len)
{
    return e->body_len == body_len && e->scope_len == scope_len
        && memcmp(e->sha, sha, 32) == 0
        && memcmp(e->scope, scope, scope_len) == 0;
}

static boom_tcache_entry_t *
boom_tcache_lookup(boom_tcache_t *c, const uint8_t sha[32], size_t body_len,
    const unsigned char *scope, size_t scope_len, uint32_t bucket)
{
    boom_tcache_entry_t  *e;

    for (e = c->buckets[bucket]; e != NULL; e = e->hnext) {
        if (boom_tcache_same(e, sha, body_len, scope, scope_len)) {
            return e;
        }
    }
    return NULL;
}

/** Find an entry; a hit becomes the most recently used. NULL = miss. Counts both. */
static boom_tcache_entry_t *
boom_tcache_find(boom_tcache_t *c, const uint8_t sha[32], size_t body_len,
    const unsigned char *scope, size_t scope_len)
{
    boom_tcache_entry_t  *e;

    if (c->cap == 0) {
        return NULL;
    }
    e = boom_tcache_lookup(c, sha, body_len, scope, scope_len, boom_tcache_bucket(c, sha));
    if (e == NULL) {
        c->misses++;
        return NULL;
    }
    c->hits++;
    e->tick = ++c->tick;
    if (e != c->head) {
        e->lprev->lnext = e->lnext;
        if (e->lnext) {
            e->lnext->lprev = e->lprev;
        } else {
            c->tail = e->lprev;
        }
        e->lprev = NULL;
        e->lnext = c->head;
        c->head->lprev = e;
        c->head = e;
    }
    return e;
}

/** Find an entry WITHOUT counting a hit or touching its LRU position (cache-fill bookkeeping). */
static boom_tcache_entry_t *
boom_tcache_peek(boom_tcache_t *c, const uint8_t sha[32], size_t body_len,
    const unsigned char *scope, size_t scope_len)
{
    if (c->cap == 0) {
        return NULL;
    }
    return boom_tcache_lookup(c, sha, body_len, scope, scope_len, boom_tcache_bucket(c, sha));
}

/** Record a cache-fill outcome on an entry (see the fill fields of boom_tcache_entry_t). */
static void
boom_tcache_set_fill(boom_tcache_entry_t *e, unsigned fill, int64_t dec_us, int64_t budget_us,
    size_t other_len)
{
    e->fill = fill;
    e->fill_dec_us = dec_us;
    e->fill_budget_us = budget_us;
    e->fill_other_len = other_len;
}

/**
 * Store a copy of `frame` (0 = cached, -1 = not cached: cache off, too large, out of memory).
 * An existing entry for the same key is replaced. Eviction order: the chain's own LRU entry
 * when the chain is full, then the global LRU tail until the entry and byte caps both fit.
 */
static int
boom_tcache_insert(boom_tcache_t *c, const uint8_t sha[32], size_t body_len,
    const unsigned char *scope, size_t scope_len, const unsigned char *frame,
    size_t frame_len, const char *engine, unsigned fallback, unsigned streaming)
{
    boom_tcache_entry_t  *e, *x, *old;
    uint32_t              b;
    size_t                cost;

    cost = sizeof(boom_tcache_entry_t) + scope_len + frame_len;
    if (c->cap == 0 || frame_len == 0 || cost > c->cap / 2) {
        return -1;
    }
    b = boom_tcache_bucket(c, sha);

    e = boom_tcache_lookup(c, sha, body_len, scope, scope_len, b);
    if (e != NULL) {
        boom_tcache_remove(c, e);
    }

    while (c->chain[b] >= c->max_chain) {
        old = c->buckets[b];
        for (x = old; x != NULL; x = x->hnext) {
            if (x->tick < old->tick) {
                old = x;
            }
        }
        boom_tcache_remove(c, old);
        c->chain_evictions++;
    }
    while (c->tail != NULL && (c->bytes + cost > c->cap || c->entries >= c->max_entries)) {
        boom_tcache_remove(c, c->tail);
        c->evictions++;
    }

    e = (boom_tcache_entry_t *) malloc(sizeof(boom_tcache_entry_t) + scope_len);
    if (e == NULL) {
        return -1;
    }
    e->frame = (unsigned char *) malloc(frame_len);
    if (e->frame == NULL) {
        free(e);
        return -1;
    }
    memcpy(e->frame, frame, frame_len);
    e->scope = (unsigned char *) (e + 1);
    memcpy(e->scope, scope, scope_len);
    e->scope_len = scope_len;
    memcpy(e->sha, sha, 32);
    e->body_len = body_len;
    e->bucket = b;
    e->frame_len = frame_len;
    e->cost = cost;
    e->engine = engine;
    e->fallback = fallback;
    e->streaming = streaming ? 1 : 0;
    boom_tcache_set_fill(e, 0, -1, -1, 0);
    e->tick = ++c->tick;

    e->hprev = NULL;
    e->hnext = c->buckets[b];
    if (e->hnext) {
        e->hnext->hprev = e;
    }
    c->buckets[b] = e;
    c->chain[b]++;

    e->lprev = NULL;
    e->lnext = c->head;
    if (c->head) {
        c->head->lprev = e;
    } else {
        c->tail = e;
    }
    c->head = e;
    c->bytes += cost;
    c->entries++;
    return 0;
}

/** Parse 64 hex digits into 32 bytes; 0 on success. */
static int
boom_tcache_unhex(const char *hex, uint8_t out[32])
{
    int i, hi, lo;

    for (i = 0; i < 32; i++) {
        hi = hex[2 * i]; lo = hex[2 * i + 1];
        hi = (hi >= '0' && hi <= '9') ? hi - '0' : (hi >= 'a' && hi <= 'f') ? hi - 'a' + 10 : -1;
        lo = (lo >= '0' && lo <= '9') ? lo - '0' : (lo >= 'a' && lo <= 'f') ? lo - 'a' + 10 : -1;
        if (hi < 0 || lo < 0) {
            return -1;
        }
        out[i] = (uint8_t) ((hi << 4) | lo);
    }
    return 0;
}

#endif /* BOOM_TCACHE_H */
