/*
 * boom-quantum-encode — the shared FFI Quantum encoder CLI.
 *
 * WHY THIS EXISTS. The Quantum encoder's full 19-engine tournament is JavaScript-
 * only and its SOURCE is private, but the RAW+ZSTD baseline (strategy marker 0x51)
 * ships compiled inside libboom_lz as boom_quantum_encode_json / _binary. That 0x51
 * frame is the ONE Quantum marker every implementation can decode (CLAUDE.md:
 * "0x51 is the only marker every implementation can read, so cross-language paths
 * MUST use it" — interopBaseline). This CLI is a thin, language-agnostic wrapper
 * over those two entry points so that EVERY image that ships libboom_lz can GENERATE
 * a Quantum frame, not just decode one — the gap the per-format interop matrix
 * (pact/docker-matrix-test.js) found fleet-wide. Because all eleven FFI languages
 * share this one binary and the one C++ encoder behind it, their output is
 * byte-identical, which is exactly what the interop baseline needs.
 *
 * CONTRACT (same as every other boom-*-encode CLI — docker/boom-cli-shims.sh):
 *   reads the file named by argv[1], or stdin when no argument is given (the shim
 *   spools stdin to a temp file and passes that path), and writes the frame to
 *   stdout. A BOOM-magic input is treated as a pre-encoded .boom binary and routed
 *   to boom_quantum_encode_binary (flag 0x26); anything else is treated as JSON text
 *   and routed to boom_quantum_encode_json (flag 0x25).
 *
 * STORE GUARD (SECURITY, CLAUDE.md "The Quantum encoders enforce a STORE GUARD and
 * report it as -1"): the encoder REFUSES to emit a frame that is >= the input
 * ("never emit a compressed form that is larger than the input; send it
 * uncompressed"). This CLI surfaces that refusal as a non-zero exit with a message
 * on stderr — it NEVER emits a larger-than-input frame, and it never prints empty
 * output on exit 0 (a silent-misread shape the interop suite treats as failure).
 *
 * Exit codes: 0 ok | 1 usage/IO error | 2 encode refused (store guard / incompressible).
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

/* Declared here rather than including boom_lz_ffi.h so this CLI compiles against
 * nothing but the library's stable C ABI — the four symbols it actually calls. */
extern int boom_ffi_version(void);
extern int boom_quantum_max_size(int input_len);
extern int boom_quantum_encode_json(const char *json_text, int json_len,
                                     unsigned char *out, int out_capacity, int *out_len);
extern int boom_quantum_encode_binary(const unsigned char *input, int input_len,
                                       unsigned char *out, int out_capacity, int *out_len);

static unsigned char *read_all(FILE *f, int *out_len) {
    size_t cap = 1 << 16, len = 0;
    unsigned char *buf = (unsigned char *)malloc(cap);
    if (!buf) return NULL;
    for (;;) {
        if (len == cap) {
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

int main(int argc, char **argv) {
    const char *prog = "boom-quantum-encode";
    FILE *in = stdin;
    if (argc > 1) {
        in = fopen(argv[1], "rb");
        if (!in) {
            fprintf(stderr, "%s: cannot open %s\n", prog, argv[1]);
            return 1;
        }
    }

    int in_len = 0;
    unsigned char *input = read_all(in, &in_len);
    if (in != stdin) fclose(in);
    if (!input) {
        fprintf(stderr, "%s: read error\n", prog);
        return 1;
    }
    if (in_len <= 0) {
        fprintf(stderr, "%s: empty input\n", prog);
        free(input);
        return 1;
    }

    /* Route on the BOOM magic: a pre-encoded .boom binary -> 0x26, else JSON -> 0x25. */
    int is_boom = (in_len >= 4 && input[0] == 0x42 && input[1] == 0x4F &&
                   input[2] == 0x4F && input[3] == 0x4D);

    int cap = boom_quantum_max_size(in_len);
    if (cap < 64) cap = in_len + 64;
    unsigned char *out = (unsigned char *)malloc((size_t)cap);
    if (!out) {
        fprintf(stderr, "%s: out of memory\n", prog);
        free(input);
        return 1;
    }

    int out_len = 0;
    int rc = is_boom
        ? boom_quantum_encode_binary(input, in_len, out, cap, &out_len)
        : boom_quantum_encode_json((const char *)input, in_len, out, cap, &out_len);

    if (rc == -1 && out_len > cap) {
        /* Capacity (not the store guard): retry once with the size it asked for. */
        int need = out_len;
        unsigned char *bigger = (unsigned char *)realloc(out, (size_t)need);
        if (bigger) {
            out = bigger;
            out_len = 0;
            rc = is_boom
                ? boom_quantum_encode_binary(input, in_len, out, need, &out_len)
                : boom_quantum_encode_json((const char *)input, in_len, out, need, &out_len);
        }
    }

    if (rc != 0 || out_len <= 0) {
        /* The store guard (rc=-1, out_len=0) is the common, correct refusal for
         * incompressible input: say so and never emit a larger-than-input frame. */
        fprintf(stderr,
                "%s: %s refused (rc=%d) — input is incompressible under RAW+ZSTD "
                "(store guard: a Quantum frame would be >= the %d-byte input); "
                "send it uncompressed\n",
                prog, is_boom ? "0x26" : "0x25", rc, in_len);
        free(out);
        free(input);
        return 2;
    }

    if (fwrite(out, 1, (size_t)out_len, stdout) != (size_t)out_len) {
        fprintf(stderr, "%s: write error\n", prog);
        free(out);
        free(input);
        return 1;
    }
    free(out);
    free(input);
    return 0;
}
