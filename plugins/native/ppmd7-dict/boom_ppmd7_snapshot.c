/* boom_ppmd7_snapshot.c -- primed-model snapshots over the shared Ppmd7 engine.
 * See boom_ppmd7_snapshot.h for the contract. Written for BOOM (not from the LZMA SDK).
 *
 * Arena layout (Ppmd7.c RestartModel / AllocUnitsRare / GlueFreeBlocks):
 *   [Base, Text)                       alignment pad + successor text (grows up)
 *   [UnitsStart, LoUnit)               units allocated upward (UnitsStart may move DOWN
 *                                      into the text gap via AllocUnitsRare)
 *   [HiUnit, Base+AlignOffset+Size+12) contexts allocated downward + the GlueFreeBlocks
 *                                      sentinel node in the UNIT_SIZE tail
 * Bytes in (Text, UnitsStart) and (LoUnit, HiUnit) are never read before the engine
 * writes them (the SDK itself mallocs the arena uninitialised), so copying the three
 * used regions reproduces the model exactly. Every reference INSIDE the arena is a
 * 32-bit offset from Base; only the struct's own pointers need rebasing.
 */
#if defined(__linux__) && !defined(_GNU_SOURCE)
#define _GNU_SOURCE 1  /* memfd_create */
#endif
#include "boom_ppmd7_snapshot.h"
#include "boom_ppmd7.h"
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "Ppmd7.h"

/* ---- COPY-ON-WRITE RESTORE (2026-11-16) ------------------------------------------------
 * Profiled: ~47% of a small-input 0x28 encode was the memcpy of the used regions (50-120 MB)
 * in restore(), paid once per primed PPMd candidate. Where the platform has anonymous shared
 * memory, the primed arena now lives in ONE shared mapping (memfd on Linux, an immediately
 * unlinked shm_open object on macOS), made read-only (PROT_READ) after it is written so any
 * write to the pristine image faults instead of corrupting it. A restore maps a PRIVATE
 * copy-on-write view of it: O(pages the stream writes), not O(snapshot), and untouched pages
 * stay shared (with every forked server worker, too). Output is byte-identical by
 * construction: the view starts from the same bytes the memcpy produced.
 * POSITION INDEPENDENCE: every reference INSIDE the arena is a 32-bit offset from Base
 * (the engine is built without PPMD_32BIT, asserted below), so a view at any address is
 * valid once the struct's own pointers are rebased, exactly as the memcpy path does.
 * BOOM_PPMD_SNAPSHOT_RESTORE=memcpy forces the old path (A/B); BOOM_PPMD_COW_MAX_INPUT=<n>
 * restricts copy-on-write to streams of at most n bytes. Windows and any platform without
 * shared anonymous memory always use memcpy.
 * DEFAULT n = 4096, MEASURED 2026-11-17 (real-world-content, one primed encode + decode, min of
 * 7; restore_bench): the view costs one 4 KiB fault per page the stream touches, the memcpy into
 * the thread's warm arena costs a copy of the used regions and no faults. Linux arm64 (M1, Docker,
 * THP always): 2-4 KiB view 3.7/4.2 ms vs memcpy 4.0/4.2 ms (equal), 8 KiB 7.2 vs 4.9, 64 KiB
 * 21.9 vs 8.6, 1 MB 72 vs 48, 1.5 MB 210 vs 115; THP disabled: 2 KiB 2.7-3.6 vs 4.2-4.6 ms (view
 * faster), 8 KiB 6.6 vs 5.4. macOS x86-64: 2 KiB 17.5 vs 16.7 ms, 1 MB 121 vs 88. So the view is
 * never worse up to 4 KiB and slower above it: larger streams use the arena. */
#ifdef PPMD_32BIT
#error "boom_ppmd7_snapshot requires 32-bit OFFSET refs (no PPMD_32BIT): the arena must be position-independent"
#endif
typedef char boom_snap_refs_are_offsets[(sizeof(CPpmd7_Context_Ref) == 4 && sizeof(CPpmd_State_Ref) == 4 &&
                                         sizeof(CPpmd_Void_Ref) == 4) ? 1 : -1];

#if defined(__linux__) || defined(__APPLE__)
#define BOOM_SNAP_COW 1
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <sys/mman.h>
#include <unistd.h>
#endif

