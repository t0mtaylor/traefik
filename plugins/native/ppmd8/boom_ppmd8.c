/* boom_ppmd8.c -- BOOM's C decode driver over the vendored Ppmd8 codec.
 * Written for BOOM. See boom_ppmd8.h. The Ppmd8 model itself is the vendored
 * public-domain 7-Zip LZMA SDK code (Ppmd8.c / Ppmd8Dec.c).
 */

#include "boom_ppmd8.h"

#include <stdlib.h>
#include <string.h>

#include "Ppmd8.h"

/* ---- IByteIn: pull input one byte at a time, 0 past the end (SDK convention).
 * A premature end does not loop forever: either Ppmd8_DecodeSymbol reports a
 * DataError (-2), or the output budget in the decode loop trips -3. */
typedef struct {
  IByteIn vt;                 /* must be first: &CByteIn == &vt */
  const unsigned char *data;
  size_t pos;
  size_t len;
  int past;                   /* 1 once the decoder asked for a byte beyond len */
} CByteIn;

static Byte boom_byte_in_read(const IByteIn *pp) {
  CByteIn *p = (CByteIn *)pp;
  if (p->pos < p->len)
    return p->data[p->pos++];
  p->past = 1;
  return 0;
}

/* ---- IAlloc: the model arena is one malloc / one free. */
static void *boom_ppmd_alloc(size_t size) { return malloc(size); }
static void  boom_ppmd_free_cb(void *addr) { free(addr); }

#define BOOM_PPMD8_OUT_CHUNK (64u * 1024u)

int ppmd8_decode_alloc(unsigned order, unsigned mem_size,
                            const unsigned char *in, size_t in_len,
                            unsigned char **out, size_t *out_len,
                            size_t budget_cap) {
  if (out) *out = NULL;
  if (out_len) *out_len = 0;
  if (!in || !out || !out_len) return -1;
  if (order < PPMD8_MIN_ORDER || order > PPMD8_MAX_ORDER) return -1;
  if (mem_size < (1u << 11)) return -1;          /* a sane model floor */
  /* The range decoder primes itself with 4 bytes; a shorter stream is corrupt. */
  if (in_len < 4) return -1;

  IAlloc alloc;
  alloc.Alloc = boom_ppmd_alloc;
  alloc.Free  = boom_ppmd_free_cb;

  CByteIn byteIn;
  byteIn.vt.Read = boom_byte_in_read;
  byteIn.data = in;
  byteIn.pos = 0;
  byteIn.len = in_len;
  byteIn.past = 0;

  CPpmd8 p;
  Ppmd8_Construct(&p);
  if (!Ppmd8_Alloc(&p, mem_size, &alloc))
    return -1;
  Ppmd8_Init(&p, order, PPMD8_RESTORE_METHOD_RESTART);
  p.Stream.In = &byteIn.vt;
  if (!Ppmd8_RangeDec_Init(&p)) {
    Ppmd8_Free(&p, &alloc);
    return -1;
  }

  unsigned char *buf = NULL;
  size_t cap = 0, len = 0;
  int rc = 0;

  for (;;) {
    int sym = Ppmd8_DecodeSymbol(&p);
    if (sym < 0) {
      /* -1 = EndMarker (clean end), -2 = DataError. */
      if (sym == -2) rc = -1;
      break;
    }
    /* Charge the amplification budget BEFORE growing the buffer: the next byte
     * must not push us past the ceiling the caller tied to the input size. */
    if (len + 1 > budget_cap) {
      rc = -3;
      break;
    }
    if (len == cap) {
      size_t ncap = cap ? cap * 2 : BOOM_PPMD8_OUT_CHUNK;
      if (ncap > budget_cap) ncap = budget_cap;
      if (ncap <= len) ncap = len + 1;           /* still honour one more byte */
      unsigned char *nbuf = (unsigned char *)realloc(buf, ncap);
      if (!nbuf) { rc = -1; break; }
      buf = nbuf;
      cap = ncap;
    }
    buf[len++] = (unsigned char)sym;
  }

  Ppmd8_Free(&p, &alloc);

  /* var.I has no stored length, so the stream must be consumed EXACTLY: a decoder that read
   * past the end (truncated stream) or stopped short of it (bytes after the EndMarker) is
   * looking at a malformed frame. Same rule as the JS reference (src/text-ppmd.ts:
   * readPastEnd / "trailing byte(s) unread"); before 2026-11-17 this driver accepted both, so
   * C and the eleven FFI languages returned rc 0 where JS refused. */
  if (rc == 0 && (byteIn.past || byteIn.pos != in_len)) rc = -1;

  if (rc != 0) {
    free(buf);
    return rc;
  }

  /* Hand back exactly `len` bytes (len may be 0 for an empty-but-valid frame). */
  if (len == 0) {
    free(buf);
    buf = (unsigned char *)malloc(1);            /* never return NULL on success */
    if (!buf) return -1;
  }
  *out = buf;
  *out_len = len;
  return 0;
}

void ppmd8_free(unsigned char *p) { free(p); }
