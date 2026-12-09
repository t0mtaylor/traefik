/*
 * boom-turbo-encode / boom-css-micro-encode — shared FFI encoder CLIs.
 *
 * WHY THIS EXISTS. The SCOPE RULE (CLAUDE.md) makes JSON LZ Turbo 0x16 and CSS Micro
 * CM/CL encode-required in all 16 languages, but until 2026-11-16 only the nodejs
 * (and, for CSS Micro, wasm) images could produce them, so the per-format interop
 * matrix (pact/docker-matrix-test.js) had no cross-language ENCODE evidence for either.
 * libboom_lz exports both encoders (boom_json_lz_turbo_encode, boom_css_micro_encode),
 * so — exactly like boom-quantum-encode (boom_quantum_encode_cli.c) — this thin,
 * language-agnostic wrapper lets EVERY image that ships libboom_lz generate the frame,
 * through ONE implementation, byte-identically across the FFI images.
 *
 * ONE SOURCE, TWO BINARIES: compiled with -DBOOM_CLI_TURBO or -DBOOM_CLI_CSS_MICRO
 * (plugins/native/Makefile). The kind is fixed at build time, never sniffed from argv[0]
 * (the image shims exec a libexec path whose basename is not guaranteed).
 *
 * CONTRACT (same as every other boom-*-encode CLI — docker/boom-cli-shims.sh): reads
 * the file named by argv[1], or stdin when no argument is given, and writes the frame
 * to stdout. Never prints empty output on exit 0 (a silent-misread shape the interop
 * suite treats as a failure).
 *   boom-turbo-encode [FILE] [QUALITY]   JSON text -> 0x16|mode frame (minifying codec:
 *                                         decode yields the input with insignificant
 *                                         JSON whitespace removed, tokens verbatim)
 *   boom-css-micro-encode [FILE]          CSS text  -> CM/CL frame (smaller of the two;
 *                                         input > 65535 B is refused, exit 2: use Text LZ)
 *
 * Exit codes: 0 ok | 1 usage/IO/encode error | 2 input outside the format's domain.
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#if defined(BOOM_CLI_TURBO) == defined(BOOM_CLI_CSS_MICRO)
#error "build with exactly one of -DBOOM_CLI_TURBO / -DBOOM_CLI_CSS_MICRO"
#endif

/* Declared here rather than including boom_lz_ffi.h so the CLI compiles against nothing
 * but the library's stable C ABI — the symbols it actually calls. */
#ifdef BOOM_CLI_TURBO
#define PROG "boom-turbo-encode"
extern int boom_json_lz_turbo_encode(const char *json, int json_len, int quality,
                                     unsigned char *out, int out_capacity, int *out_len);
extern int boom_json_lz_turbo_max_size(int input_len);
#else
#define PROG "boom-css-micro-encode"
extern int boom_css_micro_encode(const char *css, int css_len,
                                 unsigned char *out, int out_capacity, int *out_len);
extern int boom_css_micro_max_size(int input_len);
#endif

static unsigned char *read_all(FILE *f, int *out_len) {
    size_t cap = 1 << 16, len = 0;
    unsigned char *buf = (unsigned char *)malloc(cap);
    if (!buf) return NULL;
    for (;;) {
        if (len == cap) {
            if (cap > (size_t)0x3FFFFFFF) { free(buf); return NULL; } /* int-sized API */
            cap *= 2;
            unsigned char *n = (unsigned char *)realloc(buf, cap);
            if (!n) { free(buf); return NULL; }
            buf = n;
        }
        size_t got = fread(buf + len, 1, cap - len, f);
        len += got;
        if (got == 0) break;
    }
    if (ferror(f)) { free(buf); return NULL; }
    *out_len = (int)len;
    return buf;
}

static int run_encode(const unsigned char *input, int in_len, int quality,
                      unsigned char *out, int cap, int *out_len) {
#ifdef BOOM_CLI_TURBO
    return boom_json_lz_turbo_encode((const char *)input, in_len, quality, out, cap, out_len);
#else
    (void)quality;
    return boom_css_micro_encode((const char *)input, in_len, out, cap, out_len);
#endif
}

int main(int argc, char **argv) {
    FILE *in = stdin;
    /* A first argument of "-" (or none) means stdin, so a quality can follow it. */
    if (argc > 1 && strcmp(argv[1], "-") != 0) {
        in = fopen(argv[1], "rb");
        if (!in) {
            fprintf(stderr, "%s: cannot open %s\n", PROG, argv[1]);
            return 1;
        }
    }
    int quality = 11;
#ifdef BOOM_CLI_TURBO
    if (argc > 2) {
        char *end = NULL;
        long q = strtol(argv[2], &end, 10);
        if (!end || *end || q < 1 || q > 11) {
            fprintf(stderr, "%s: quality must be 1-11, got '%s'\n", PROG, argv[2]);
            if (in != stdin) fclose(in);
            return 1;
        }
        quality = (int)q;
    }
#endif

    int in_len = 0;
    unsigned char *input = read_all(in, &in_len);
    if (in != stdin) fclose(in);
    if (!input) {
        fprintf(stderr, "%s: read error\n", PROG);
        return 1;
    }
    if (in_len <= 0) {
        fprintf(stderr, "%s: empty input\n", PROG);
        free(input);
        return 1;
    }

#ifdef BOOM_CLI_TURBO
    int cap = boom_json_lz_turbo_max_size(in_len);
#else
    int cap = boom_css_micro_max_size(in_len);
#endif
    if (cap < in_len + 64) cap = in_len + 64;
    unsigned char *out = (unsigned char *)malloc((size_t)cap);
    if (!out) {
        fprintf(stderr, "%s: out of memory\n", PROG);
        free(input);
        return 1;
    }

    int out_len = 0;
    int rc = run_encode(input, in_len, quality, out, cap, &out_len);
    if (rc == -1 && out_len > cap) {
        /* Capacity: retry once with the size the library asked for. */
        int need = out_len;
        unsigned char *bigger = (unsigned char *)realloc(out, (size_t)need);
        if (bigger) {
            out = bigger;
            out_len = 0;
            rc = run_encode(input, in_len, quality, out, need, &out_len);
        }
    }

    if (rc == -2) {
        fprintf(stderr, "%s: input (%d B) is outside this format's domain (rc=-2)%s\n", PROG, in_len,
#ifdef BOOM_CLI_CSS_MICRO
                " — CSS Micro frames hold at most 65535 B; use Text LZ (boom-text-encode)"
#else
                ""
#endif
        );
        free(out);
        free(input);
        return 2;
    }
    if (rc != 0 || out_len <= 0) {
        fprintf(stderr, "%s: encode failed (rc=%d)\n", PROG, rc);
        free(out);
        free(input);
        return 1;
    }
    if (fwrite(out, 1, (size_t)out_len, stdout) != (size_t)out_len) {
        fprintf(stderr, "%s: write error\n", PROG);
        free(out);
        free(input);
        return 1;
    }
    free(out);
    free(input);
    return 0;
}
