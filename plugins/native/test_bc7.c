/*
 * test_bc7.c — BC7 lossless tournament round-trip test for libboom_lz.
 *
 * Encodes a real BC7 .dds (from the GACL InsectsDemo corpus — NO synthetic
 * data) via boom_bc7_encode_lossless, decodes it back via
 * boom_bc7_decode_lossless, and verifies byte-identical round-trip.
 *
 * Also dumps the C++-produced Quantum payload to <input>.boomdds so the Rust
 * reference decoder (quantum::decompress) can cross-validate byte-identity.
 *
 * Usage: test_bc7 <bc7.dds> [out.boomdds]
 */
#include "boom_lz_ffi.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static unsigned char* read_file(const char* path, int* out_len) {
    FILE* f = fopen(path, "rb");
    if (!f) { fprintf(stderr, "cannot open %s\n", path); return NULL; }
    fseek(f, 0, SEEK_END);
    long sz = ftell(f);
    fseek(f, 0, SEEK_SET);
    unsigned char* buf = (unsigned char*)malloc(sz);
    if (!buf) { fclose(f); return NULL; }
    if (fread(buf, 1, sz, f) != (size_t)sz) { fclose(f); free(buf); return NULL; }
    fclose(f);
    *out_len = (int)sz;
    return buf;
}

/* --hostile <frame>: a standalone-DDS frame that must be REFUSED with -3 (the
 * amplification bound) and nothing written - e.g. pact/quantum-vectors/hostile/
 * dds_declared_64m.qbin, whose 170 B frame declares a 64 MiB texture. The output buffer is
 * deliberately generous so a refusal cannot be blamed on capacity. */
static int run_hostile(const char* path) {
    int len = 0;
    unsigned char* frame = read_file(path, &len);
    if (!frame) return 2;
    const int cap = 80 * 1024 * 1024;
    unsigned char* out = (unsigned char*)malloc(cap);
    int out_len = 12345;
    int rc = boom_bc7_decode_lossless(frame, len, out, cap, &out_len);
    printf("hostile %s: rc=%d out_len=%d\n", path, rc, out_len);
    free(frame); free(out);
    if (rc != -3 || out_len != 0) {
        fprintf(stderr, "FAIL: hostile standalone-DDS frame must be refused -3 with out_len 0\n");
        return 1;
    }
    printf("hostile frame refused by the amplification bound OK\n");
    return 0;
}

int main(int argc, char** argv) {
    if (argc == 3 && strcmp(argv[1], "--hostile") == 0) return run_hostile(argv[2]);
    if (argc < 2) {
        fprintf(stderr, "usage: %s <bc7.dds> [out.boomdds] | --hostile <frame>\n", argv[0]);
        return 2;
    }

    int in_len = 0;
    unsigned char* input = read_file(argv[1], &in_len);
    if (!input) return 2;

    int cap = boom_bc7_max_size(in_len);
    unsigned char* enc = (unsigned char*)malloc(cap);
    int enc_len = 0;
    int rc = boom_bc7_encode_lossless(input, in_len, enc, cap, &enc_len);
    if (rc != 0) {
        fprintf(stderr, "FAIL: encode rc=%d (need %d, cap %d)\n", rc, enc_len, cap);
        return 1;
    }

    double ratio = 100.0 * (double)enc_len / (double)in_len;
    printf("encode: %d -> %d bytes (%.2f%% of original, sub-format 0x%02X)\n",
           in_len, enc_len, ratio, enc[2 /*combined*/ + 2 /*ver*/ - 1 ]);
    /* enc layout: [0]=0xD1 [1]=0x70 [2]=version [3]=sub_format ... */
    printf("        wire: combined=0x%02X extra=0x%02X version=0x%02X sub_format=0x%02X\n",
           enc[0], enc[1], enc[2], enc[3]);

    /* Round-trip decode in C. */
    unsigned char* dec = (unsigned char*)malloc(in_len + 64);
    int dec_len = 0;
    rc = boom_bc7_decode_lossless(enc, enc_len, dec, in_len + 64, &dec_len);
    if (rc != 0) {
        fprintf(stderr, "FAIL: decode rc=%d (need %d)\n", rc, dec_len);
        return 1;
    }
    if (dec_len != in_len || memcmp(dec, input, in_len) != 0) {
        fprintf(stderr, "FAIL: C round-trip mismatch (dec_len=%d in_len=%d)\n",
                dec_len, in_len);
        return 1;
    }
    printf("C round-trip: byte-identical OK\n");

    /* Dump the C++-produced payload for Rust cross-validation. */
    const char* out_path = (argc >= 3) ? argv[2] : NULL;
    char default_path[2048];
    if (!out_path) {
        snprintf(default_path, sizeof(default_path), "%s.boomdds", argv[1]);
        out_path = default_path;
    }
    FILE* of = fopen(out_path, "wb");
    if (of) {
        fwrite(enc, 1, enc_len, of);
        fclose(of);
        printf("wrote C++ payload: %s (%d bytes)\n", out_path, enc_len);
    }

    free(input); free(enc); free(dec);
    return 0;
}
