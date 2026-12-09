/* boom_ppmd7_dict.c -- dictionary-PRIMED Ppmd7 var.H encode/decode for BOOM.
 *
 * Reference driver for the dict-primed PPMd large-JSON codec. The PPMd MODEL
 * update is driven only by the symbol stream and context navigation, NOT by the
 * range coder (see Ppmd7_EncodeSymbol in Ppmd7Enc.c: the RangeEnc_* calls only
 * emit bytes). So both sides warm an identical model by feeding the preset
 * dictionary through Ppmd7_EncodeSymbol into a DISCARD sink, then a FRESH range
 * coder codes ONLY the payload. The dictionary bytes are NEVER emitted — the
 * frame carries the payload stream alone (~5 B flush overhead), which is what
 * makes this shippable (the decoder holds the dictionary as a versioned asset).
 *
 * This is byte-exact: the model state entering the payload is identical on both
 * sides because both reach it by encoding the same dictionary symbols.
 */

#include "boom_ppmd7.h"
#include <stdlib.h>
#include "Ppmd7.h"
#include "boom_ppmd7_dict.h"  /* the prototypes this file defines (incl. ppmd7_decode_primed_c) */

/* ---- discard sink: counts/ignores bytes, used only to warm the model. */
typedef struct { IByteOut vt; } CNullOut;
static void null_out_write(const IByteOut *pp, Byte b) { (void)pp; (void)b; }

/* ---- growable output sink (payload stream only). */
typedef struct {
  IByteOut vt;
  unsigned char *data;
  size_t pos, cap, max_out;
  int failed; /* 1 alloc, 2 ceiling */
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

/* ---- input byte source for the decoder. */
typedef struct {
  IByteIn vt; const unsigned char *data; size_t pos, len; int past;
} CBufIn;
static Byte buf_in_read(const IByteIn *pp) {
  CBufIn *p = (CBufIn *)pp;
  if (p->pos < p->len) return p->data[p->pos++];
  p->past = 1; return 0;
}

static void *b_alloc(size_t s) { return malloc(s); }
static void  b_free(void *a) { free(a); }

/* Warm the model by feeding the dictionary through the encoder into a discard
 * sink. Returns 0 on success. The CPpmd7 *p is left warmed; no bytes kept. */
static void warm_model(CPpmd7 *p, const unsigned char *dict, size_t dict_len) {
  if (!dict || dict_len == 0) return;
  CNullOut sink; sink.vt.Write = null_out_write;
  CPpmd7z_RangeEnc rc; rc.Stream = &sink.vt;
  Ppmd7z_RangeEnc_Init(&rc);
  for (size_t i = 0; i < dict_len; i++)
    Ppmd7_EncodeSymbol(p, &rc, dict[i]);
  Ppmd7z_RangeEnc_FlushData(&rc); /* flush into discard; model untouched by it */
}

int ppmd7_encode_primed(unsigned order, unsigned mem_size,
                        const unsigned char *dict, size_t dict_len,
                        const unsigned char *in, size_t in_len,
                        unsigned char **out, size_t *out_len, size_t max_out) {
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!out || !out_len) return -1;
  if (in_len > 0 && !in) return -1;
  if (dict_len > 0 && !dict) return -1;
  if (order < PPMD7_MIN_ORDER || order > PPMD7_MAX_ORDER) return -1;
  if (mem_size < (1u << 11)) return -1;

  IAlloc alloc; alloc.Alloc = b_alloc; alloc.Free = b_free;
  CPpmd7 p; Ppmd7_Construct(&p);
  if (!Ppmd7_Alloc(&p, mem_size, &alloc)) return -1;
  Ppmd7_Init(&p, order);

  warm_model(&p, dict, dict_len);

  CGrowOut out_sink; out_sink.vt.Write = grow_out_write;
  out_sink.data = NULL; out_sink.pos = 0; out_sink.cap = 0;
  out_sink.max_out = max_out; out_sink.failed = 0;
  CPpmd7z_RangeEnc rc; rc.Stream = &out_sink.vt;
  Ppmd7z_RangeEnc_Init(&rc);
  for (size_t i = 0; i < in_len; i++) {
    Ppmd7_EncodeSymbol(&p, &rc, in[i]);
    if (out_sink.failed) break;
  }
  if (!out_sink.failed) Ppmd7z_RangeEnc_FlushData(&rc);

  Ppmd7_Free(&p, &alloc);
  if (out_sink.failed) { free(out_sink.data); return -1; }
  if (out_sink.data == NULL) {
    out_sink.data = (unsigned char *)malloc(1);
    if (!out_sink.data) return -1;
  }
  *out = out_sink.data; *out_len = out_sink.pos;
  return 0;
}