#ifdef BOOM_PPMD_SNAP_TEST_HOOKS
/* TEST ONLY: corrupt one page of every ENCODE restore, to prove the encoder's
 * decode-before-emit self-check catches a broken restore. Never compiled into libboom_lz. */
int boom_ppmd7_snap_test_skip_page = 0;
int boom_ppmd7_snap_test_mutations = 0;  /* how many encode restores were corrupted */
#endif

#define SNAP_UNIT_SIZE 12u

struct boom_ppmd7_snap {
  CPpmd7 model;           /* primed master; Base = the malloc arena, or the shared mapping */
  unsigned order, mem;
  size_t used;
  int fd;                 /* shared-memory object backing the arena, -1 = memcpy only */
  size_t map_len;         /* page-rounded arena size of the mapping */
};

static void snap_share(boom_ppmd7_snap *s);

typedef struct { IByteOut vt; } CNullOut;
static void null_out_write(const IByteOut *pp, Byte b) { (void)pp; (void)b; }

typedef struct {
  IByteOut vt; unsigned char *data; size_t pos, cap, max_out; int failed;
} CGrowOut;
static void grow_out_write(const IByteOut *pp, Byte b) {
  CGrowOut *p = (CGrowOut *)pp;
  if (p->failed) return;
  if (p->max_out && p->pos >= p->max_out) { p->failed = 2; return; }
  if (p->pos >= p->cap) {
    size_t ncap = p->cap ? p->cap * 2 : 256;
    if (p->max_out && ncap > p->max_out) ncap = p->max_out;
    unsigned char *nd = (unsigned char *)realloc(p->data, ncap);
    if (!nd) { p->failed = 1; return; }
    p->data = nd; p->cap = ncap;
  }
  p->data[p->pos++] = b;
}

typedef struct { IByteIn vt; const unsigned char *data; size_t pos, len; int past; } CBufIn;
static Byte buf_in_read(const IByteIn *pp) {
  CBufIn *p = (CBufIn *)pp;
  if (p->pos < p->len) return p->data[p->pos++];
  p->past = 1; return 0;
}

static void *b_alloc(size_t s) { return malloc(s); }
static void b_free(void *a) { free(a); }

static size_t arena_end_off(const CPpmd7 *p) {
  return (size_t)p->AlignOffset + (size_t)p->Size + SNAP_UNIT_SIZE;
}
/* The arena bytes the model holds (text + units below LoUnit + units above HiUnit): the same formula as
 * the snapshot's `used`. Called per symbol by the growth hook. */
static size_t model_used(const CPpmd7 *m) {
  return (size_t)(m->Text - m->Base) + (size_t)(m->LoUnit - m->UnitsStart) + (arena_end_off(m) - (size_t)(m->HiUnit - m->Base));
}
/* Growth enforcement (memory cap): after EVERY symbol the used bytes are compared with `*granted`; past it
 * the hook is asked for more (it reserves under the caller's budget and raises *granted) or refuses, which
 * stops the stream with -3. The overshoot is therefore at most ONE symbol's allocation. *hw (optional)
 * receives the high-water used bytes of the stream (monotonic, including the restored model). */
typedef struct { boom_ppmd7_grow_fn fn; void *ctx; size_t granted, hw; } GrowCheck;
static int grow_check(GrowCheck *g, const CPpmd7 *w) {
  const size_t u = model_used(w);
  if (u > g->hw) g->hw = u;
  if (!g->fn || g->hw <= g->granted) return 0;
  size_t gr = g->granted;
  if (g->fn(g->ctx, g->hw, &gr) != 0 || gr < g->hw) return -3;
  g->granted = gr;
  return 0;
}

