/* test_json_struct_ppmd.c — flag 0x29 (structural PPMd large JSON) decode test for
 * libboom_lz. Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md.
 *
 * Arguments (any number, any order):
 *   pos:<frame>:<expected>[:<dict>]  frame must decode rc=0 BYTE-EXACT to <expected>
 *                                    (frames are produced by the JS reference encoder
 *                                    from REAL corpus files — no synthetic content)
 *   bomb:<frame>                     adversarial frame, must be refused with rc=-3
 *   reject:<frame>                   malformed frame, must be refused with rc=-1 (INTLANE
 *                                    placeholder-count and SIGNBITS-predecessor vectors)
 *
 * Every pos frame is also checked for: the dictId helper, the capacity-too-small
 * path (-1 + needed size), a flipped payload byte (must NOT return 0 with the
 * original bytes — CRC32 catches it), and reserved transform bits (-2).
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "boom_lz_ffi.h"

static unsigned char* slurp(const char* p, long* n) {
  FILE* f = fopen(p, "rb");
  if (!f) { fprintf(stderr, "cannot open %s\n", p); exit(2); }
  fseek(f, 0, SEEK_END); *n = ftell(f); fseek(f, 0, SEEK_SET);
  unsigned char* b = (unsigned char*)malloc(*n ? (size_t)*n : 1);
  if (*n && fread(b, 1, (size_t)*n, f) != (size_t)*n) { fprintf(stderr, "short read %s\n", p); exit(2); }
  fclose(f);
  return b;
}

static int fails = 0;
#define CHECK(cond, ...) do { if (!(cond)) { fails++; printf("FAIL: "); printf(__VA_ARGS__); printf("\n"); } \
                              else { printf("ok:   "); printf(__VA_ARGS__); printf("\n"); } } while (0)

static void positive(char* spec) {
  char* fp = strtok(spec, ":"); char* ep = strtok(NULL, ":"); char* dp = strtok(NULL, ":");
  long fn, en, dn = 0;
  unsigned char* frame = slurp(fp, &fn);
  unsigned char* exp = slurp(ep, &en);
  unsigned char* dict = dp ? slurp(dp, &dn) : NULL;
  unsigned int id = 99;
  int rc = boom_json_struct_ppmd_dict_id(frame, (int)fn, &id);
  CHECK(rc == 0 && (dp ? id != 0 : id == 0), "%s dictId helper rc=%d id=%u", fp, rc, id);

  int need = 0;
  rc = boom_json_struct_ppmd_decode(frame, (int)fn, dict, (int)dn, NULL, 0, &need);
  CHECK(rc == -1 && need == (int)en, "%s capacity probe rc=%d needed=%d (expect %ld)", fp, rc, need, en);

  char* out = (char*)malloc((size_t)en + 1);
  int olen = 0;
  rc = boom_json_struct_ppmd_decode(frame, (int)fn, dict, (int)dn, out, (int)en, &olen);
  CHECK(rc == 0 && olen == (int)en && memcmp(out, exp, (size_t)en) == 0,
        "%s decode rc=%d len=%d byte-exact=%s", fp, rc, olen,
        (rc == 0 && olen == (int)en && memcmp(out, exp, (size_t)en) == 0) ? "yes" : "NO");

  /* corruption: flip a MID-payload byte; it changes the symbol stream, so the
   * decoder must refuse (CRC32 / structure). The last bytes of a range-coder
   * stream are flush padding and may legitimately not change the output, so the
   * general property checked for the tail flip is: never rc=0 with WRONG bytes. */
  unsigned char* bad = (unsigned char*)malloc((size_t)fn);
  memcpy(bad, frame, (size_t)fn); bad[fn - fn / 3] ^= 0x5A;
  rc = boom_json_struct_ppmd_decode(bad, (int)fn, dict, (int)dn, out, (int)en, &olen);
  CHECK(rc != 0, "%s flipped mid-payload byte refused rc=%d", fp, rc);
  memcpy(bad, frame, (size_t)fn); bad[fn - 1] ^= 0x5A;
  rc = boom_json_struct_ppmd_decode(bad, (int)fn, dict, (int)dn, out, (int)en, &olen);
  CHECK(rc != 0 || (olen == (int)en && memcmp(out, exp, (size_t)en) == 0),
        "%s flipped tail byte: rc=%d, never a silent misread", fp, rc);

  /* reserved transform bit -> -2 (future layout), never a misread */
  memcpy(bad, frame, (size_t)fn); bad[7] |= 0x80;
  rc = boom_json_struct_ppmd_decode(bad, (int)fn, dict, (int)dn, out, (int)en, &olen);
  CHECK(rc == -2, "%s reserved transform bit rc=%d", fp, rc);

  free(bad); free(out); free(frame); free(exp); free(dict);
}

static void bomb(const char* fp) {
  long fn; unsigned char* frame = slurp(fp, &fn);
  static char out[1 << 20];
  int olen = 0;
  int rc = boom_json_struct_ppmd_decode(frame, (int)fn, NULL, 0, out, (int)sizeof out, &olen);
  if (rc == -1 && olen > (int)sizeof out) {
    /* An honest-length bomb asks for a bigger buffer first (rc -1 + needed size, <= W); a binding
     * then retries with that capacity, and only the running charge may refuse it. */
    char* big = (char*)malloc((size_t)olen);
    const int need = olen;
    rc = boom_json_struct_ppmd_decode(frame, (int)fn, NULL, 0, big, need, &olen);
    free(big);
  }
  CHECK(rc == -3, "%s adversarial frame refused rc=%d (expect -3)", fp, rc);
  free(frame);
}

static void reject(const char* fp) {
  long fn; unsigned char* frame = slurp(fp, &fn);
  static char out[1 << 20];
  int olen = 0;
  int rc = boom_json_struct_ppmd_decode(frame, (int)fn, NULL, 0, out, (int)sizeof out, &olen);
  CHECK(rc == -1, "%s malformed frame refused rc=%d (expect -1)", fp, rc);
  free(frame);
}

int main(int argc, char** argv) {
  printf("boom_ffi_version() = %d\n", boom_ffi_version());
  CHECK(boom_ffi_version() >= 11200, "ffi version gate >= 11200");
  for (int i = 1; i < argc; i++) {
    if (!strncmp(argv[i], "pos:", 4)) positive(argv[i] + 4);
    else if (!strncmp(argv[i], "bomb:", 5)) bomb(argv[i] + 5);
    else if (!strncmp(argv[i], "reject:", 7)) reject(argv[i] + 7);
    else { fprintf(stderr, "bad arg %s\n", argv[i]); return 2; }
  }
  printf("%s (%d failure%s)\n", fails ? "FAILED" : "PASSED", fails, fails == 1 ? "" : "s");
  return fails ? 1 : 0;
}
