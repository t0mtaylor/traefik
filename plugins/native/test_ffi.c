/**
 * BOOM LZ FFI - C test
 *
 * Verifies:
 *   1. Encodes "Hello World" repeated 100 times
 *   2. Output starts with BOOM magic (0x42 0x4F 0x4F 0x4D)
 *   3. Flag byte is 0x01 (Text LZ rANS)
 *   4. Compressed size < original size
 *   5. Roundtrip: decode matches original
 */

#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <sys/resource.h>
#include "boom_lz_ffi.h"

/* Read a whole file. Returns malloc'd buffer, *len set. NULL on failure. */
static unsigned char* read_file(const char* path, int* len) {
    FILE* f = fopen(path, "rb");
    if (!f) { fprintf(stderr, "FAIL: cannot open %s\n", path); return NULL; }
    fseek(f, 0, SEEK_END);
    long n = ftell(f);
    fseek(f, 0, SEEK_SET);
    if (n <= 0) { fclose(f); fprintf(stderr, "FAIL: empty %s\n", path); return NULL; }
    unsigned char* buf = (unsigned char*)malloc((size_t)n);
    if (!buf) { fclose(f); fprintf(stderr, "malloc failed\n"); return NULL; }
    if (fread(buf, 1, (size_t)n, f) != (size_t)n) {
        fclose(f); free(buf); fprintf(stderr, "FAIL: short read %s\n", path); return NULL;
    }
    fclose(f);
    *len = (int)n;
    return buf;
}

static int test_roundtrip(void) {
    /* Build input: "Hello World" x 100 */
    const char* chunk = "Hello World";
    int chunk_len = (int)strlen(chunk);
    int repeat = 100;
    int text_len = chunk_len * repeat;
    char* text = (char*)malloc(text_len + 1);
    if (!text) { fprintf(stderr, "malloc failed\n"); return 1; }

    for (int i = 0; i < repeat; i++) {
        memcpy(text + i * chunk_len, chunk, chunk_len);
    }
    text[text_len] = '\0';

    /* Allocate output buffer */
    int max_size = boom_text_max_size(text_len);
    unsigned char* compressed = (unsigned char*)malloc(max_size);
    if (!compressed) { fprintf(stderr, "malloc failed\n"); free(text); return 1; }

    int comp_len = 0;
    int rc;

    /* Encode */
    rc = boom_text_encode(text, text_len, 6, compressed, max_size, &comp_len);
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_text_encode returned %d\n", rc);
        free(text); free(compressed);
        return 1;
    }

    /* Check 1: BOOM magic */
    if (comp_len < 6) {
        fprintf(stderr, "FAIL: compressed output too short (%d bytes)\n", comp_len);
        free(text); free(compressed);
        return 1;
    }
    if (compressed[0] != 0x42 || compressed[1] != 0x4F ||
        compressed[2] != 0x4F || compressed[3] != 0x4D) {
        fprintf(stderr, "FAIL: missing BOOM magic bytes\n");
        free(text); free(compressed);
        return 1;
    }
    printf("  [PASS] BOOM magic bytes present\n");

    /* Check 2: Version 0x02 */
    if (compressed[4] != 0x02) {
        fprintf(stderr, "FAIL: expected version 0x02, got 0x%02x\n", compressed[4]);
        free(text); free(compressed);
        return 1;
    }
    printf("  [PASS] Version byte is 0x02\n");

    /* Check 3: Flag 0x01 (Text LZ rANS), NOT 0x03 (zlib) */
    if (compressed[5] != 0x01) {
        fprintf(stderr, "FAIL: expected flag 0x01, got 0x%02x\n", compressed[5]);
        free(text); free(compressed);
        return 1;
    }
    printf("  [PASS] Flag byte is 0x01 (Text LZ rANS)\n");

    /* Check 4: Compressed smaller than original */
    if (comp_len >= text_len) {
        fprintf(stderr, "FAIL: compressed (%d) >= original (%d)\n", comp_len, text_len);
        free(text); free(compressed);
        return 1;
    }
    printf("  [PASS] Compressed %d bytes < original %d bytes (%.1f%% ratio)\n",
           comp_len, text_len, 100.0 * comp_len / text_len);

    /* Check 5: Roundtrip decode */
    char* decoded = (char*)malloc(text_len + 1);
    if (!decoded) { fprintf(stderr, "malloc failed\n"); free(text); free(compressed); return 1; }

    int dec_len = 0;
    rc = boom_text_decode(compressed, comp_len, decoded, text_len + 1, &dec_len);
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_text_decode returned %d\n", rc);
        free(text); free(compressed); free(decoded);
        return 1;
    }

    if (dec_len != text_len) {
        fprintf(stderr, "FAIL: decoded length %d != original %d\n", dec_len, text_len);
        free(text); free(compressed); free(decoded);
        return 1;
    }

    if (memcmp(text, decoded, text_len) != 0) {
        fprintf(stderr, "FAIL: decoded content does not match original\n");
        free(text); free(compressed); free(decoded);
        return 1;
    }
    printf("  [PASS] Roundtrip decode matches original\n");

    /* Check version function */
    int ver = boom_ffi_version();
    /* A FLOOR, not an equality pin: every bump since 1.9.0 (10900) is additive and the
     * exact-match form went stale at 11000 (it failed `make test` at 11200 on HEAD). The
     * per-feature tests (test_json_struct_ppmd / test_json_tokref / test_primed_ppmd_text)
     * gate on the version their feature needs. */
    if (ver < 10900) {
        fprintf(stderr, "FAIL: boom_ffi_version returned %d, expected >= 10900\n", ver);
        free(text); free(compressed); free(decoded);
        return 1;
    }
    printf("  [PASS] boom_ffi_version() = %d\n", ver);

    free(text);
    free(compressed);
    free(decoded);
    return 0;
}