boom_ppmd7_snap *ppmd7_snap_build(unsigned order, unsigned mem_size,
                                  const unsigned char *dict, size_t dict_len) {
  if (order < PPMD7_MIN_ORDER || order > PPMD7_MAX_ORDER) return NULL;
  if (mem_size < PPMD7_MIN_MEM_SIZE) return NULL;
  if (dict_len > 0 && !dict) return NULL;
  boom_ppmd7_snap *s = (boom_ppmd7_snap *)calloc(1, sizeof(*s));
  if (!s) return NULL;
  IAlloc alloc; alloc.Alloc = b_alloc; alloc.Free = b_free;
  Ppmd7_Construct(&s->model);
  if (!Ppmd7_Alloc(&s->model, mem_size, &alloc)) { free(s); return NULL; }
  Ppmd7_Init(&s->model, order);
  if (dict_len) {
    /* Identical warm-up to boom_ppmd7_dict.c warm_model(): the model update is driven
       only by the symbol stream, never by the range coder, so a discard sink is exact. */
    CNullOut sink; sink.vt.Write = null_out_write;
    CPpmd7z_RangeEnc rc; rc.Stream = &sink.vt;
    Ppmd7z_RangeEnc_Init(&rc);
    for (size_t i = 0; i < dict_len; i++) Ppmd7_EncodeSymbol(&s->model, &rc, dict[i]);
    Ppmd7z_RangeEnc_FlushData(&rc);
  }
  const CPpmd7 *m = &s->model;
  s->order = order; s->mem = mem_size;
  s->used = (size_t)(m->Text - m->Base) + (size_t)(m->LoUnit - m->UnitsStart) +
            (arena_end_off(m) - (size_t)(m->HiUnit - m->Base));
  s->fd = -1; s->map_len = 0;
  snap_share(s);
  return s;
}

void ppmd7_snap_free(boom_ppmd7_snap *s) {
  if (!s) return;
#ifdef BOOM_SNAP_COW
  if (s->fd >= 0) {
    munmap(s->model.Base, s->map_len);
    close(s->fd);
    free(s);
    return;
  }
#endif
  IAlloc alloc; alloc.Alloc = b_alloc; alloc.Free = b_free;
  Ppmd7_Free(&s->model, &alloc);
  free(s);
}

int ppmd7_snap_is_shared(const boom_ppmd7_snap *s) { return s && s->fd >= 0; }

/* Read one byte per page of the snapshot arena's used regions (after MADV_WILLNEED on a shared
 * mapping): maps the pristine pages into THIS process's page tables without copying them. A
 * forked worker inherits the master's shared mapping with no page-table entries (Linux skips
 * copying them for a shared file mapping), so without it the first restore or deep copy that
 * reads the arena takes one minor fault per page. Returns the pages touched. */
size_t ppmd7_snap_prefault(const boom_ppmd7_snap *s) {
  if (!s) return 0;
  const CPpmd7 *m = &s->model;
  size_t pg = 4096;
#ifdef BOOM_SNAP_COW
  { const long p = sysconf(_SC_PAGESIZE); if (p > 0) pg = (size_t)p; }
  if (s->fd >= 0) (void)madvise(m->Base, s->map_len, MADV_WILLNEED);
#endif
  const volatile Byte *b = m->Base;
  const size_t hi = (size_t)(m->HiUnit - m->Base), us = (size_t)(m->UnitsStart - m->Base);
  const size_t lo = (size_t)(m->LoUnit - m->Base), tx = (size_t)(m->Text - m->Base);
  const size_t end = arena_end_off(m);
  size_t n = 0, off;
  Byte acc = 0;
  for (off = 0; off < tx; off += pg, n++) acc = (Byte)(acc + b[off]);
  for (off = us; off < lo; off += pg, n++) acc = (Byte)(acc + b[off]);
  for (off = hi; off < end; off += pg, n++) acc = (Byte)(acc + b[off]);
  (void)acc;
  return n;
}

size_t ppmd7_snap_used_bytes(const boom_ppmd7_snap *s) { return s ? s->used : 0; }
/* TEST ONLY (diagnosis, BOOM_PPT_TEST_DIGEST callers): FNV-1a over the master model's header (CPpmd7 struct, pointers
 * included: a read-only snapshot never moves them) and its WHOLE arena bytes, so a restore that writes into the shared
 * arena instead of a private copy is caught. Cheap to compile in; only the diagnosis build calls it. */
unsigned long long ppmd7_snap_digest(const boom_ppmd7_snap *s) {
  unsigned long long h = 1469598103934665603ull;
  const unsigned char *b; size_t i, n;
  if (!s) return 0;
  b = (const unsigned char *)&s->model; for (i = 0; i < sizeof(s->model); i++) { h ^= b[i]; h *= 1099511628211ull; }
  h ^= s->order; h *= 1099511628211ull; h ^= s->mem; h *= 1099511628211ull; h ^= (unsigned long long)s->used; h *= 1099511628211ull;
  if (!s->model.Base) return h;
  n = s->fd >= 0 && s->map_len ? s->map_len : (size_t)s->model.AlignOffset + s->model.Size;
  b = (const unsigned char *)s->model.Base; for (i = 0; i < n; i++) { h ^= b[i]; h *= 1099511628211ull; }
  return h;
}
unsigned ppmd7_snap_order(const boom_ppmd7_snap *s) { return s ? s->order : 0; }
unsigned ppmd7_snap_mem(const boom_ppmd7_snap *s) { return s ? s->mem : 0; }

