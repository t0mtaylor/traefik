/* boom_ppmd7_dict.h -- dictionary-PRIMED Ppmd7 var.H entry points for the BOOM
 * dict-primed large-JSON codec (wire flag 0x27). These are the DELTA over the
 * shared Ppmd7 engine (plugins/native/ppmd7/: Ppmd7.c / Ppmd7Enc.c / Ppmd7Dec.c
 * / boom_ppmd7.c) that already ships fleet-wide as the flag-0x1B decode path in
 * libboom_lz. The only new behaviour is warm-starting the model on a preset
 * dictionary WITHOUT emitting the dictionary's coded bytes — the frame carries
 * the payload stream alone, so the dictionary is a versioned shipped asset, not
 * wire overhead.
 *
 * Production integration: export these two symbols from libboom_lz (the export
 * map is a boom_* glob, so no map edit is needed) and the 16-language FFI
 * bindings call them exactly as they call ppmd7_encode_alloc / _decode_alloc.
 */
#ifndef BOOM_PPMD7_DICT_H
#define BOOM_PPMD7_DICT_H

#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

/* Encode `in` against a Ppmd7 model warmed on `dict` (dict_len may be 0 = cold).
 * *out is the PAYLOAD stream only (no BOOM header, no length prefix, no dict
 * bytes); caller adds the 0x27 envelope + varint dictId + varint length.
 * order 2..64, mem_size in bytes. max_out = abort-early ceiling (0 = unbounded).
 * Returns 0 ok; -1 on error / max_out reached. Byte-exact with ppmd7_decode_primed. */
int ppmd7_encode_primed(unsigned order, unsigned mem_size,
                        const unsigned char *dict, size_t dict_len,
                        const unsigned char *in, size_t in_len,
                        unsigned char **out, size_t *out_len, size_t max_out);

/* Decode a primed payload stream to exactly `out_length` bytes against a model
 * warmed on the same `dict`. budget_cap is the decompression-amplification
 * ceiling: out_length MUST already be <= budget_cap (the caller validates it
 * against min(hard_cap, payload_len*K) BEFORE calling); -3 is returned if not.
 * Returns 0 ok; -1 on data error; -3 on budget breach. */
int ppmd7_decode_primed(unsigned order, unsigned mem_size,
                        const unsigned char *dict, size_t dict_len,
                        const unsigned char *in, size_t in_len,
                        size_t out_length,
                        unsigned char **out, size_t *out_len,
                        size_t budget_cap);
/* As ppmd7_decode_primed, and *consumed (optional) = the payload bytes the range decoder read. A
 * well-formed stream from ppmd7_encode_primed is read EXACTLY to its end (7-Zip Ppmd7z: 5 init bytes
 * + one per normalisation = the 5 flush bytes + one per normalisation), so an exact-consume caller
 * (the BOOM TINY 0x27 record) refuses *consumed != in_len as trailing bytes. */
int ppmd7_decode_primed_c(unsigned order, unsigned mem_size,
                          const unsigned char *dict, size_t dict_len,
                          const unsigned char *in, size_t in_len,
                          size_t out_length,
                          unsigned char **out, size_t *out_len,
                          size_t budget_cap, size_t *consumed);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_PPMD7_DICT_H */
