/*
 * Binary Object PACKED_UINT8 (value marker 0x86, ffi 12800) through the PUBLIC FFI.
 *
 * Drives every vector in pact/bo-packed-uint8-vectors/vectors.json (the JS reference's own
 * output, src/core.ts) through boom_binary_decode / boom_binary_encode in libboom_lz:
 *   - expect "decode": rc 0 and the compact JSON equals the vector's `json` byte-for-byte;
 *   - expect "refuse": a non-zero rc and nothing reported written (the amplification bound:
 *     a declared count larger than the remaining bytes is refused BEFORE allocating);
 *   - every vector with `frameMarker` set, plus the nested one: boom_binary_encode(json) must
 *     equal the JS frame BYTE-FOR-BYTE (encoder precedence int8 -> uint8 -> int16 ...).
 * Plus byte-identity on REAL data: the bare 1536-d OpenAI embedding array
 * (test/fixtures/embeddings/openai-text-embedding-3-large-2.json, data[0].embedding) must
 * encode to exactly the committed JS reference frame testdata/bo_embedding_bare.js.boom
 * (6,153 B, PACKED_FLOAT32 - the 0x86 change must not move float output).
 *
 * Usage: test_bo_packed_uint8 <vectors.json> <embedding.json> <embedding.js.boom>
 */
#include <boom/boom_http.hpp>
#include "boom_lz_ffi.h"

#include <cstdio>
#include <fstream>
#include <sstream>
#include <string>
#include <vector>

static int g_fail = 0, g_pass = 0;

static void check(bool ok, const std::string& what) {
    if (ok) { ++g_pass; std::printf("  PASS %s\n", what.c_str()); }
    else    { ++g_fail; std::printf("  FAIL %s\n", what.c_str()); }
}

static std::string readFile(const char* path) {
    std::ifstream f(path, std::ios::binary);
    if (!f) { std::fprintf(stderr, "cannot read %s\n", path); std::exit(2); }
    std::ostringstream ss; ss << f.rdbuf(); return ss.str();
}

static std::vector<unsigned char> fromHex(const std::string& h) {
    std::vector<unsigned char> out;
    for (size_t i = 0; i + 1 < h.size(); i += 2) out.push_back((unsigned char)std::stoi(h.substr(i, 2), nullptr, 16));
    return out;
}

static std::string toHex(const unsigned char* p, int n) {
    static const char* d = "0123456789abcdef";
    std::string s;
    for (int i = 0; i < n; ++i) { s += d[p[i] >> 4]; s += d[p[i] & 15]; }
    return s;
}

static const boom::Value* field(const boom::Value& obj, const char* key) {
    const auto& o = obj.get<boom::Object>();
    auto it = o.find(key);
    return it == o.end() ? nullptr : &it->second;
}

static bool encodeJson(const std::string& json, std::vector<unsigned char>& out) {
    out.assign(json.size() * 4 + 64, 0);
    int n = 0;
    int rc = boom_binary_encode(json.data(), (int)json.size(), out.data(), (int)out.size(), &n);
    if (rc != 0) return false;
    out.resize((size_t)n);
    return true;
}

// Bracket-match the first `"embedding":[...]` array in the fixture text - the bare array the
// JS reference encoded, as the same JSON text the FFI receives from a server.
static std::string firstEmbeddingArray(const std::string& text) {
    size_t k = text.find("\"embedding\"");
    if (k == std::string::npos) return {};
    size_t b = text.find('[', k);
    int depth = 0;
    for (size_t i = b; i < text.size(); ++i) {
        if (text[i] == '[') ++depth;
        else if (text[i] == ']' && --depth == 0) return text.substr(b, i - b + 1);
    }
    return {};
}

int main(int argc, char** argv) {
    if (argc < 4) {
        std::fprintf(stderr, "usage: %s <vectors.json> <embedding.json> <embedding.js.boom>\n", argv[0]);
        return 2;
    }
    std::printf("Binary Object PACKED_UINT8 (0x86) FFI test, boom_ffi_version()=%d\n", boom_ffi_version());
    check(boom_ffi_version() >= 12800, "boom_ffi_version() >= 12800");

    const boom::Value doc = boom::http::parseJson(readFile(argv[1]));
    const auto& vectors = field(doc, "vectors")->get<boom::Array>();
    int encodeChecked = 0;
    for (const auto& v : vectors) {
        const std::string name = field(v, "name")->get<std::string>();
        const std::string expect = field(v, "expect")->get<std::string>();
        const std::vector<unsigned char> frame = fromHex(field(v, "frame")->get<std::string>());
        const boom::Value* jsonV = field(v, "json");

        std::vector<char> out(1 << 16);
        int n = -7;
        int rc = boom_binary_decode(frame.data(), (int)frame.size(), out.data(), (int)out.size(), &n);
        if (expect == "decode") {
            const std::string want = jsonV->get<std::string>();
            const std::string got = rc == 0 ? std::string(out.data(), (size_t)n) : std::string();
            check(rc == 0 && got == want, name + " decode rc=" + std::to_string(rc) +
                  (rc == 0 && got != want ? " got " + got : ""));
        } else {
            // refused by name inside the decoder (rc -1); the buffer would have held any output,
            // so rc != 0 is the refusal, not a capacity miss
            check(rc != 0, name + " refuse rc=" + std::to_string(rc));
        }

        const bool encoderCheckable = field(v, "frameMarker") != nullptr || name == "uint8_real_sha256_nested";
        if (jsonV && encoderCheckable) {
            std::vector<unsigned char> enc;
            const bool ok = encodeJson(jsonV->get<std::string>(), enc);
            const bool same = ok && enc == frame;
            check(same, name + " encode byte-identical to JS (" + std::to_string(enc.size()) + " B" +
                  (same ? "" : ", got " + toHex(enc.data(), (int)enc.size())) + ")");
            ++encodeChecked;
        }
    }
    check(encodeChecked == 8, "8 encoder-checkable vectors exercised (got " + std::to_string(encodeChecked) + ")");

    // Real data: 1536-d embedding, PACKED_FLOAT32, must be unchanged by the uint8 branch.
    const std::string arr = firstEmbeddingArray(readFile(argv[2]));
    const std::string ref = readFile(argv[3]);
    std::vector<unsigned char> enc;
    const bool ok = !arr.empty() && encodeJson(arr, enc);
    const bool same = ok && enc.size() == ref.size() && std::equal(enc.begin(), enc.end(), (const unsigned char*)ref.data());
    check(same, "embedding bare array encode byte-identical to JS (" + std::to_string(enc.size()) + " B vs " +
          std::to_string(ref.size()) + " B, marker " + (enc.size() > 6 ? toHex(&enc[6], 1) : "-") + ")");

    std::printf("%d passed, %d failed\n", g_pass, g_fail);
    return g_fail == 0 ? 0 : 1;
}