#define REBASE(field, T) do { if (w->field) w->field = (T)(nb + ((const Byte *)w->field - ob)); } while (0)
#define REBASE_ALL() do { REBASE(MinContext, CPpmd7_Context *); REBASE(MaxContext, CPpmd7_Context *); \
    REBASE(FoundState, CPpmd_State *); REBASE(LoUnit, Byte *); REBASE(HiUnit, Byte *); \
    REBASE(Text, Byte *); REBASE(UnitsStart, Byte *); } while (0)

/* 1 = copy-on-write restores allowed (default where supported), 0 = BOOM_PPMD_SNAPSHOT_RESTORE=memcpy. */
static int cow_enabled(void) {
  static int v = -1;
  if (v < 0) { const char *e = getenv("BOOM_PPMD_SNAPSHOT_RESTORE"); v = !(e && strcmp(e, "memcpy") == 0); }
  return v;
}
/* Largest stream that restores by copy-on-write (BOOM_PPMD_COW_MAX_INPUT, default 4096: see
 * the measurement above). */
#define BOOM_PPMD_COW_MAX_INPUT_DEFAULT 4096u
static size_t cow_max_input(void) {
  static size_t v = 0; static int set = 0;
  if (!set) {
    const char *e = getenv("BOOM_PPMD_COW_MAX_INPUT");
    v = e && *e ? (size_t)strtoull(e, NULL, 10) : BOOM_PPMD_COW_MAX_INPUT_DEFAULT;
    set = 1;
  }
  return v;
}

/* Move the primed arena into a read-only shared mapping (best effort; on any failure the
 * snapshot keeps its malloc arena and every restore uses memcpy). */
