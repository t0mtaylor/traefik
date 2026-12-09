/*
 * boom-jsp-encode / boom-ppt-encode / boom-ppmd-dict-encode — shared FFI encoder CLIs for the
 * PPMd frame family: flag 0x29 (structural PPMd JSON, TOKPACK/TOKREF), flag 0x28 (primed PPMd
 * web text) and flag 0x27 (dict-primed PPMd JSON).
 *
 * WHY THIS EXISTS. The SCOPE RULE (CLAUDE.md) makes every wire format encode-required in all 16
 * languages. Before ffi 12200 only JavaScript could produce 0x29 / 0x27, and no image carried a
 * 0x28 encode CLI, so the per-format interop matrix (pact/docker-matrix-test.js) had no
 * cross-language ENCODE evidence for any of them. libboom_lz now exports all three encoders, so
 * — exactly like boom-turbo-encode (boom_ffi_encode_cli.c) — this thin wrapper lets every image
 * that ships libboom_lz generate the frame through ONE implementation. C++ only because the 0x28
 * CLI registers the verified web dictionaries through boom/ppt_dicts_loader.hpp.
 *
 * ONE SOURCE, FOUR BINARIES: -DBOOM_CLI_JSP, -DBOOM_CLI_PPT, -DBOOM_CLI_PPMD_DICT or -DBOOM_CLI_PPMD_TEXT
 * (plugins/native/Makefile). The kind is fixed at build time, never sniffed from argv[0].
 *
 * CONTRACT (same as every other boom-*-encode CLI): reads the file named by argv[1], or stdin when
 * it is absent or "-", and writes the frame to stdout. Never prints empty output on exit 0.
 *   boom-jsp-encode [FILE|-] [default|all]   JSON -> 0x29 frame, cold PPMd (dictId 0). Tournament
 *                                            over the chains: `all` (default) = JSP_DEFAULT_CHAINS
 *                                            + JSP_TOKREF_CHAINS, `default` = JSP_DEFAULT_CHAINS.
 *                                            Byte-identical to the JS reference
 *                                            jsonStructPpmdBest(t, { chains, dictIds: [0] }).
 *   boom-jsp-encode FILE 0xNN [TOKMINLEN [DICTID DICTFILE]]
 *                                            ONE explicit chain (jsonStructPpmdEncode(t,
 *                                            { transforms, tokMinLen, dictId })); TOKMINLEN 0 =
 *                                            default; DICTFILE = the caller-resolved registry
 *                                            bytes. For the JS<->C++ identity harness
 *                                            (scripts/check-jsp-encode-identity.mjs).
 *   boom-ppt-encode [FILE|-] <css|js|html|xml> [batch|interactive]
 *                                            web text -> 0x28 frame (boom_primed_text_encode_ex:
 *                                            full tournament incl. CM coders; default batch).
 *                                            The registry dictionaries are loaded from
 *                                            $BOOM_PRIMED_TEXT_DICT_DIR and EVERY entry must
 *                                            verify (size + sha256), else exit 1: an encoder
 *                                            missing a dictionary emits valid but different
 *                                            frames, which is a silent capability loss.
 *   boom-ppmd-dict-encode [FILE|-]           JSON text -> 0x27 frame, cold PPMd (dictId 0).
 *   boom-ppmd-text-encode [FILE|-] [ORDER [MEMCODE]]
 *                                            text -> PPMd Text 0x1B frame, method 0x02 (var.H),
 *                                            boom_ppmd_text_encode. Defaults order 32, memCode 2 =
 *                                            the JS reference ppmdTextEncodeBytes(input) default,
 *                                            so frames are byte-identical to it. NOT the servers'
 *                                            size-based memcode_for (same stream, params byte
 *                                            differs: 5c9cfb86). Decoded back before it is written.
 *
 * Exit codes: 0 ok | 1 usage/IO/encode error | 2 input outside the format's domain.
 */
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>
#include <vector>

#if (defined(BOOM_CLI_JSP) + defined(BOOM_CLI_PPT) + defined(BOOM_CLI_PPMD_DICT) + defined(BOOM_CLI_PPMD_TEXT)) != 1
#error "build with exactly one of -DBOOM_CLI_JSP / -DBOOM_CLI_PPT / -DBOOM_CLI_PPMD_DICT / -DBOOM_CLI_PPMD_TEXT"
#endif

#ifdef BOOM_CLI_PPT
#include "boom/ppt_dicts_loader.hpp"
#define PROG "boom-ppt-encode"
extern "C" int boom_primed_text_encode_ex(const unsigned char* in, int in_len, int content_type, int mode,
                                          unsigned char* out, int out_capacity, int* out_len);
