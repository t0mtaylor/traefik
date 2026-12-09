/*
 * Regression test for boom_json_lz_turbo_decode (flag 0x16 / wire 0x76/0x56/...).
 *
 * Standalone so it does not perturb the shared test_ffi.c harness. It:
 *   1. decodes the committed conformance fixture (a real 0x76 direct-mode frame)
 *      and asserts byte-exact equality with the JS reference decoder's output;
 *   2. asserts a non-turbo frame returns -2 (route to another decoder);
 *   3. asserts an amplification bomb (tiny frame declaring a 2e9 output length,
 *      flag 0xf6 static mode) is refused with -1 and writes nothing — proving the
 *      decompression-amplification guard is load-bearing, not decorative.
 *
 * Usage: test_json_lz_turbo <fixture.boom> <fixture.expected>
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "boom_lz_ffi.h"

static unsigned char* read_file(const char* path, int* len) {
    FILE* f = fopen(path, "rb");
    if (!f) { *len = -1; return NULL; }
    fseek(f, 0, SEEK_END); long s = ftell(f); fseek(f, 0, SEEK_SET);
    unsigned char* b = malloc(s > 0 ? s : 1);
    if (fread(b, 1, (size_t)s, f) != (size_t)s) { fclose(f); free(b); *len = -1; return NULL; }
    fclose(f); *len = (int)s; return b;
}

int main(int argc, char** argv) {
    if (argc < 3) { fprintf(stderr, "usage: %s <fixture.boom> <fixture.expected>\n", argv[0]); return 2; }
    printf("JSON LZ Turbo (flag 0x16) decode test\n");

    int fl = 0, el = 0;
    unsigned char* frame = read_file(argv[1], &fl);
    unsigned char* exp   = read_file(argv[2], &el);
    if (!frame || !exp) { fprintf(stderr, "FAIL: could not read fixtures\n"); return 1; }

    /* 1. byte-exact decode vs the JS reference. */
    int cap = el + 16;
    char* out = malloc(cap);
    int outlen = 0;
    int rc = boom_json_lz_turbo_decode(frame, fl, out, cap, &outlen);
    if (rc != 0) { fprintf(stderr, "FAIL: decode rc=%d (flag 0x%02x)\n", rc, frame[5]); return 1; }
    if (outlen != el || memcmp(out, exp, el) != 0) {
        fprintf(stderr, "FAIL: decode mismatch (%d vs expected %d)\n", outlen, el); return 1;
    }
    printf("  [PASS] fixture (flag 0x%02x) decoded byte-exact to %d bytes\n", frame[5], outlen);

    /* short output buffer -> -1 with the needed size reported. */
    rc = boom_json_lz_turbo_decode(frame, fl, out, 1, &outlen);
    if (rc != -1 || outlen != el) {
        fprintf(stderr, "FAIL: short buffer rc=%d outlen=%d (want -1/%d)\n", rc, outlen, el); return 1;
    }
    printf("  [PASS] short output buffer -> -1 with required size %d\n", outlen);

    /* 2. a BOOM Text LZ frame is not a Turbo frame -> -2. */
    unsigned char textlz[] = { 0x42,0x4F,0x4F,0x4D, 0x02, 0x01, 0x00 };
    rc = boom_json_lz_turbo_decode(textlz, (int)sizeof textlz, out, cap, &outlen);
    if (rc != -2) { fprintf(stderr, "FAIL: non-turbo frame rc=%d (want -2)\n", rc); return 1; }
    printf("  [PASS] non-Turbo (flag 0x01) frame rejected with -2\n");

    /* 3. amplification bomb: static mode (flag 0xf6) declaring a 2,000,000,000-byte
     * output from a ~24-byte frame must be refused BEFORE allocating. */
    unsigned char bomb[] = {
        0x42,0x4F,0x4F,0x4D, 0x02, 0xF6,            /* BOOM v2, flag 0xf6 (mode 0xE0 | 0x16) */
        0x80,0x94,0xEB,0xDC,0x03,                   /* turbo varint originalLength = 2e9 */
        0x07,                                       /* static marker 7 */
        0x80,0x94,0xEB,0xDC,0x03,                   /* inner originalLength = 2e9 */
        0x01,0x01,0x00,0x05,0x05,0x00,0x00,         /* token/lit/dist counts + stream sizes */
        0x00,0x00,0x00,0x01, 0x00,0x00,0x00,0x20    /* payload bytes */
    };
    outlen = 123;
    rc = boom_json_lz_turbo_decode(bomb, (int)sizeof bomb, out, cap, &outlen);
    if (rc != -1 || outlen != 0) {
        fprintf(stderr, "FAIL: amplification bomb rc=%d outlen=%d (want -1/0)\n", rc, outlen); return 1;
    }
    printf("  [PASS] amplification bomb (declares 2e9 B) refused with -1, nothing written\n");

    /* 4. inner-Text-LZ bomb: a direct-mode (0x76) frame whose inner BOOM Text LZ frame
     * declares a 2,000,000,000-byte output. The inner decode must be bounded and refuse
     * BEFORE boom::lz::textDecode allocates. */
    unsigned char innerbomb[] = {
        0x42,0x4F,0x4F,0x4D, 0x02, 0x76,            /* outer: flag 0x76 (mode 0x60 | 0x16) */
        0x64,                                       /* turbo originalLength = 100 */
        0x42,0x4F,0x4F,0x4D, 0x02, 0x01,            /* inner: BOOM v2 Text LZ (flag 0x01) */
        0x80,0x94,0xEB,0xDC,0x03,                   /* inner declared length = 2e9 */
        0x01,0x02,0x03,0x04                         /* payload */
    };
    outlen = 123;
    rc = boom_json_lz_turbo_decode(innerbomb, (int)sizeof innerbomb, out, cap, &outlen);
    if (rc != -1 || outlen != 0) {
        fprintf(stderr, "FAIL: inner Text LZ bomb rc=%d outlen=%d (want -1/0)\n", rc, outlen); return 1;
    }
    printf("  [PASS] inner Text LZ bomb (inner declares 2e9 B) refused with -1\n");

    free(frame); free(exp); free(out);
    printf("\nAll JSON LZ Turbo tests PASSED\n");
    return 0;
}
