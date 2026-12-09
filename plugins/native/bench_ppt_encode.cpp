// Encode-time benchmark for flag 0x28 (primed PPMd text) through libboom_lz, the exact entry
// point a server module calls (boom_primed_text_encode_ex). Real files only; the caller picks
// them (scripts/bench-ppt28-encode.mjs uses the held-out TEST side of split v2).
//
//   c++ -std=c++17 -O2 -I../cpp/include -I. bench_ppt_encode.cpp -L. -lboom_lz -o bench_ppt_encode
//   ./bench_ppt_encode <dict-dir> <mode 0|1|2> <reps> <type:path>...    type = css|js|html|xml
//   mode 0 batch / 1 interactive (boom_primed_text_encode_ex, CM included: interactive admits CM
//   only for inputs <= 8 KiB); mode 2 = boom_primed_text_encode, PPMd candidates ONLY (no CM).
//
// One JSON line per file: {"file","type","size","first_ms","ms":[...],"frame"}. Every file is
// encoded once in a warm pass first ("first_ms", which includes any dictionary priming it
// triggered) and then timed `reps` times, so the driver computes min / median itself.
// {"rss_mib":..,"after":..} lines report max RSS (getrusage) at start, after registration and
// after the warm pass: the per-process memory a server worker pays.

#include "boom/ppt_dicts_loader.hpp"

#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>
#include <sys/resource.h>
#include <vector>

extern "C" int boom_primed_text_encode(const unsigned char* in, int in_len, int content_type,
                                       unsigned char* out, int out_capacity, int* out_len);
extern "C" int boom_primed_text_encode_ex(const unsigned char* in, int in_len, int content_type, int mode,
                                          unsigned char* out, int out_capacity, int* out_len);

static double rss_mib() {
    struct rusage ru;
    getrusage(RUSAGE_SELF, &ru);
#ifdef __APPLE__
    return ru.ru_maxrss / (1024.0 * 1024.0);  // bytes on macOS
#else
    return ru.ru_maxrss / 1024.0;  // KiB on Linux
#endif
}

int main(int argc, char** argv) {
    if (argc < 5) {
        std::fprintf(stderr, "usage: %s <dict-dir> <mode 0|1> <reps> <type:path>...\n", argv[0]);
        return 2;
    }
    std::printf("{\"rss_mib\":%.1f,\"after\":\"start\"}\n", rss_mib());
    char report[2048];
    const int n = boom_ppt_load_dicts(argv[1], 15, report, sizeof report);
    std::fprintf(stderr, "%s\n", report);
    if (n <= 0) return 1;
    std::printf("{\"rss_mib\":%.1f,\"after\":\"register\"}\n", rss_mib());
    const int mode = std::atoi(argv[2]);
    const int reps = std::atoi(argv[3]);
    struct Item { std::string type, path; int ct; std::vector<unsigned char> in; double first_ms; };
    std::vector<Item> items;
    for (int a = 4; a < argc; a++) {
        const std::string spec = argv[a];
        const auto colon = spec.find(':');
        Item it{spec.substr(0, colon), spec.substr(colon + 1), 0, {}, 0};
        it.ct = it.type == "css" ? 1 : it.type == "js" ? 2 : it.type == "html" ? 4 : it.type == "xml" ? 8 : 0;
        if (!it.ct || !boom::ppt_loader::read_file(it.path, it.in) || it.in.empty()) {
            std::fprintf(stderr, "skip %s\n", spec.c_str());
            continue;
        }
        items.push_back(std::move(it));
    }
    std::vector<unsigned char> out;
    int out_len = 0;
    auto enc = [&](const Item& it) {
        out.resize(it.in.size() + 4096);
        const auto t0 = std::chrono::steady_clock::now();
        const int rc = mode == 2
            ? boom_primed_text_encode(it.in.data(), (int)it.in.size(), it.ct, out.data(), (int)out.size(), &out_len)
            : boom_primed_text_encode_ex(it.in.data(), (int)it.in.size(), it.ct, mode, out.data(), (int)out.size(), &out_len);
        const double ms = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
        return rc == 0 ? ms : -1.0;
    };
    // WARM PASS: every file once, untimed as a per-request cost. Priming is per DICTIONARY
    // (a <= 8 KiB input in interactive mode also primes the CM model), so warming one file per
    // type is not enough: measured, a 4.9 KB CSS paid 6.0 s on its first encode after a 14 KB
    // CSS had already primed the PPMd dictionaries.
    for (auto& it : items) it.first_ms = enc(it);
    std::printf("{\"rss_mib\":%.1f,\"after\":\"warm\"}\n", rss_mib());
    for (const auto& it : items) {
        std::printf("{\"file\":\"%s\",\"type\":\"%s\",\"size\":%zu,\"first_ms\":%.3f,\"ms\":[",
                    it.path.c_str(), it.type.c_str(), it.in.size(), it.first_ms);
        for (int r = 0; r < reps; r++) std::printf("%s%.3f", r ? "," : "", enc(it));
        std::printf("],\"frame\":%d}\n", out_len);
        std::fflush(stdout);
    }
    std::printf("{\"rss_mib\":%.1f,\"after\":\"end\"}\n", rss_mib());
    return 0;
}