#elif defined(BOOM_CLI_JSP)
#define PROG "boom-jsp-encode"
extern "C" int boom_json_struct_ppmd_encode_best(const unsigned char* in, int in_len, const unsigned char* chains,
                                                 int n_chains, unsigned int dict_id, const unsigned char* dict,
                                                 int dict_len, unsigned char* out, int out_capacity, int* out_len,
                                                 int* chosen_transforms);
extern "C" int boom_json_struct_ppmd_encode(const unsigned char* in, int in_len, int transforms, unsigned int dict_id,
                                            const unsigned char* dict, int dict_len, int tok_min_len,
                                            unsigned char* out, int out_capacity, int* out_len);
#elif defined(BOOM_CLI_PPMD_TEXT)
#define PROG "boom-ppmd-text-encode"
extern "C" int boom_ppmd_text_encode(int method, int order, int memCode, const unsigned char* in, int in_len,
                                     unsigned char* out, int out_capacity, int* out_len);
extern "C" int boom_ppmd_text_decode_frame(const unsigned char* data, int data_len, char* out, int out_capacity,
                                           int* out_len);
#else
#define PROG "boom-ppmd-dict-encode"
extern "C" int boom_json_ppmd_dict_encode(const unsigned char* in, int in_len, unsigned int dict_id,
                                          const unsigned char* dict, int dict_len, unsigned char* out,
                                          int out_capacity, int* out_len);
#endif
extern "C" int boom_json_struct_ppmd_max_size(int input_len);

static bool read_all(std::FILE* f, std::vector<unsigned char>& b) {
    unsigned char buf[65536];
    size_t n;
    while ((n = std::fread(buf, 1, sizeof buf, f)) > 0) {
        b.insert(b.end(), buf, buf + n);
        if (b.size() > 0x3FFFFFFFu) return false;   /* int-sized API */
    }
    return !std::ferror(f);
}

[[maybe_unused]] static int usage() {
#ifdef BOOM_CLI_PPT
    std::fprintf(stderr, "usage: %s [FILE|-] <css|js|html|xml> [batch|interactive]\n", PROG);
#elif defined(BOOM_CLI_JSP)
    std::fprintf(stderr, "usage: %s [FILE|-] [all|default]\n", PROG);
#elif defined(BOOM_CLI_PPMD_TEXT)
    std::fprintf(stderr, "usage: %s [FILE|-] [ORDER 2..63 [MEMCODE 0..3]]\n", PROG);
#else
    std::fprintf(stderr, "usage: %s [FILE|-]\n", PROG);
#endif
    return 1;
}

