/* test_bo_hostile_ffi.c - the adversarial Binary Object packed-array fixtures
 * (pact/conformance/fixtures/bo_hostile_*.boom, from pact/bo-hostile-vectors/make-vectors.mjs)
 * through the PUBLIC FFI boom_binary_decode, which is what the servers and the 11 FFI languages call.
 * Every fixture must be REFUSED (rc != 0) and write nothing. Run by `make test-bo-hostile`. */
#include "boom_lz_ffi.h"
#include <stdio.h>
#include <stdlib.h>
int main(int argc, char** argv) {
  int pass = 0, fail = 0;
  for (int i = 1; i < argc; ++i) {
    FILE* f = fopen(argv[i], "rb"); if (!f) { perror(argv[i]); return 2; }
    fseek(f, 0, SEEK_END); long n = ftell(f); fseek(f, 0, SEEK_SET);
    unsigned char* b = malloc((size_t)n); if (fread(b, 1, (size_t)n, f) != (size_t)n) return 2; fclose(f);
    char out[4096]; int out_len = 0;
    int rc = boom_binary_decode(b, (int)n, out, (int)sizeof out, &out_len);
    int ok = rc != 0;
    printf("%s rc=%d %s\n", ok ? "ok  " : "FAIL", rc, argv[i]);
    ok ? ++pass : ++fail; free(b);
  }
  printf("%d refused, %d decoded (must be 0)\n", pass, fail);
  return (fail || pass == 0) ? 1 : 0;
}
