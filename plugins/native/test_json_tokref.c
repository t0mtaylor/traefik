/* test_json_tokref.c — flag 0x29 transform bit 0x10 TOKREF through libboom_lz (RESEARCH).
 * Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md §4.4.
 *
 *   cc -std=c11 -I. -L. -o test_json_tokref test_json_tokref.c -lboom_lz -lstdc++
 *   DYLD_LIBRARY_PATH=. ./test_json_tokref        (LD_LIBRARY_PATH on Linux)
 *
 * Unlike test_json_struct_ppmd.c's bomb check (1 MiB output buffer), the copy bomb here is
 * given an output buffer as large as its DECLARED length, so the FFI's capacity check cannot
 * be what refuses it: the -3 must come from the TOKREF per-reference charge. Positive frames
 * are compared byte-exact with the real files they encode. */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "boom_lz_ffi.h"

static int fails = 0;
#define CHECK(c, ...) do { if (c) { printf("ok:   "); } else { printf("FAIL: "); fails++; } printf(__VA_ARGS__); printf("\n"); } while (0)

static unsigned char* slurp(const char* p, long* n) {
  FILE* f = fopen(p, "rb"); if (!f) { perror(p); exit(2); }
  fseek(f, 0, SEEK_END); *n = ftell(f); fseek(f, 0, SEEK_SET);
  unsigned char* b = (unsigned char*)malloc(*n ? (size_t)*n : 1);
  if (fread(b, 1, (size_t)*n, f) != (size_t)*n) { perror("read"); exit(2); }
  fclose(f); return b;
}

static void pos(const char* fp, const char* ep) {
  long fn, en; unsigned char* f = slurp(fp, &fn); unsigned char* e = slurp(ep, &en);
  char* out = (char*)malloc((size_t)en + 1); int olen = 0;
  int rc = boom_json_struct_ppmd_decode(f, (int)fn, NULL, 0, out, (int)en + 1, &olen);
  CHECK(rc == 0 && olen == en && !memcmp(out, e, (size_t)en), "%s decode rc=%d len=%d byte-exact=%s", fp, rc, olen, rc == 0 && olen == en && !memcmp(out, e, (size_t)en) ? "yes" : "NO");
  /* a TOKREF frame with the TOKPACK bit also set is malformed (mutually exclusive) */
  unsigned char* bad = (unsigned char*)malloc((size_t)fn); memcpy(bad, f, (size_t)fn); bad[7] |= 0x08;
  rc = boom_json_struct_ppmd_decode(bad, (int)fn, NULL, 0, out, (int)en + 1, &olen);
  CHECK(rc == -1, "%s TOKPACK|TOKREF together refused rc=%d (expect -1)", fp, rc);
  free(bad); free(out); free(f); free(e);
}

/* Declared origLen is read from the header (5th varint after dictId). */
static unsigned long declared(const unsigned char* f) {
  size_t p = 8; unsigned long v[3] = {0, 0, 0};
  for (int k = 0; k < 3; k++) { unsigned long x = 0; int s = 0; unsigned char b; do { b = f[p++]; x |= (unsigned long)(b & 0x7f) << s; s += 7; } while (b & 0x80); v[k] = x; }
  return v[1];
}

static void bomb(const char* fp) {
  long fn; unsigned char* f = slurp(fp, &fn);
  unsigned long cap = declared(f) + 16;
  char* out = (char*)malloc(cap); int olen = 0;
  int rc = boom_json_struct_ppmd_decode(f, (int)fn, NULL, 0, out, (int)cap, &olen);
  CHECK(rc == -3, "%s refused rc=%d with a %lu-byte buffer (expect -3)", fp, rc, cap);
  free(out); free(f);
}

int main(void) {
  printf("boom_ffi_version() = %d\n", boom_ffi_version());
  CHECK(boom_ffi_version() >= 11500, "ffi version gate >= 11500 (TOKREF)");
  pos("testdata/json_struct_ppmd_tokref.boom", "../../benchmarks/llm-accuracy/tasks/real/github_prs_raw.json");
  pos("testdata/json_struct_ppmd_tokref_lit.boom", "../../benchmarks/micro-json/manifest.json");
  bomb("testdata/json_struct_ppmd_bomb_tokref_copy.boom");
  bomb("testdata/json_struct_ppmd_bomb_tokref_run.boom");
  if (fails) { printf("FAILED (%d)\n", fails); return 1; }
  printf("all TOKREF checks passed\n");
  return 0;
}