int main(int argc, char** argv) {
    /* No version gate: the entry points are linked directly, so a library without them
     * fails at load time (loudly), never at run time. */
    std::FILE* in = stdin;
    if (argc > 1 && std::strcmp(argv[1], "-") != 0) {
        in = std::fopen(argv[1], "rb");
        if (!in) { std::fprintf(stderr, "%s: cannot open %s\n", PROG, argv[1]); return 1; }
    }
#ifdef BOOM_CLI_PPT
    if (argc < 3) { if (in != stdin) std::fclose(in); return usage(); }
    const std::string t = argv[2];
    const int type = t == "css" ? 1 : t == "js" ? 2 : t == "html" ? 4 : (t == "xml" || t == "rss") ? 8 : 0;
    int mode = 0;
    if (argc > 3) mode = std::strcmp(argv[3], "interactive") == 0 ? 1 : std::strcmp(argv[3], "batch") == 0 ? 0 : -1;
    if (!type || mode < 0) { if (in != stdin) std::fclose(in); return usage(); }
#elif defined(BOOM_CLI_JSP)
    // JSP_DEFAULT_CHAINS then JSP_TOKREF_CHAINS (src/json-struct-ppmd.ts).
    static const unsigned char ALL[] = {0x07, 0x06, 0x01, 0x03, 0x0F, 0x0E, 0x09, 0x0B, 0x11, 0x17};
    int nChains = 10, explicitTr = -1, tokMin = 0;
    unsigned dictId = 0;
    std::vector<unsigned char> dict;
    if (argc > 2) {
        if (std::strcmp(argv[2], "default") == 0) nChains = 8;
        else if (std::strncmp(argv[2], "0x", 2) == 0) {
            explicitTr = static_cast<int>(std::strtol(argv[2], nullptr, 16));
            if (argc > 3) tokMin = std::atoi(argv[3]);
            if (argc > 5) {
                dictId = static_cast<unsigned>(std::strtoul(argv[4], nullptr, 10));
                std::FILE* df = std::fopen(argv[5], "rb");
                if (!df || !read_all(df, dict)) { std::fprintf(stderr, "%s: cannot read dict %s\n", PROG, argv[5]); return 1; }
                std::fclose(df);
            }
        } else if (std::strcmp(argv[2], "all") != 0) { if (in != stdin) std::fclose(in); return usage(); }
    }
#elif defined(BOOM_CLI_PPMD_TEXT)
    const int order = argc > 2 ? std::atoi(argv[2]) : 32;
    const int memCode = argc > 3 ? std::atoi(argv[3]) : 2;
    if (order < 2 || order > 63 || memCode < 0 || memCode > 3) { if (in != stdin) std::fclose(in); return usage(); }
#endif
    std::vector<unsigned char> input;
    const bool ok = read_all(in, input);
    if (in != stdin) std::fclose(in);
    if (!ok) { std::fprintf(stderr, "%s: read error\n", PROG); return 1; }
    if (input.empty()) { std::fprintf(stderr, "%s: empty input\n", PROG); return 1; }

#ifdef BOOM_CLI_PPT
    const char* dir = std::getenv("BOOM_PRIMED_TEXT_DICT_DIR");
    if (!dir || !*dir) { std::fprintf(stderr, "%s: BOOM_PRIMED_TEXT_DICT_DIR is not set\n", PROG); return 1; }
    char report[2048] = {0};
    const int registered = boom_ppt_load_dicts(dir, 15u, report, sizeof report);
    if (registered != BOOM_PPT_ENTRY_COUNT) {
        std::fprintf(stderr, "%s: only %d of %d registry dictionaries verified (%s) - refusing to encode with a partial candidate set\n",
                     PROG, registered, BOOM_PPT_ENTRY_COUNT, report);
        return 1;
    }
#endif
    const int n = static_cast<int>(input.size());
    int cap = boom_json_struct_ppmd_max_size(n);
    std::vector<unsigned char> out(static_cast<size_t>(cap));
    int out_len = 0, rc = -1;
    for (int attempt = 0; attempt < 2; ++attempt) {
#ifdef BOOM_CLI_PPT
        rc = boom_primed_text_encode_ex(input.data(), n, type, mode, out.data(), cap, &out_len);
#elif defined(BOOM_CLI_JSP)
        rc = explicitTr >= 0
            ? boom_json_struct_ppmd_encode(input.data(), n, explicitTr, dictId, dict.empty() ? nullptr : dict.data(),
                                           static_cast<int>(dict.size()), tokMin, out.data(), cap, &out_len)
            // `all` = the library's DEFAULT tournament (chains NULL): the 10 base chains, plus every
            // chain | INTLANE when the input carries an eligible integer array (= JS jsonStructPpmdBest()).
            : nChains == 10 ? boom_json_struct_ppmd_encode_best(input.data(), n, nullptr, 0, 0, nullptr, 0, out.data(), cap, &out_len, nullptr)
            : boom_json_struct_ppmd_encode_best(input.data(), n, ALL, nChains, 0, nullptr, 0, out.data(), cap, &out_len, nullptr);
#elif defined(BOOM_CLI_PPMD_TEXT)
        rc = boom_ppmd_text_encode(0x02, order, memCode, input.data(), n, out.data(), cap, &out_len);
#else
        rc = boom_json_ppmd_dict_encode(input.data(), n, 0, nullptr, 0, out.data(), cap, &out_len);
#endif
        if (rc == -1 && out_len > cap) { cap = out_len; out.resize(static_cast<size_t>(cap)); out_len = 0; continue; }
        break;
    }
    if (rc == -2) {
        std::fprintf(stderr, "%s: input (%d B) is outside this format's domain (rc=-2)\n", PROG, n);
        return 2;
    }
    if (rc == -3) {
        std::fprintf(stderr, "%s: frame would breach the decoder's amplification bound (rc=-3); not emittable\n", PROG);
        return 2;
    }
    if (rc != 0 || out_len <= 0) { std::fprintf(stderr, "%s: encode failed (rc=%d)\n", PROG, rc); return 1; }
#ifdef BOOM_CLI_PPMD_TEXT
    {   // decode-before-emit (the 0x1B encode entry point does not self-check)
        std::vector<char> back(input.size() + 1);
        int bl = 0;
        if (boom_ppmd_text_decode_frame(out.data(), out_len, back.data(), static_cast<int>(back.size()), &bl) != 0 ||
            bl != n || std::memcmp(back.data(), input.data(), input.size()) != 0) {
            std::fprintf(stderr, "%s: frame failed decode-before-emit; refusing to write it\n", PROG);
            return 1;
        }
    }
#endif
    if (std::fwrite(out.data(), 1, static_cast<size_t>(out_len), stdout) != static_cast<size_t>(out_len)) {
        std::fprintf(stderr, "%s: write error\n", PROG);
        return 1;
    }
    return 0;
}
