/**
 * BOOM LZ FFI Header - Clean C interface for language bindings
 *
 * This header provides a simple C API for encoding and decoding text
 * using the BOOM Text LZ compressor (rANS-based, flag 0x01).
 *
 * All functions use plain C types (no C++ types, no size_t for portability).
 * Return 0 on success, negative on error.
 */

#ifndef BOOM_LZ_FFI_H
#define BOOM_LZ_FFI_H

#ifdef __cplusplus
extern "C" {
#endif

/**
 * Encode text using BOOM Text LZ compression (flag 0x01, rANS-based).
 *
 * Output includes the full BOOM header:
 *   Bytes 0-3: "BOOM" magic (0x42 0x4F 0x4F 0x4D)
 *   Byte  4:   Version (0x02)
 *   Byte  5:   Flag (0x01 = Text LZ rANS)
 *   Bytes 6+:  Varint original size + compressed data
 *
 * @param text         Input text (UTF-8, need not be NUL-terminated)
 * @param text_len     Length of input text in bytes
 * @param quality      Compression quality 1-11 (6 recommended)
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, set to the number of bytes written
 * @return 0 on success, -1 on error (buffer too small or internal failure)
 */
int boom_text_encode(const char* text, int text_len, int quality,
                     unsigned char* out, int out_capacity, int* out_len);

/**
 * Decode BOOM Text LZ compressed data back to the original text.
 *
 * Accepts data produced by boom_text_encode (flag 0x01) and the stored-text
 * guard (flag 0x06). Streaming data (flag 0x81) must go to
 * boom_text_decode_streaming instead.
 *
 * @param data         Compressed data (with BOOM header)
 * @param data_len     Length of compressed data
 * @param out          Pre-allocated output buffer for decoded text
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on error (corrupt data, buffer too small),
 *         -2 if the BOOM header carries another mode (e.g. 0x81, 0x00, 0x26),
 *         -3 (*out_len = 0) if the envelope DECLARES more than
 *         max(64 KiB, 1024 x data_len) bytes - refused before decoding
 */
int boom_text_decode(const unsigned char* data, int data_len,
                     char* out, int out_capacity, int* out_len);

/**
 * Decode BOOM Streaming Text LZ data (flag 0x81, version 0x02) — what nginx,
 * Apache, lighttpd and boom_text_encode_streaming emit for content >= 10 KB.
 * Decodes block by block (rep distances reset per block, per-block frequency
 * tables) into one contiguous output; the whole payload must be present.
 *
 * @param data         Compressed data (with BOOM header, flag 0x81)
 * @param data_len     Length of compressed data
 * @param out          Pre-allocated output buffer for decoded bytes
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on error (truncated/corrupt stream, buffer too small),
 *         -2 if the BOOM header carries another mode (e.g. 0x01, 0x00, 0x26)
 */
int boom_text_decode_streaming(const unsigned char* data, int data_len,
                               char* out, int out_capacity, int* out_len);

/**
 * Decode CSS Micro data ("CM" dictionary-only or "CL" dictionary + LZ), the
 * zero-overhead format servers use for small CSS. No BOOM header: bytes 0-1 are
 * the magic, bytes 2-3 the original length (little-endian, max 65535).
 *
 * @param data         CSS Micro payload
 * @param data_len     Length of payload
 * @param out          Pre-allocated output buffer for the decoded CSS
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on error (corrupt data, buffer too small),
 *         -2 if the data does not start with "CM" or "CL"
 */
int boom_css_micro_decode(const unsigned char* data, int data_len,
                          char* out, int out_capacity, int* out_len);

/**
 * Encode CSS as CSS Micro ("CM" dictionary-only or "CL" dictionary + LZ) — the
 * near-zero-overhead format servers use for small CSS. Runs both sub-formats
 * and keeps the smaller, mirroring the JS reference cssMicroEncodeBest()'s
 * strategy (but not, byte for byte, its output — see below).
 *
 * There is NO BOOM header: bytes 0-1 are the magic, bytes 2-3 the original
 * length (little-endian). Overhead is ~4 bytes, so it is worth trying from
 * ~5 bytes upward — far below the 2048-byte Text LZ minimum.
 *
 * NOTE ON OUTPUT BYTES: this produces a valid CSS Micro frame that every
 * CSS Micro decoder (this library's boom_css_micro_decode, the JS
 * cssMicroDecode, the browser extensions) reads back byte-exactly, but it is
 * NOT byte-identical to the JS encoder's output — the two encoders make
 * different literal-batching and LZ-search choices. On the 14,465 B
 * css_0_google_com.css fixture this encoder emits 4,514 B where the JS
 * reference emits 5,222 B (13.6% smaller), diverging from the first payload
 * byte. Do not diff encoder output across implementations; diff the DECODED
 * bytes.
 *
 * NOTE ON COST: the underlying C++ LZ search (boom_css_micro.hpp findLZMatch)
 * is an exhaustive O(n^2) scan, unlike the JS encoder's hash-head table.
 * Measured on an Intel i7-6920HQ: ~20 ms at 2 KB, ~140 ms at 14 KB, ~1.5 s at
 * the 64 KB ceiling. That is fine for CSS Micro's intended domain (small CSS,
 * a few KB) but too slow to sit on a hot server path for tens of KB — cap the
 * size at which a server reaches for this, or use Text LZ (flag 0x01) instead.
 *
 * @param css          CSS input (UTF-8, need not be NUL-terminated)
 * @param css_len      Length of input in bytes
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on error (buffer too small, internal failure),
 *         -2 if the input exceeds 65535 bytes — the CSS Micro frame's 2-byte
 *         length field cannot represent it; use Text LZ (flag 0x01) instead
 */
int boom_css_micro_encode(const char* css, int css_len,
                          unsigned char* out, int out_capacity, int* out_len);

/**
 * Maximum CSS Micro output size for a given input length (buffer sizing).
 *
 * @param input_len Length of the CSS input in bytes
 * @return Maximum possible CSS Micro frame size
 */
int boom_css_micro_max_size(int input_len);

/**
 * Estimate the maximum compressed size for a given input length.
 *
 * Use this to pre-allocate the output buffer for boom_text_encode.
 * The actual compressed output will typically be much smaller.
 *
 * @param input_len Length of the input text in bytes
 * @return Maximum possible compressed size in bytes
 */
int boom_text_max_size(int input_len);

/**
 * Compress BOOM binary data with Quantum (flag 0x26, ZSTD level 21).
 *
 * Used for pre-encoded .boom files. Uses ZSTD with windowLog=27 + LDM
 * for ~77% compression on BOOM binary data.
 *
 * Output format:
 *   Bytes 0-5: BOOM header (0x42 0x4F 0x4F 0x4D 0x01 0x26)
 *   Byte  6:   Strategy marker (0x51 = raw+ZSTD)
 *   Bytes 7+:  ZSTD compressed payload
 *
 * @param input        BOOM binary input data
 * @param input_len    Length of input data
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written to output
 * @return 0 on success, -1 if compression expands data or error.
 *         Also -1 with *out_len = 0 when input_len exceeds the registry browserHardCap
 *         (16 MiB, ffi >= 12300): the browser extensions refuse a larger Quantum plaintext,
 *         so the frame is not emitted. Same meaning as the store guard - send the body
 *         uncompressed or pick another encoding. boom_quantum_encode_json behaves the same.
 */
int boom_quantum_encode_binary(const unsigned char* input, int input_len,
                               unsigned char* out, int out_capacity, int* out_len);

/**
 * Get max possible output size for Quantum binary compression.
 *
 * @param input_len Input data length
 * @return Maximum compressed size (for buffer allocation)
 */
int boom_quantum_max_size(int input_len);

/**
 * Decode Quantum BOOM Binary (flag 0x26) back to the original BOOM binary.
 *
 * Inverse of boom_quantum_encode_binary. Input format:
 *   Bytes 0-5: BOOM header (0x42 0x4F 0x4F 0x4D 0x01 0x26)
 *   Byte  6:   Strategy marker (high nibble = strategy, low nibble = compressor)
 *   Bytes 7+:  Compressed payload
 *
 * The FFI encoder emits strategy marker 0x51 (RAW + ZSTD), which this decoder
 * inverts directly via ZSTD (windowLogMax raised to 31 for the LDM/windowLog=27
 * frames the encoder produces). Payloads using the full Quantum strategy set
 * (JSONH, BWT+MTF, URL dedup, archetype/domain/pattern dictionaries) are not
 * handled here — they require the boom-quantum-compressor library — and return
 * -2 so callers fail fast rather than receive corrupt output.
 *
 * @param data         Quantum BOOM Binary input
 * @param data_len     Length of input
 * @param out          Pre-allocated output buffer for decoded BOOM binary
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written; on -1 size error, required size
 * @return 0 on success, -1 on bad input / buffer too small / ZSTD error,
 *         -2 if the strategy is unsupported by this minimal decoder
 */
int boom_quantum_decode_binary(const unsigned char* data, int data_len,
                               unsigned char* out, int out_capacity, int* out_len);

/**
 * Compress JSON text with Quantum (flag 0x25), strategy RAW + ZSTD level 21.
 *
 * WHAT THIS IS. Flag 0x25 is the Quantum JSON envelope. Its payload begins with
 * a combined strategy marker (high nibble = strategy, low nibble = compressor).
 * This function emits the tournament's simplest legal strategy —
 * RAW (0x5) + ZSTD (0x1), combined marker 0x51 — i.e. plain ZSTD-21 over the
 * untransformed JSON, with no dictionary. Output:
 *   Bytes 0-5: BOOM header (0x42 0x4F 0x4F 0x4D 0x01 0x25)
 *   Byte  6:   Strategy marker (0x51 = RAW + ZSTD)
 *   Bytes 7+:  ZSTD compressed payload
 * Every Quantum decoder round-trips it: boom_quantum_decode_json below, the
 * browser extensions' fzstd path, and the Rust/WASM quantum::decompress().
 *
 * WHAT THIS IS NOT. It is NOT the 19-engine Quantum tournament (JSONH,
 * BWT+MTF, URL dedup, archetype / domain / pattern dictionaries). That encoder
 * is a separate library with a ~35 MB dictionary corpus, is not linked here,
 * and cannot be: this shared library ships publicly, and a tournament payload
 * is undecodable without the exact dictionary that produced it — which this
 * library has no way to carry. The published "33-78% better than Brotli"
 * Quantum JSON figures come from the tournament and MUST NOT be attributed to
 * this function. Treat it as: FFI languages can now produce and consume a
 * valid, self-describing flag 0x25 payload where before they could produce
 * none at all.
 *
 * Like the 0x26 encoder, it refuses to emit a frame that is not smaller than
 * the input (returns -1) so callers fall back to the uncompressed body.
 *
 * @param json_text    JSON input text (UTF-8)
 * @param json_len     Length of JSON text
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on error / compression did not shrink the input
 */
int boom_quantum_encode_json(const char* json_text, int json_len,
                             unsigned char* out, int out_capacity, int* out_len);

/**
 * Decode Quantum JSON (flag 0x25) back to the original JSON text.
 *
 * WHICH STRATEGY MARKERS THIS INVERTS (from boom_ffi_version() >= 10900; before
 * that it was marker 0x51 and nothing else). The payload's first byte is a
 * combined marker: high nibble = strategy, low nibble = compressor, except the
 * whole byte 0x10 which is a distinct marker in its own right.
 *
 * INVERTED without any external data:
 *   strategies 0x00, 0x03, 0x04, 0x05, 0x08, 0x09, 0x0A  (no transform)
 *   strategies 0x01, 0x02, 0x06, 0x07, 0x0F              (key / prefix / block-sort)
 *   strategy   0x0E                                      (dictionary travels in the frame)
 *   strategy   0x0D                                      (per sub-marker; see below)
 *   compressor 0x05 with sub-marker 0xAA or 0xAB         (packed integer series)
 *
 * INVERTED ONLY WITH A REGISTERED DICTIONARY PROVIDER (see
 * boom_quantum_set_dict_provider); -2 without one:
 *   strategies 0x0B and 0x0C, and compressor 0x03.
 *
 * REFUSED with -2 in this build, deliberately:
 *   marker 0x10; compressor 0x02; compressor 0x00 (reserved, never assigned);
 *   strategy 0x0D sub-markers 0x40, 0x50, 0x70 and 0x80 - each carries its own
 *   container, so treating it as transform-free would hand back transformed
 *   bytes. (0x70 is reachable through boom_bc7_decode_lossless instead.)
 *
 * A marker, compressor or sub-marker this build cannot invert returns -2 and
 * writes NOTHING. It never returns partial or guessed output: a silent misread
 * is worse than a refusal, because the caller cannot tell it happened.
 *
 * @param data         Quantum JSON input (with BOOM header, flag 0x25)
 * @param data_len     Length of input
 * @param out          Pre-allocated output buffer for the JSON text
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success, -1 on bad input / buffer too small / damaged frame,
 *         -2 if this build does not invert that marker,
 *         -3 if a declared size or a decode work bound was exceeded
 */
int boom_quantum_decode_json(const unsigned char* data, int data_len,
                             char* out, int out_capacity, int* out_len);

/** Dictionary kinds passed to a boom_quantum_dict_provider_fn. */
#define BOOM_QUANTUM_DICT_KIND_A 0
#define BOOM_QUANTUM_DICT_KIND_B 1

/**
 * Resolve a trained side dictionary. Return 0 and set *out_dict / *out_dict_len
 * on success, non-zero if that (kind, index) is not available.
 *
 * The bytes must remain valid and unchanged for as long as decoding may run.
 * libboom_lz never frees them.
 */
typedef int (*boom_quantum_dict_provider_fn)(int kind, int index,
                                             const unsigned char** out_dict,
                                             int* out_dict_len,
                                             void* user_data);

/**
 * Register the trained side-dictionary provider, or pass NULL to clear it.
 *
 * A few Quantum strategies compress against a trained dictionary that the
 * payload does NOT carry, so a decoder cannot invert them from the frame alone.
 * That dictionary set is large and is distributed separately from this library,
 * so libboom_lz does not go looking for it - a host registers a resolver.
 *
 * With no provider registered, those markers return -2, which is what they
 * returned before this entry point existed: registering only ever adds
 * capability. Call it once at startup; it is not synchronised against a
 * concurrent decode.
 *
 * @return 0 always. Gate on boom_ffi_version() >= 10900.
 */
int boom_quantum_set_dict_provider(boom_quantum_dict_provider_fn fn, void* user_data);

/**
 * Encode JSON text as BOOM Binary Object (flag 0x00).
 *
 * Parses JSON and encodes with string interning, producing identical
 * output across all servers (same C++ encoder via FFI).
 *
 * @param json_text     JSON input text (UTF-8)
 * @param json_len      Length of JSON text
 * @param out           Pre-allocated output buffer
 * @param out_capacity  Size of output buffer
 * @param out_len       On success, bytes written
 * @return 0 on success, -1 on error (invalid JSON, buffer too small)
 */
int boom_binary_encode(const char* json_text, int json_len,
                       unsigned char* out, int out_capacity, int* out_len);

/**
 * Decode BOOM Binary Object data back to JSON text.
 *
 * Byte 5 of the header is VERSION-QUALIFIED. Only two spellings carry a value
 * tree at offset 6 and are accepted here:
 *   version 0x01 + flag 0x00 - Binary Object
 *   version 0x01 + flag 0x01 - Binary Object using the shared dictionary
 *                              (0x61 DICT_REF; Ruby's default output)
 * Any other header (Text LZ, streaming, Quantum, the deprecated HTML/CSS/JS
 * Binary markers, ...) returns -2 rather than being parsed as values.
 *
 * @param data          BOOM binary data (with header)
 * @param data_len      Length of data
 * @param out           Pre-allocated output buffer for JSON text
 * @param out_capacity  Size of output buffer
 * @param out_len       On success, bytes written
 * @return 0 on success, -1 on error (if out_capacity is too small, *out_len is
 *         set to the size needed), -2 if this is not a Binary Object header
 */
int boom_binary_decode(const unsigned char* data, int data_len,
                       char* out, int out_capacity, int* out_len);

/**
 * Encode text using streaming Text LZ for large content (flag 0x81).
 * Use for content >= 10KB. Matches nginx/Apache/lighttpd output exactly.
 *
 * Output includes the full BOOM header with streaming flag:
 *   Bytes 0-3: "BOOM" magic (0x42 0x4F 0x4F 0x4D)
 *   Byte  4:   Version (0x02)
 *   Byte  5:   Flag (0x81 = Streaming LZ)
 *   Bytes 6+:  Block-based streaming data
 *
 * @param text         Input text (UTF-8, need not be NUL-terminated)
 * @param text_len     Length of input text in bytes
 * @param quality      Compression quality 1-11 (6 recommended)
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, set to the number of bytes written
 * @return 0 on success, -1 on error (buffer too small or internal failure)
 */
int boom_text_encode_streaming(const char* text, int text_len, int quality,
                               unsigned char* out, int out_capacity, int* out_len);

/**
 * Get the streaming threshold in bytes (10240 = 10KB).
 * Content >= this size should use boom_text_encode_streaming instead of
 * boom_text_encode for byte-identical output with nginx/Apache/lighttpd.
 *
 * @return Streaming threshold in bytes
 */
int boom_streaming_threshold(void);

/**
 * Encode a standalone BC7 .dds file losslessly, running the same tournament
 * as the Rust reference (boom-quantum-compressor compress()):
 *   - raw xz-9e tuned (sub-format 0x0C, lc=0/lp=0/pb=4) — the -9.41% winner
 *   - Algorithm-A bucketed shuffle -> zstd-21 (sub-format 0x07)
 *   - Algorithm-A bucketed shuffle -> brotli-11 (sub-format 0x0D)
 * The smallest candidate (header-size aware, matching Rust min_by_key) wins.
 *
 * Output is the Quantum-native wire format (NO 6-byte BOOM header):
 *   Byte 0:  combined = (ENGINE 0x0D << 4) | ZSTD 0x01 = 0xD1
 *   Byte 1:  STANDALONE_DDS_SUB_ENGINE = 0x70
 *   Byte 2+: inner DDS payload (version, sub_format, bcn_byte, bler_threshold,
 *            varint header_len, header bytes, varint payload_len, payload)
 *
 * This is byte-identical to what `quantum::compress()` emits for the winning
 * candidate, so the existing Rust/WASM `quantum::decompress()` round-trips it.
 *
 * @param input        BC7 .dds file bytes (must start with "DDS ")
 * @param input_len    Length of input
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written; on size error, required size
 * @return 0 on success, -1 on error (not a BC7 DDS, buffer too small, encode fail)
 */
int boom_bc7_encode_lossless(const unsigned char* input, int input_len,
                             unsigned char* out, int out_capacity, int* out_len);

/**
 * Decode a standalone-DDS payload produced by boom_bc7_encode_lossless (or by
 * the Rust quantum::compress() standalone-DDS path) back to the original .dds.
 *
 * Handles sub-formats 0x06 (positional shuffle), 0x07 (BC7-bucketed),
 * 0x0C (raw xz-9e) and 0x0D (Alg-A + brotli-11). Lossy BLER sub-formats
 * (0x0B/0x0E/0x0F with threshold>0) are rejected with -2.
 *
 * Input is the Quantum-native wire format (combined byte 0xD1, extra 0x70, ...).
 *
 * @param data         Quantum-native standalone-DDS bytes
 * @param data_len     Length of input
 * @param out          Pre-allocated output buffer for the decoded .dds
 * @param out_capacity Size of output buffer
 * @param out_len      On success, bytes written; on size error, required size
 * @return 0 on success, -1 on bad input / buffer too small,
 *         -2 if the sub-format is unsupported by this decoder
 */
int boom_bc7_decode_lossless(const unsigned char* data, int data_len,
                             unsigned char* out, int out_capacity, int* out_len);

/**
 * Max output size for boom_bc7_encode_lossless given an input length.
 * @param input_len Input data length
 * @return Maximum possible output size (for buffer allocation)
 */
int boom_bc7_max_size(int input_len);

/**
 * Encode JSON with BOOM Micro - the sub-2 KB JSON codec.
 *
 * BOOM Micro is a structural, model-based codec for small JSON payloads: the
 * range where BOOM Binary Object, Text LZ, Quantum, brotli, gzip and zstd all
 * fail to amortise their own overhead. It uses NO third-party compressor, and
 * its trained context models are compiled in and cost ZERO bytes on the wire.
 *
 * Output is a self-framed BOOM Micro payload - there is NO 6-byte "BOOM"
 * envelope and no top-level BOOM flag. Byte 0 is the whole header:
 *   0xB1  BOOM Micro v1, arithmetic-coded body
 *   0xB9  BOOM Micro v1, STORED body (the payload verbatim)
 * followed by an LEB128 original length, a 24-bit checksum and the body.
 * Dispatch MUST compare the WHOLE byte; `byte & 0xF0` is a bug, because 0xB2 is
 * a future version this build cannot decode.
 *
 * The encoder never fails on well-formed input: anything it cannot code (not
 * JSON, nesting over 64, whitespace no layout reproduces) falls back to the
 * stored form, so the output never exceeds input + 9 bytes.
 *
 * BYTE-IDENTICAL to the JavaScript reference (src/micro) and the Python port
 * over all 156 files of benchmarks/micro-json/corpus - that identity is the
 * conformance gate, not round-trip success.
 *
 * @param json         JSON text (or any bytes; non-JSON takes the stored form)
 * @param json_len     Length of the input in bytes
 * @param out          Pre-allocated output buffer
 * @param out_capacity Size of the output buffer
 * @param out_len      On success, bytes written; on -1 size error, required size
 * @return 0 on success, -1 on bad arguments / buffer too small,
 *         -2 if the input is longer than a frame can declare (2^31 - 1 bytes)
 */
int boom_micro_encode(const char* json, int json_len,
                      unsigned char* out, int out_capacity, int* out_len);

/**
 * Decode a BOOM Micro payload back to the original JSON bytes.
 *
 * A range coder NEVER fails on bad input - any bit sequence decodes to SOME
 * symbol sequence - so this decoder verifies the declared length and the 24-bit
 * checksum and returns -1 rather than partially decoded data. It is also
 * bounded up front by a work budget computed from the declared length and the
 * coded body length, so a damaged or hostile frame cannot drive an unbounded
 * decode.
 *
 * @param data         BOOM Micro frame (header byte 0xB1 or 0xB9)
 * @param data_len     Length of the frame
 * @param out          Pre-allocated output buffer for the decoded JSON
 * @param out_capacity Size of the output buffer
 * @param out_len      On success, bytes written; on -1 size error, required size
 * @return 0 on success, -1 on a damaged frame / buffer too small,
 *         -2 if byte 0 is not a BOOM Micro v1 header (not this format)
 */
int boom_micro_decode(const unsigned char* data, int data_len,
                      char* out, int out_capacity, int* out_len);

/**
 * Decode a BOOM Columnar-E frame (self-framed, no BOOM envelope: 0xC1 range-coded / 0xC9 stored) to its
 * minified JSON bytes. Since ffi 13800. Byte-identical to the JS reference (src/columnar-entropy.ts) on
 * pact/columnar-entropy-vectors/vectors.json. Every bound is tied to data_len (the frame bytes), never to
 * a value the frame declares: declared length <= min(64 MiB, 256 x data_len), model arena <=
 * min(2^22, 34110 + 1024 x data_len), work <= min(4096 + 512 x declared, 4096 + 4096 x data_len).
 *
 * @param out_len  On success, bytes written; on -1 with a too-small buffer, the required size
 * @return 0 ok; -1 damaged frame (length / checksum / structure) or buffer too small; -2 byte 0 is not
 *         0xC1/0xC9 (0xC0 reserved and 0xC2..0xCF future versions included: not this format);
 *         -3 a declared LIMIT / input-tied bound / the work budget was exceeded. Writes nothing on error.
 */
int boom_columnar_entropy_decode(const unsigned char* data, int data_len,
                                 char* out, int out_capacity, int* out_len);

/**
 * Maximum BOOM Micro output size for a given input length (buffer sizing).
 *
 * The stored form is the ceiling: 1 header byte + up to 5 LEB128 length groups
 * + a 3-byte checksum + the payload verbatim. The coded form is only ever
 * emitted when it is strictly SMALLER than the input.
 *
 * @param input_len Length of the JSON input in bytes
 * @return Maximum possible BOOM Micro frame size
 */
int boom_micro_max_size(int input_len);

/* ---------------------------------------------------------------------------
 * A3 PREFIX DICTIONARY - flag 0x19 VERSION 2 (Text LZ seeded by a dictionary).
 *
 * A 0x19 frame references a dictionary that its payload does NOT carry. The
 * caller supplies it EXPLICITLY, as a (dict, dict_len) pair on the decode call:
 *
 *   1. boom_lz_prefix_dict_frame_info() reads the 4-byte dictionary id the frame
 *      names, without decoding anything;
 *   2. the caller finds that dictionary in its own store (boom_lz_prefix_dict_id()
 *      computes the same id for any candidate, so the store can be keyed on it);
 *   3. the caller passes the bytes to boom_lz_prefix_dict_decode().
 *
 * There is no registry and no side channel in this library, deliberately: a
 * process-global dictionary table would make which dictionary a decode used
 * depend on load order, and a WRONG dictionary does not fail loudly - it yields a
 * plausible wrong document. A mismatch is therefore refused with its own return
 * code (-4) rather than decoded.
 *
 * Decode is the only direction implemented. Encoding a 0x19 frame is JavaScript
 * only (src/lz-prefix-dict-v2.ts).
 * ------------------------------------------------------------------------- */

/**
 * Read the prologue of a flag 0x19 frame without decoding it.
 *
 * @param data        Frame bytes (with BOOM header)
 * @param data_len    Length of the frame
 * @param version     Out: frame version (1 = A3's own codec, 2 = Text LZ). May be NULL.
 *                    Returned rather than checked, so a caller can tell the versions
 *                    apart by name instead of mis-reading one as the other.
 * @param dict_id_out Out: 4 bytes, the dictionary id the frame names. All-zero means
 *                    the frame names NO dictionary. May be NULL.
 * @param digest_out  Out: 4 bytes, the payload digest the frame carries. May be NULL.
 * @param payload_len Out: declared payload length. May be NULL.
 * @return 0 on success,
 *         -1 on bad arguments,
 *         -2 if this is not a flag 0x19 frame (another BOOM mode, or not BOOM at all)
 */
int boom_lz_prefix_dict_frame_info(const unsigned char* data, int data_len,
                                   int* version, unsigned char* dict_id_out,
                                   unsigned char* digest_out, int* payload_len);

/**
 * Compute the 4-byte prefix-dictionary id of a dictionary: the first 4 bytes of
 * sha256 over the WHOLE dictionary, so appending bytes changes the id.
 *
 * @param dict     Dictionary bytes (may be NULL only when dict_len is 0)
 * @param dict_len Length of the dictionary
 * @param id_out   Out: exactly 4 bytes
 * @return 0 on success, -1 on bad arguments
 */
int boom_lz_prefix_dict_id(const unsigned char* dict, int dict_len,
                           unsigned char* id_out);

/**
 * Decode a flag 0x19 VERSION 2 frame against an explicitly supplied dictionary.
 *
 * @param data         Frame bytes (with BOOM header, flag 0x19, version 2)
 * @param data_len     Length of the frame
 * @param dict         Dictionary bytes; NULL/0 only for a frame that names none
 * @param dict_len     Length of the dictionary
 * @param out          Pre-allocated output buffer for the decoded payload
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; on buffer-too-small, required size
 * @return 0 on success,
 *         -1 on error (corrupt frame, or buffer too small - *out_len holds the
 *            required size in that case),
 *         -2 if this is not a flag 0x19 VERSION 2 frame (another BOOM mode, or
 *            frame version 1, which is A3's own codec and is not decoded here),
 *         -3 (*out_len = 0) if the frame DECLARES a payload longer than
 *            max(64 KiB, 1024 x (data_len + dict_len)): refused before any size is
 *            reported or any buffer allocated, so a caller never sizes a buffer
 *            from a hostile declaration,
 *         -4 if the dictionary the frame names was not supplied, or a DIFFERENT
 *            one was: nothing is decoded, because a wrong dictionary produces a
 *            plausible wrong document rather than an error,
 *         -5 if the payload digest did not match after decode - the frame decoded
 *            to the declared LENGTH but not to the declared BYTES. Do not retry
 *            with another dictionary; the payload is corrupt.
 *
 * -4 and -5 exist on this entry point from boom_ffi_version() >= 10800 (-5 also on the 0x1B
 * PPMd Text decoders from 12900, for a CRC-32 mismatch).
 * Older bindings see a non-zero error, so the addition is backward compatible.
 */
int boom_lz_prefix_dict_decode(const unsigned char* data, int data_len,
                               const unsigned char* dict, int dict_len,
                               char* out, int out_capacity, int* out_len);

/* ---------------------------------------------------------------------------
 * PPMd Text (flag 0x1B) -- DECODE ONLY. Both methods (0x01 var.I, 0x02 var.H, and
 * the FROZEN params layout below) from boom_ffi_version() >= 12000 on this line
 * (main numbered them 11000/11100; renumbered at the merge, see boom_ffi_version).
 *
 * Wire frame:  "BOOM" 0x02 0x1B  method(1) params(1)  <method-specific body>
 *   method  0x01 = PPMd var.I (Ppmd8, 7-Zip LZMA SDK).
 *           0x02 = PPMd var.H (Ppmd7, 7-Zip LZMA SDK).
 *           0x04 = var.I + CRC32, 0x03 = var.H + CRC32 (ffi >= 12900): the same bodies
 *                  with a little-endian reflected CRC-32 (0xEDB88320) of the ORIGINAL
 *                  bytes - 0x04: crc32 then the var.I stream; 0x03: LEB128 length, crc32,
 *                  then the var.H stream. A mismatch is -5 (integrity check failed)
 *                  with nothing written. 0x01 /
 *                  0x02 have no integrity field (a damaged stream can decode to wrong
 *                  bytes with rc 0) and stay accepted forever.
 *           Any other method = -2.
 *   params (FROZEN) = (order << 2) | memCode
 *           order   : bits 7..2, model order 2..63 (var.I decode caps at 16,
 *                     var.H at 64; an out-of-range order for the method = -1).
 *           memCode : bits 1..0 -> { 0:16, 1:32, 2:64, 3:128 } MiB arena.
 *   body for 0x01 : a raw Ppmd8 var.I stream ending with the codec's EndMarker
 *                   (pyppmd/7-Zip encode+flush). NO stored output length; the
 *                   decoder runs to the EndMarker.
 *   body for 0x02 : a LEB128 varint uncompressed length, then a raw Ppmd7 var.H
 *                   stream (var.H has NO EndMarker, so the length is stored).
 *
 * DECOMPRESSION-AMPLIFICATION BOUND (mandatory, not optional, BOTH methods).
 * PPMd can expand a few input bytes into an enormous run, so the decoder caps
 * output at min(256 MiB, in_len * 256) -- 10x the largest ratio observed on the
 * real JS corpus (25x). For 0x01 the bound is charged while the output buffer
 * grows; for 0x02 the declared varint length is additionally validated against
 * that ceiling BEFORE any allocation, so a lying length cannot force an
 * over-allocation. A frame whose decode would exceed the cap is refused with -3
 * and never partially emitted.
 *
 * Return codes: 0 ok; -1 corrupt stream / init failure / buffer too small
 * (with *out_len = needed size, or 0 if > INT_MAX); -2 not a PPMd-Text frame /
 * unsupported method; -3 the amplification bound was exceeded; -5 (ffi >= 12900)
 * a method 0x03 / 0x04 frame whose decoded bytes fail its CRC-32 - an INTEGRITY
 * failure, nothing written (the same code boom_lz_prefix_dict_decode uses for a
 * digest mismatch). A binding should name it, e.g. "integrity check failed (CRC-32)".
 */

/* Stream form: caller has already split off method + params + the raw stream. */
int boom_ppmd_text_decode(int method, int params,
                          const unsigned char* in, int in_len,
                          char* out, int out_capacity, int* out_len);

/* Frame form: pass the whole "BOOM"-0x1B envelope; this parses method+params. */
int boom_ppmd_text_decode_frame(const unsigned char* data, int data_len,
                                char* out, int out_capacity, int* out_len);

/* ---------------------------------------------------------------------------
 * PPMd Text ENCODE (flag 0x1B), added at boom_ffi_version() >= 12000.
 *
 * Emits a complete, self-describing BOOM PPMd Text frame that is BYTE-IDENTICAL
 * to the JS reference (src/text-ppmd.ts ppmdTextEncodeBytes) for the same
 * (method, order, memCode): same 7-Zip range coder, same shared model (the
 * vendored public-domain Ppmd7.c already driven by the decoder). Verified both
 * directions (C-encode -> JS-decode and JS-encode -> C-decode) on the real
 * top-sites corpus.
 *
 *   method  : 0x02 (Ppmd7 var.H) or 0x03 (var.H + CRC32, ffi >= 12900); var.I
 *             (0x01 / 0x04) encode is not built (decode-only). -2 for anything else.
 *   order   : PPMd order 2..63 (var.H model allows <=64; the params field is
 *             6 bits so <=63). Pass 0 for the frozen var.H default (32).
 *   memCode : 0..3 -> {16,32,64,128} MiB model arena. Pass 2 (64 MiB) to match
 *             the JS default and the frozen params byte (order<<2)|memCode.
 *   in/in_len : raw bytes to compress.
 *
 * Frame written: "BOOM" 0x02 0x1B 0x02 params, then LEB128(in_len), then the
 * raw Ppmd7 var.H stream (no EndMarker).
 *
 * Return: 0 ok; -1 error — buffer too small (*out_len = the full frame size
 * needed, or 0 if that exceeds INT_MAX), bad order/memCode, or internal
 * failure; -2 unsupported method. PPMd can expand incompressible input, so the
 * caller MUST apply the usual store guard (send uncompressed when the frame is
 * not smaller than the body). */
int boom_ppmd_text_encode(int method, int order, int memCode,
                          const unsigned char* in, int in_len,
                          unsigned char* out, int out_capacity, int* out_len);

/* Same encoder with an ABORT-EARLY ceiling on the raw var.H stream (0 = unbounded): returns -1
 * with *out_len = 0 as soon as the stream would reach max_stream bytes. The frame is
 * byte-identical to boom_ppmd_text_encode whenever it completes. For servers that run the
 * encoder inline (pass the store-guard length). Since boom_ffi_version() >= 12000. */
int boom_ppmd_text_encode_bounded(int method, int order, int memCode,
                                  const unsigned char* in, int in_len, int max_stream,
                                  unsigned char* out, int out_capacity, int* out_len);

/*
 * SHARED PPMd inline-encode DoS POLICY (boom_ffi_version() >= 12000).
 *
 * The one definition the whole server/proxy fleet applies when it runs the PPMd
 * var.H encoder INLINE in the request path. The four C server modules
 * (nginx/apache/lighttpd/litespeed) compile the BOOM headers directly and call
 * boom::ppmd::* in plugins/cpp/include/boom/ppmd_policy.hpp; Varnish links this
 * library and reaches the SAME definition through these C re-exports. Before
 * 12000 each server carried its own copy of both policies.
 *
 * boom_ppmd_memcode_for: the smallest memCode (0..3 -> 16/32/64/128 MiB model
 *   arena) whose arena is >= ~8x len, so peak allocation tracks the body rather
 *   than a fixed 64 MiB. memCode 0 (16 MiB) for every body a server offers to
 *   PPMd (<=256 KiB). The CODED STREAM is byte-identical to the former fixed
 *   memCode 2 on the real corpus, but the FRAME is not: the params byte (offset 7)
 *   records the memCode, so a memcode_for frame differs from JS's default
 *   (memCode 2) in exactly that one byte (0x80 vs 0x82; measured 2026-11-17, Go
 *   0x1B binding). Both decode; every server using memcode_for agrees with every
 *   other, so the fleet is consistent with itself. len is an int
 *   (this header's no-size_t convention); every body offered to PPMd is far
 *   under INT_MAX, and a caller with a larger size_t caps the memCode anyway.
 *
 * boom_ppmd_gate_try_acquire / boom_ppmd_gate_release: a PER-PROCESS counting
 *   gate (default cap 2 in flight) that stops N concurrent inline encodes from
 *   summing their model arenas into an OOM. try_acquire returns 1 when admitted
 *   (the caller MUST pair it with exactly one release) and 0 when over the cap
 *   (balanced internally; the caller does NOT release). ONE counter per process
 *   that loads this library; a cross-process bound (prefork, worker pools) would
 *   need shared memory and is out of scope.
 */
int  boom_ppmd_memcode_for(int len);
int  boom_ppmd_gate_try_acquire(void);
void boom_ppmd_gate_release(void);

/* ---------------------------------------------------------------------------
 * CAPACITY CONTRACT, common to every function above that takes
 * (out, out_capacity, out_len).
 *
 * out_capacity is an int, so a result larger than INT_MAX cannot be described
 * by this ABI at all. Such a call returns -1 with *out_len = 0, NOT a
 * truncated size: a truncated figure would make the caller allocate too little
 * and come straight back. *out_len = 0 rather than a needed size is already how
 * this library distinguishes the Quantum store-guard -1 from the capacity -1.
 *
 * So the three -1 shapes a caller must tell apart are:
 *   *out_len > 0   the buffer was too small; allocate that many bytes and retry
 *   *out_len == 0  either the result cannot be expressed in an int, or the
 *                  operation refused (Quantum store guard, corrupt frame)
 *   -3 / -4 / -5   named conditions; see the individual functions
 *
 * Before 2026-11-09 the capacity check was `(int)result.size() > out_capacity`
 * at fourteen sites. Past INT_MAX that cast wraps NEGATIVE, the comparison is
 * false, and the memcpy that follows runs with the full untruncated size_t
 * length - an unbounded heap write reachable from an untrusted frame, since
 * every server module calls these on network input and no decoder here bounds
 * its output against its input.
 * ------------------------------------------------------------------------- */

/**
 * Decode a JSON LZ Turbo frame (flag 0x16) back to JSON text.
 *
 * The encoder ORs mode bits into the top of the flag byte, so the wire flag is
 * 0x76 / 0x56 / 0x16 (etc.), never a bare 0x16. This function masks (flag & 0x1F)
 * to accept the frame and (flag & 0xE0) to select the sub-mode. It decodes the
 * direct (0x60/0x40), static-table rANS (0xE0/0x20) and numeric (0xA0/0xC0) modes
 * — every mode the reference encoder emits on real JSON. The columnar (0x00),
 * string-extraction (0x80) and transform modes require a JS-exact JSON serializer
 * and return -1 rather than risk silent corruption.
 *
 * Output is bounded against the compressed input (decompression-amplification
 * guard) BEFORE allocation, so a crafted frame declaring a huge length is refused.
 *
 * @param data         Turbo frame (with BOOM header)
 * @param data_len     Length of the frame
 * @param out          Pre-allocated output buffer for decoded JSON text
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; if capacity too small, bytes needed
 * @return 0 ok; -1 error (incl. unsupported sub-mode / amplification refusal; if
 *         out_capacity too small, *out_len = needed size); -2 not a Turbo frame
 */
int boom_json_lz_turbo_decode(const unsigned char* data, int data_len,
                              char* out, int out_capacity, int* out_len);

/**
 * Encode JSON text as a JSON LZ Turbo frame (flag 0x16 | mode).
 *
 * Emits the DIRECT sub-modes only - 0x60 (wire byte 0x76, no patterns) or 0x40
 * (0x56, value patterns), the smaller of the two at `quality` and at 11, the same
 * candidates the JS reference considers first. Every candidate is decoded before it
 * may win, so the output always round-trips through every 0x16 decoder in the
 * fleet. NOT byte-identical to the JS encoder (which may pick a structural
 * sub-mode); like CSS Micro, both directions interoperate.
 *
 * Contract (same as JS): MINIFYING. decode(encode(x)) == x with insignificant JSON
 * whitespace removed, every token verbatim. Non-JSON input is carried verbatim.
 *
 * @param json         JSON text (UTF-8, need not be NUL-terminated)
 * @param json_len     Length in bytes (0 encodes the empty-document frame)
 * @param quality      Text LZ quality 1-11 (11 is always tried as well)
 * @param out          Pre-allocated output buffer (boom_json_lz_turbo_max_size)
 * @param out_capacity Size of the output buffer in bytes
 * @param out_len      On success, bytes written; if capacity too small, bytes needed
 * @return 0 ok; -1 error (if out_capacity too small, *out_len = needed size)
 */
int boom_json_lz_turbo_encode(const char* json, int json_len, int quality,
                              unsigned char* out, int out_capacity, int* out_len);

/* 11700: boom_json_lz_turbo_encode/_max_size (gate on boom_ffi_version() >= 11700). */
/** Upper bound on boom_json_lz_turbo_encode output for `input_len` bytes. */
int boom_json_lz_turbo_max_size(int input_len);

/**
 * Decode a dict-primed PPMd large-JSON frame (flag 0x27, FLAG_JSON_PPMD_DICT)
 * back to the original JSON text.
 *
 * Frame: "BOOM" 0x02 0x27 | varint dictId | varint uncompressedLen | Ppmd7 payload.
 * The preset dictionary is NEVER on the wire. The CALLER resolves the varint
 * dictId against the versioned registry (src/json-ppmd-dict-registry.json) and
 * passes the dictionary bytes in `dict`/`dict_len` (dictId 0 => dict_len 0, cold
 * PPMd). An unknown dictId must be refused BY NAME at the binding BEFORE calling
 * this — never substitute another dictionary (the fail-OPEN defect).
 *
 * The decompression-amplification bound (declared length <= min(256 MiB,
 * 1024 * payload bytes)) is charged BEFORE allocation; a tiny frame declaring
 * gigabytes is refused with -3.
 *
 * @param frame        the full 0x27 BOOM frame
 * @param frame_len    length of the frame
 * @param dict         caller-resolved registry dictionary bytes (NULL/0 = cold)
 * @param dict_len     dictionary length in bytes
 * @param out          pre-allocated output buffer for the decoded JSON text
 * @param out_capacity size of the output buffer in bytes
 * @param out_len      on success, bytes written; if capacity too small, bytes needed
 * @return 0 ok; -1 data error / capacity too small (*out_len = needed); -2 not a
 *         (2,0x27) frame; -3 the declared length breached the amplification bound
 */
int boom_json_ppmd_dict_decode(const unsigned char* frame, int frame_len,
                               const unsigned char* dict, int dict_len,
                               char* out, int out_capacity, int* out_len);

/**
 * Read the varint dictId of a structural PPMd large-JSON frame (flag 0x29), so the
 * binding can resolve the registry dictionary BEFORE calling the decoder.
 * @return 0 ok; -1 malformed header; -2 not a (2,0x29) layout-v1 frame
 */
int boom_json_struct_ppmd_dict_id(const unsigned char* frame, int frame_len, unsigned int* dict_id);

/**
 * Decode a structural PPMd large-JSON frame (flag 0x29, FLAG_JSON_STRUCT_PPMD,
 * RESEARCH) to the ORIGINAL bytes, byte-exact (whitespace, key order and number
 * text preserved). Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md.
 *
 * Frame: "BOOM" 02 29 | 01 (layout) | transforms | varint dictId | varint origLen |
 *        varint interLen | [varint skelLen if SPLIT] | [varint sideLen if TOKPACK/TOKREF] |
 *        u32le crc32(original) | [side region] | Ppmd7 payload. Transform bit 0x10 TOKREF
 *        (token back-references, after DEDUP) needs ffi >= 11500; an older library returns -2.
 * The dictionary is resolved by the CALLER exactly as for 0x27 (0 = cold).
 *
 * Declared lengths are bounded by min(256 MiB, 1024 * payload bytes) BEFORE any
 * allocation, and every inverse-transform write (including each dedup
 * back-reference copy) is charged before it is made.
 *
 * @return 0 ok; -1 data error / CRC mismatch / capacity too small (*out_len =
 *         needed); -2 not this format, an unknown layout, or reserved transform
 *         bits; -3 a declared length or back-reference expansion breached the budget
 */
int boom_json_struct_ppmd_decode(const unsigned char* frame, int frame_len,
                                 const unsigned char* dict, int dict_len,
                                 char* out, int out_capacity, int* out_len);

/**
 * 0x27 / 0x29 primed-model snapshot cache, ffi >= 12700. Wire-neutral: both decoders above restore
 * a cached snapshot of the model primed on `dict` (keyed by the EXACT dictionary bytes) instead of
 * re-priming it per frame. Process-wide, thread-safe; LRU over snapshot bytes.
 *
 * boom_ppmd_dict_cache_set_cap_mib: cap in MiB (default $BOOM_PPT_MODEL_CACHE_MIB, else 512);
 *   entries above the cap are evicted LRU-first (an entry in use is freed by its last user).
 *   Returns 0, or -1 for mib <= 0.
 * boom_ppmd_dict_cache_stats: hits, misses (= snapshots built), evictions, resident bytes and
 *   entries; any pointer may be NULL. Returns 0.
 * boom_ppmd_dict_cache_clear: drop every entry (tests, reconfiguration).
 */
int boom_ppmd_dict_cache_set_cap_mib(int mib);
int boom_ppmd_dict_cache_stats(unsigned long long* hits, unsigned long long* misses, unsigned long long* evictions,
                               unsigned long long* bytes, unsigned long long* entries);
void boom_ppmd_dict_cache_clear(void);

/**
 * ENCODE flag 0x29 (structural PPMd large JSON), ffi >= 12200. Byte-identical to the JS
 * reference jsonStructPpmdEncode(input, { transforms, dictId, tokMinLen }) in
 * src/json-struct-ppmd.ts (proof: scripts/check-jsp-encode-identity.mjs).
 *
 * `in` must be valid UTF-8 JSON with no 0x01/0x02/0x03 byte (isJspEligible), else -2.
 * `transforms` is the byte-7 chain (bits DEDUP 0x01, SPLIT_STR 0x02, SPLIT_NUM 0x04,
 * TOKPACK 0x08, TOKREF 0x10); reserved/invalid combinations return -2 / -1.
 * `dict`/`dict_len` are the caller-resolved registry bytes for `dict_id` (0 = cold, len 0).
 * `tok_min_len` 0 = the reference default (16). The frame is emitted only if the decoder's
 * amplification budget admits it (-3 otherwise) and only after it has been DECODED back to
 * `in` (decode-before-emit; -1 if not).
 * @return 0 ok; -1 error / capacity too small (*out_len = needed); -2 input not eligible;
 *         -3 not emittable under the decoder's amplification bound
 */
int boom_json_struct_ppmd_encode(const unsigned char* in, int in_len, int transforms,
                                 unsigned int dict_id, const unsigned char* dict, int dict_len,
                                 int tok_min_len,
                                 unsigned char* out, int out_capacity, int* out_len);

/**
 * Flag 0x29 tournament, ffi >= 12200: jsonStructPpmdBest(input, { chains, dictIds: [dict_id] })
 * — every chain (and, for TOKPACK chains, tokMinLen 16 / 24 when each packs a distinct run
 * set), the FIRST strictly smallest frame wins. `chains` NULL / n_chains 0 = the default
 * tournament: JSP_DEFAULT_CHAINS then JSP_TOKREF_CHAINS (0x07 0x06 0x01 0x03 0x0F 0x0E 0x09 0x0B
 * 0x11 0x17; TOKREF joined the default 2026-11-17 — before that, NULL meant the first 8 only).
 * TOKREF chains run with tokMinLen unset (TOKREF_MIN_LEN 16).
 * `chosen_transforms` (may be NULL) receives the winning chain. Same returns as above.
 */
int boom_json_struct_ppmd_encode_best(const unsigned char* in, int in_len,
                                      const unsigned char* chains, int n_chains,
                                      unsigned int dict_id, const unsigned char* dict, int dict_len,
                                      unsigned char* out, int out_capacity, int* out_len,
                                      int* chosen_transforms);

/** Upper bound for a 0x29 (or 0x27) frame of an input of `input_len` bytes. ffi >= 12200. */
int boom_json_struct_ppmd_max_size(int input_len);

/**
 * ENCODE flag 0x27 (dict-primed PPMd large JSON), ffi >= 12200. Byte-identical to the JS
 * reference jsonPpmdDictEncode(json, { dictId }): "BOOM" 02 27 | varint dictId | varint len |
 * Ppmd7 (order 16, 256 MiB) payload primed on `dict`. `in` must be valid UTF-8 (-2 otherwise:
 * the JS encoder takes a string). -3 when the decoder's bound min(256 MiB, 1024 * payload)
 * would refuse the frame; every frame is decoded back before it is returned.
 */
int boom_json_ppmd_dict_encode(const unsigned char* in, int in_len,
                               unsigned int dict_id, const unsigned char* dict, int dict_len,
                               unsigned char* out, int out_capacity, int* out_len);

/**
 * Return the library version as a packed integer: major*10000 + minor*100 + patch.
 * For example version 1.2.3 returns 10203.
 */
/* Build the 0x28 primed snapshots for every registered entry whose type mask intersects
 * type_mask (1 CSS, 2 JS, 4 HTML, 8 XML) now instead of on first use; a forking server calls it
 * in the master so workers share them copy-on-write. Returns entries built, -1 on failure.
 * Since boom_ffi_version() >= 12100. */
int boom_primed_text_prime(unsigned int type_mask);

/* Per-THREAD 0x28 working memory (a server's encode threads). Since boom_ffi_version() >= 12400.
 *
 * boom_primed_text_warm_thread: do now, on the CALLING thread, what its first primed 0x28 stream
 * of those types would do lazily: build the snapshots if needed, restore every PPMd snapshot once
 * into the thread's working arena (faulting its pages in) and make the thread's CM workspace copy
 * of every primed-CM snapshot (~100 MiB each, the up-to-2.6 s first-use cost). Call it on the
 * thread that will encode, before it takes traffic. Returns the entries warmed (>= 0), -1 on
 * failure.
 *
 * boom_primed_text_release_thread: free the CALLING thread's PPMd working arena and CM
 * workspaces (a large encode leaves ~0.25 GiB of arena resident on its thread). The next
 * primed stream on the thread re-allocates them. Returns the bytes released (allocated size; the
 * resident part is at most that), -1 on failure. Never call it from inside an encode/decode. */
int boom_primed_text_warm_thread(unsigned int type_mask);
long long boom_primed_text_release_thread(void);

/* boom_primed_text_prefault (ffi >= 12600): read one byte per page of every BUILT 0x28 snapshot
 * whose type mask intersects `type_mask` (PPMd arenas and primed-CM tables; builds nothing). The
 * snapshots are read-only shared mappings (memfd / shm_open) where the platform has them, else the
 * builder's heap; either way a forked worker inherits them without page-table entries for the
 * shared case and takes one minor fault per page on first read. Prefaulting maps them SHARED (no
 * copy, no private memory). A forking server calls it in each worker before it takes traffic,
 * after the master called boom_primed_text_prime. Returns the pages touched, -1 on failure. */
long long boom_primed_text_prefault(unsigned int type_mask);

/* 0x28 primed-model MEMORY CAP (ffi >= 13400; the same contract as Rust/WASM). Every primed snapshot
 * (PPMd, CM v1, CM-HX) is charged its planned bytes BEFORE it is built, against one process-wide cap;
 * a record whose snapshot would pass it is refused with -3 by name (a declared limit, as every
 * other bound; never -2, which means "not this format"; never an OOM), and the encoder
 * skips that candidate. Built snapshots are never evicted. Precedence: these setters > env
 * BOOM_PRIMED_MODEL_BUDGET_MIB > the default (384 MiB, PROVISIONAL). A server that primes in its master
 * (boom_primed_text_prime) must set its config-sized cap first.
 *   boom_primed_text_set_memory_cap(bytes)  returns the previous cap in bytes
 *   boom_primed_text_set_max_models(n)      cap on the NUMBER of resident primed models, 0 = none; returns the previous
 *   boom_primed_text_set_resident_hint(id, bytes)  the registry's "residentBytes" for PPMd entry id (its planned
 *       charge; without it the whole arena is charged, which refuses a cold id 1-4 build under the default). 0 ok,
 *       -1 unknown / CM / already-built entry. Call it after registering, before the first use.
 *   boom_primed_text_budget_stats(&resident_bytes, &cap_bytes, &models)  0 ok, -1 failure (any pointer may be NULL) */
unsigned long long boom_primed_text_set_memory_cap(unsigned long long bytes);
unsigned int boom_primed_text_set_max_models(unsigned int n);
int boom_primed_text_set_resident_hint(unsigned int id, unsigned long long bytes);
int boom_primed_text_budget_stats(unsigned long long* resident, unsigned long long* cap, unsigned int* models);

/* boom_primed_text_set_coders (ffi >= 13900): the record coders the 0x28 ENCODERS may use, process-wide; bit
 * (1 << coder id): 0 PPMd (always on), 1 cold CM v1, 2 primed CM v1, 3 cold CM-HX, 4 primed CM-HX. Default
 * 0b00111 (PPMd + CM v1; HX off). Returns the previous mask. Call it BEFORE boom_primed_text_prime: prime /
 * warm_thread build CM snapshots only when primed CM (bit 2) is set, so mask 1 (PPMd-only) never builds or
 * charges a CM model. Decode is not affected. boom_primed_text_encode_ex follows it; boom_primed_text_encode
 * is PPMd-only as always. */
unsigned int boom_primed_text_set_coders(unsigned int mask);
/* boom_primed_text_budget_skips (ffi >= 13900): process-wide counts (since start) of 0x28 ENCODER candidates that were
 * SKIPPED because the primed-model memory cap refused a charge - a primed PPMd snapshot / arena / growth, a CM v1
 * or a CM-HX snapshot / workspace. A skip is not an error (the frame stays valid 0x28, it only grows), so this is the
 * only signal of that degrade: servers log it and a proof under the configured cap asserts all three stay 0.
 * Any pointer may be NULL. 0 ok, -1 failure. */
int boom_primed_text_budget_skips(unsigned long long* ppmd, unsigned long long* cm, unsigned long long* hx);
/* boom_primed_text_set_admit_wait_ms (ffi >= 13900): the DECODER ADMISSION WAIT, process-wide. A 0x28 / 0x27 / 0x29
 * primed DECODE whose working memory (thread arena, CM workspace, snapshot) does not fit the primed-model memory cap
 * beside the streams other threads have IN FLIGHT does not fail at once: it WAITS for them to finish (their idle
 * charges are then reclaimed) for up to `ms` milliseconds, and only then returns -3 by name. So A DECODE MAY BLOCK
 * UP TO `ms` UNDER CONTENTION. A waiter holds no charge of its own and is woken on every stream exit; past the
 * deadline it returns -3 and writes no output. Encoders never wait (a skipped candidate is always safe).
 * DEFAULT 0 = NEVER WAIT (fail fast with -3), or $BOOM_PRIMED_ADMIT_WAIT_MS (precedence: this setter > env > default).
 * Waiting is OPT-IN: a thread-pool client (the Go binding for its concurrent decodes, any pooled FFI SDK) calls this
 * with e.g. 5000 at init. EVENT-LOOP / single-threaded hosts (nginx-style workers, node, browsers) must keep 0: a wait
 * blocks the loop. Idle threads' charges are reclaimed regardless of this setting. Returns the previous effective value. */
unsigned int boom_primed_text_set_admit_wait_ms(unsigned int ms);
/* boom_primed_text_admit_wait_ms (ffi >= 13900): the EFFECTIVE admission wait in ms (setter > env > build default), so a
 * server can log it at init and assert it is 0. Also boom_primed_text_admit_stats: waits started, timeouts, decoders
 * refused at once because BOOM_PRIMED_ADMIT_MAX_WAITERS were already waiting, and that cap. Any pointer may be NULL. */
unsigned int boom_primed_text_admit_wait_ms(void);
/* boom_primed_text_last_refusal (ffi >= 13900): the reason for the LAST -3 refusal on THIS THREAD, by name, so a binding
 * can tell the cases apart: "... primed-model memory cap ..." (memory; the caller may retry later or opt into the
 * admission wait), "... rebuild-rate: ..." (the fleet REBUILD RATE bound: a decoder rebuild of an evicted model
 * without enough earned credit, or an encoder rebuild the interactive bucket refused; distinct from the memory cap;
 * with the opt-in admission wait > 0 a decoder first WAITS for credit up to that wait), vs a frame-declared limit (declared length / arena / CM work; the text stays empty for
 * those). Every 0x28 / 0x27 / 0x29 decode and encode entry point CLEARS it first, so it describes that call only.
 * Copies at most cap - 1 bytes plus a NUL into buf (buf may be NULL); returns the full length (0 = no named reason),
 * -1 on failure. Thread-local: a concurrent call on another thread never changes it. */
int boom_primed_text_last_refusal(char* buf, unsigned int cap);
int boom_primed_text_admit_stats(unsigned long long* waits, unsigned long long* timeouts, unsigned long long* refused_full,
                                 unsigned int* max_waiters);
/* boom_primed_server_cap_bytes3 (ffi >= 13900): the server cap for the CM kinds the server enables. flags: 1 CM
 * (coders 1 / 2), 2 HX (coders 3 / 4; implies CM), 4 UNSHARED (the process cannot share snapshots - Windows, or
 * BOOM_CM_SNAPSHOT_RESTORE=memcpy - so each thread may hold every enabled CM model's workspace); 0 = PPMd-only. Per thread class: the arena estimate +
 * min(3, enabled CM models) x the largest enabled workspace (a thread keeps at most 3 CM workspaces). Snapshots:
 * PPMd always, CM v1 / CM-HX only when enabled. With all thread counts 0 it returns exactly the SHARED part
 * (snapshot union + one build transient). Start-up rule: cap >= cap3(CM[|HX]) -> normal; else cap >=
 * cap3(0) -> set_coders(1), PPMd-only, log both figures; else 0x28 off. */
unsigned long long boom_primed_server_cap_bytes3(unsigned int type_mask, unsigned int flags, unsigned int heavy_threads,
                                                 unsigned long long heavy_max_stream, unsigned int light_threads,
                                                 unsigned long long light_max_stream);

/* boom_primed_server_cap_bytes (ffi >= 13500): the per-PROCESS primed-model cap for a server that primes
 * `type_mask` (1 CSS, 2 JS, 4 HTML, 8 XML). threads_per_process = threads in THIS process that may run a 0x28
 * encode or decode AT ONCE (nginx 1 + min(pool, slots); Apache inline + encode slots; lighttpd lanes + 1; Go
 * lanes). = the union of the snapshot bytes of every model of the mask (PPMd + CM v1 + CM-HX; snapshots count
 * even when shared copy-on-write from a master) + one build transient + threads_per_process x (the largest
 * PPMd arena resident charge at max_stream_bytes + one workspace per CM model of the mask, v1 and HX). From
 * the generated table, identical in C++, Rust and JS. Pass it to boom_primed_text_set_memory_cap BEFORE
 * boom_primed_text_prime. Since 13500 a PPMd arena is charged at its RESIDENT estimate, not its virtual size. */
unsigned long long boom_primed_server_cap_bytes(unsigned int type_mask, unsigned int threads_per_process,
                                                unsigned long long max_stream_bytes);
/* boom_primed_server_cap_bytes2 (ffi >= 13600): the same with TWO thread classes. heavy = encode lanes /
 * pool / background threads (streams up to the collection ceiling), light = inline threads (streams up to
 * inline-max); each class pays its own PPMd arena estimate plus every CM workspace of the mask.
 * boom_primed_server_cap_bytes2(m, n, s, 0, 0) == boom_primed_server_cap_bytes(m, n, s). */
unsigned long long boom_primed_server_cap_bytes2(unsigned int type_mask, unsigned int heavy_threads,
                                                 unsigned long long heavy_max_stream, unsigned int light_threads,
                                                 unsigned long long light_max_stream);

int boom_ffi_version(void);

/**
 * Flag 0x28 — PRIMED PPMd TEXT (web HTML/CSS/JS). RESEARCH, unreleased; ffi >= 11400.
 * Spec: docs/plans/PRIMED-PPMD-TEXT-0x28-2026-11-14.md.
 *
 * register_dict: hand the library one web-registry entry (id, verified blob bytes, order,
 *   memory in MiB, type mask 1=CSS 2=JS 4=HTML 8=XML feeds). Idempotent; a CONFLICTING re-registration
 *   of the same id returns -1. The bytes are copied.
 * dict_ids: the distinct non-zero dictIds a frame references (so a binding can register
 *   only what it needs). -1 with *n_ids = needed when max_ids is too small.
 * decode: 0 ok; -1 data/CRC/capacity (*out_len = needed); -2 not (2,0x28) layout 1 or a
 *   reserved transform bit; -3 amplification bound; -4 unregistered dictId.
 * encode: full tournament over the registered dicts of that content type + cold PPMd.
 */
int boom_primed_text_register_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                   unsigned int order, unsigned int mem_mib, unsigned int type_mask);
/**
 * register_dict_ex (ffi >= 12200): register_dict plus the registry entry's "minLen" (ENCODER hint,
 *   never wire; 0 = none): the entry competes only for streams of >= min_len bytes, as in the JS
 *   reference. A re-registration of an id with a different min_len returns -1 (conflict).
 */