static void snap_share(boom_ppmd7_snap *s) {
#ifdef BOOM_SNAP_COW
  if (!cow_enabled()) return;
  (void)cow_max_input();  /* read the env NOW: a forking server builds snapshots in its master,
                           * and nginx clears a worker's environment */
  CPpmd7 *m = &s->model;
  const size_t need = arena_end_off(m);
  const long pg = sysconf(_SC_PAGESIZE);
  if (pg <= 0) return;
  const size_t len = (need + (size_t)pg - 1) / (size_t)pg * (size_t)pg;
  int fd = -1;
#if defined(__linux__)
  fd = memfd_create("boom-ppmd7-snap", MFD_CLOEXEC);
#else
  {
    static unsigned seq = 0;
    char name[32];
    snprintf(name, sizeof name, "/boomppmd.%d.%u", (int)getpid(), __sync_fetch_and_add(&seq, 1));
    fd = shm_open(name, O_RDWR | O_CREAT | O_EXCL, 0600);
    if (fd >= 0) shm_unlink(name);  /* nameless from here on: lives as long as fd + mappings */
  }
#endif
  if (fd < 0) return;
  if (ftruncate(fd, (off_t)len) != 0) { close(fd); return; }
  Byte *nb = (Byte *)mmap(NULL, len, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
  if (nb == (Byte *)MAP_FAILED) { close(fd); return; }
  /* Only the used regions carry state (see the layout note above); the rest stays the
   * zero pages ftruncate gave us, which costs no memory. */
  const Byte *ob = m->Base;
  memcpy(nb, ob, (size_t)(m->Text - m->Base));
  memcpy(nb + (m->UnitsStart - ob), m->UnitsStart, (size_t)(m->LoUnit - m->UnitsStart));
  const size_t hi = (size_t)(m->HiUnit - ob);
  memcpy(nb + hi, ob + hi, need - hi);
  if (mprotect(nb, len, PROT_READ) != 0) { munmap(nb, len); close(fd); return; }
  Byte *old = m->Base;
  CPpmd7 *w = m;  /* rebase the master struct onto the mapping (REBASE writes through w) */
  REBASE_ALL();
  m->Base = nb;
  free(old);      /* the malloc arena Ppmd7_Alloc made (b_alloc = malloc) */
  s->fd = fd; s->map_len = len;
#else
  (void)s;
#endif
}

void ppmd7_ws_free(boom_ppmd7_ws *ws) {
  if (!ws) return;
  free(ws->mem); ws->mem = NULL; ws->cap = 0;
}

/* Restore the snapshot into a working model whose arena is either the workspace (grown
 * on demand, never freed here) or a fresh malloc. *owned = 1 when the caller must free
 * w->Base. Returns 0 ok. */
static int restore(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws, CPpmd7 *w, int *owned,
                   size_t stream_len) {
  const CPpmd7 *m = &s->model;
  const size_t need = arena_end_off(m);
  Byte *nb;
#ifdef BOOM_SNAP_COW
  if (s->fd >= 0 && cow_enabled() && stream_len != SIZE_MAX && stream_len <= cow_max_input()) {
    nb = (Byte *)mmap(NULL, s->map_len, PROT_READ | PROT_WRITE, MAP_PRIVATE, s->fd, 0);
    if (nb != (Byte *)MAP_FAILED) {
      const Byte *ob = m->Base;
      memcpy(w, m, sizeof(*w));
      w->Base = nb;
      REBASE_ALL();
      *owned = 2;  /* munmap(w->Base, s->map_len) */
      return 0;
    }
    /* mapping failed (address space, limits): fall through to the memcpy path */
  }
#endif
  (void)stream_len;
  if (ws) {
    if (ws->cap < need) {
      free(ws->mem); ws->mem = NULL; ws->cap = 0;
      ws->mem = (unsigned char *)malloc(need);
      if (!ws->mem) return -1;
      ws->cap = need;
    }
    nb = ws->mem; *owned = 0;
  } else {
    nb = (Byte *)malloc(need);
    if (!nb) return -1;
    *owned = 1;
  }
  const Byte *ob = m->Base;
  memcpy(w, m, sizeof(*w));          /* copies every scalar + table field ... */
  w->Base = nb;                      /* ... then the pointers are rebased */
  REBASE_ALL();
  memcpy(nb, ob, (size_t)(m->Text - m->Base));
  memcpy(nb + (m->UnitsStart - ob), m->UnitsStart, (size_t)(m->LoUnit - m->UnitsStart));
  const size_t hi = (size_t)(m->HiUnit - ob), end = arena_end_off(m);
  memcpy(nb + hi, ob + hi, end - hi);
  return 0;
}

static void release(const boom_ppmd7_snap *s, CPpmd7 *w, int owned) {
#ifdef BOOM_SNAP_COW
  if (owned == 2) { munmap(w->Base, s->map_len); return; }
#endif
  (void)s;
  if (owned) free(w->Base);
}

int ppmd7_snap_warm_ws(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws) {
  if (!s || !ws) return -1;
  CPpmd7 w; int owned = 0;
  if (restore(s, ws, &w, &owned, SIZE_MAX /* never a view: fill the arena */) != 0) return -1;
  release(s, &w, owned);
  return 0;
}

int ppmd7_snap_encode(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                      const unsigned char *in, size_t in_len,
                      unsigned char **out, size_t *out_len, size_t max_out) {
  return ppmd7_snap_encode_ex(s, ws, in, in_len, out, out_len, max_out, NULL, NULL, 0, NULL);
}
int ppmd7_snap_encode_ex(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                         const unsigned char *in, size_t in_len,
                         unsigned char **out, size_t *out_len, size_t max_out,
                         boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out) {
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!s || !out || !out_len || (in_len > 0 && !in)) return -1;
  CPpmd7 w; int owned = 0;
  if (restore(s, ws, &w, &owned, in_len) != 0) return -1;
#ifdef BOOM_PPMD_SNAP_TEST_HOOKS
  if (boom_ppmd7_snap_test_skip_page) {
    /* Corrupt ONE symbol frequency in a NON-root context of the restored model (the suffix
     * of the current context, or the current context when that suffix is the root), keeping
     * that context's SummFreq consistent so the coder runs normally and simply emits a frame
     * for a DIFFERENT model - exactly what a restore that dropped or mis-copied a page would
     * produce. (Zeroing the root context's page instead made the coder divide by zero.) */
    /* The CURRENT context (used by the very first symbol): after priming it is a high-order
     * context, so it is not the root unless the model is cold (never the case for a primed
     * snapshot); a deeper suffix may never be visited by a short input. */
    CPpmd7_Context *ctx = w.MinContext;
    boom_ppmd7_snap_test_mutations++;
    CPpmd_State *st = ctx->NumStats != 1 ? Ppmd7_GetStats(&w, ctx) : Ppmd7Context_OneState(ctx);
    const int d = st->Freq < 120 ? 4 : -4;
    st->Freq = (Byte)(st->Freq + d);
    if (ctx->NumStats != 1) ctx->SummFreq = (UInt16)(ctx->SummFreq + d);
  }
#endif
  CGrowOut sink; sink.vt.Write = grow_out_write;
  sink.data = NULL; sink.pos = 0; sink.cap = 0; sink.max_out = max_out; sink.failed = 0;
  CPpmd7z_RangeEnc rc; rc.Stream = &sink.vt;
  Ppmd7z_RangeEnc_Init(&rc);
  GrowCheck g; g.fn = grow; g.ctx = grow_ctx; g.granted = granted; g.hw = 0;
  int capped = grow_check(&g, &w);
  for (size_t i = 0; !capped && i < in_len; i++) {
    Ppmd7_EncodeSymbol(&w, &rc, in[i]);
    if (sink.failed) break;
    capped = grow_check(&g, &w);
  }
  if (!sink.failed && !capped) Ppmd7z_RangeEnc_FlushData(&rc);
  release(s, &w, owned);
  if (hw_out) *hw_out = g.hw;
  if (capped) { free(sink.data); return -3; }
  if (sink.failed) { free(sink.data); return -1; }
  if (!sink.data) { sink.data = (unsigned char *)malloc(1); if (!sink.data) return -1; }
  *out = sink.data; *out_len = sink.pos;
  return 0;
}

