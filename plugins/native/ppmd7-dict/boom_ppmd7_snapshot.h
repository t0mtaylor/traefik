/* boom_ppmd7_snapshot.h -- primed-model SNAPSHOTS for the shared Ppmd7 var.H engine.
 *
 * Delta over plugins/native/ppmd7/ (the ONE shared engine) and the priming driver in
 * boom_ppmd7_dict.c. Priming a 2 MiB preset dictionary costs ~200 ms of model updates
 * per call; a snapshot builds the primed model ONCE per process and every later encode
 * or decode restores it with a memcpy of only the arena regions the model actually uses
 * (the text area and the two unit regions), then rebases the struct's raw pointers.
 *
 * The Ppmd7 model stores every internal reference as a 32-bit offset from Base (the
 * engine is built without PPMD_32BIT), so the arena is position-independent apart from
 * the eight Byte* / context pointers held in the CPpmd7 struct itself.
 *
 * Byte-exactness contract: ppmd7_snap_encode(snap(dict), x) == ppmd7_encode_primed(dict, x)
 * and ppmd7_snap_decode inverts both. Verified by test_primed_ppmd_text (plugins/native).
 *
 * Used by BOOM wire flag 0x28 (primed PPMd text). See
 * docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md.
 */
#ifndef BOOM_PPMD7_SNAPSHOT_H
#define BOOM_PPMD7_SNAPSHOT_H

#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct boom_ppmd7_snap boom_ppmd7_snap;

/* Build a primed model: Ppmd7_Init(order) on a mem_size arena, then warm it on `dict`
 * exactly as ppmd7_encode_primed does. dict_len may be 0 (a cold snapshot). Returns NULL
 * on bad parameters or allocation failure. */
boom_ppmd7_snap *ppmd7_snap_build(unsigned order, unsigned mem_size,
                                  const unsigned char *dict, size_t dict_len);
void ppmd7_snap_free(boom_ppmd7_snap *s);

/* Bytes of arena actually copied per restore (resident cost of the snapshot). */
size_t ppmd7_snap_used_bytes(const boom_ppmd7_snap *s);
/* TEST ONLY: digest of the master model header + its whole arena (diagnosis builds, BOOM_PPT_TEST_DIGEST). */
unsigned long long ppmd7_snap_digest(const boom_ppmd7_snap *s);
unsigned ppmd7_snap_order(const boom_ppmd7_snap *s);
unsigned ppmd7_snap_mem(const boom_ppmd7_snap *s);
/* 1 when the arena lives in a read-only shared mapping and restores can be copy-on-write
 * views (see boom_ppmd7_snapshot.c; BOOM_PPMD_SNAPSHOT_RESTORE=memcpy disables it). */
int ppmd7_snap_is_shared(const boom_ppmd7_snap *s);
/* Read-touch the snapshot's used arena pages (shared or not) so they are mapped in this process
 * without being copied; returns the pages touched. See boom_primed_text_prefault. */
size_t ppmd7_snap_prefault(const boom_ppmd7_snap *s);

/* Optional caller-owned WORKSPACE: a reusable working arena. Restoring into a warm
 * workspace costs one memcpy of the used regions and no page faults; without one, every
 * call mallocs (and faults in) a fresh arena. A workspace is NOT thread-safe: give each
 * thread its own. Release with ppmd7_ws_free. */
typedef struct { unsigned char *mem; size_t cap; } boom_ppmd7_ws;
void ppmd7_ws_free(boom_ppmd7_ws *ws);
/* Restore the snapshot into the workspace by COPY (never a copy-on-write view), so its arena is
 * allocated and its pages are resident before the thread takes traffic. 0 ok, -1 error. */
int ppmd7_snap_warm_ws(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws);

/* Encode `in` from the snapshot state. *out is malloc'd (release with ppmd7_free), the
 * payload stream only. max_out = abort-early ceiling (0 = unbounded). 0 ok, -1 error. */
int ppmd7_snap_encode(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                      const unsigned char *in, size_t in_len,
                      unsigned char **out, size_t *out_len, size_t max_out);

/* Decode exactly out_length bytes into the CALLER's buffer `out` (capacity >= out_length).
 * The caller has already charged out_length against the frame's amplification budget.
 * Returns 0 ok, -1 data error / alloc failure. Never writes past out_length. */
int ppmd7_snap_decode(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                      const unsigned char *in, size_t in_len,
                      size_t out_length, unsigned char *out);

/* Growth-enforcing forms (the 0x28 primed-model memory cap). After the restore and after EVERY symbol the
 * model's used arena bytes are compared with `granted`; above it, grow(ctx, need, &granted) must raise
 * granted to >= need (it reserves the delta under the caller's budget) or return nonzero, which stops the
 * stream: return -3, nothing more is allocated. The charge is therefore never exceeded by more than ONE
 * symbol's allocation. grow NULL = no enforcement (the plain functions above). *hw_out (optional) = the
 * high-water used bytes of the call (monotonic; the restored model included). */
typedef int (*boom_ppmd7_grow_fn)(void *ctx, size_t need, size_t *granted);
int ppmd7_snap_decode_ex(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                         const unsigned char *in, size_t in_len,
                         size_t out_length, unsigned char *out,
                         boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out);
/* As ppmd7_snap_decode_ex, and *consumed (optional) = the payload bytes the range decoder read (an
 * exact-consume caller - 0x28 layout 3 and BOOM TINY - refuses *consumed != in_len as trailing bytes). */
int ppmd7_snap_decode_ex_c(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                           const unsigned char *in, size_t in_len,
                           size_t out_length, unsigned char *out,
                           boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out,
                           size_t *consumed);
int ppmd7_snap_encode_ex(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                         const unsigned char *in, size_t in_len,
                         unsigned char **out, size_t *out_len, size_t max_out,
                         boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_PPMD7_SNAPSHOT_H */