int boom_primed_text_register_dict_ex(unsigned int id, const unsigned char* dict, int dict_len,
                                      unsigned int order, unsigned int mem_mib, unsigned int type_mask,
                                      unsigned int min_len);
/**
 * register_cm_dict (ffi >= 11600): hand the library one PRIMED-CM web-registry entry
 *   (registry "coder": "cm"; id, verified blob bytes, hash_bits = registry "hashBits", type
 *   mask as for register_dict). Mirrors Registry::addCm. Returns 0 ok, and 0 again for an
 *   identical re-registration; -1 bad args (id 0, null, len <= 0, len > 4 MiB (PRIMED_FLOOR),
 *   hash_bits outside 10..20) or the id is already registered with different bytes, hashBits
 *   or coder. The bytes are copied. Without it a primed-CM record decodes as -4.
 */
int boom_primed_text_register_cm_dict(unsigned int id, const unsigned char* dict, int dict_len,
                                      unsigned int hash_bits, unsigned int type_mask);
int boom_primed_text_dict_ids(const unsigned char* frame, int frame_len,
                              unsigned int* ids, int max_ids, int* n_ids);
int boom_primed_text_decode(const unsigned char* frame, int frame_len,
                            char* out, int out_capacity, int* out_len);
int boom_primed_text_encode(const unsigned char* in, int in_len, int content_type,
                            unsigned char* out, int out_capacity, int* out_len);