/* Quantum BOOM Binary (flag 0x26) encode -> decode roundtrip. */
static int test_quantum_roundtrip(void) {
    printf("Quantum binary roundtrip\n");

    int n = 20000;
    unsigned char* in = (unsigned char*)malloc(n);
    if (!in) { fprintf(stderr, "malloc failed\n"); return 1; }
    for (int i = 0; i < n; i++) in[i] = (unsigned char)('A' + (i % 16)); /* compressible */

    int cap = boom_quantum_max_size(n);
    unsigned char* enc = (unsigned char*)malloc(cap);
    int elen = 0;
    int rc = boom_quantum_encode_binary(in, n, enc, cap, &elen);
    if (rc != 0) { fprintf(stderr, "FAIL: quantum encode rc=%d\n", rc); free(in); free(enc); return 1; }
    if (enc[6] != 0x51) { fprintf(stderr, "FAIL: strategy marker 0x%02X != 0x51\n", enc[6]); free(in); free(enc); return 1; }
    printf("  [PASS] quantum encode %d -> %d bytes (marker 0x51)\n", n, elen);

    unsigned char* dec = (unsigned char*)malloc(n + 16);
    int dlen = 0;
    rc = boom_quantum_decode_binary(enc, elen, dec, n + 16, &dlen);
    if (rc != 0) { fprintf(stderr, "FAIL: quantum decode rc=%d\n", rc); free(in); free(enc); free(dec); return 1; }
    if (dlen != n || memcmp(in, dec, n) != 0) {
        fprintf(stderr, "FAIL: quantum roundtrip mismatch (dlen=%d)\n", dlen);
        free(in); free(enc); free(dec); return 1;
    }
    printf("  [PASS] quantum decode roundtrip matches (%d bytes)\n", dlen);

    /* Negative: corrupted flag must fail, not silently succeed. */
    unsigned char saved = enc[5];
    enc[5] = 0x00;
    int x = 0;
    rc = boom_quantum_decode_binary(enc, elen, dec, n + 16, &x);
    enc[5] = saved;
    if (rc != -1) { fprintf(stderr, "FAIL: bad-flag decode rc=%d, expected -1\n", rc); free(in); free(enc); free(dec); return 1; }
    printf("  [PASS] corrupted flag rejected (rc=-1)\n");

    free(in); free(enc); free(dec);
    return 0;
}


/*
 * CSS Micro (CM/CL) encode -> decode roundtrip on a REAL top-100 CSS file.
 * CLAUDE.md forbids synthetic corpora for compression tests: real CSS has
 * obfuscated class names and build-tool output that synthetic samples lack.
 */
static int test_css_micro_roundtrip(const char* path) {
    printf("CSS Micro roundtrip (real CSS: %s)\n", path);

    int css_len = 0;
    unsigned char* css = read_file(path, &css_len);
    if (!css) return 1;

    if (css_len > 65535) {
        /* Frame length field is 2 bytes: encoder must say "not this format". */
        fprintf(stderr, "FAIL: fixture %d bytes exceeds the CSS Micro ceiling; "
                        "pick a smaller real CSS file\n", css_len);
        free(css);
        return 1;
    }

    int cap = boom_css_micro_max_size(css_len);
    unsigned char* enc = (unsigned char*)malloc((size_t)cap);
    if (!enc) { fprintf(stderr, "malloc failed\n"); free(css); return 1; }

    clock_t t0 = clock();
    int elen = 0;
    int rc = boom_css_micro_encode((const char*)css, css_len, enc, cap, &elen);
    double ms = 1000.0 * (double)(clock() - t0) / CLOCKS_PER_SEC;
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_css_micro_encode rc=%d\n", rc);
        free(css); free(enc); return 1;
    }

    if (elen < 4 || enc[0] != 0x43 || (enc[1] != 0x4D && enc[1] != 0x4C)) {
        fprintf(stderr, "FAIL: output is not a CM/CL frame (%02X %02X)\n",
                enc[0], enc[1]);
        free(css); free(enc); return 1;
    }
    printf("  [PASS] magic \"%c%c\", %d -> %d bytes (%.1f%%), %.0f ms\n",
           enc[0], enc[1], css_len, elen, 100.0 * elen / css_len, ms);

    /* The 2-byte length field must carry the true original length. */
    int framed_len = enc[2] | (enc[3] << 8);
    if (framed_len != css_len) {
        fprintf(stderr, "FAIL: frame length %d != original %d\n", framed_len, css_len);
        free(css); free(enc); return 1;
    }
    printf("  [PASS] frame length field == original length (%d)\n", framed_len);

    /* Roundtrip through the library's own decoder. */
    char* dec = (char*)malloc((size_t)css_len + 16);
    if (!dec) { fprintf(stderr, "malloc failed\n"); free(css); free(enc); return 1; }
    int dlen = 0;
    rc = boom_css_micro_decode(enc, elen, dec, css_len + 16, &dlen);
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_css_micro_decode rc=%d\n", rc);
        free(css); free(enc); free(dec); return 1;
    }
    if (dlen != css_len || memcmp(css, dec, (size_t)css_len) != 0) {
        fprintf(stderr, "FAIL: CSS Micro roundtrip mismatch (dlen=%d, orig=%d)\n",
                dlen, css_len);
        free(css); free(enc); free(dec); return 1;
    }
    printf("  [PASS] decode roundtrip byte-identical (%d bytes)\n", dlen);

    /* Buffer-too-small must report the size needed, not truncate. */
    int need = 0;
    rc = boom_css_micro_encode((const char*)css, css_len, enc, 4, &need);
    if (rc != -1 || need != elen) {
        fprintf(stderr, "FAIL: short-buffer encode rc=%d need=%d (expected -1/%d)\n",
                rc, need, elen);
        free(css); free(enc); free(dec); return 1;
    }
    printf("  [PASS] short output buffer -> -1 with required size %d\n", need);

    free(css); free(enc); free(dec);
    return 0;
}

/*
 * Cross-implementation decode: the committed conformance fixture css_micro.boom
 * was produced by the JS reference encoder (cssMicroEncodeBest). This library's
 * decoder must reproduce css_micro.expected from it byte-for-byte - the other
 * half of the interop contract that test_css_micro_roundtrip proves outbound.
 */
static int test_css_micro_decode_js_fixture(const char* boom_path,
                                            const char* expected_path) {
    printf("CSS Micro decode of the JS-produced conformance fixture\n");

    int enc_len = 0, exp_len = 0;
    unsigned char* enc = read_file(boom_path, &enc_len);
    if (!enc) return 1;
    unsigned char* exp = read_file(expected_path, &exp_len);
    if (!exp) { free(enc); return 1; }

    char* dec = (char*)malloc((size_t)exp_len + 16);
    if (!dec) { fprintf(stderr, "malloc failed\n"); free(enc); free(exp); return 1; }

    int dlen = 0;
    int rc = boom_css_micro_decode(enc, enc_len, dec, exp_len + 16, &dlen);
    if (rc != 0) {
        fprintf(stderr, "FAIL: decode of JS fixture rc=%d\n", rc);
        free(enc); free(exp); free(dec); return 1;
    }
    if (dlen != exp_len || memcmp(exp, dec, (size_t)exp_len) != 0) {
        fprintf(stderr, "FAIL: JS fixture decode mismatch (%d vs expected %d)\n",
                dlen, exp_len);
        free(enc); free(exp); free(dec); return 1;
    }
    printf("  [PASS] JS-encoded %d B frame decoded to the expected %d B\n",
           enc_len, dlen);

    free(enc); free(exp); free(dec);
    return 0;
}

/*
 * Quantum JSON (flag 0x25) encode -> decode roundtrip on a real PACT fixture.
 * This is the minimal RAW+ZSTD strategy (marker 0x51), not the 19-engine
 * tournament - see boom_lz_ffi.h for what that does and does not mean.
 */
