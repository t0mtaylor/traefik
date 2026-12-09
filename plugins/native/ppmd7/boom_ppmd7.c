/* boom_ppmd7.c -- BOOM's C decode driver over the vendored Ppmd7 codec.
 * Written for BOOM. See boom_ppmd7.h. The Ppmd7 model itself is the vendored
 * public-domain 7-Zip LZMA SDK code (Ppmd7.c / Ppmd7Dec.c).
 */

#include "boom_ppmd7.h"

#include <stdlib.h>

#include "Ppmd7.h"

/* ---- IByteIn: pull input one byte at a time, 0 past the end (SDK convention).
 * A premature end cannot loop forever: the fixed symbol count (out_length)
 * terminates the loop, and Ppmd7_DecodeSymbol reports a DataError (<0) on a
 * corrupt escape chain. */
typedef struct {
  IByteIn vt;                 /* must be first: &CByteIn == &vt */
  const unsigned char *data;
  size_t pos;
  size_t len;
  int read_past_end;
} CByteIn;

static Byte boom_byte_in_read(const IByteIn *pp) {
  CByteIn *p = (CByteIn *)pp;
  if (p->pos < p->len)
    return p->data[p->pos++];
  p->read_past_end = 1;
  return 0;
}

static void *boom_ppmd7_alloc(size_t size) { return malloc(size); }
static void  boom_ppmd7_free_cb(void *addr) { free(addr); }

int ppmd7_decode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char *in, size_t in_len,
                       size_t out_length,
                       unsigned char **out, size_t *out_len,
                       size_t budget_cap) {
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!in || !out || !out_len) return -1;
  if (order < PPMD7_MIN_ORDER || order > PPMD7_MAX_ORDER) return -1;
  if (mem_size < (1u << 11)) return -1;          /* a sane model floor */
  /* The range decoder primes itself with 1 (zero) + 4 bytes; shorter is corrupt. */
  if (in_len < 5) return -1;
  if (out_length > budget_cap) return -3;        /* input-tied amplification bound */

  IAlloc alloc;
  alloc.Alloc = boom_ppmd7_alloc;
  alloc.Free  = boom_ppmd7_free_cb;

  CByteIn byteIn;
  byteIn.vt.Read = boom_byte_in_read;
  byteIn.data = in;
  byteIn.pos = 0;
  byteIn.len = in_len;
  byteIn.read_past_end = 0;

  CPpmd7 p;
  Ppmd7_Construct(&p);
  if (!Ppmd7_Alloc(&p, mem_size, &alloc))
    return -1;
  Ppmd7_Init(&p, order);

  CPpmd7z_RangeDec rc;
  rc.Stream = &byteIn.vt;
  if (!Ppmd7z_RangeDec_Init(&rc)) {
    Ppmd7_Free(&p, &alloc);
    return -1;
  }

  unsigned char *buf = NULL;
  if (out_length > 0) {
    buf = (unsigned char *)malloc(out_length);
    if (!buf) { Ppmd7_Free(&p, &alloc); return -1; }
  } else {
    buf = (unsigned char *)malloc(1);            /* never return NULL on success */
    if (!buf) { Ppmd7_Free(&p, &alloc); return -1; }
  }

  int rc_out = 0;
  size_t len = 0;
  for (len = 0; len < out_length; len++) {
    int sym = Ppmd7_DecodeSymbol(&p, &rc);
    if (sym < 0) {             /* corrupt / truncated escape chain */
      rc_out = -1;
      break;
    }
    buf[len] = (unsigned char)sym;
  }
  /* A well-formed Ppmd7 stream never pulls zero-fill past its flush bytes. */
  if (rc_out == 0 && byteIn.read_past_end)
    rc_out = -1;

  Ppmd7_Free(&p, &alloc);

  if (rc_out != 0) {
    free(buf);
    return rc_out;
  }
  *out = buf;
  *out_len = out_length;
  return 0;
}

/* ---- IByteOut: append encoder output to a growable heap buffer. A realloc
 * failure cannot abort Ppmd7_EncodeSymbol (it returns void), so it is latched
 * and the driver reports it AFTER the encode loop; Write becomes a no-op once
 * the buffer is marked failed, so nothing is written past the allocation. */
typedef struct {
  IByteOut vt;                /* must be first: &CByteOut == &vt */
  unsigned char *data;
  size_t pos;
  size_t cap;
  size_t max_out;             /* abort-early ceiling (0 = unbounded) */
  int failed;                 /* 1 = alloc failure, 2 = max_out ceiling hit */
} CByteOut;

static void boom_byte_out_write(const IByteOut *pp, Byte b) {
  CByteOut *p = (CByteOut *)pp;
  if (p->failed) return;
  /* ABORT-EARLY DoS GUARD: stop the moment output would pass the ceiling, so a
   * pathological / incompressible body cannot run the optimal-parse model to
   * completion only to be discarded. The caller sets max_out to the current
   * best candidate length (the store guard). */
  if (p->max_out && p->pos >= p->max_out) { p->failed = 2; return; }
  if (p->pos >= p->cap) {
    size_t ncap = p->cap ? p->cap * 2 : 256;
    if (p->max_out && ncap > p->max_out) ncap = p->max_out;  /* never over-allocate */
    unsigned char *nd = (unsigned char *)realloc(p->data, ncap);
    if (!nd) { p->failed = 1; return; }
    p->data = nd;
    p->cap = ncap;
  }
  p->data[p->pos++] = b;
}

int ppmd7_encode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char *in, size_t in_len,
                       unsigned char **out, size_t *out_len, size_t max_out) {
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!out || !out_len) return -1;
  if (in_len > 0 && !in) return -1;
  if (order < PPMD7_MIN_ORDER || order > PPMD7_MAX_ORDER) return -1;
  if (mem_size < (1u << 11)) return -1;          /* a sane model floor */

  IAlloc alloc;
  alloc.Alloc = boom_ppmd7_alloc;
  alloc.Free  = boom_ppmd7_free_cb;

  CByteOut byteOut;
  byteOut.vt.Write = boom_byte_out_write;
  byteOut.data = NULL;
  byteOut.pos = 0;
  byteOut.cap = 0;
  byteOut.max_out = max_out;
  byteOut.failed = 0;

  CPpmd7 p;
  Ppmd7_Construct(&p);
  if (!Ppmd7_Alloc(&p, mem_size, &alloc)) {
    free(byteOut.data);
    return -1;
  }
  Ppmd7_Init(&p, order);

  CPpmd7z_RangeEnc rc;
  rc.Stream = &byteOut.vt;
  Ppmd7z_RangeEnc_Init(&rc);

  /* var.H: no EndMarker. Encode exactly in_len symbols, then flush. */
  for (size_t i = 0; i < in_len; i++) {
    Ppmd7_EncodeSymbol(&p, &rc, in[i]);
    if (byteOut.failed) break;
  }
  if (!byteOut.failed) {
    Ppmd7z_RangeEnc_FlushData(&rc);
  }

  Ppmd7_Free(&p, &alloc);

  if (byteOut.failed) {
    free(byteOut.data);
    return -1;
  }

  /* A well-formed stream is always at least the 5 flush bytes. */
  if (byteOut.data == NULL) {
    byteOut.data = (unsigned char *)malloc(1);  /* never NULL on success */
    if (!byteOut.data) return -1;
  }
  *out = byteOut.data;
  *out_len = byteOut.pos;
  return 0;
}

void ppmd7_free(unsigned char *p) { free(p); }