/* mode 0 = batch (best bytes incl. CM coders), 1 = interactive (CM only for inputs <= 8 KiB),
 * 2 = interactive on the per-REQUEST path (ffi >= 12500): mode 1, but an input of at least
 * BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES (boom/routing_c.h, generated from
 * routing-table.json) runs the pruned variant set; identical to mode 1 below it. */
int boom_primed_text_encode_ex(const unsigned char* in, int in_len, int content_type, int mode,
                               unsigned char* out, int out_capacity, int* out_len);

/**
 * BOOM TINY frame DECODE (ffi >= 13700; markers 0xA1-0xA4, docs/plans/TINY-FRAME-2026-11-21.md).
 * boom_tiny_info reads the header only: *family 0x28 / 0x27, *dict_id (0x27: resolve it against
 * src/json-ppmd-dict-registry.json; 0 = cold), *orig_len. Returns 0, -1 malformed, -2 not TINY.
 * boom_tiny_decode: 0 ok; -1 malformed / CRC / capacity (*out_len = needed); -2 not TINY; -3 a
 * declared limit; -4 unknown dictionary. `dict` is used only by 0x27 frames.
 */
int boom_tiny_info(const unsigned char* frame, int frame_len, int* family, unsigned int* dict_id, int* orig_len);
int boom_tiny_decode(const unsigned char* frame, int frame_len, const unsigned char* dict, int dict_len,
                     char* out, int out_capacity, int* out_len);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_LZ_FFI_H */
