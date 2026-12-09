/* test_json_ppmd_floor.c - flag 0x27 (ffi 13100) and 0x29 (ffi 13200) primed-payload floor, PUBLIC FFI only.
 * One min-payload rule for 0x27 and 0x28 (user decision 2026-11-21): a dict-primed 0x27 frame whose
 * PPMd payload is under 8 B is refused as a LIMIT (-3) before any dictionary restore; cold has no floor.
 * Vectors: scripts/make-json-ppmd-floor-vectors.mjs [--check].
 *   test_json_ppmd_floor <dict6.bin> <testdata dir>
 */
#include "boom_lz_ffi.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static unsigned char* rd(const char* p, int* n) {
  FILE* f = fopen(p, "rb"); if (!f) { perror(p); exit(2); }
  fseek(f, 0, SEEK_END); long m = ftell(f); fseek(f, 0, SEEK_SET);
  unsigned char* b = malloc((size_t)m + 1); if (m && fread(b, 1, (size_t)m, f) != (size_t)m) exit(2);
  fclose(f); *n = (int)m; return b;
}
static int fails = 0;
#define CHECK(c, ...) do { if (!(c)) { ++fails; printf("FAIL %s:%d ", __FILE__, __LINE__); printf(__VA_ARGS__); printf("\n"); } } while (0)

int main(int argc, char** argv) {
  if (argc != 3) { fprintf(stderr, "usage: %s <dict6.bin> <testdata dir>\n", argv[0]); return 2; }
  int dn; unsigned char* d6 = rd(argv[1], &dn);
  char p[4096], e[4096]; char out[256]; int on = 0, fn, en;
  /* 1. the floor vector: a REAL dictId-6 encode of {} (7 B payload), refused -3, nothing written */
  snprintf(p, sizeof p, "%s/json_ppmd_dict_bomb_primed_floor.boom", argv[2]);
  unsigned char* f = rd(p, &fn); on = 12345;
  int rc = boom_json_ppmd_dict_decode(f, fn, d6, dn, out, (int)sizeof out, &on);
  CHECK(rc == -3 && on == 0, "primed floor: rc=%d out_len=%d (want -3, 0)", rc, on);
  /* 2. the boundary (primed, payload exactly 8 B) and a cold 7 B payload: decoded byte-exact */
  const char* ok[2] = {"json_ppmd_dict_primed_floor_ok", "json_ppmd_dict_cold_tiny"};
  for (int i = 0; i < 2; i++) {
    snprintf(p, sizeof p, "%s/%s.boom", argv[2], ok[i]); snprintf(e, sizeof e, "%s/%s.expected", argv[2], ok[i]);
    unsigned char* g = rd(p, &fn); unsigned char* x = rd(e, &en);
    int cold = g[6] == 0;
    rc = boom_json_ppmd_dict_decode(g, fn, cold ? NULL : d6, cold ? 0 : dn, out, (int)sizeof out, &on);
    CHECK(rc == 0 && on == en && !memcmp(out, x, (size_t)en), "%s: rc=%d out_len=%d", ok[i], rc, on);
    free(g); free(x);
  }
  /* 3. the encoder never emits the refused shape; cold stays emittable */
  unsigned char fr[256];
  rc = boom_json_ppmd_dict_encode((const unsigned char*)"{}", 2, 6, d6, dn, fr, (int)sizeof fr, &on);
  CHECK(rc == -3 && on == 0, "encode {} dictId 6: rc=%d (want -3)", rc);
  rc = boom_json_ppmd_dict_encode((const unsigned char*)"{}", 2, 0, NULL, 0, fr, (int)sizeof fr, &on);
  CHECK(rc == 0 && on > 0, "encode {} cold: rc=%d", rc);
  /* 4. flag 0x29, the same rule: the floor vector refused -3, the boundary and cold accepted, the encoder refuses */
  snprintf(p, sizeof p, "%s/json_struct_ppmd_bomb_primed_floor.boom", argv[2]);
  unsigned char* s = rd(p, &fn); on = 12345;
  rc = boom_json_struct_ppmd_decode(s, fn, d6, dn, out, (int)sizeof out, &on);
  CHECK(rc == -3 && on == 0, "0x29 primed floor: rc=%d out_len=%d (want -3, 0)", rc, on);
  free(s);
  const char* ok29[2] = {"json_struct_ppmd_primed_floor_ok", "json_struct_ppmd_cold_tiny"};
  for (int i = 0; i < 2; i++) {
    snprintf(p, sizeof p, "%s/%s.boom", argv[2], ok29[i]); snprintf(e, sizeof e, "%s/%s.expected", argv[2], ok29[i]);
    unsigned char* g = rd(p, &fn); unsigned char* x = rd(e, &en);
    int cold = g[8] == 0;
    rc = boom_json_struct_ppmd_decode(g, fn, cold ? NULL : d6, cold ? 0 : dn, out, (int)sizeof out, &on);
    CHECK(rc == 0 && on == en && !memcmp(out, x, (size_t)en), "%s: rc=%d out_len=%d", ok29[i], rc, on);
    free(g); free(x);
  }
  rc = boom_json_struct_ppmd_encode((const unsigned char*)"{}", 2, 0x01, 6, d6, dn, 0, fr, (int)sizeof fr, &on);
  CHECK(rc == -3 && on == 0, "0x29 encode {} dictId 6: rc=%d (want -3)", rc);
  rc = boom_json_struct_ppmd_encode((const unsigned char*)"{}", 2, 0x01, 0, NULL, 0, 0, fr, (int)sizeof fr, &on);
  CHECK(rc == 0 && on > 0, "0x29 encode {} cold: rc=%d", rc);
  CHECK(boom_ffi_version() >= 13200, "ffi version %d < 13200", boom_ffi_version());
  free(f); free(d6);
  printf("%s test_json_ppmd_floor (%d failures)\n", fails ? "FAIL" : "ok", fails);
  return fails ? 1 : 0;
}
