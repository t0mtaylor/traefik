/* GENERATED FILE - DO NOT EDIT.
 * Source: src/primed-ppmd-text-dict-registry.json
 * Regenerate: node scripts/generate-server-codec-tables.mjs
 * Verify:     node scripts/generate-server-codec-tables.mjs --check */

#ifndef BOOM_PPT_REGISTRY_C_H
#define BOOM_PPT_REGISTRY_C_H

/* Flag 0x28 (primed PPMd text) dictionary registry, generated. A frame names entry ids;
 * an id is APPEND-ONLY once published (see the registry's own status note). Blobs are
 * gitignored build output (scripts/build-web-ppmd-dicts.mjs, gated by
 * scripts/ensure-web-ppmd-dicts.mjs); a loader MUST verify size + sha256 before use.
 * Type mask bits: 1 CSS, 2 JS, 4 HTML, 8 XML (an encoder heuristic, never wire).
 * min_len = the registry's per-entry "minLen" (an ENCODER-only hint, never wire; 0 = none):
 * register it with boom_primed_text_register_dict_ex (ffi >= 12200) so the native encoder
 * filters candidates exactly as the JS reference does.
 * resident_bytes = the registry's measured "residentBytes" of a PPMd entry's primed snapshot (0 for CM):
 * pass it with boom_primed_text_set_resident_hint (ffi >= 13400). It is the planned charge of that
 * snapshot against the primed-model memory cap; without it the whole arena is charged. */

#define BOOM_PPT_REGISTRY_SHA256 "c140ecc349d48f81c508097ba191e6b930ca8cc223487d604530d9c58424f5be"
#define BOOM_PPT_BLOB_COUNT 8
#define BOOM_PPT_ENTRY_COUNT 14
#define BOOM_PPT_CODER_PPMD 0
#define BOOM_PPT_CODER_CM 1

typedef struct boom_ppt_blob { const char *name; unsigned long size; const char *sha256; } boom_ppt_blob;
typedef struct boom_ppt_entry {
    unsigned id; int blob; int coder; unsigned order; unsigned mem_mib; unsigned hash_bits; unsigned type_mask; unsigned min_len;
    unsigned long long resident_bytes;
} boom_ppt_entry;

static const boom_ppt_blob BOOM_PPT_BLOBS[BOOM_PPT_BLOB_COUNT] = {
    {"css-2m", 2097152UL, "2ab52a3ec8c0677020dfff2543321e0b34c19a221e2a1d922597fc65be8664ed"},
    {"html-2m", 2097152UL, "35521bf03c379d6ca26763d87f4dfb03502a8b2a66db2bb8a8bf3c90a269e6b8"},
    {"web-2m", 2097152UL, "a608fd7c00c362e2b78fe33b3d47d8ed4a61e9a1cb787a8b0750abca603bd240"},
    {"web-4m", 4194304UL, "03c2dafe794cdee1ef00e183099d9b2a307cd8ac9639b599fbfd745b637f429b"},
    {"rscsvg-2m", 1840865UL, "d39dc31e3a4ad2cc5c886b67d16e66708ee71b8b1d21794850809b4ae9992cf0"},
    {"htmlmix-2m", 2097152UL, "93033973d1cfb1dd4f94af5527600c500d82b2d50d98aadaf52e8077246a3f6c"},
    {"feed-rss", 569687UL, "8c9416348f9c8f5547bdf976d7b2ff06028b588abfcec981e299cd0ff58523a0"},
    {"feed-atom", 873760UL, "cf46e43ed999e100b36685e80c5206573f4123ea535934797ab4fd8d71cc9f5e"},
};

static const boom_ppt_entry BOOM_PPT_ENTRIES[BOOM_PPT_ENTRY_COUNT] = {
    {1, 0, BOOM_PPT_CODER_PPMD, 32, 256, 0, 1, 0, 107907675ULL},  /* css-2m css */
    {2, 2, BOOM_PPT_CODER_PPMD, 16, 256, 0, 1, 0, 52218790ULL},  /* web-2m css */
    {3, 3, BOOM_PPT_CODER_PPMD, 16, 256, 0, 2, 0, 96860181ULL},  /* web-4m js */
    {4, 2, BOOM_PPT_CODER_PPMD, 32, 256, 0, 6, 0, 106410497ULL},  /* web-2m js/html */
    {5, 4, BOOM_PPT_CODER_CM, 0, 0, 19, 2, 0, 0ULL},  /* rscsvg-2m js */
    {6, 2, BOOM_PPT_CODER_CM, 0, 0, 19, 2, 0, 0ULL},  /* web-2m js */
    {7, 0, BOOM_PPT_CODER_CM, 0, 0, 19, 1, 0, 0ULL},  /* css-2m css */
    {8, 5, BOOM_PPT_CODER_CM, 0, 0, 19, 4, 0, 0ULL},  /* htmlmix-2m html */
    {9, 6, BOOM_PPT_CODER_PPMD, 32, 32, 0, 8, 5094, 20864671ULL},  /* feed-rss xml */
    {10, 7, BOOM_PPT_CODER_PPMD, 32, 64, 0, 8, 6171, 25273597ULL},  /* feed-atom xml */
    {11, 6, BOOM_PPT_CODER_PPMD, 12, 8, 0, 8, 1416, 5798409ULL},  /* feed-rss xml */
    {12, 6, BOOM_PPT_CODER_PPMD, 4, 2, 0, 8, 0, 937282ULL},  /* feed-rss xml */
    {13, 7, BOOM_PPT_CODER_PPMD, 12, 8, 0, 8, 1648, 6748414ULL},  /* feed-atom xml */
    {14, 7, BOOM_PPT_CODER_PPMD, 4, 2, 0, 8, 0, 1060941ULL},  /* feed-atom xml */
};

#endif /* BOOM_PPT_REGISTRY_C_H */