int ppmd7_decode_primed(unsigned order, unsigned mem_size,
                        const unsigned char *dict, size_t dict_len,
                        const unsigned char *in, size_t in_len,
                        size_t out_length,
                        unsigned char **out, size_t *out_len,
                        size_t budget_cap) {
  return ppmd7_decode_primed_c(order, mem_size, dict, dict_len, in, in_len, out_length, out, out_len, budget_cap, NULL);
}
int ppmd7_decode_primed_c(unsigned order, unsigned mem_size,
                          const unsigned char *dict, size_t dict_len,
                          const unsigned char *in, size_t in_len,
                          size_t out_length,
                          unsigned char **out, size_t *out_len,
                          size_t budget_cap, size_t *consumed) {
  if (consumed) *consumed = 0;
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!in || !out || !out_len) return -1;
  if (dict_len > 0 && !dict) return -1;
  if (order < PPMD7_MIN_ORDER || order > PPMD7_MAX_ORDER) return -1;
  if (mem_size < (1u << 11)) return -1;
  if (in_len < 5) return -1;                 /* range decoder primes with 5 B */
  /* Input-tied hard ceiling the CALLER CANNOT LOOSEN: a PPMd frame of in_len bytes
     cannot legitimately expand past 256 MiB or 1024 * in_len. Enforce it here, then
     take the min with the caller's budget_cap (callers may TIGHTEN, never loosen).
     Prevents a hostile frame declaring out_length = gigabytes from forcing a huge
     malloc even if a careless caller passes an oversized budget_cap. */
  {
    const size_t PPMD_HARD_CAP = (size_t)256u * 1024u * 1024u;
    const size_t PPMD_K = 1024u;
    size_t in_tied = (in_len > PPMD_HARD_CAP / PPMD_K) ? PPMD_HARD_CAP
                                                       : (size_t)in_len * PPMD_K;
    size_t eff_cap = in_tied < budget_cap ? in_tied : budget_cap;
    if (out_length > eff_cap) return -3;     /* input-tied amplification bound */
  }

  IAlloc alloc; alloc.Alloc = b_alloc; alloc.Free = b_free;
  CPpmd7 p; Ppmd7_Construct(&p);
  if (!Ppmd7_Alloc(&p, mem_size, &alloc)) return -1;
  Ppmd7_Init(&p, order);

  warm_model(&p, dict, dict_len);

  CBufIn in_src; in_src.vt.Read = buf_in_read;
  in_src.data = in; in_src.pos = 0; in_src.len = in_len; in_src.past = 0;
  CPpmd7z_RangeDec rc; rc.Stream = &in_src.vt;
  if (!Ppmd7z_RangeDec_Init(&rc)) { Ppmd7_Free(&p, &alloc); return -1; }

  unsigned char *buf = (unsigned char *)malloc(out_length ? out_length : 1);
  if (!buf) { Ppmd7_Free(&p, &alloc); return -1; }

  int rc_out = 0;
  for (size_t len = 0; len < out_length; len++) {
    int sym = Ppmd7_DecodeSymbol(&p, &rc);
    if (sym < 0) { rc_out = -1; break; }
    buf[len] = (unsigned char)sym;
  }
  if (rc_out == 0 && in_src.past) rc_out = -1;
  if (consumed) *consumed = in_src.pos;  /* bytes the range decoder actually read (exact-consume callers) */

  Ppmd7_Free(&p, &alloc);
  if (rc_out != 0) { free(buf); return rc_out; }
  *out = buf; *out_len = out_length;
  return 0;
}