static int test_quantum_json_roundtrip(const char* path) {
    printf("Quantum JSON flag 0x25 roundtrip (real fixture: %s)\n", path);

    int n = 0;
    unsigned char* in = read_file(path, &n);
    if (!in) return 1;

    int cap = boom_quantum_max_size(n);
    unsigned char* enc = (unsigned char*)malloc((size_t)cap);
    if (!enc) { fprintf(stderr, "malloc failed\n"); free(in); return 1; }

    int elen = 0;
    int rc = boom_quantum_encode_json((const char*)in, n, enc, cap, &elen);
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_quantum_encode_json rc=%d\n", rc);
        free(in); free(enc); return 1;
    }
    if (elen < 8 || enc[0] != 0x42 || enc[1] != 0x4F || enc[2] != 0x4F ||
        enc[3] != 0x4D || enc[4] != 0x01 || enc[5] != 0x25) {
        fprintf(stderr, "FAIL: not a flag-0x25 BOOM header\n");
        free(in); free(enc); return 1;
    }
    if (enc[6] != 0x51) {
        fprintf(stderr, "FAIL: strategy marker 0x%02X != 0x51\n", enc[6]);
        free(in); free(enc); return 1;
    }
    printf("  [PASS] header 424F4F4D0125, marker 0x51, %d -> %d bytes (%.1f%%)\n",
           n, elen, 100.0 * elen / n);

    char* dec = (char*)malloc((size_t)n + 16);
    if (!dec) { fprintf(stderr, "malloc failed\n"); free(in); free(enc); return 1; }
    int dlen = 0;
    rc = boom_quantum_decode_json(enc, elen, dec, n + 16, &dlen);
    if (rc != 0) {
        fprintf(stderr, "FAIL: boom_quantum_decode_json rc=%d\n", rc);
        free(in); free(enc); free(dec); return 1;
    }
    if (dlen != n || memcmp(in, dec, (size_t)n) != 0) {
        fprintf(stderr, "FAIL: 0x25 roundtrip mismatch (dlen=%d, orig=%d)\n", dlen, n);
        free(in); free(enc); free(dec); return 1;
    }
    printf("  [PASS] decode roundtrip byte-identical (%d bytes)\n", dlen);

    /* A tournament strategy this minimal decoder cannot invert must return -2,
     * never a truncated or corrupt body. */
    unsigned char saved = enc[6];
    enc[6] = 0x0C1;  /* DOMAIN_DICT + ZSTD - needs the dictionary corpus */
    int x = 0;
    rc = boom_quantum_decode_json(enc, elen, dec, n + 16, &x);
    enc[6] = saved;
    if (rc != -2) {
        fprintf(stderr, "FAIL: unsupported strategy rc=%d, expected -2\n", rc);
        free(in); free(enc); free(dec); return 1;
    }
    printf("  [PASS] unsupported Quantum strategy rejected (rc=-2)\n");

    /* A 0x26 payload must not be accepted by the 0x25 decoder and vice versa. */
    enc[5] = 0x26;
    rc = boom_quantum_decode_json(enc, elen, dec, n + 16, &x);
    enc[5] = 0x25;
    if (rc != -1) {
        fprintf(stderr, "FAIL: 0x26 payload into 0x25 decoder rc=%d, expected -1\n", rc);
        free(in); free(enc); free(dec); return 1;
    }
    printf("  [PASS] flag 0x26 payload rejected by the 0x25 decoder (rc=-1)\n");

    free(in); free(enc); free(dec);
    return 0;
}

/*
 * BOOM Micro through the SHARED LIBRARY, both directions, against bytes the
 * JavaScript reference encoder produced.
 *
 * The fixtures are the committed conformance vectors in pact/micro-vectors:
 * intact.micro is `microEncode(benchmarks/micro-json/corpus/ghuser_fabpot.json)`
 * out of dist/micro.js, and intact.expected is that corpus file. So this proves
 *   (a) the dylib DECODES a frame it did not produce, byte-exactly, and
 *   (b) the dylib RE-ENCODES that input to the same bytes JavaScript emitted.
 * (b) is the conformance gate; (a) alone would pass for fifteen different
 * encoders (see plugins/python/boom/micro/PORTING.md section 4).
 */