int ppmd7_snap_decode(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                      const unsigned char *in, size_t in_len,
                      size_t out_length, unsigned char *out) {
  return ppmd7_snap_decode_ex(s, ws, in, in_len, out_length, out, NULL, NULL, 0, NULL);
}
int ppmd7_snap_decode_ex(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                         const unsigned char *in, size_t in_len,
                         size_t out_length, unsigned char *out,
                         boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out) {
  return ppmd7_snap_decode_ex_c(s, ws, in, in_len, out_length, out, grow, grow_ctx, granted, hw_out, NULL);
}
int ppmd7_snap_decode_ex_c(const boom_ppmd7_snap *s, boom_ppmd7_ws *ws,
                           const unsigned char *in, size_t in_len,
                           size_t out_length, unsigned char *out,
                           boom_ppmd7_grow_fn grow, void *grow_ctx, size_t granted, size_t *hw_out,
                           size_t *consumed) {
  if (consumed) *consumed = 0;
  if (hw_out) *hw_out = 0;
  if (!s || !in || (out_length > 0 && !out)) return -1;
  if (in_len < 5) return -1;                 /* the range decoder primes with 5 bytes */
  CPpmd7 w; int owned = 0;
  if (restore(s, ws, &w, &owned, out_length) != 0) return -1;
  CBufIn src; src.vt.Read = buf_in_read; src.data = in; src.pos = 0; src.len = in_len; src.past = 0;
  CPpmd7z_RangeDec rc; rc.Stream = &src.vt;
  int r = 0;
  GrowCheck g; g.fn = grow; g.ctx = grow_ctx; g.granted = granted; g.hw = 0;
  if (!Ppmd7z_RangeDec_Init(&rc)) r = -1;
  if (r == 0) r = grow_check(&g, &w);
  for (size_t i = 0; r == 0 && i < out_length; i++) {
    int sym = Ppmd7_DecodeSymbol(&w, &rc);
    if (sym < 0) { r = -1; break; }
    out[i] = (unsigned char)sym;
    r = grow_check(&g, &w);  /* -3: past the granted bytes and the hook refused */
  }
  if (r == 0 && src.past) r = -1;
  if (consumed) *consumed = src.pos;  /* bytes the range decoder actually read (exact-consume callers) */
  release(s, &w, owned);
  if (hw_out) *hw_out = g.hw;
  return r;
}