static int test_micro_roundtrip(const char* frame_path, const char* expected_path) {
    printf("\nBOOM Micro (0xB1/0xB9) round-trip against the JS reference frame\n");

    int frame_len = 0, exp_len = 0;
    unsigned char* frame = read_file(frame_path, &frame_len);
    if (!frame) return 1;
    unsigned char* exp = read_file(expected_path, &exp_len);
    if (!exp) { free(frame); return 1; }

    /* (a) decode the JS-produced frame */
    char* dec = (char*)malloc((size_t)exp_len + 16);
    if (!dec) { fprintf(stderr, "malloc failed\n"); free(frame); free(exp); return 1; }
    int dlen = 0;
    int rc = boom_micro_decode(frame, frame_len, dec, exp_len + 16, &dlen);
    if (rc != 0 || dlen != exp_len || memcmp(exp, dec, (size_t)exp_len) != 0) {
        fprintf(stderr, "FAIL: micro decode of the JS frame rc=%d, %d B vs expected %d B\n",
                rc, dlen, exp_len);
        free(frame); free(exp); free(dec); return 1;
    }
    printf("  [PASS] JS-encoded %d B frame decoded to the expected %d B\n", frame_len, dlen);

    /* (b) re-encode and demand byte identity with the JS frame */
    int cap = boom_micro_max_size(exp_len);
    unsigned char* enc = (unsigned char*)malloc((size_t)cap);
    if (!enc) { fprintf(stderr, "malloc failed\n"); free(frame); free(exp); free(dec); return 1; }
    int elen = 0;
    rc = boom_micro_encode((const char*)exp, exp_len, enc, cap, &elen);
    if (rc != 0) {
        fprintf(stderr, "FAIL: micro encode rc=%d\n", rc);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    if (elen != frame_len || memcmp(enc, frame, (size_t)frame_len) != 0) {
        int off = 0;
        while (off < elen && off < frame_len && enc[off] == frame[off]) off++;
        fprintf(stderr, "FAIL: micro encode is NOT byte-identical to the JS reference "
                        "(%d B vs %d B, first differing byte at offset %d)\n",
                elen, frame_len, off);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    printf("  [PASS] re-encode is byte-identical to the JS reference (%d B, %.1f%% of %d B)\n",
           elen, 100.0 * elen / exp_len, exp_len);

    /* not this format: the WHOLE header byte is compared, so 0xB3 (a future
     * version) is -2 and not a v1 payload. (0xB2 was the probe until ffi 1.10.0
     * made it Micro v2, a real format; the stale probe then failed with -1.) */
    unsigned char bad[8];
    memcpy(bad, frame, 8);
    bad[0] = 0xB3;
    rc = boom_micro_decode(bad, 8, dec, exp_len + 16, &dlen);
    if (rc != -2) {
        fprintf(stderr, "FAIL: header 0xB3 rc=%d, expected -2 (not this format)\n", rc);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    unsigned char not_micro[8] = {0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x01, 0x00, 0x00};
    rc = boom_micro_decode(not_micro, 8, dec, exp_len + 16, &dlen);
    if (rc != -2) {
        fprintf(stderr, "FAIL: BOOM envelope into the micro decoder rc=%d, expected -2\n", rc);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    printf("  [PASS] non-Micro and future-version headers return -2\n");

    /* buffer too small: -1 with the required size in *out_len */
    rc = boom_micro_decode(frame, frame_len, dec, 4, &dlen);
    if (rc != -1 || dlen != exp_len) {
        fprintf(stderr, "FAIL: short decode buffer rc=%d out_len=%d, expected -1/%d\n",
                rc, dlen, exp_len);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    rc = boom_micro_encode((const char*)exp, exp_len, enc, 4, &elen);
    if (rc != -1 || elen != frame_len) {
        fprintf(stderr, "FAIL: short encode buffer rc=%d out_len=%d, expected -1/%d\n",
                rc, elen, frame_len);
        free(frame); free(exp); free(dec); free(enc); return 1;
    }
    printf("  [PASS] short buffers return -1 with the required size in *out_len\n");

    /* a damaged frame returns -1, never partially decoded data */
    unsigned char* damaged = (unsigned char*)malloc((size_t)frame_len);
    if (!damaged) { fprintf(stderr, "malloc failed\n"); free(frame); free(exp); free(dec); free(enc); return 1; }
    memcpy(damaged, frame, (size_t)frame_len);
    damaged[frame_len - 1] ^= 0xFF;
    damaged[frame_len / 2] ^= 0xFF;
    dlen = 0;
    rc = boom_micro_decode(damaged, frame_len, dec, exp_len + 16, &dlen);
    if (rc == 0 && (dlen != exp_len || memcmp(exp, dec, (size_t)exp_len) != 0)) {
        fprintf(stderr, "FAIL: damaged frame returned different bytes with rc=0\n");
        free(frame); free(exp); free(dec); free(enc); free(damaged); return 1;
    }
    if (rc != -1) {
        fprintf(stderr, "FAIL: damaged frame rc=%d, expected -1 (integrity, NOT the limit code -3)\n", rc);
        free(frame); free(exp); free(dec); free(enc); free(damaged); return 1;
    }
    printf("  [PASS] damaged frame rc=-1 (integrity, distinct from -3)\n");

    free(frame); free(exp); free(dec); free(enc); free(damaged);
    return 0;
}

/*
 * A declared LIMIT must return -3, NOT -1.
 *
 * MANIFEST.json requires limit failures to surface by NAME. Before ffi 10700 the
 * decoder caught everything and returned -1, so a binding could not tell a limit
 * breach from a checksum mismatch. Two of the three limit conditions are
 * expressible from the frame header and a binding can pre-validate them; the
 * WORK BUDGET is not - it is only knowable inside the decoder. That is why the
 * distinct code has to come from here.
 *
 * This test guards against the collapse being reintroduced, in BOTH directions:
 * a limit must be -3, and a merely-damaged frame must stay -1 (asserted above).
 */
static int test_micro_limit_code(const char* const* paths, int n) {
    char* dec = (char*)malloc(1 << 22);
    if (!dec) { fprintf(stderr, "malloc failed\n"); return 1; }
    for (int i = 0; i < n; i++) {
        int flen = 0;
        unsigned char* f = read_file(paths[i], &flen);
        if (!f) { fprintf(stderr, "FAIL: cannot read %s\n", paths[i]); free(dec); return 1; }
        int dlen = -1;
        int rc = boom_micro_decode(f, flen, dec, 1 << 22, &dlen);
        if (rc != -3 || dlen != 0) {
            fprintf(stderr, "FAIL: %s rc=%d out_len=%d, expected -3/0 (limit by name)\n",
                    paths[i], rc, dlen);
            free(f); free(dec); return 1;
        }
        free(f);
    }
    printf("  [PASS] all %d limit vectors return -3 with out_len 0 (not -1)\n", n);
    free(dec);
    return 0;
}


/*
 * THE CAPACITY GUARD, exercised rather than asserted.
 *
 * The bug this pins: `if ((int)result.size() > out_capacity)` wraps NEGATIVE past
 * INT_MAX, so the guard is skipped and the memcpy that follows runs with the full
 * untruncated size_t length. Every server module calls these entry points on
 * untrusted network frames.
 *
 * WHAT IS ACTUALLY REACHABLE ON A 4-CORE / 3 GB MACHINE, stated plainly rather than
 * papered over: a >INT_MAX RESULT cannot be produced here without a multi-gigabyte
 * allocation, so the wrap itself is NOT exercised by this test. What IS exercised,
 * with a poisoned sentinel after the buffer:
 *
 *   1. the ordinary too-small case writes NOTHING past out[out_capacity-1] and
 *      reports the needed size - the same code path, one branch earlier;
 *   2. a frame DECLARING a >INT_MAX payload is refused BEFORE the decoder allocates
 *      for it, with *out_len = 0 (the size is not representable, so a truncated
 *      figure would make the caller allocate too little and come straight back).
 *      This is the pre-decode guard, and it is the one that turns a decompression
 *      bomb into an early refusal;
 *   3. out_capacity = 1 and out_capacity = 0 are handled without a write.
 *
 * The sentinel is the honest part: a passing assertion about a comparison proves
 * nothing, whereas a clobbered sentinel is a real overflow caught.
 */
#define SENTINEL_LEN 64
static const unsigned char SENTINEL_BYTE = 0xA5;

static int sentinel_intact(const unsigned char* p) {
    for (int i = 0; i < SENTINEL_LEN; i++) {
        if (p[i] != SENTINEL_BYTE) return 0;
    }
    return 1;
}

static int test_capacity_guard(const char* css_path) {
    printf("\nCapacity guard (poisoned sentinel after the output buffer)\n");
    int fails = 0;

    int n = 0;
    unsigned char* css = read_file(css_path, &n);
    if (!css) { fprintf(stderr, "FAIL: cannot read %s\n", css_path); return 1; }

    /* A real Text LZ frame to decode. */
    int cap = boom_text_max_size(n);
    unsigned char* frame = malloc((size_t)cap);
    int frame_len = 0;
    if (boom_text_encode((const char*)css, n, 6, frame, cap, &frame_len) != 0) {
        fprintf(stderr, "FAIL: could not encode the fixture\n");
        free(css); free(frame);
        return 1;
    }

    /* 1. too-small buffer: report the needed size, write nothing past the end. */
    const int small = 16;
    unsigned char* buf = malloc((size_t)small + SENTINEL_LEN);
    memset(buf, 0, (size_t)small);
    memset(buf + small, SENTINEL_BYTE, SENTINEL_LEN);
    int out_len = -999;
    int rc = boom_text_decode(frame, frame_len, (char*)buf, small, &out_len);
    if (rc != -1) { printf("  [FAIL] too-small buffer rc=%d, expected -1\n", rc); fails++; }
    else if (out_len != n) {
        printf("  [FAIL] too-small buffer reported %d, expected the needed %d\n", out_len, n);
        fails++;
    } else if (!sentinel_intact(buf + small)) {
        printf("  [FAIL] SENTINEL CLOBBERED past a %d-byte buffer - heap overflow\n", small);
        fails++;
    } else {
        printf("  [PASS] too-small buffer: rc=-1, needed %d reported, sentinel intact\n", out_len);
    }

    /* 2. out_capacity = 1 and the refused out_capacity = 0. */
    out_len = -999;
    memset(buf + 1, SENTINEL_BYTE, SENTINEL_LEN);
    rc = boom_text_decode(frame, frame_len, (char*)buf, 1, &out_len);
    if (rc != -1 || !sentinel_intact(buf + 1)) {
        printf("  [FAIL] out_capacity=1 rc=%d, sentinel %s\n", rc,
               sentinel_intact(buf + 1) ? "intact" : "CLOBBERED");
        fails++;
    } else {
        printf("  [PASS] out_capacity=1: rc=-1, sentinel intact\n");
    }
    out_len = -999;
    rc = boom_text_decode(frame, frame_len, (char*)buf, 0, &out_len);
    if (rc != -1) { printf("  [FAIL] out_capacity=0 rc=%d, expected -1\n", rc); fails++; }
    else { printf("  [PASS] out_capacity=0 is refused\n"); }
    free(buf);

    /* 3. THE PRE-DECODE GUARD. A hand-built Text LZ envelope whose declared output
     *    size varint says 2^40 bytes. The decoder would allocate exactly that, so the
     *    refusal must happen before it is called - and it must report *out_len = 0,
     *    because 2^40 is not representable in the int this ABI returns.
     *
     *    0x42 4F 4F 4D | ver 02 | flag 01 | varint(1<<40) | one payload byte
     */
    {
        unsigned char bomb[32];
        int k = 0;
        bomb[k++] = 0x42; bomb[k++] = 0x4F; bomb[k++] = 0x4F; bomb[k++] = 0x4D;
        bomb[k++] = 0x02; bomb[k++] = 0x01;
        unsigned long long declared = 1ULL << 40;
        while (declared >= 0x80) { bomb[k++] = (unsigned char)((declared & 0x7F) | 0x80); declared >>= 7; }
        bomb[k++] = (unsigned char)declared;
        bomb[k++] = 0x06;   /* a block marker; never reached */

        unsigned char guard[8 + SENTINEL_LEN];
        memset(guard, 0, 8);
        memset(guard + 8, SENTINEL_BYTE, SENTINEL_LEN);
        out_len = -999;
        rc = boom_text_decode(bomb, k, (char*)guard, 8, &out_len);
        if (rc != -1) {
            printf("  [FAIL] a frame declaring 2^40 B returned rc=%d, expected -1\n", rc);
            fails++;
        } else if (out_len != 0) {
            printf("  [FAIL] a frame declaring 2^40 B reported out_len=%d; the needed size "
                   "is not representable so it must be 0\n", out_len);
            fails++;
        } else if (!sentinel_intact(guard + 8)) {
            printf("  [FAIL] SENTINEL CLOBBERED by the 2^40 frame\n");
            fails++;
        } else {
            printf("  [PASS] a frame declaring 2^40 B is refused pre-decode: rc=-1, "
                   "out_len=0, sentinel intact\n");
        }

        /* And the same shape at exactly INT_MAX + 1, the boundary itself. */
        k = 0;
        bomb[k++] = 0x42; bomb[k++] = 0x4F; bomb[k++] = 0x4F; bomb[k++] = 0x4D;
        bomb[k++] = 0x02; bomb[k++] = 0x01;
        declared = (unsigned long long)INT_MAX + 1ULL;
        while (declared >= 0x80) { bomb[k++] = (unsigned char)((declared & 0x7F) | 0x80); declared >>= 7; }
        bomb[k++] = (unsigned char)declared;
        bomb[k++] = 0x06;
        out_len = -999;
        rc = boom_text_decode(bomb, k, (char*)guard, 8, &out_len);
        if (rc != -1 || out_len != 0 || !sentinel_intact(guard + 8)) {
            printf("  [FAIL] INT_MAX+1 declared: rc=%d out_len=%d sentinel %s\n", rc, out_len,
                   sentinel_intact(guard + 8) ? "intact" : "CLOBBERED");
            fails++;
        } else {
            printf("  [PASS] INT_MAX+1 declared is refused pre-decode (the boundary itself)\n");
        }
    }

    free(css); free(frame);
    /* MUTATION-TESTED 2026-11-09, and the result is worth stating rather than hiding:
     *   removing the PRE-DECODE declared-size refusal makes this test RED (two cells),
     *   so that guard is genuinely covered;
     *   restoring the truncating `(int)n > out_capacity` cast inside boom_ffi_fits
     *   leaves this test GREEN, because a >INT_MAX RESULT cannot be produced on a
     *   3 GB machine. Do not read the passes above as coverage of the wrap itself.
     * The post-decode guard is correct by construction (it compares in size_t), and
     * for boom_text_decode it is unreachable anyway because the pre-decode refusal
     * fires first. It remains the ONLY guard for the formats that declare no output
     * size - streaming LZ 0x81 and boom_binary_decode - and that branch is untested. */
    printf("  NOT VERIFIED: a >INT_MAX RESULT is not produced here - that needs a\n");
    printf("                multi-gigabyte allocation this machine cannot afford, and a\n");
    printf("                mutant restoring the truncating cast still passes this test.\n");
    printf("                The pre-decode refusal above is what stops it being reachable\n");
    printf("                for boom_text_decode; 0x81 and boom_binary_decode declare no\n");
    printf("                output size and rely on the post-decode guard alone.\n");
    return fails == 0 ? 0 : 1;
}

/* php-ffi-outbuf N0 (2026-12-06): boom_text_decode bounds a DECLARED size by the INPUT
 * (max(64 KiB, 1024 x data_len)) and refuses past it with -3 BEFORE textDecode allocates.
 * pact/ffi-outbuf-vectors: ffi_outbuf_text_declared_huge is the real frame
 * text_lz_fse_tables.boom (809 B, 2166 B of text) with its length varint rewritten to
 * 200,000,000 B; before the fix it DECODED here to 200 MB of padding and every binding was
 * told to allocate that. Its control (the untouched frame) must still decode byte-exact.
 * Paths are relative to plugins/native (make's cwd); a missing vector FAILS, never skips.
 * Failure lines name the vector: "FAIL vector <name>". */
#define OUTBUF_VEC "../../pact/ffi-outbuf-vectors/"
#define OUTBUF_FIX "../../pact/conformance/fixtures/"
static long max_rss_kib(void) {
    struct rusage ru;
    if (getrusage(RUSAGE_SELF, &ru) != 0) return -1;
#ifdef __APPLE__
    return ru.ru_maxrss / 1024;   /* bytes on Darwin */
#else
    return ru.ru_maxrss;          /* KiB on Linux */
#endif
}
static int test_text_declared_bound(void) {
    printf("\nText LZ declared-size bound (pact/ffi-outbuf-vectors)\n");
    int fails = 0, hn = 0, cn = 0, en = 0;
    unsigned char* huge = read_file(OUTBUF_VEC "ffi_outbuf_text_declared_huge.boom", &hn);
    unsigned char* ctl = read_file(OUTBUF_FIX "text_lz_fse_tables.boom", &cn);
    unsigned char* exp = read_file(OUTBUF_FIX "text_lz_fse_tables.expected", &en);
    if (!huge || !ctl || !exp) {
        printf("  [FAIL] vector ffi_outbuf_text_declared_huge: vectors not found from %s\n", OUTBUF_VEC);
        free(huge); free(ctl); free(exp);
        return 1;
    }
    /* The refusal: rc -3, out_len 0, nothing written, and no 200 MB touched. */
    const int cap = 1 << 20;   /* what an input-tied binding would hand it */
    unsigned char* buf = malloc((size_t)cap + SENTINEL_LEN);
    memset(buf, 0, (size_t)cap);
    memset(buf + cap, SENTINEL_BYTE, SENTINEL_LEN);
    const long rss0 = max_rss_kib();
    int out_len = -999;
    int rc = boom_text_decode(huge, hn, (char*)buf, cap, &out_len);
    const long grew = max_rss_kib() - rss0;
    if (rc != -3 || out_len != 0) {
        printf("  [FAIL] vector ffi_outbuf_text_declared_huge: rc=%d out_len=%d, want -3 / 0 "
               "(%d B frame declaring 200000000 B)\n", rc, out_len, hn);
        fails++;
    } else if (grew > 16 * 1024) {
        printf("  [FAIL] vector ffi_outbuf_text_declared_huge: refused, but peak RSS grew %ld KiB "
               "first - the bound must run before textDecode allocates\n", grew);
        fails++;
    } else if (!sentinel_intact(buf + cap)) {
        printf("  [FAIL] vector ffi_outbuf_text_declared_huge: SENTINEL CLOBBERED\n");
        fails++;
    } else {
        printf("  [PASS] ffi_outbuf_text_declared_huge refused pre-decode: rc=-3, out_len=0, "
               "peak RSS +%ld KiB\n", grew);
    }
    /* The control: the same real frame, honest length, decodes byte-exact. */
    out_len = -999;
    rc = boom_text_decode(ctl, cn, (char*)buf, cap, &out_len);
    if (rc != 0 || out_len != en || memcmp(buf, exp, (size_t)en) != 0) {
        printf("  [FAIL] vector ffi_outbuf_text_control: rc=%d out_len=%d, want 0 / %d byte-exact\n",
               rc, out_len, en);
        fails++;
    } else {
        printf("  [PASS] ffi_outbuf_text_control decodes byte-exact (%d B)\n", en);
    }
    free(buf); free(huge); free(ctl); free(exp);
    return fails == 0 ? 0 : 1;
}

/* N0b (2026-12-06): boom_lz_prefix_dict_decode bounds the DECLARED payload length by
 * max(64 KiB, 1024 x (frame + dictionary)) and refuses past it with -3 BEFORE its -1
 * size report. ffi_outbuf_prefix_dict_declared_huge is the real frame lz_prefix_dict_v2
 * (554 B, 4888 B of payload against a 14465 B dictionary) with its payload-length varint
 * rewritten to 200,000,000 B; before the fix the library answered rc -1 + 200000000, i.e.
 * it told the caller to allocate 200 MB. The control (untouched frame) decodes byte-exact.
 * A missing vector FAILS, never skips. Failure lines name the vector. */
static int test_prefix_dict_declared_bound(void) {
    printf("\nPrefix-dictionary (0x19) declared-size bound (pact/ffi-outbuf-vectors)\n");
    int fails = 0, hn = 0, cn = 0, dn = 0, en = 0;
    unsigned char* huge = read_file(OUTBUF_VEC "ffi_outbuf_prefix_dict_declared_huge.boom", &hn);
    unsigned char* ctl = read_file(OUTBUF_FIX "lz_prefix_dict_v2.boom", &cn);
    unsigned char* dict = read_file(OUTBUF_FIX "lz_prefix_dict_v2.dict", &dn);
    unsigned char* exp = read_file(OUTBUF_FIX "lz_prefix_dict_v2.payload", &en);
    if (!huge || !ctl || !dict || !exp) {
        printf("  [FAIL] vector ffi_outbuf_prefix_dict_declared_huge: vectors not found from %s\n",
               OUTBUF_VEC);
        free(huge); free(ctl); free(dict); free(exp);
        return 1;
    }
    const int cap = 1 << 20;
    unsigned char* buf = malloc((size_t)cap + SENTINEL_LEN);
    memset(buf, 0, (size_t)cap);
    memset(buf + cap, SENTINEL_BYTE, SENTINEL_LEN);
    int out_len = -999;
    int rc = boom_lz_prefix_dict_decode(huge, hn, dict, dn, (char*)buf, cap, &out_len);
    if (rc != -3 || out_len != 0) {
        printf("  [FAIL] vector ffi_outbuf_prefix_dict_declared_huge: rc=%d out_len=%d, want -3 / 0 "
               "(%d B frame + %d B dictionary declaring 200000000 B)\n", rc, out_len, hn, dn);
        fails++;
    } else if (!sentinel_intact(buf + cap)) {
        printf("  [FAIL] vector ffi_outbuf_prefix_dict_declared_huge: SENTINEL CLOBBERED\n");
        fails++;
    } else {
        printf("  [PASS] ffi_outbuf_prefix_dict_declared_huge refused before a size report: "
               "rc=-3, out_len=0\n");
    }
    out_len = -999;
    rc = boom_lz_prefix_dict_decode(ctl, cn, dict, dn, (char*)buf, cap, &out_len);
    if (rc != 0 || out_len != en || memcmp(buf, exp, (size_t)en) != 0) {
        printf("  [FAIL] vector ffi_outbuf_prefix_dict_control: rc=%d out_len=%d, want 0 / %d "
               "byte-exact\n", rc, out_len, en);
        fails++;
    } else {
        printf("  [PASS] ffi_outbuf_prefix_dict_control decodes byte-exact (%d B)\n", en);
    }
    free(buf); free(huge); free(ctl); free(dict); free(exp);
    return fails == 0 ? 0 : 1;
}

/* PPMd Text (flag 0x1B) decode: a real JS frame byte-exact, the capacity
 * contract, the decompression-amplification bound (-3), and a non-0x1B frame
 * (-2). intact.boom1b is pyppmd's Ppmd8 var.I compression of intact.expected (a
 * real corpus file); bomb.boom1b is a tiny frame that would expand past the
 * min(256 MiB, in_len*256) bound. Regenerate with pact/ppmd-vectors/make-ppmd-vectors.py. */
static int test_ppmd_text(const char* frame_path, const char* expected_path,
                          const char* bomb_path) {
    int frame_len = 0, exp_len = 0;
    unsigned char* frame = read_file(frame_path, &frame_len);
    unsigned char* exp = read_file(expected_path, &exp_len);
    if (!frame || !exp) {
        fprintf(stderr, "FAIL: could not read PPMd vectors\n");
        free(frame); free(exp); return 1;
    }
    char* out = (char*)malloc(exp_len + 16);
    int out_len = 0;
    int rc = boom_ppmd_text_decode_frame(frame, (int)frame_len, out, (int)exp_len + 16, &out_len);
    if (rc != 0 || out_len != exp_len || memcmp(out, exp, exp_len) != 0) {
        fprintf(stderr, "FAIL: PPMd decode rc=%d out_len=%d (expected %d)\n", rc, out_len, exp_len);
        free(frame); free(exp); free(out); return 1;
    }
    printf("  [PASS] PPMd-Text %d B frame decoded to the expected %d B\n", frame_len, exp_len);

    /* capacity: a one-byte buffer -> -1 with *out_len = the needed size */
    char tiny[1]; out_len = 0;
    rc = boom_ppmd_text_decode_frame(frame, (int)frame_len, tiny, 1, &out_len);
    if (rc != -1 || out_len != exp_len) {
        fprintf(stderr, "FAIL: PPMd capacity rc=%d out_len=%d (expected -1/%d)\n", rc, out_len, exp_len);
        free(frame); free(exp); free(out); return 1;
    }
    printf("  [PASS] PPMd capacity guard: rc=-1, needed=%d\n", out_len);
    free(out);

    /* non-0x1B BOOM frame -> -2 (not this format) */
    unsigned char txt[8] = { 'B','O','O','M', 0x02, 0x01, 0, 0 };
    out_len = 0;
    rc = boom_ppmd_text_decode_frame(txt, 8, tiny, 1, &out_len);
    if (rc != -2) {
        fprintf(stderr, "FAIL: PPMd non-0x1B frame rc=%d (expected -2)\n", rc);
        free(frame); free(exp); return 1;
    }
    printf("  [PASS] PPMd rejects a non-0x1B BOOM frame with -2\n");

    /* amplification bound: the bomb must be refused -3, never OOM or partial */
    int bomb_len = 0;
    unsigned char* bomb = read_file(bomb_path, &bomb_len);
    if (bomb) {
        char sink[64]; out_len = 0;
        rc = boom_ppmd_text_decode_frame(bomb, (int)bomb_len, sink, (int)sizeof sink, &out_len);
        if (rc != -3 || out_len != 0) {
            fprintf(stderr, "FAIL: PPMd bomb rc=%d out_len=%d (expected -3/0)\n", rc, out_len);
            free(frame); free(exp); free(bomb); return 1;
        }
        printf("  [PASS] PPMd amplification bound: tiny bomb frame refused with -3\n");
        free(bomb);
    }
    free(frame); free(exp);
    return 0;
}

/* PPMd Text method 0x02 (Ppmd7 var.H) decode: the var.H frame is a pyppmd
 * Ppmd7 compression of the SAME real corpus file (byte-exact decode proves the
 * C decoder matches pyppmd/7-Zip var.H), and the var.H bomb (a tiny frame
 * declaring a huge length) must be refused by the amplification bound (-3). */
static int test_ppmd_text_h(const char* frame_path, const char* expected_path,
                            const char* bomb_path) {
    int frame_len = 0, exp_len = 0;
    unsigned char* frame = read_file(frame_path, &frame_len);
    unsigned char* exp = read_file(expected_path, &exp_len);
    if (!frame || !exp) {
        fprintf(stderr, "FAIL: could not read var.H PPMd vectors\n");
        free(frame); free(exp); return 1;
    }
    if (frame_len < 8 || frame[6] != 0x02) {
        fprintf(stderr, "FAIL: var.H vector is not method 0x02 (byte6=%d)\n", frame_len >= 7 ? frame[6] : -1);
        free(frame); free(exp); return 1;
    }
    char* out = (char*)malloc(exp_len + 16);
    int out_len = 0;
    int rc = boom_ppmd_text_decode_frame(frame, (int)frame_len, out, (int)exp_len + 16, &out_len);
    if (rc != 0 || out_len != exp_len || memcmp(out, exp, exp_len) != 0) {
        fprintf(stderr, "FAIL: var.H decode rc=%d out_len=%d (expected %d)\n", rc, out_len, exp_len);
        free(frame); free(exp); free(out); return 1;
    }
    printf("  [PASS] PPMd-Text var.H (0x02) %d B frame decoded to the expected %d B\n", frame_len, exp_len);
    free(out);

    int bomb_len = 0;
    unsigned char* bomb = read_file(bomb_path, &bomb_len);
    if (bomb) {
        char sink[64]; out_len = 0;
        rc = boom_ppmd_text_decode_frame(bomb, (int)bomb_len, sink, (int)sizeof sink, &out_len);
        if (rc != -3 || out_len != 0) {
            fprintf(stderr, "FAIL: var.H bomb rc=%d out_len=%d (expected -3/0)\n", rc, out_len);
            free(frame); free(exp); free(bomb); return 1;
        }
        printf("  [PASS] PPMd var.H amplification bound: tiny bomb frame refused with -3\n");
        free(bomb);
    }
    free(frame); free(exp);
    return 0;
}

/* PPMd Text method 0x02 (Ppmd7 var.H) ENCODE: encoding the reference plaintext
 * at the frozen var.H default (order 32, memCode 2 -> params 0x82) MUST produce
 * the committed reference frame BYTE-FOR-BYTE. The reference frame is pyppmd /
 * the JS reference output, so this proves C-encode == the JS reference. Then the
 * freshly produced frame must decode back to the plaintext (round-trip). */
static int test_ppmd_text_h_encode(const char* expected_path, const char* frame_path) {
    int exp_len = 0, frame_len = 0;
    unsigned char* exp = read_file(expected_path, &exp_len);
    unsigned char* frame = read_file(frame_path, &frame_len);
    if (!exp || !frame) {
        fprintf(stderr, "FAIL: could not read var.H encode vectors\n");
        free(exp); free(frame); return 1;
    }
    int cap = (int)frame_len + 64, out_len = 0;
    unsigned char* got = (unsigned char*)malloc(cap);
    int rc = boom_ppmd_text_encode(0x02, 32, 2, exp, (int)exp_len, got, cap, &out_len);
    if (rc != 0 || out_len != frame_len || memcmp(got, frame, frame_len) != 0) {
        fprintf(stderr, "FAIL: var.H encode rc=%d out_len=%d (expected byte-identical %d B frame)\n",
                rc, out_len, frame_len);
        free(exp); free(frame); free(got); return 1;
    }
    printf("  [PASS] PPMd-Text var.H (0x02) encode: %d B plaintext -> %d B frame, BYTE-IDENTICAL to the reference\n",
           exp_len, out_len);
    /* round-trip the freshly-encoded frame */
    char* dec = (char*)malloc(exp_len + 16); int dlen = 0;
    rc = boom_ppmd_text_decode_frame(got, out_len, dec, (int)exp_len + 16, &dlen);
    if (rc != 0 || dlen != exp_len || memcmp(dec, exp, exp_len) != 0) {
        fprintf(stderr, "FAIL: var.H encode->decode round-trip rc=%d dlen=%d\n", rc, dlen);
        free(exp); free(frame); free(got); free(dec); return 1;
    }
    printf("  [PASS] PPMd-Text var.H encode->decode round-trip byte-exact\n");
    /* bounded (server) encode: a ceiling the stream fits under gives the SAME frame; a tiny
     * ceiling aborts early with -1 and out_len 0 (proves the bound is load-bearing). */
    out_len = 0;
    rc = boom_ppmd_text_encode_bounded(0x02, 32, 2, exp, (int)exp_len, (int)frame_len * 2, got, cap, &out_len);
    if (rc != 0 || out_len != frame_len || memcmp(got, frame, frame_len) != 0) {
        fprintf(stderr, "FAIL: bounded var.H encode rc=%d out_len=%d (expected the reference frame)\n", rc, out_len);
        free(exp); free(frame); free(got); free(dec); return 1;
    }
    out_len = 123;
    rc = boom_ppmd_text_encode_bounded(0x02, 32, 2, exp, (int)exp_len, 16, got, cap, &out_len);
    if (rc != -1 || out_len != 0) {
        fprintf(stderr, "FAIL: bounded encode with a 16 B stream ceiling: rc=%d out_len=%d (want -1, 0)\n", rc, out_len);
        free(exp); free(frame); free(got); free(dec); return 1;
    }
    printf("  [PASS] PPMd-Text bounded encode: byte-identical under the ceiling, aborts (-1) above it\n");
    /* unsupported method is -2 */
    out_len = 0;
    rc = boom_ppmd_text_encode(0x01, 6, 0, exp, (int)exp_len, got, cap, &out_len);
    if (rc != -2) {
        fprintf(stderr, "FAIL: var.I encode should be -2 (not built), got %d\n", rc);
        free(exp); free(frame); free(got); free(dec); return 1;
    }
    printf("  [PASS] PPMd-Text encode of method 0x01 refused with -2 (var.I encode not built)\n");
    free(exp); free(frame); free(got); free(dec);
    return 0;
}

int main(int argc, char** argv) {
    printf("BOOM LZ FFI Test\n");
    printf("=================\n");

    const char* css_fixture   = (argc > 1) ? argv[1] : NULL;
    const char* json_fixture  = (argc > 2) ? argv[2] : NULL;
    const char* micro_boom    = (argc > 3) ? argv[3] : NULL;
    const char* micro_expect  = (argc > 4) ? argv[4] : NULL;
    const char* bmicro_frame  = (argc > 5) ? argv[5] : NULL;
    const char* bmicro_expect = (argc > 6) ? argv[6] : NULL;
    /* args 7-10 are the four micro limit vectors; 11-13 are the PPMd vectors. */
    const char* ppmd_frame    = (argc > 11) ? argv[11] : NULL;
    const char* ppmd_expect   = (argc > 12) ? argv[12] : NULL;
    const char* ppmd_bomb     = (argc > 13) ? argv[13] : NULL;
    /* 14-15: method 0x02 (Ppmd7 var.H) frame + bomb (same expected as arg 12). */
    const char* ppmdh_frame   = (argc > 14) ? argv[14] : NULL;
    const char* ppmdh_bomb    = (argc > 15) ? argv[15] : NULL;

    int result = test_roundtrip();
    if (result == 0 && css_fixture) result = test_capacity_guard(css_fixture);
    if (result == 0) result = test_text_declared_bound();
    if (result == 0) result = test_prefix_dict_declared_bound();
    if (result == 0) result = test_quantum_roundtrip();
    if (result == 0 && css_fixture)  result = test_css_micro_roundtrip(css_fixture);
    if (result == 0 && json_fixture) result = test_quantum_json_roundtrip(json_fixture);
    if (result == 0 && micro_boom && micro_expect) {
        result = test_css_micro_decode_js_fixture(micro_boom, micro_expect);
    }
    if (result == 0 && bmicro_frame && bmicro_expect) {
        result = test_micro_roundtrip(bmicro_frame, bmicro_expect);
    if (result == 0 && argc > 10) {
        const char* limits[4] = { argv[7], argv[8], argv[9], argv[10] };
        result = test_micro_limit_code(limits, 4);
    }
    }
    if (result == 0 && ppmdh_frame && ppmd_expect) {
        result = test_ppmd_text_h(ppmdh_frame, ppmd_expect, ppmdh_bomb);
    }
    if (result == 0 && ppmd_expect && ppmdh_frame) {
        result = test_ppmd_text_h_encode(ppmd_expect, ppmdh_frame);
    }
    if (result == 0 && ppmd_frame && ppmd_expect) {
        result = test_ppmd_text(ppmd_frame, ppmd_expect, ppmd_bomb);
    }
    if (result == 0 && (!css_fixture || !json_fixture || !micro_boom || !micro_expect ||
                        !bmicro_frame || !bmicro_expect)) {
        fprintf(stderr, "FAIL: real fixtures not supplied (usage: test_ffi "
                        "<real.css> <real.json> <css_micro.boom> <css_micro.expected> "
                        "<intact.micro> <intact.expected>)\n");
        result = 1;
    }

    if (result == 0) {
        printf("\nAll tests PASSED\n");
    } else {
        printf("\nTests FAILED\n");
    }
    return result;
}
