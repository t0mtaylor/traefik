# BOOM LZ Shared Library Build
#
# Builds libboom_lz.so (Linux) / libboom_lz.dylib (macOS) from the
# header-only C++ encoder wrapped by boom_lz_ffi.cpp.
#
# Usage:
#   make              # = make all: shared library + the encode CLIs
#   make clean        # remove build artifacts
#   make test         # build and run the C test
#   make install      # install to /usr/local/lib + /usr/local/include

# `make` with no target MUST build `all`. Without this the first rule in the file - the
# static-pattern rule for $(PPMD_OBJS) below - became the default goal, and a plain `make`
# built ONLY ppmd7/Ppmd7.o and exited 0 (found 2026-11-16 on M1: no libboom_lz at all).
.DEFAULT_GOAL := all

CXX      ?= g++
CXXFLAGS ?= -O2 -std=c++17 -fPIC -Wall -Wextra
INCLUDES  = -I../cpp/include -I.

# Platform detection
UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)
ifeq ($(UNAME_S),Darwin)
    SHARED_EXT  = dylib
    SHARED_FLAG = -dynamiclib -install_name @rpath/libboom_lz.dylib
    LDFLAGS    ?=
    # liblzma (xz) + brotli from Homebrew (/usr/local on Intel, /opt/homebrew
    # on Apple Silicon) for the BC7 lossless tournament (sub-formats 0x0C/0x0D).
    # BREW_PREFIX: `brew --prefix` when Homebrew is on PATH, else the arch default.
    # zstd (quantum_inverse.hpp) comes from it too: /usr/local/include is on the
    # compiler's default search path on Intel, /opt/homebrew/include is NOT on Apple
    # Silicon, so it is added explicitly (M1 failed with "'zstd.h' file not found").
    BREW_PREFIX ?= $(shell brew --prefix 2>/dev/null)
    ifeq ($(strip $(BREW_PREFIX)),)
        ifeq ($(UNAME_M),arm64)
            BREW_PREFIX := /opt/homebrew
        else
            BREW_PREFIX := /usr/local
        endif
    endif
    XZ_PREFIX     ?= $(BREW_PREFIX)/opt/xz
    BROTLI_PREFIX ?= $(BREW_PREFIX)/opt/brotli
    INCLUDES += -I$(XZ_PREFIX)/include -I$(BROTLI_PREFIX)/include -I$(BREW_PREFIX)/include
    EXTRA_LDFLAGS = -L$(XZ_PREFIX)/lib -L$(BROTLI_PREFIX)/lib -L$(BREW_PREFIX)/lib
else
    SHARED_EXT  = so
    SHARED_FLAG = -shared -Wl,-soname,libboom_lz.so
    LDFLAGS    ?=
    EXTRA_LDFLAGS =
endif

# zstd is already linked; add lzma + brotli encoder/decoder/common for BC7.
EXTRA_LIBS = -llzma -lbrotlienc -lbrotlidec -lbrotlicommon

LIB_NAME = libboom_lz.$(SHARED_EXT)
STATIC_LIB = libboom_lz.a

PREFIX ?= /usr/local

# Real BC7 .dds corpus for the lossless tournament round-trip test (NO synthetic).
BC7_CORPUS ?= $(HOME)/workspace/GACL/Assets/TestImages/InsectsDemo/BC7mip0
BC7_FIXTURE ?= $(BC7_CORPUS)/BookPileA_normal.DDS

.PHONY: all clean test test-ppmd-dict-cache test-bc7 test-turbo test-json-struct test-quantum-cli install uninstall static self-contained test-primed-text test-ppt-cmhx test-ppt-budget test-budget-split test-nginx-mem-plan test-ppt-loader-budget test-ppt-snapshot-race test-quantum-vectors test-bo-packed-uint8 test-bo-hostile test-ppt-framed-rank test-tiny-frame

# boom-quantum-encode: the shared FFI Quantum encoder CLI (boom_quantum_encode_cli.c).
# A pure-C wrapper over boom_quantum_encode_json / _binary so every image that ships
# libboom_lz can GENERATE a Quantum frame (marker 0x51, the cross-language interop
# baseline), not just decode one. Built here and in each SDK image's native-builder,
# then dropped on PATH next to the other boom-*-encode CLIs. See the file header.
CLI_NAME = boom-quantum-encode
# boom-turbo-encode / boom-css-micro-encode: the shared FFI encoder CLIs for JSON LZ
# Turbo 0x16 and CSS Micro CM/CL (boom_ffi_encode_cli.c, one source, the kind fixed by
# -DBOOM_CLI_*). Same role as boom-quantum-encode: cross-language ENCODE in every image.
TURBO_CLI = boom-turbo-encode
CSSMICRO_CLI = boom-css-micro-encode
# boom-jsp-encode / boom-ppt-encode / boom-ppmd-dict-encode: the shared FFI encoder CLIs for the
# PPMd frame family - flag 0x29 (structural PPMd JSON), 0x28 (primed PPMd web text), 0x27
# (dict-primed PPMd JSON). boom_ppmd_encode_cli.cpp, one C++ source (the 0x28 CLI registers the
# verified web dictionaries through boom/ppt_dicts_loader.hpp), the kind fixed by -DBOOM_CLI_*.
JSP_CLI = boom-jsp-encode
PPT_CLI = boom-ppt-encode
PPMD_DICT_CLI = boom-ppmd-dict-encode
PPMD_TEXT_CLI = boom-ppmd-text-encode
PPMD_CLIS = $(JSP_CLI) $(PPT_CLI) $(PPMD_DICT_CLI) $(PPMD_TEXT_CLI)
ENCODE_CLIS = $(CLI_NAME) $(TURBO_CLI) $(CSSMICRO_CLI) $(PPMD_CLIS)

all: $(LIB_NAME) $(ENCODE_CLIS)

# Dev build (macOS dylib / plain .so): libboom_lz pulls in libstdc++ dynamically, so
# the test harnesses link it and so does this. Run it with (DY)LD_LIBRARY_PATH=. — the
# SDK images set LD_LIBRARY_PATH=/usr/local/lib and build their own CLI in self-contained.
$(CLI_NAME): boom_quantum_encode_cli.c $(LIB_NAME)
	$(CC) -std=c11 -I. -L. -o $@ boom_quantum_encode_cli.c -lboom_lz -lstdc++

$(TURBO_CLI): boom_ffi_encode_cli.c $(LIB_NAME)
	$(CC) -std=c11 -DBOOM_CLI_TURBO -I. -L. -o $@ boom_ffi_encode_cli.c -lboom_lz -lstdc++

$(CSSMICRO_CLI): boom_ffi_encode_cli.c $(LIB_NAME)
	$(CC) -std=c11 -DBOOM_CLI_CSS_MICRO -I. -L. -o $@ boom_ffi_encode_cli.c -lboom_lz -lstdc++

$(JSP_CLI): boom_ppmd_encode_cli.cpp $(LIB_NAME)
	$(CXX) -std=c++17 -O2 -DBOOM_CLI_JSP -I. -I../cpp/include -L. -o $@ boom_ppmd_encode_cli.cpp -lboom_lz

$(PPT_CLI): boom_ppmd_encode_cli.cpp $(LIB_NAME) ../cpp/include/boom/ppt_dicts_loader.hpp ../cpp/include/boom/ppt_registry_c.h
	$(CXX) -std=c++17 -O2 -DBOOM_CLI_PPT -I. -I../cpp/include -L. -o $@ boom_ppmd_encode_cli.cpp -lboom_lz

$(PPMD_DICT_CLI): boom_ppmd_encode_cli.cpp $(LIB_NAME)
	$(CXX) -std=c++17 -O2 -DBOOM_CLI_PPMD_DICT -I. -I../cpp/include -L. -o $@ boom_ppmd_encode_cli.cpp -lboom_lz

$(PPMD_TEXT_CLI): boom_ppmd_encode_cli.cpp $(LIB_NAME)
	$(CXX) -std=c++17 -O2 -DBOOM_CLI_PPMD_TEXT -I. -I../cpp/include -L. -o $@ boom_ppmd_encode_cli.cpp -lboom_lz

# The FFI wraps the header-only C++ encoder — a change to any boom/*.hpp header
# MUST trigger a relink, or the dylib silently ships stale codec logic (bit us
# 2026-06-16: a header-only wire-flag change produced a no-op `make`).
BOOM_HEADERS := $(wildcard ../cpp/include/boom/*.hpp)

# ---------------------------------------------------------------------------
# PPMd — ONE vendored copy of each public-domain 7-Zip engine, each compiled ONCE
# and linked into libboom_lz. Merged 2026-11-14 (merge/ppmd-0x1b): flag 0x1B and
# flag 0x27 share the SAME Ppmd7 objects; there is no second engine anywhere.
#
#   ppmd8/       var.I (Ppmd8) DECODER - flag 0x1B method 0x01. Ppmd8Enc.c is
#                deliberately NOT built: BOOM only decodes var.I.
#   ppmd7/       var.H (Ppmd7) DECODER + ENCODER - flag 0x1B method 0x02 (the C
#                servers emit it via boom_ppmd_text_encode, byte-identical to the
#                JS reference src/ppmd7.ts) AND the engine under flag 0x27.
#   ppmd7-dict/  the dict-priming DELTAS only - boom_ppmd7_dict.c (flag 0x27,
#                boom_json_ppmd_dict_decode) and boom_ppmd7_snapshot.c (flag 0x28
#                primed-model snapshots). They include ../ppmd7 headers; they never
#                carry engine sources.
#
# -ffunction-sections/-fdata-sections let the self-contained --gc-sections drop
# unreachable model symbols.
CC          ?= cc
PPMD_DIR     = ppmd8
PPMD_HDRS    = $(PPMD_DIR)/Ppmd8.h $(PPMD_DIR)/Ppmd.h $(PPMD_DIR)/Arch.h \
               $(PPMD_DIR)/Interface.h $(PPMD_DIR)/boom_ppmd8.h
PPMD_SRCS    = $(PPMD_DIR)/Ppmd8.c $(PPMD_DIR)/Ppmd8Dec.c $(PPMD_DIR)/boom_ppmd8.c
PPMD_CFLAGS ?= -O2 -std=c11 -fPIC -Wall -ffunction-sections -fdata-sections

PPMD7_DIR    = ppmd7
PPMD7_HDRS   = $(PPMD7_DIR)/Ppmd7.h $(PPMD7_DIR)/Ppmd.h $(PPMD7_DIR)/Arch.h \
               $(PPMD7_DIR)/Interface.h $(PPMD7_DIR)/boom_ppmd7.h
PPMD7_SRCS   = $(PPMD7_DIR)/Ppmd7.c $(PPMD7_DIR)/Ppmd7Dec.c $(PPMD7_DIR)/Ppmd7Enc.c \
               $(PPMD7_DIR)/boom_ppmd7.c

PPMD_DICT_DIR  = ppmd7-dict
PPMD_DICT_SRCS = $(PPMD_DICT_DIR)/boom_ppmd7_dict.c $(PPMD_DICT_DIR)/boom_ppmd7_snapshot.c

PPMD_OBJS    = $(PPMD_SRCS:.c=.o) $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)

$(PPMD_DIR)/%.o: $(PPMD_DIR)/%.c $(PPMD_HDRS)
	$(CC) $(PPMD_CFLAGS) -I$(PPMD_DIR) -c -o $@ $<

$(PPMD7_DIR)/%.o: $(PPMD7_DIR)/%.c $(PPMD7_HDRS)
	$(CC) $(PPMD_CFLAGS) -I$(PPMD7_DIR) -c -o $@ $<

$(PPMD_DICT_DIR)/%.o: $(PPMD_DICT_DIR)/%.c $(wildcard $(PPMD_DICT_DIR)/*.h) $(PPMD7_HDRS)
	$(CC) $(PPMD_CFLAGS) -I$(PPMD7_DIR) -c -o $@ $<

# Shared library
# $(wildcard *.hpp), not a hand list: quantum_inverse.hpp was missing, so an edit to the Quantum
# inverse left a STALE library that every test then ran against (caught 2026-11-16 when a
# mutation check reported the previous mutant's results). Same fix on boom_lz_ffi.o below.
$(LIB_NAME): boom_lz_ffi.cpp boom_lz_ffi.h $(wildcard *.hpp) $(BOOM_HEADERS) $(PPMD_OBJS)
	$(CXX) $(CXXFLAGS) $(INCLUDES) $(SHARED_FLAG) -o $@ boom_lz_ffi.cpp $(PPMD_OBJS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS) -pthread

# ---------------------------------------------------------------------------
# self-contained: the shared library the SDK Docker IMAGES ship (Linux only).
#
# WHY THIS TARGET EXISTS. `make` produces a 360 KB .so that dynamically needs
# libzstd, liblzma, libbrotli{enc,dec,common}, libstdc++ and libgcc_s. Installing
# those six packages into sixteen SDK images costs ~5 MB EACH, in six different
# package-name dialects (alpine/debian/ubuntu), and every image that missed one
# would fail to dlopen at RUNTIME - the exact silent-capability-gap this target
# exists to close (measured 2026-08-31: no shipped image contained libboom_lz at
# all, 81 capability cells unreachable).
#
# So: link the codec's dependencies IN, statically, and export only the 20
# `boom_*` FFI entry points (16 until v1.5.0 added CSS Micro encode + Quantum
# JSON encode/decode). The export map below is a `boom_*` GLOB, not an explicit
# name list, so any new entry point is exported automatically - keep the prefix.
# The result is one 2.0 MB file whose only dependency
# is libc - it drops into any Linux image of the right libc with no packages
# added, and `ldd` proves it. Measured on alpine:3.20 x86_64:
#     dynamic + 6 runtime packages   360 KB + ~5 MB of packages
#     static, all symbols exported   3.4 MB
#     static, version-scripted       2.0 MB   <- this target
# --gc-sections is what makes the version script pay: with every symbol still
# globally visible the linker cannot drop the unreachable half of brotli/lzma.
#
# The export map is generated here rather than committed so this Makefile stays
# the single source of truth for what the FFI surface is.
#
# NOT for macOS: -Bstatic/--version-script/--gc-sections are GNU ld spellings.
# The dylib developers build with `make` is unchanged.
# LDD_CHECK: print a binary's resolved dependencies and FAIL when any is missing. It runs with
# LD_LIBRARY_PATH=. so the freshly built libboom_lz.so is the one resolved: without it musl's ldd
# reported "Error loading shared library libboom_lz.so ... symbol not found" for every CLI, and the old
# `ldd ... || true` let that pass in every image build (found in the nginx native-builder log,
# 2026-11-21). A check that cannot fail is not a check.
LDD_CHECK = LD_LIBRARY_PATH=. ldd $(1) > /tmp/ldd.$$$$ 2>&1; ldd_rc=$$?; cat /tmp/ldd.$$$$; \
	if [ $$ldd_rc -ne 0 ] || grep -qiE 'not found|error' /tmp/ldd.$$$$; then \
	    echo "FATAL: $(1) has an unresolved runtime dependency (ldd above)" >&2; rm -f /tmp/ldd.$$$$; exit 1; fi; \
	rm -f /tmp/ldd.$$$$

# -pthread on BOTH .so links: the 0x28 admission wait (primed_ppmd_text.hpp admitCv_.wait_until)
# makes libstdc++ (GCC >= 10) reference pthread_cond_clockwait, which glibc < 2.34 (bullseye 2.31)
# keeps in libpthread, not libc. Without -pthread the .so carries no NEEDED libpthread, so every
# consumer linked or dlopen'd against it fails "undefined reference to pthread_cond_clockwait".
self-contained: $(PPMD_OBJS)
ifeq ($(UNAME_S),Darwin)
	@echo "self-contained is Linux-only (the SDK images); use 'make' on macOS" >&2; exit 1
else
	printf '{ global: boom_*; local: *; };\n' > boom_exports.map
	$(CXX) $(CXXFLAGS) -ffunction-sections -fdata-sections $(INCLUDES) \
	    $(SHARED_FLAG) -Wl,--gc-sections -Wl,--version-script=boom_exports.map \
	    -o $(LIB_NAME) boom_lz_ffi.cpp $(PPMD_OBJS) \
	    -static-libstdc++ -static-libgcc \
	    -Wl,-Bstatic -lzstd -llzma -lbrotlienc -lbrotlidec -lbrotlicommon -Wl,-Bdynamic \
	    -pthread
	strip --strip-unneeded $(LIB_NAME)
	@echo "--- $(LIB_NAME) ---"; ls -l $(LIB_NAME)
	@$(call LDD_CHECK,./$(LIB_NAME))
	# boom-quantum-encode CLI, linked against the self-contained .so just built.
	# NO -lstdc++: the .so carries libstdc++ statically, so this binary's only
	# runtime dependency is libboom_lz.so (resolved via LD_LIBRARY_PATH) + libc.
	$(CC) -std=c11 -I. -L. -o $(CLI_NAME) boom_quantum_encode_cli.c -lboom_lz
	strip --strip-unneeded $(CLI_NAME)
	@echo "--- $(CLI_NAME) ---"; ls -l $(CLI_NAME)
	@$(call LDD_CHECK,./$(CLI_NAME))
	$(CC) -std=c11 -DBOOM_CLI_TURBO -I. -L. -o $(TURBO_CLI) boom_ffi_encode_cli.c -lboom_lz
	$(CC) -std=c11 -DBOOM_CLI_CSS_MICRO -I. -L. -o $(CSSMICRO_CLI) boom_ffi_encode_cli.c -lboom_lz
	strip --strip-unneeded $(TURBO_CLI) $(CSSMICRO_CLI)
	# PPMd-family encoder CLIs (C++): libstdc++ is linked IN statically, because the
	# self-contained .so keeps its own copy LOCAL (version script) and the image may have none.
	for k in JSP:$(JSP_CLI) PPT:$(PPT_CLI) PPMD_DICT:$(PPMD_DICT_CLI) PPMD_TEXT:$(PPMD_TEXT_CLI); do \
	    $(CXX) -std=c++17 -O2 -DBOOM_CLI_$${k%%:*} -I. -I../cpp/include -L. -o $${k#*:} boom_ppmd_encode_cli.cpp \
	        -lboom_lz -static-libstdc++ -static-libgcc || exit 1; \
	done
	strip --strip-unneeded $(PPMD_CLIS)
	@for b in $(TURBO_CLI) $(CSSMICRO_CLI) $(PPMD_CLIS); do echo "--- $$b ---"; $(call LDD_CHECK,./$$b); done
endif

# Static library (for static linking in CGO, etc.)
static: $(STATIC_LIB)

$(STATIC_LIB): boom_lz_ffi.o $(PPMD_OBJS)
	ar rcs $@ boom_lz_ffi.o $(PPMD_OBJS)

# Every local header, as for $(LIB_NAME) above (only bcn_shuffle.hpp was listed here).
boom_lz_ffi.o: boom_lz_ffi.cpp boom_lz_ffi.h $(wildcard *.hpp) $(BOOM_HEADERS)
	$(CXX) $(CXXFLAGS) $(INCLUDES) -c -o $@ boom_lz_ffi.cpp

# Real-world fixtures for the CSS Micro and Quantum JSON round-trips.
# CLAUDE.md forbids synthetic corpora for compression tests; these are the
# top-100-website CSS file and the PACT JSON fixture the conformance suite uses.
# css_0_google_com.css is 14,465 B - under the CSS Micro 65,535-byte ceiling.
CSS_FIXTURE  ?= ../../integrations/servers/nginx/benchmark/real-world-content/css_0_google_com.css
JSON_FIXTURE ?= ../../pact/fixtures/medium.json
# JS-produced CSS Micro frame + its expected plaintext: proves this library
# decodes what the JS reference encoder emits (the inbound half of interop).
MICRO_BOOM   ?= ../../pact/conformance/fixtures/css_micro.boom
MICRO_EXPECT ?= ../../pact/conformance/fixtures/css_micro.expected
# BOOM Micro (0xB1) conformance vector: intact.micro is dist/micro.js's
# microEncode() of intact.expected (a real corpus file), so it proves both
# directions of interop through the shared library.
BMICRO_FRAME  ?= ../../pact/micro-vectors/intact.micro
BMICRO_EXPECT ?= ../../pact/micro-vectors/intact.expected
# Hostile vectors: each breaches a DECLARED LIMIT and must return -3, never -1.
MICRO_LIMITS := ../../pact/micro-vectors/length_over_cap.micro \
                ../../pact/micro-vectors/length_eight_groups.micro \
                ../../pact/micro-vectors/work_budget_truncated.micro \
                ../../pact/micro-vectors/work_budget_lying_length.micro
# PPMd Text (flag 0x1B) decode vectors: a real JS frame + its plaintext, and a
# tiny decompression-bomb frame that must be refused with -3.
PPMD_FRAME  ?= ../../pact/ppmd-vectors/intact.boom1b
PPMD_EXPECT ?= ../../pact/ppmd-vectors/intact.expected
PPMD_BOMB   ?= ../../pact/ppmd-vectors/bomb.boom1b
PPMDH_FRAME ?= ../../pact/ppmd-vectors/intactH.boom1b
PPMDH_BOMB  ?= ../../pact/ppmd-vectors/bombH.boom1b

# Test binary
test: $(LIB_NAME) test_ffi.c test-quantum-vectors test-columnar-entropy
	$(CC) -std=c11 -I. -L. -o test_ffi test_ffi.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_ffi "$(CSS_FIXTURE)" "$(JSON_FIXTURE)" "$(MICRO_BOOM)" "$(MICRO_EXPECT)" "$(BMICRO_FRAME)" "$(BMICRO_EXPECT)" $(MICRO_LIMITS) "$(PPMD_FRAME)" "$(PPMD_EXPECT)" "$(PPMD_BOMB)" "$(PPMDH_FRAME)" "$(PPMDH_BOMB)"
else
	LD_LIBRARY_PATH=. ./test_ffi "$(CSS_FIXTURE)" "$(JSON_FIXTURE)" "$(MICRO_BOOM)" "$(MICRO_EXPECT)" "$(BMICRO_FRAME)" "$(BMICRO_EXPECT)" $(MICRO_LIMITS) "$(PPMD_FRAME)" "$(PPMD_EXPECT)" "$(PPMD_BOMB)" "$(PPMDH_FRAME)" "$(PPMDH_BOMB)"
endif

# JSON LZ Turbo (flag 0x16) decode regression test. Uses the committed conformance
# fixture + its JS-reference expected decode (both in testdata/). NO synthetic data
# for the positive case; the amplification bomb is a hand-built adversarial frame.
TURBO_BOOM   ?= testdata/json_lz_turbo.boom
TURBO_EXPECT ?= testdata/json_lz_turbo.expected
test-turbo: $(LIB_NAME) test_json_lz_turbo.c
	$(CC) -std=c11 -I. -L. -o test_json_lz_turbo test_json_lz_turbo.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_json_lz_turbo "$(TURBO_BOOM)" "$(TURBO_EXPECT)"
else
	LD_LIBRARY_PATH=. ./test_json_lz_turbo "$(TURBO_BOOM)" "$(TURBO_EXPECT)"
endif

# Flag 0x29 structural PPMd large-JSON decode (RESEARCH). Positive frames are the
# JS reference's encodes of REAL corpus files, compared byte-exact to those files;
# the bombs are adversarial and must return -3. Regenerate / check the vectors with
# node scripts/make-json-struct-ppmd-vectors.mjs [--check].
JSP_REAL := ../../benchmarks/llm-accuracy/tasks/real
JSP_ARGS := pos:testdata/json_struct_ppmd.boom:$(JSP_REAL)/github_torvalds_repos.json \
            pos:testdata/json_struct_ppmd_dedup.boom:$(JSP_REAL)/github_prs_raw.json \
            bomb:testdata/json_struct_ppmd_bomb_len.boom \
            bomb:testdata/json_struct_ppmd_bomb_nested.boom \
            bomb:testdata/json_struct_ppmd_bomb_flat.boom \
            pos:testdata/json_struct_ppmd_tokpack.boom:../../benchmarks/micro-json/manifest.json \
            bomb:testdata/json_struct_ppmd_bomb_tokpack.boom \
            pos:testdata/json_struct_ppmd_intlane.boom:../../pact/conformance/fixtures/json_struct_ppmd_intlane.expected \
            pos:testdata/json_struct_ppmd_intlane_residual.boom:../../pact/conformance/fixtures/json_struct_ppmd_intlane_residual.expected \
            bomb:testdata/json_struct_ppmd_bomb_intlane_values.boom \
            reject:testdata/json_struct_ppmd_reject_intlane_count.boom \
            reject:testdata/json_struct_ppmd_reject_intlane_signbits.boom
test-json-struct: $(LIB_NAME) test_json_struct_ppmd.c
	$(CC) -std=c11 -I. -L. -o test_json_struct_ppmd test_json_struct_ppmd.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_json_struct_ppmd $(JSP_ARGS)
else
	LD_LIBRARY_PATH=. ./test_json_struct_ppmd $(JSP_ARGS)
endif

# Flags 0x27 / 0x29 primed-payload floor (ffi 13100 / 13200; one min-payload rule for every dict-primed frame): a real
# dictId-6 frame with a 7 B payload is refused -3 before the restore, the 8 B boundary and a cold 7 B payload
# decode byte-exact, and the encoder refuses the primed shape. Vectors: scripts/make-json-ppmd-floor-vectors.mjs.
test-json-ppmd-floor: $(LIB_NAME) test_json_ppmd_floor.c
	mkdir -p build/json-ppmd-dicts
	node -e 'const r=require("../../src/json-ppmd-dict-registry.json");const e=r.entries.find(x=>x.index===6);require("fs").writeFileSync("build/json-ppmd-dicts/id6.bin",Buffer.from(e.bytesBase64,"base64"))'
	$(CC) -std=c11 -I. -L. -o test_json_ppmd_floor test_json_ppmd_floor.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_json_ppmd_floor build/json-ppmd-dicts/id6.bin testdata
else
	LD_LIBRARY_PATH=. ./test_json_ppmd_floor build/json-ppmd-dicts/id6.bin testdata
endif

# Binary Object PACKED_UINT8 (value marker 0x86, ffi 12800) through the public FFI:
# every vector in pact/bo-packed-uint8-vectors/vectors.json (JS reference output) decodes /
# refuses as stated, boom_binary_encode is byte-identical to JS on the encoder-checkable
# vectors, and the REAL 1536-d embedding bare array still encodes to the committed JS frame.
BO_U8_VECTORS ?= ../../pact/bo-packed-uint8-vectors/vectors.json
BO_U8_EMBED   ?= ../../test/fixtures/embeddings/openai-text-embedding-3-large-2.json
BO_U8_EMBED_JS ?= testdata/bo_embedding_bare.js.boom
test-bo-packed-uint8: $(LIB_NAME) test_bo_packed_uint8.cpp
	$(CXX) -std=c++17 -O1 $(INCLUDES) -L. -o test_bo_packed_uint8 test_bo_packed_uint8.cpp -lboom_lz
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_bo_packed_uint8 "$(BO_U8_VECTORS)" "$(BO_U8_EMBED)" "$(BO_U8_EMBED_JS)"
else
	LD_LIBRARY_PATH=. ./test_bo_packed_uint8 "$(BO_U8_VECTORS)" "$(BO_U8_EMBED)" "$(BO_U8_EMBED_JS)"
endif

# BC7 lossless tournament round-trip test (encode -> decode, byte-identical).
# Uses a real BC7 .dds from the GACL InsectsDemo corpus (NO synthetic data).
test-bc7: $(LIB_NAME) test_bc7.c
	$(CC) -std=c11 -I. -L. -o test_bc7 test_bc7.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_bc7 "$(BC7_FIXTURE)"
	DYLD_LIBRARY_PATH=. ./test_bc7 --hostile ../../pact/quantum-vectors/hostile/dds_declared_64m.qbin
else
	LD_LIBRARY_PATH=. ./test_bc7 "$(BC7_FIXTURE)"
	LD_LIBRARY_PATH=. ./test_bc7 --hostile ../../pact/quantum-vectors/hostile/dds_declared_64m.qbin
endif

# boom-quantum-encode round-trip: encode a real JSON fixture to a 0x25 frame and
# decode it back through boom_quantum_decode_json, byte-exact. NO synthetic data.
# .PHONY + depends on the dev CLI build rule.
test-quantum-cli: $(CLI_NAME) $(LIB_NAME)
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./$(CLI_NAME) "$(JSON_FIXTURE)" > /tmp/boom_qcli.boom
else
	LD_LIBRARY_PATH=. ./$(CLI_NAME) "$(JSON_FIXTURE)" > /tmp/boom_qcli.boom
endif
	@head -c6 /tmp/boom_qcli.boom | od -An -tx1 | tr -s ' ' | grep -q ' 42 4f 4f 4d 01 25' \
	    && echo "test-quantum-cli OK  0x25 frame emitted ($(JSON_FIXTURE))" \
	    || (echo "test-quantum-cli FAIL  not a 0x25 frame" >&2; exit 1)

# Install
install: $(LIB_NAME)
	install -d $(PREFIX)/lib $(PREFIX)/include/boom
	install -m 755 $(LIB_NAME) $(PREFIX)/lib/
	install -m 644 boom_lz_ffi.h $(PREFIX)/include/boom/
ifeq ($(UNAME_S),Linux)
	ldconfig $(PREFIX)/lib 2>/dev/null || true
endif

uninstall:
	rm -f $(PREFIX)/lib/$(LIB_NAME)
	rm -f $(PREFIX)/include/boom/boom_lz_ffi.h

# Quantum (flags 0x25/0x26) strategy-marker inverse vs the REFERENCE DECODE VECTORS
# (pact/quantum-vectors/MANIFEST.json, from the portable reference decoder). A prerequisite
# of `make test`, so a native/vector divergence fails the build: md1_sub99 sat as
# "expect decode" for a week while libboom_lz (correctly) refused it and only Java's unit
# rows noticed.
QV_DIR ?= ../../pact/quantum-vectors
test-quantum-vectors: $(LIB_NAME) test_quantum_vectors.c
	$(CC) -std=c11 -I. -L. -o test_quantum_vectors test_quantum_vectors.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_quantum_vectors $(QV_DIR)
else
	LD_LIBRARY_PATH=. ./test_quantum_vectors $(QV_DIR)
endif

# Flag 0x28 primed PPMd text: the 20 conformance/hostile vectors through the PUBLIC FFI
# (testdata/ppt_vectors.txt from scripts/make-primed-ppmd-text-vectors.mjs). Needs the web
# dictionaries: node scripts/build-web-ppmd-dicts.mjs (-> build/web-ppmd-dicts/).
test-primed-text: $(LIB_NAME) test_primed_ppmd_text.c
	$(CC) -std=c11 -I. -L. -o test_primed_ppmd_text test_primed_ppmd_text.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_primed_ppmd_text testdata/ppt_vectors.txt
else
	LD_LIBRARY_PATH=. ./test_primed_ppmd_text testdata/ppt_vectors.txt
endif

# Mutation tests for the 0x28 encoder's decode-before-emit self-check: the codec + snapshot built
# FROM SOURCE with test-only hooks (never in libboom_lz). Real files + the registered web
# dictionaries. PPMd: a corrupted RESTORE, in both restore modes (copy-on-write for EVERY size, and
# BOOM_PPMD_SNAPSHOT_RESTORE=memcpy). CM (--cm): a corrupted ENCODER workspace, real <= 8 KiB files,
# in both verifier modes (a copy-on-write view for every size, and BOOM_CM_SNAPSHOT_RESTORE=memcpy:
# deep copies; the size-chosen defaults sit between the two), plus a negative
# control proving a verifier that shared the encoder's workspace would have let them through.
MUT_CORPUS ?= ../../integrations/servers/nginx/benchmark/real-world-content
MUT_FILES  ?= css:$(MUT_CORPUS)/css_103_target_com.css css:$(MUT_CORPUS)/css_0_google_com.css \
              js:$(MUT_CORPUS)/js_167_alibaba_com.js html:$(MUT_CORPUS)/html_27_bestbuy_com.html
# Files on which a PRIMED-CM coder wins in interactive mode (css id 7, js ids 5 and 6), plus one a
# primed PPMd coder wins (the hook must not break it).
MUT_CM_FILES ?= css:$(MUT_CORPUS)/css_22_netflix_com.css css:$(MUT_CORPUS)/css_69_netflix_com.css \
              js:$(MUT_CORPUS)/js_114_hackernews_com.js js:$(MUT_CORPUS)/js_1287_tailwindcss_com.js \
              js:$(MUT_CORPUS)/js_167_alibaba_com.js
# 0x28 framed-size ranking: a synthetic id-16 twin of id 1 must never win (test_ppt_framed_rank.cpp),
# and the same test built with the old STREAM ranking restored must FAIL (proves it is load-bearing).
RANK_FILES ?= $(MUT_CORPUS)/css_103_target_com.css $(MUT_CORPUS)/css_0_google_com.css \
              $(MUT_CORPUS)/css_22_netflix_com.css $(MUT_CORPUS)/css_69_netflix_com.css
test-ppt-framed-rank: test_ppt_framed_rank.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	rm -rf build/rank && mkdir -p build/rank
	for f in $(PPMD7_SRCS) $(PPMD_DICT_SRCS); do $(CC) -O2 -I$(PPMD7_DIR) -I. -c $$f -o build/rank/$$(basename $$f .c).o || exit 1; done
	$(CXX) -std=c++17 -O2 -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/rank/test_ppt_framed_rank test_ppt_framed_rank.cpp build/rank/*.o
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_STREAM_RANK_MUTATION -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/rank/test_ppt_framed_rank_mut test_ppt_framed_rank.cpp build/rank/*.o
	./build/rank/test_ppt_framed_rank build/web-ppmd-dicts $(RANK_FILES)
	@if ./build/rank/test_ppt_framed_rank_mut build/web-ppmd-dicts $(RANK_FILES); then \
	    echo "MUTATION NOT CAUGHT: stream ranking passed the twin test"; exit 1; \
	else echo "MUTATION OK: stream ranking fails the twin test"; fi

test-ppt-restore-mutation: test_ppt_restore_mutation.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	# every registered snapshot is built in one process: the primed-model cap is lifted (its own test: test-ppt-budget)
	rm -rf build/mutation && mkdir -p build/mutation
	for f in $(PPMD7_SRCS) $(PPMD_DICT_SRCS); do $(CC) -O2 -DBOOM_PPMD_SNAP_TEST_HOOKS -I$(PPMD7_DIR) -I. \
	    -c $$f -o build/mutation/$$(basename $$f .c).o || exit 1; done
	$(CXX) -std=c++17 -O2 -DBOOM_PPMD_SNAP_TEST_HOOKS -DBOOM_PPT_CM_TEST_HOOKS -I. -I$(PPMD7_DIR) $(INCLUDES) \
	    -o test_ppt_restore_mutation test_ppt_restore_mutation.cpp build/mutation/*.o
	BOOM_PRIMED_MODEL_BUDGET_MIB=1048576 BOOM_PPMD_COW_MAX_INPUT=1073741824 ./test_ppt_restore_mutation build/web-ppmd-dicts $(MUT_FILES)
	BOOM_PRIMED_MODEL_BUDGET_MIB=1048576 BOOM_PPMD_SNAPSHOT_RESTORE=memcpy ./test_ppt_restore_mutation build/web-ppmd-dicts $(MUT_FILES)
	BOOM_PRIMED_MODEL_BUDGET_MIB=1048576 BOOM_CM_COW_MAX_INPUT=1073741824 ./test_ppt_restore_mutation build/web-ppmd-dicts --cm $(MUT_CM_FILES)
	BOOM_PRIMED_MODEL_BUDGET_MIB=1048576 BOOM_CM_SNAPSHOT_RESTORE=memcpy ./test_ppt_restore_mutation build/web-ppmd-dicts --cm $(MUT_CM_FILES)

# Flag 0x28 record coders 3 / 4 (CM-HX v1 cold / primed, ffi 13300), the codec built from source:
# byte identity with the JS reference (length + CRC-32 of the JS cold stream and of the JS frames
# {cm: 2, hx: true} and {cm: 2} - CM v1 unchanged - recorded in the test), round trips on real files,
# the primed CM-HX workspace roll-back, and the hostile vectors (CPU bound -3, unknown / PPMd dictId
# -4, coder 5 -2, hashBits above the CM-HX cap -3). Needs the web dictionaries (build/web-ppmd-dicts).
CMHX_CORPUS ?= ../../integrations/servers/nginx/benchmark/real-world-content
test-ppt-cmhx: test_ppt_cmhx.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	$(CXX) -std=c++17 -O2 -Wall -Wextra -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_cmhx test_ppt_cmhx.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	./test_ppt_cmhx testdata/ppt_vectors.txt $(CMHX_CORPUS)
	# MUTANT: no CPU bound for coder 3 (BOOM_PPT_TEST_NO_HX_WORK_BOUND). The test MUST fail (the work bombs).
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_HX_WORK_BOUND -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_cmhx_mut test_ppt_cmhx.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if ./test_ppt_cmhx_mut testdata/ppt_vectors.txt $(CMHX_CORPUS) > build/cmhx-mutant.log 2>&1; then \
	    echo "FAIL mutant (no coder-3 CPU bound) PASSED: the work-bomb vectors are not load-bearing"; exit 1; fi
	out=$$(grep FAIL build/cmhx-mutant.log); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no coder-3 CPU bound) failed, but NOT on the assertion it targets"; grep "^FAIL" build/cmhx-mutant.log | head -8; exit 1; }; echo "ok   mutant (no coder-3 CPU bound) fails as it must, on its targeted assertion"

# 0x28 process-wide primed-model memory cap (ffi 13400): one tiny hostile frame per registered entry
# (primed PPMd 1-4, CM v1 and CM-HX on every CM entry) under the default cap - each builds or is refused
# -2 by name before any build - plus the larger-than-cap and model-count cases. Prints the planned bytes,
# resident charge and peak RSS per build (the measurement the PROVISIONAL default waits on). Then the
# MUTANT without the cap (BOOM_PPT_TEST_NO_PRIMED_BUDGET) must FAIL.
# primed_budget_split.h (the 0x28 memory terms the server planners use) pinned against the BUILT library's
# boom_primed_server_cap_bytes2 for every type mask; the mutant (HX dropped) MUST fail.
test-budget-split: $(LIB_NAME) test_primed_budget_split.c primed_budget_split.h primed_budget_table.h
	@mkdir -p build
	$(CC) -std=c11 -O2 -Wall -Wextra -Werror -I. -L. -o test_primed_budget_split test_primed_budget_split.c -lboom_lz -lstdc++
	$(CC) -std=c11 -O2 -Wall -Wextra -Werror -DBOOM_PRIMED_SPLIT_TEST_MUTANT -I. -L. -o test_primed_budget_split_mut test_primed_budget_split.c -lboom_lz -lstdc++
	LD_LIBRARY_PATH=. DYLD_LIBRARY_PATH=. ./test_primed_budget_split
	if LD_LIBRARY_PATH=. DYLD_LIBRARY_PATH=. ./test_primed_budget_split_mut > build/budget-split-mutant.log 2>&1; then \
	    echo "FAIL mutant (HX dropped from the split) PASSED: the pin is not load-bearing"; exit 1; fi
	grep FAIL build/budget-split-mutant.log | head -3; echo "ok   mutant (HX dropped from the split) fails as it must"

# The nginx 0x28 memory planner (plugins/cpp/include/boom/cgroup_mem.h + primed_budget_split.h): the
# fail-safe plans (2 GiB x 2 workers OFF in both warm modes, 4 GiB ON) and the squeeze arithmetic, in CI
# (the test lives with the nginx module; header-only C, no library). The mutant (master warm state
# dropped from the plan) MUST fail.
test-nginx-mem-plan: ../../integrations/servers/nginx/unit/cgroup_mem_test.c ../cpp/include/boom/cgroup_mem.h primed_budget_split.h primed_budget_table.h
	@mkdir -p build
	$(CC) -std=c99 -O2 -Wall -Wextra -Werror -I../cpp/include -I. -o build/cgroup_mem_test ../../integrations/servers/nginx/unit/cgroup_mem_test.c
	$(CC) -std=c99 -O2 -Wall -Wextra -Werror -DBOOM_MEM_TEST_MUTANT_NO_MASTER_ANON -I../cpp/include -I. -o build/cgroup_mem_test_mut ../../integrations/servers/nginx/unit/cgroup_mem_test.c
	./build/cgroup_mem_test
	if ./build/cgroup_mem_test_mut > build/nginx-mem-plan-mutant.log 2>&1; then \
	    echo "FAIL mutant (master warm state dropped from the plan) PASSED: the test is not load-bearing"; exit 1; fi
	grep FAIL build/nginx-mem-plan-mutant.log | head -3; echo "ok   mutant (master warm state dropped from the plan) fails as it must"
	$(CC) -std=c99 -O2 -Wall -Wextra -Werror -DBOOM_MEM_TEST_MUTANT_NO_POOL -I../cpp/include -I. -o build/cgroup_mem_test_mut2 ../../integrations/servers/nginx/unit/cgroup_mem_test.c
	if ./build/cgroup_mem_test_mut2 > build/nginx-mem-plan-mutant2.log 2>&1; then \
	    echo "FAIL mutant (pool residency dropped from the plan) PASSED: the test is not load-bearing"; exit 1; fi
	grep FAIL build/nginx-mem-plan-mutant2.log | head -3; echo "ok   mutant (pool residency dropped from the plan) fails as it must"

# Every test_ppt_budget binary runs under a wall-clock limit (run-limit.sh, exit 124, "INCONCLUSIVE") so a looping
# mutant cannot starve the CPU lane again (m1-run #484: 10 h 46 min). PPT_LIMIT_S overrides it.
PPT_LIMIT_S ?= 900
PPT_LIMIT = ./run-limit.sh $(PPT_LIMIT_S)
# The BASE test_ppt_budget run only, no mutants: the ASan + UBSan job (run-native-sanitize.sh) runs this. Mutant scoring
# under a sanitizer is not meaningful (an RSS-based base check is SKIPPED there, and timing-derived blocks slow down);
# every mutant stays in the plain test-ppt-budget gate.
test-ppt-budget-base: test_ppt_budget.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -Wall -Wextra -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_COW_MAX_INPUT=4096 $(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json

test-ppt-budget: test_ppt_budget.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	rm -f build/budget-mutants.failed
	$(CXX) -std=c++17 -O2 -Wall -Wextra -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_PRIMED_BUDGET -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_mut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	# BOOM_CM_COW_MAX_INPUT=4096: the per-thread LRU only drops VIEW workspaces, and the platform default makes NONE
	# on macOS or on Linux with THP "always" (M1 Docker), where every workspace is deep and the LRU is never exercised.
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_COW_MAX_INPUT=4096 $(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json || touch build/budget-mutants.failed
	# every snapshot built once, in a fresh process: the library's actual charge per model == its plan line
	$(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --plan-delta || touch build/budget-mutants.failed
	# the workspace-LRU amplification: rotating tiny frames, shared snapshots (COW views) and unshared (memcpy: -3)
	$(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate || touch build/budget-mutants.failed
	BOOM_CM_SNAPSHOT_RESTORE=memcpy $(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate || touch build/budget-mutants.failed
	# the PPMd-only tier (set_coders(1) before prime), in a fresh process
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --coders || touch build/budget-mutants.failed
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PPT_TEST_SKIP_EVICTION=1 $(PPT_LIMIT) ./test_ppt_budget_mut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-mutant.log 2>&1; then \
	    echo "FAIL mutant (no primed-model cap) PASSED: the cap is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-mutant.log && { echo "INCONCLUSIVE mutant: build/budget-mutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep FAIL build/budget-mutant.log | head -5); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no primed-model cap) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-mutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no primed-model cap) fails as it must, on its targeted assertion"
	# MUTANT 2: PPMd arenas charged at their VIRTUAL size (BOOM_PPT_TEST_VIRTUAL_ARENA). The 8-thread test MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_VIRTUAL_ARENA -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_vmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PPT_TEST_SKIP_EVICTION=1 $(PPT_LIMIT) ./test_ppt_budget_vmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-vmutant.log 2>&1; then \
	    echo "FAIL mutant (virtual arena charge) PASSED: the resident charge is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-vmutant.log && { echo "INCONCLUSIVE mutant: build/budget-vmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "8 concurrent" build/budget-vmutant.log); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (virtual arena charge) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-vmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (virtual arena charge) fails as it must, on its targeted assertion"
	# MUTANT 3: the growth estimate trusted, no per-symbol enforcement (BOOM_PPT_TEST_NO_GROWTH_ENFORCE). The hostile
	# arena-growth test MUST fail (the charge stays below the true high-water). The vector is left in
	# build/ppt_hostile_arena_growth.boom for the Rust port.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_GROWTH_ENFORCE -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_gmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PPT_TEST_SKIP_EVICTION=1 $(PPT_LIMIT) ./test_ppt_budget_gmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-gmutant.log 2>&1; then \
	    echo "FAIL mutant (growth not enforced) PASSED: the enforcement is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-gmutant.log && { echo "INCONCLUSIVE mutant: build/budget-gmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "high-water\|-3 by name" build/budget-gmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (growth not enforced) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-gmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (growth not enforced) fails as it must, on its targeted assertion"
	# MUTANT 4: no per-thread CM workspace LRU (BOOM_PPT_TEST_NO_WS_LRU): the LRU test MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_WS_LRU -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_lmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_COW_MAX_INPUT=4096 BOOM_PPT_TEST_SKIP_EVICTION=1 $(PPT_LIMIT) ./test_ppt_budget_lmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-lmutant.log 2>&1; then \
	    echo "FAIL mutant (no workspace LRU) PASSED: the LRU is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-lmutant.log && { echo "INCONCLUSIVE mutant: build/budget-lmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "per-thread LRU" build/budget-lmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no workspace LRU) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-lmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no workspace LRU) fails as it must, on its targeted assertion"
	# MUTANT 6: every workspace a deep copy with no work charge (BOOM_PPT_TEST_WS_DEEP_COPY): --ws-rotate MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_WS_DEEP_COPY -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_wmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if $(PPT_LIMIT) ./test_ppt_budget_wmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate > build/budget-wmutant.log 2>&1; then \
	    echo "FAIL mutant (deep-copy workspaces, no work charge) PASSED: the amplification bound is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-wmutant.log && { echo "INCONCLUSIVE mutant: build/budget-wmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "deep-copy NOTHING" build/budget-wmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (deep-copy workspaces, no work charge) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-wmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (deep-copy workspaces, no work charge) fails as it must, on its targeted assertion"
	# A view that FAILS at runtime (BOOM_PPT_TEST_VIEW_FAIL forces ZBuf's deep fallback on a shared snapshot): the
	# workspace must be charged and kept like a deep one, so rotation copies nothing. MUTANT 7 decides the LRU by
	# expectation (snap.shared()) and drops the deep fallback: --ws-rotate MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_VIEW_FAIL -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_vfail test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	$(PPT_LIMIT) ./test_ppt_budget_vfail testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_VIEW_FAIL -DBOOM_PPT_TEST_LRU_BY_EXPECTATION -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_emut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if $(PPT_LIMIT) ./test_ppt_budget_emut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate > build/budget-emutant.log 2>&1; then \
	    echo "FAIL mutant (LRU by expectation after a failed view) PASSED: the fail-open fix is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-emutant.log && { echo "INCONCLUSIVE mutant: build/budget-emutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "deep-copy NOTHING" build/budget-emutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (LRU by expectation after a failed view) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-emutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (LRU by expectation after a failed view) fails as it must, on its targeted assertion"
	# MUTANT 8: unlimited rebuild credit (BOOM_PPT_TEST_UNLIMITED_CREDIT): the rebuild-credit test MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_UNLIMITED_CREDIT -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_umut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_umut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-umutant.log 2>&1; then \
	    echo "FAIL mutant (unlimited rebuild credit) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-umutant.log && { echo "INCONCLUSIVE mutant: build/budget-umutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "rebuild" build/budget-umutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (unlimited rebuild credit) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-umutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (unlimited rebuild credit) fails as it must, on its targeted assertion"
	grep "^FAIL hostile rebuild" build/budget-umutant.log || { echo "FAIL mutant (unlimited rebuild credit) did not fail the HOSTILE evict -> rebuild amplification test"; touch build/budget-mutants.failed; false; } && echo "ok   mutant (unlimited rebuild credit) fails the hostile evict -> rebuild test too"
	# No reservation leaks when a charged object fails to build (BOOM_PPT_TEST_THROW_HOOKS): --throw. MUTANT 9 without
	# the ReservationGuard (BOOM_PPT_TEST_NO_RESERVE_GUARD) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_THROW_HOOKS -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_throw test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	$(PPT_LIMIT) ./test_ppt_budget_throw testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --throw
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_THROW_HOOKS -DBOOM_PPT_TEST_NO_RESERVE_GUARD -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_rmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if $(PPT_LIMIT) ./test_ppt_budget_rmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --throw > build/budget-rmutant.log 2>&1; then \
	    echo "FAIL mutant (no reservation guard) PASSED: the guard is not load-bearing"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-rmutant.log && { echo "INCONCLUSIVE mutant: build/budget-rmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "leak nothing" build/budget-rmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no reservation guard) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-rmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no reservation guard) fails as it must, on its targeted assertion"
	# MUTANT 11: no journal roll-back when a stream throws (BOOM_PPT_TEST_NO_JOURNAL_RESET): --throw MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_THROW_HOOKS -DBOOM_PPT_TEST_NO_JOURNAL_RESET -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_jmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if $(PPT_LIMIT) ./test_ppt_budget_jmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --throw > build/budget-jmutant.log 2>&1; then \
	    echo "FAIL mutant (no journal roll-back on a throw) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-jmutant.log && { echo "INCONCLUSIVE mutant: build/budget-jmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "SAME thread" build/budget-jmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no journal roll-back on a throw) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-jmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no journal roll-back on a throw) fails as it must, on its targeted assertion"
	# MUTANT 10: skips never counted (BOOM_PPT_TEST_NO_SKIP_COUNT): the skip-count test MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_SKIP_COUNT -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_smut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PPT_TEST_SKIP_EVICTION=1 $(PPT_LIMIT) ./test_ppt_budget_smut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-smutant.log 2>&1; then \
	    echo "FAIL mutant (skips never counted) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-smutant.log && { echo "INCONCLUSIVE mutant: build/budget-smutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "SKIPPED and COUNTED" build/budget-smutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (skips never counted) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-smutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (skips never counted) fails as it must, on its targeted assertion"
	# MUTANT 14: no idle-snapshot eviction, no boundary release (BOOM_PPT_TEST_NO_EVICT, the pre-2026-11-23 behaviour):
	# the sequential multi-model encode at the DEFAULT cap MUST skip (census m1-run #306 / #392).
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_EVICT -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_kmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_kmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-kmutant.log 2>&1; then \
	    echo "FAIL mutant (no idle-snapshot eviction) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-kmutant.log && { echo "INCONCLUSIVE mutant: build/budget-kmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "skips NOTHING" build/budget-kmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no idle-snapshot eviction) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-kmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no idle-snapshot eviction) fails as it must, on its targeted assertion"
	# MUTANT 15: no stream-boundary self-release (BOOM_PPT_TEST_NO_SELF_RELEASE; idle-snapshot eviction kept): the
	# Go-shaped concurrent decodes (E5) MUST fail: a decoder that cannot release its own idle charges strands them
	# (m1-run #587: E5 9/16, E6 (a), E7 (d), hostile rebuild all fail without it; E4 passes on eviction + the LRU).
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_SELF_RELEASE -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_srmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_srmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-srmutant.log 2>&1; then \
	    echo "FAIL mutant (no stream-boundary self-release) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-srmutant.log && { echo "INCONCLUSIVE mutant: build/budget-srmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E5: 16 concurrent decodes" build/budget-srmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no stream-boundary self-release) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-srmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no stream-boundary self-release) fails as it must, on its targeted assertion"
	# MUTANT 16: idle threads keep their charges (BOOM_PPT_TEST_NO_THREAD_RECLAIM): E5 MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_THREAD_RECLAIM -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m16 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m16 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m16.log 2>&1; then \
	    echo "FAIL mutant (idle threads keep their charges) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m16.log && { echo "INCONCLUSIVE mutant: build/budget-m16.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E5: 16 concurrent decodes" build/budget-m16.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (idle threads keep their charges) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m16.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (idle threads keep their charges) fails as it must, on its targeted assertion"
	# MUTANT 17: no decoder admission wait (BOOM_PPT_TEST_NO_ADMIT_WAIT): E5 MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_ADMIT_WAIT -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m17 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m17 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m17.log 2>&1; then \
	    echo "FAIL mutant (no decoder admission wait) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m17.log && { echo "INCONCLUSIVE mutant: build/budget-m17.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E5: 16 concurrent decodes" build/budget-m17.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no decoder admission wait) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m17.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no decoder admission wait) fails as it must, on its targeted assertion"
	# MUTANT 18: admission wait never notified (BOOM_PPT_TEST_NO_ADMIT_NOTIFY): E6 (a) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_ADMIT_NOTIFY -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m18 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m18 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m18.log 2>&1; then \
	    echo "FAIL mutant (admission wait never notified) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m18.log && { echo "INCONCLUSIVE mutant: build/budget-m18.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E6 (a): it is WOKEN" build/budget-m18.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (admission wait never notified) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m18.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (admission wait never notified) fails as it must, on its targeted assertion"
	# MUTANT 19: waits for what can never fit (BOOM_PPT_TEST_WAIT_NEVER_FITS): E7 (c) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_WAIT_NEVER_FITS -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m19 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m19 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m19.log 2>&1; then \
	    echo "FAIL mutant (waits for what can never fit) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m19.log && { echo "INCONCLUSIVE mutant: build/budget-m19.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E7 (c)" build/budget-m19.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (waits for what can never fit) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m19.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (waits for what can never fit) fails as it must, on its targeted assertion"
	# MUTANT 20: unlimited admission waiters (BOOM_PPT_TEST_NO_WAITER_CAP): E7 (d) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_WAITER_CAP -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m20 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m20 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m20.log 2>&1; then \
	    echo "FAIL mutant (unlimited admission waiters) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m20.log && { echo "INCONCLUSIVE mutant: build/budget-m20.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E7 (d): with at most 3 waiters" build/budget-m20.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (unlimited admission waiters) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m20.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (unlimited admission waiters) fails as it must, on its targeted assertion"
	# MUTANT 21: the library default waits (-DBOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS=5000, fail-open): E7 (e) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PRIMED_ADMIT_WAIT_DEFAULT_MS=5000 -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m21 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB -u BOOM_PRIMED_ADMIT_WAIT_MS $(PPT_LIMIT) ./test_ppt_budget_m21 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m21.log 2>&1; then \
	    echo "FAIL mutant (fail-open default wait) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m21.log && { echo "INCONCLUSIVE mutant: build/budget-m21.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E7 (e)" build/budget-m21.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (fail-open default wait) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m21.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (fail-open default wait) fails as it must, on its targeted assertion"
	# MUTANT 22: no encoder rebuild bucket (BOOM_PPT_TEST_NO_REBUILD_BUCKET): E8 MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_REBUILD_BUCKET -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m22 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m22 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m22.log 2>&1; then \
	    echo "FAIL mutant (no encoder rebuild bucket) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m22.log && { echo "INCONCLUSIVE mutant: build/budget-m22.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E8: rebuild time" build/budget-m22.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no encoder rebuild bucket) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m22.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no encoder rebuild bucket) fails as it must, on its targeted assertion"
	# MUTANT 23: the rebuild bucket checks, then charges later (BOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE, TOCTOU): E8b MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_BUCKET_CHECK_THEN_CHARGE -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m23 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m23 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m23.log 2>&1; then \
	    echo "FAIL mutant (bucket check-then-charge) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m23.log && { echo "INCONCLUSIVE mutant: build/budget-m23.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E8c: the rebuild bucket reserves" build/budget-m23.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (bucket check-then-charge) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m23.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (bucket check-then-charge) fails as it must, on its targeted assertion"
	# FRESH PROCESS (m1-run #590): tiny frames across every 0x28 model, 2 rounds, never -3; MUTANT 24 (credit starts
	# empty, BOOM_PPT_TEST_CREDIT_STARTS_ZERO) MUST fail it.
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --fresh || touch build/budget-mutants.failed
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_CREDIT_STARTS_ZERO -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m24 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m24 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --fresh > build/budget-m24.log 2>&1; then \
	    echo "FAIL mutant (rebuild credit starts empty) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m24.log && { echo "INCONCLUSIVE mutant: build/budget-m24.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "fresh: a fresh process" build/budget-m24.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (rebuild credit starts empty) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m24.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (rebuild credit starts empty) fails as it must, on its targeted assertion"
	# MUTANT 25: no structural pre-pass (BOOM_PPT_TEST_NO_PREPASS): E9 (trailing garbage refused before the build) MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_PREPASS -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m25 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m25 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m25.log 2>&1; then \
	    echo "FAIL mutant (no structural pre-pass) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m25.log && { echo "INCONCLUSIVE mutant: build/budget-m25.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E9: ... and refused BEFORE" build/budget-m25.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no structural pre-pass) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m25.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no structural pre-pass) fails as it must, on its targeted assertion"
	# MUTANT 27: soft mode WITHOUT the hard ceiling (BOOM_PPT_TEST_NO_CEILING): E8-default MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_CEILING -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_m27 test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_m27 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/budget-m27.log 2>&1; then \
	    echo "FAIL mutant (no encoder rebuild ceiling) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-m27.log && { echo "INCONCLUSIVE mutant: build/budget-m27.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "E8-default: the shipped" build/budget-m27.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (no encoder rebuild ceiling) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-m27.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (no encoder rebuild ceiling) fails as it must, on its targeted assertion"
	# MUTANT 5: prime ignores the coder mask (BOOM_PPT_TEST_PRIME_IGNORES_CODERS): the --coders run MUST fail.
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_PRIME_IGNORES_CODERS -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget_cmut test_ppt_budget.cpp \
	    $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB $(PPT_LIMIT) ./test_ppt_budget_cmut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --coders > build/budget-cmutant.log 2>&1; then \
	    echo "FAIL mutant (prime ignores the coder mask) PASSED"; touch build/budget-mutants.failed; fi
	grep -q "^INCONCLUSIVE" build/budget-cmutant.log && { echo "INCONCLUSIVE mutant: build/budget-cmutant.log timed out (not scored)"; touch build/budget-mutants.failed; }; out=$$(grep "PPMd-only" build/budget-cmutant.log | grep FAIL); echo "$$out"; echo "$$out" | grep -q FAIL || { echo "FAIL mutant (prime ignores the coder mask) failed, but NOT on the assertion it targets"; grep "^FAIL" build/budget-cmutant.log | head -8; touch build/budget-mutants.failed; false; } && echo "ok   mutant (prime ignores the coder mask) fails as it must, on its targeted assertion"
	@if [ -f build/budget-mutants.failed ]; then echo "FAIL test-ppt-budget: a test run or a mutant failed (see the lines above: FAIL / PASSED / NOT on the assertion / INCONCLUSIVE)"; exit 1; fi; echo "ok   every test-ppt-budget mutant fails as it must"

# The 0x27 once-flag test (8 threads on one key: admission outside the flag, a failed build) under ThreadSanitizer and
# AddressSanitizer, once (lead 2026-11-24).
test-jpd-once-sanitize: test_jpd_budget.cpp ppmd_dict_snapshot_cache.hpp json_ppmd_dict.hpp
	mkdir -p build/json-ppmd-dicts build/jpd-variants
	node -e 'const r=require("../../src/json-ppmd-dict-registry.json");for(const e of r.entries)require("fs").writeFileSync("build/json-ppmd-dicts/id"+e.index+".bin",Buffer.from(e.bytesBase64,"base64"))'
	$(CXX) $(CXXFLAGS) -O1 -g -fsanitize=thread $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -o build/jpd-variants/once_tsan $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB TSAN_OPTIONS=halt_on_error=1 ./run-limit.sh 900 ./build/jpd-variants/once_tsan once build/json-ppmd-dicts ../../pact/conformance/fixtures
	$(CXX) $(CXXFLAGS) -O1 -g -fsanitize=address -fno-omit-frame-pointer $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -o build/jpd-variants/once_asan $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ASAN_OPTIONS=detect_leaks=0 ./run-limit.sh 900 ./build/jpd-variants/once_asan once build/json-ppmd-dicts ../../pact/conformance/fixtures

# PROOF (lead condition 1, 2026-11-24): the real census in ONE fresh process, INTERACTIVE, random order, default cap:
# 0 rebuild-rate refusals (encoder bucket and decoder credit), every frame byte-exact.
bench-ppt-shuffle-census: bench_ppt_shuffle_census.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	../../scripts/ppt-census/list.sh > build/census-list.tsv
	$(CXX) -std=c++17 -O2 -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/bench_ppt_shuffle_census bench_ppt_shuffle_census.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	# DEMAND (the reference): the same census with the encoder bucket effectively off; also the rebuild-ms per input KB
	-env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PRIMED_ENC_REBUILD_ENFORCE=1 BOOM_PRIMED_ENC_REBUILD_RATE=1000000 BOOM_PRIMED_ENC_REBUILD_BURST_MS=1000000000 ./build/bench_ppt_shuffle_census testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json build/census-list.tsv 20261124 > build/shuffle-off.txt; grep -v "^frame" build/shuffle-off.txt
	# THE DEFAULT (measure-only bucket): asserted 0 rebuild-rate refusals, and 0 files larger than the bucket-off reference
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB -u BOOM_PRIMED_ENC_REBUILD_ENFORCE -u BOOM_PRIMED_ENC_REBUILD_RATE -u BOOM_PRIMED_ENC_REBUILD_BURST_MS ./build/bench_ppt_shuffle_census testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json build/census-list.tsv 20261124 > build/shuffle-default.txt || { grep -v "^frame" build/shuffle-default.txt; exit 1; }
	grep -v "^frame" build/shuffle-default.txt
	awk -F'\t' 'FNR==NR && $$1=="frame" { ref[$$2]=$$3; next } $$1=="frame" { n++; if ($$3+0 > ref[$$2]+0) { big++; lost += $$3 - ref[$$2] } } END { printf "shuffle default vs bucket-off: %d files, %d larger, %d bytes lost\n", n, big, lost; exit (big > 0) }' build/shuffle-off.txt build/shuffle-default.txt
	# MUTANT 26: the encoder bucket ENFORCING by default (BOOM_PPT_TEST_BUCKET_ENFORCE_DEFAULT) MUST make files larger
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_BUCKET_ENFORCE_DEFAULT -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/bench_ppt_shuffle_census_m26 bench_ppt_shuffle_census.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	-env -u BOOM_PRIMED_MODEL_BUDGET_MIB -u BOOM_PRIMED_ENC_REBUILD_ENFORCE -u BOOM_PRIMED_ENC_REBUILD_RATE -u BOOM_PRIMED_ENC_REBUILD_BURST_MS ./build/bench_ppt_shuffle_census_m26 testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json build/census-list.tsv 20261124 > build/shuffle-m26.txt
	if awk -F'\t' 'FNR==NR && $$1=="frame" { ref[$$2]=$$3; next } $$1=="frame" { if ($$3+0 > ref[$$2]+0) big++ } END { exit (big > 0) }' build/shuffle-off.txt build/shuffle-m26.txt; then \
	    echo "FAIL mutant (enforcing encoder bucket by default) PASSED: the 0-larger check is not load-bearing"; exit 1; fi
	echo "ok   mutant (enforcing encoder bucket by default) fails as it must: it makes real files larger"

# MEASUREMENT (not a test): N concurrent census-HTML encoders at the DEFAULT cap, with idle-snapshot eviction
# ("after") and without it (BOOM_PPT_TEST_NO_EVICT, "before"), N = 2, 4, 8. One evictconc line per run.
bench-ppt-evict-conc: bench_ppt_evict_conc.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/bench_ppt_evict_conc bench_ppt_evict_conc.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_NO_EVICT -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/bench_ppt_evict_conc_before bench_ppt_evict_conc.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	for n in 2 4 8; do \
	  env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/bench_ppt_evict_conc_before testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json before $$n || exit 1; \
	  env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/bench_ppt_evict_conc testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json after $$n || exit 1; done
	for p in 1 0; do env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/bench_ppt_evict_conc testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json after adv $$p || exit 1; done

# DIAGNOSIS (m1-run #627): E1's two census files uncapped + capped, 10x in one process; every self-check failure named.
# DETERMINISTIC repro of the prefetch use-after-free (746e77ef; fixed by an owning LitStream in variantJobs): under
# ASan the first split-variant prefetch of an HTML input reads freed memory, every time, so 1 round decides. The
# fixed build must be ASan-clean; the MUTANT BOOM_PPT_TEST_LITS_BORROW (the borrowed pointer back) must report
# heap-use-after-free.
test-ppt-drift-asan: test_ppt_drift.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	mkdir -p build
	$(CXX) -std=c++17 -O1 -g -fsanitize=address -fno-omit-frame-pointer -DPPT_DRIFT_L2 -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_drift_asan test_ppt_drift.cpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	$(CXX) -std=c++17 -O1 -g -fsanitize=address -fno-omit-frame-pointer -DPPT_DRIFT_L2 -DBOOM_PPT_TEST_LITS_BORROW -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_drift_asan_mut test_ppt_drift.cpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB DRIFT_ROUNDS=2 ASAN_OPTIONS=detect_leaks=0 ./run-limit.sh 3600 ./build/test_ppt_drift_asan testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json
	! env -u BOOM_PRIMED_MODEL_BUDGET_MIB DRIFT_ROUNDS=1 ASAN_OPTIONS=detect_leaks=0 ./run-limit.sh 3600 ./build/test_ppt_drift_asan_mut testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > build/drift-asan-mut.log 2>&1
	grep -q "heap-use-after-free" build/drift-asan-mut.log && echo "ok: mutant BOOM_PPT_TEST_LITS_BORROW reports heap-use-after-free" || { tail -20 build/drift-asan-mut.log; echo "FAIL: mutant BOOM_PPT_TEST_LITS_BORROW survived ASan"; false; }

# A POISONED candidate-cache entry (BOOM_PPT_TEST_POISON_CACHE flips a byte in every primed-CM entry) must be refused
# by the encoder's self-check on the finished frame: every frame still round-trips and the refusals are counted.
test-ppt-drift-poison: test_ppt_drift.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -DPPT_DRIFT_L2 -DBOOM_PPT_TEST_POISON_CACHE -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_drift_poison test_ppt_drift.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB DRIFT_ROUNDS=2 ./run-limit.sh 3600 ./build/test_ppt_drift_poison testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json

# Drift repro (m1-run #638 / #649): 10 batch encodes of the census files + 20 decode rounds of every committed vector,
# with the L2 registry counters printed per encode (skips by kind, evictions, rebuilds, self-check failures).
test-ppt-drift: test_ppt_drift.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -DPPT_DRIFT_L2 -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_drift test_ppt_drift.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB DRIFT_ROUNDS=40 ./run-limit.sh 3600 ./build/test_ppt_drift testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json

test-ppt-e1-repeat: test_ppt_budget.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_COW_MAX_INPUT=4096 ./run-limit.sh 3600 ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e1-repeat 10
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./run-limit.sh 3600 ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e1-repeat 10
	# the same with every SNAPSHOT digest-checked around every primed stream (abort = a mutated snapshot, named), and with
	# snapshot REUSE OFF (fresh models per frame): if the drift vanishes without reuse, reuse is the cause
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_GROWTH_HOOK -DBOOM_PPT_TEST_DIGEST -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_budget_digest test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	-env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./run-limit.sh 3600 ./build/test_ppt_budget_digest testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e1-repeat 4
	-env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_PPT_TEST_NO_REUSE=1 ./run-limit.sh 3600 ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e1-repeat 10
	# and with NO copy-on-write views at all (every snapshot unshared, every workspace / fresh copy a deep copy): on macOS the
	# views only became real with abd59978 (an unlinked temp file); if the drift vanishes here, the views are the cause
	-env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_SNAPSHOT_RESTORE=memcpy ./run-limit.sh 3600 ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e1-repeat 10

# DETERMINISM (lead 2026-11-24): the E4 server worker 20x in one process; any differing request is diagnosed.
test-ppt-e4-repeat: test_ppt_budget.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o test_ppt_budget test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_COW_MAX_INPUT=4096 ./run-limit.sh 3600 ./test_ppt_budget testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --e4-repeat 20

# An FFI process registering the dictionaries through boom/ppt_dicts_loader.hpp (as the CLIs and server
# modules do) cold-builds PPMd id 1 under the DEFAULT primed-model cap: the loader passes residentBytes.
# BOOM TINY frame decode (markers 0xA1-0xA4, ffi 13700) through the PUBLIC FFI: every vector in
# pact/tiny-vectors/MANIFEST.txt (JS reference, pact/tiny-vectors/make-tiny-vectors.mjs) decodes byte-exact
# or is refused with its exact code, writing nothing. Needs the 0x28 web dictionaries (build/web-ppmd-dicts).
test-tiny-frame: $(LIB_NAME) test_tiny_frame.cpp tiny_frame.hpp ../cpp/include/boom/ppt_dicts_loader.hpp
	mkdir -p build/json-ppmd-dicts
	node -e 'const r=require("../../src/json-ppmd-dict-registry.json");for(const e of r.entries)if(e.bytesBase64)require("fs").writeFileSync("build/json-ppmd-dicts/id"+e.index+".bin",Buffer.from(e.bytesBase64,"base64"))'
	$(CXX) -std=c++17 -O2 -Wall -Wextra -I. -I../cpp/include -L. -o build/test_tiny_frame test_tiny_frame.cpp -lboom_lz
ifeq ($(UNAME_S),Darwin)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB DYLD_LIBRARY_PATH=. ./build/test_tiny_frame ../.. build/web-ppmd-dicts build/json-ppmd-dicts
else
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB LD_LIBRARY_PATH=. ./build/test_tiny_frame ../.. build/web-ppmd-dicts build/json-ppmd-dicts
endif

test-ppt-loader-budget: $(LIB_NAME) test_ppt_loader_budget.cpp ../cpp/include/boom/ppt_dicts_loader.hpp ../cpp/include/boom/ppt_registry_c.h
	mkdir -p build
	$(CXX) -std=c++17 -O2 -Wall -Wextra -I. -I../cpp/include -L. -o build/test_ppt_loader_budget test_ppt_loader_budget.cpp -lboom_lz
ifeq ($(UNAME_S),Darwin)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB DYLD_LIBRARY_PATH=. ./build/test_ppt_loader_budget build/web-ppmd-dicts testdata/ppt_vectors.txt
else
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB LD_LIBRARY_PATH=. ./build/test_ppt_loader_budget build/web-ppmd-dicts testdata/ppt_vectors.txt
endif

# ADVERSARIAL SEARCH (measurement, not a test): PPMd arena growth per coded byte for constructed hostile streams
# on every primed PPMd entry, against the 12 x order bound the 0x28 cap charges. Writes the worst stream as
# build/ppt_hostile_growth_worst.boom (native-tests.sh archives build/*hostile*.boom). TIMING not needed.
bench-ppt-growth-search: bench_ppt_growth_search.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -Wall -Wextra -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/bench_ppt_growth_search bench_ppt_growth_search.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	./build/bench_ppt_growth_search testdata/ppt_vectors.txt

# TIMING (timing lane, TIMING=true): per-frame decode time when tiny frames rotate across 4 CM entries, i.e.
# every frame re-acquires a workspace: copy-on-write views (default) vs deep copies (memcpy: refused -3).
bench-ppt-ws-reacquire: test_ppt_budget.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	mkdir -p build
	$(CXX) -std=c++17 -O2 -DBOOM_PPT_TEST_GROWTH_HOOK -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/test_ppt_budget_t test_ppt_budget.cpp $(PPMD7_SRCS:.c=.o) $(PPMD_DICT_SRCS:.c=.o)
	./build/test_ppt_budget_t testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate
	BOOM_CM_SNAPSHOT_RESTORE=memcpy ./build/test_ppt_budget_t testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json --ws-rotate

# 0x28 snapshot PUBLICATION under ThreadSanitizer: concurrent builds (PPMd, CM v1, CM-HX) of one entry
# while other threads prefault and decode real frames. Objects are rebuilt with -fsanitize=thread in a
# clean build/tsan. Then the MUTANT (BOOM_PPT_TEST_RACY_PREFAULT: prefaultSnapshots reads the owning
# fields directly, as before 2026-11-21) must make TSan report.
TSAN_FLAGS = -O1 -g -fsanitize=thread
test-ppt-snapshot-race: test_ppt_snapshot_race.cpp primed_ppmd_text.hpp primed_ppmd_text_cm.hpp $(PPMD7_SRCS) $(PPMD_DICT_SRCS)
	rm -rf build/tsan && mkdir -p build/tsan
	for f in $(PPMD7_SRCS) $(PPMD_DICT_SRCS); do $(CC) $(TSAN_FLAGS) -I$(PPMD7_DIR) -I. -c $$f -o build/tsan/$$(basename $$f .c).o || exit 1; done
	$(CXX) -std=c++17 $(TSAN_FLAGS) -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/tsan/race test_ppt_snapshot_race.cpp build/tsan/*.o
	$(CXX) -std=c++17 $(TSAN_FLAGS) -DBOOM_PPT_TEST_RACY_PREFAULT -I. -I$(PPMD7_DIR) $(INCLUDES) -o build/tsan/race_mut test_ppt_snapshot_race.cpp build/tsan/*.o
	TSAN_OPTIONS=exitcode=66 ./build/tsan/race $(CMHX_CORPUS) > build/tsan/race.log 2>&1; rc=$$?; cat build/tsan/race.log; \
	    n=$$(grep -c "WARNING: ThreadSanitizer" build/tsan/race.log); echo "TSan reports (fixed): $$n, exit $$rc"; \
	    [ $$rc -eq 0 ] && [ $$n -eq 0 ] || exit 1
	TSAN_OPTIONS=exitcode=66 ./build/tsan/race_mut $(CMHX_CORPUS) > build/tsan/race_mut.log 2>&1; rc=$$?; \
	    n=$$(grep -c "WARNING: ThreadSanitizer" build/tsan/race_mut.log); grep -m1 -A12 "WARNING: ThreadSanitizer" build/tsan/race_mut.log; \
	    echo "TSan reports (MUTANT, plain reads): $$n, exit $$rc"; [ $$n -gt 0 ] || { echo "FAIL the mutant raised no TSan report"; exit 1; }

# 0x27/0x29 primed-model snapshot cache (ppmd_dict_snapshot_cache.hpp, ffi 12700), through the public
# FFI: byte-exact on real files with the real registry dictionaries, 8 threads x one dictionary at once
# (one snapshot built), the cap, and the exact-copy verify. The verify is proved load-bearing by two
# extra builds: every key colliding (BOOM_PPMD_CACHE_TEST_CONST_HASH) must still PASS, and the same
# with the verify removed (BOOM_PPMD_CACHE_TEST_SKIP_VERIFY, the MUTANT) must FAIL.
CACHE_FILES ?= $(wildcard ../../benchmarks/micro-json/oversize/*.json)
test-ppmd-dict-cache: $(LIB_NAME) test_ppmd_dict_cache.cpp ppmd_dict_snapshot_cache.hpp $(PPMD_OBJS)
	rm -rf build/json-ppmd-dicts build/cache-variants && mkdir -p build/json-ppmd-dicts build/cache-variants
	node -e 'const r=require("../../src/json-ppmd-dict-registry.json");for(const e of r.entries)if(e.bytesBase64)require("fs").writeFileSync("build/json-ppmd-dicts/id"+e.index+".bin",Buffer.from(e.bytesBase64,"base64"))'
	$(CXX) -std=c++17 -O2 -Wall -Wextra -I. -L. -o test_ppmd_dict_cache test_ppmd_dict_cache.cpp -lboom_lz
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_ppmd_dict_cache build/json-ppmd-dicts/*.bin -- $(CACHE_FILES)
else
	LD_LIBRARY_PATH=. ./test_ppmd_dict_cache build/json-ppmd-dicts/*.bin -- $(CACHE_FILES)
endif
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_PPMD_CACHE_TEST_CONST_HASH -o build/cache-variants/collide test_ppmd_dict_cache.cpp boom_lz_ffi.cpp $(PPMD_OBJS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	./build/cache-variants/collide build/json-ppmd-dicts/*.bin -- $(firstword $(CACHE_FILES))
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_PPMD_CACHE_TEST_CONST_HASH -DBOOM_PPMD_CACHE_TEST_SKIP_VERIFY -o build/cache-variants/mutant test_ppmd_dict_cache.cpp boom_lz_ffi.cpp $(PPMD_OBJS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if ./build/cache-variants/mutant build/json-ppmd-dicts/*.bin -- $(firstword $(CACHE_FILES)) > build/cache-variants/mutant.log 2>&1; then \
	    echo "MUTANT SURVIVED: a cache without the exact-copy verify passed test_ppmd_dict_cache"; exit 1; \
	else echo "mutant (no exact-copy verify) caught: $$(grep -c '^FAIL' build/cache-variants/mutant.log) failing check(s)"; fi

# 0x27 / 0x29 JOIN the primed-model memory budget (ffi 13900): snapshots charged (cold + every registry dict),
# HOSTILE 0x27 / 0x29 frames whose true arena high-water exceeds the admission estimate are charged >= that
# high-water or refused -3 by name; a 0x27 + 0x29 + ppt_html_all sequence fits the DEFAULT cap. Then two MUTANTS
# must FAIL: the snapshot not charged (BOOM_JPD_TEST_NO_CHARGE) and the estimate trusted
# (BOOM_JPD_TEST_NO_GROWTH_ENFORCE), and the reclaim section must FAIL without the reclaimer
# (BOOM_JPD_TEST_NO_RECLAIM). The hostile frames are left in build/jpd_hostile_{27,29}.boom for Rust.
JPD_BUDGET_SRCS = test_jpd_budget.cpp boom_lz_ffi.cpp $(PPMD_OBJS)
test-jpd-budget: test_jpd_budget.cpp ppmd_dict_snapshot_cache.hpp json_ppmd_dict.hpp $(PPMD_OBJS)
	mkdir -p build/json-ppmd-dicts build/jpd-variants
	node -e 'const r=require("../../src/json-ppmd-dict-registry.json");for(const e of r.entries)require("fs").writeFileSync("build/json-ppmd-dicts/id"+e.index+".bin",Buffer.from(e.bytesBase64,"base64"))'
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -o build/jpd-variants/test $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/test all build/json-ppmd-dicts ../../pact/conformance/fixtures
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/test seq build/json-ppmd-dicts ../../pact/conformance/fixtures testdata/ppt_vectors.txt
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/test reclaim build/json-ppmd-dicts ../../pact/conformance/fixtures testdata/ppt_vectors.txt
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/test credit build/json-ppmd-dicts ../../pact/conformance/fixtures
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/test throw build/json-ppmd-dicts ../../pact/conformance/fixtures
	env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./run-limit.sh 300 ./build/jpd-variants/test once build/json-ppmd-dicts ../../pact/conformance/fixtures
	# MUTANT: the 0x27 admission waits INSIDE the once-flag (BOOM_JPD_TEST_WAIT_IN_ONCE): "once" MUST fail (security review 2026-11-24)
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -DBOOM_JPD_TEST_WAIT_IN_ONCE -o build/jpd-variants/wait_in_once $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./run-limit.sh 300 ./build/jpd-variants/wait_in_once once build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/wait_in_once.log 2>&1; then \
	    echo "FAIL mutant (wait inside the once-flag) PASSED: the admission order is not load-bearing"; exit 1; fi
	grep '^FAIL' build/jpd-variants/wait_in_once.log || true
	grep -q '^FAIL once: the decoders past the waiter cap' build/jpd-variants/wait_in_once.log || { echo "FAIL mutant (wait inside the once-flag) failed, but NOT on the assertion it targets"; exit 1; }; \
	    echo "ok   mutant (wait inside the once-flag) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -DBOOM_PPT_TEST_UNLIMITED_CREDIT -o build/jpd-variants/credit_unlimited $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/credit_unlimited credit build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/credit_unlimited.log 2>&1; then \
	    echo "FAIL mutant (unlimited rebuild credit) PASSED: the check is not load-bearing"; exit 1; fi
	echo "--- mutant (unlimited rebuild credit): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/credit_unlimited.log || true
	grep -q '^FAIL (a)' build/jpd-variants/credit_unlimited.log || { echo "FAIL mutant (unlimited rebuild credit) failed, but NOT on the assertion it targets (^FAIL (a))"; exit 1; }; \
	    echo "ok   mutant (unlimited rebuild credit) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -DBOOM_JPD_TEST_EVICT_THEN_ADMIT -o build/jpd-variants/evict_first $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/evict_first credit build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/evict_first.log 2>&1; then \
	    echo "FAIL mutant (evict then admit) PASSED: the check is not load-bearing"; exit 1; fi
	echo "--- mutant (evict then admit): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/evict_first.log || true
	grep -q '^FAIL (c)' build/jpd-variants/evict_first.log || { echo "FAIL mutant (evict then admit) failed, but NOT on the assertion it targets (^FAIL (c))"; exit 1; }; \
	    echo "ok   mutant (evict then admit) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_THROW_HOOKS -DBOOM_PPT_TEST_NO_RESERVE_GUARD -o build/jpd-variants/noguard $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/noguard throw build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/noguard.log 2>&1; then \
	    echo "FAIL mutant (no reservation guard) PASSED: the check is not load-bearing"; exit 1; fi
	echo "--- mutant (no reservation guard): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/noguard.log || true
	grep -q '^FAIL throw' build/jpd-variants/noguard.log || { echo "FAIL mutant (no reservation guard) failed, but NOT on the assertion it targets (^FAIL throw)"; exit 1; }; \
	    echo "ok   mutant (no reservation guard) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_NO_RECLAIM -o build/jpd-variants/noreclaim $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/noreclaim reclaim build/json-ppmd-dicts ../../pact/conformance/fixtures testdata/ppt_vectors.txt > build/jpd-variants/noreclaim.log 2>&1; then \
	    echo "FAIL mutant (no reclaim) PASSED: the reclaimer is not load-bearing"; exit 1; fi
	echo "--- mutant (no reclaim): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/noreclaim.log || true
	grep -q '^FAIL (a)\|^FAIL (b)\|^FAIL (c)' build/jpd-variants/noreclaim.log || { echo "FAIL mutant (no reclaim) failed, but NOT on the assertion it targets (^FAIL (a)\|^FAIL (b)\|^FAIL (c))"; exit 1; }; \
	    echo "ok   mutant (no reclaim) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_RESERVE_BEFORE_HOLD -o build/jpd-variants/reserve1st $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/reserve1st reclaim build/json-ppmd-dicts ../../pact/conformance/fixtures testdata/ppt_vectors.txt > build/jpd-variants/reserve1st.log 2>&1; then \
	    echo "FAIL mutant (arena reserved before the entry is held) PASSED: test (d) is not load-bearing"; exit 1; fi
	echo "--- mutant (arena reserved before the entry is held): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/reserve1st.log || true
	grep -q '^FAIL (d)' build/jpd-variants/reserve1st.log || { echo "FAIL mutant (arena reserved before the entry is held) failed, but NOT on the assertion it targets (^FAIL (d))"; exit 1; }; \
	    echo "ok   mutant (arena reserved before the entry is held) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_NO_CHARGE -o build/jpd-variants/nocharge $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/nocharge all build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/nocharge.log 2>&1; then \
	    echo "FAIL mutant (snapshot not charged) PASSED: the snapshot charge is not load-bearing"; exit 1; fi
	echo "--- mutant (snapshot not charged): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/nocharge.log || true
	grep -q '^FAIL snapshot dictId' build/jpd-variants/nocharge.log || { echo "FAIL mutant (snapshot not charged) failed, but NOT on the assertion it targets (^FAIL snapshot dictId)"; exit 1; }; \
	    echo "ok   mutant (snapshot not charged) fails as it must, on its targeted assertion"
	$(CXX) $(CXXFLAGS) $(INCLUDES) -DBOOM_JPD_TEST_ESTIMATE_HOOK -DBOOM_JPD_TEST_NO_GROWTH_ENFORCE -o build/jpd-variants/nogrow $(JPD_BUDGET_SRCS) $(LDFLAGS) $(EXTRA_LDFLAGS) -lzstd $(EXTRA_LIBS)
	if env -u BOOM_PRIMED_MODEL_BUDGET_MIB ./build/jpd-variants/nogrow all build/json-ppmd-dicts ../../pact/conformance/fixtures > build/jpd-variants/nogrow.log 2>&1; then \
	    echo "FAIL mutant (growth not enforced) PASSED: the enforcement is not load-bearing"; exit 1; fi
	echo "--- mutant (growth not enforced): every FAIL line from its own log"; grep '^FAIL' build/jpd-variants/nogrow.log || true
	grep -q '^FAIL .*\(high-water\|-3 by name\)' build/jpd-variants/nogrow.log || { echo "FAIL mutant (growth not enforced) failed, but NOT on the assertion it targets (^FAIL .*\(high-water\|-3 by name\))"; exit 1; }; \
	    echo "ok   mutant (growth not enforced) fails as it must, on its targeted assertion"

# ADVERSARIAL Binary Object packed-array frames (pact/bo-hostile-vectors, 2026-11-17 security fix):
# truncated / hostile-count 0x80-0x86 arrays must be refused, never read past the end.
#  1. the header decoder under AddressSanitizer + UBSan (all 23 vectors, controls included);
#  2. the public FFI boom_binary_decode (servers + the 11 FFI languages) on every hostile fixture.
BO_HOSTILE_VECTORS ?= ../../pact/bo-hostile-vectors/vectors.json
test-bo-hostile: $(LIB_NAME) test_bo_hostile_ffi.c ../cpp/test/bo_hostile_test.cpp
	$(CXX) -std=c++17 -O1 -g -fsanitize=address,undefined -I../cpp/include -o test_bo_hostile_asan ../cpp/test/bo_hostile_test.cpp
	ASAN_OPTIONS=detect_leaks=0 ./test_bo_hostile_asan $(BO_HOSTILE_VECTORS)
	$(CC) -std=c11 -I. -L. -o test_bo_hostile_ffi test_bo_hostile_ffi.c -lboom_lz -lstdc++
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_bo_hostile_ffi ../../pact/conformance/fixtures/bo_hostile_*.boom ../../pact/conformance/fixtures/bo_budget_*.boom
else
	LD_LIBRARY_PATH=. ./test_bo_hostile_ffi ../../pact/conformance/fixtures/bo_hostile_*.boom ../../pact/conformance/fixtures/bo_budget_*.boom
endif

# BOOM Columnar-E (0xC1/0xC9) decode: the 35 reference vectors (pact/columnar-entropy-vectors, from
# src/columnar-entropy.ts) through the header decoder under ASan + UBSan, then through the PUBLIC FFI
# boom_columnar_entropy_decode (servers + the 11 FFI languages). Bombs must be refused (-3), not decoded.
CE_VECTORS ?= ../../pact/columnar-entropy-vectors/vectors.json
test-columnar-entropy: $(LIB_NAME) ../cpp/test/columnar_entropy_test.cpp ../cpp/include/boom/columnar_entropy.hpp
	$(CXX) -std=c++17 -O1 -g -fsanitize=address,undefined -I../cpp/include -o test_columnar_entropy_asan ../cpp/test/columnar_entropy_test.cpp
	ASAN_OPTIONS=detect_leaks=0 ./test_columnar_entropy_asan $(CE_VECTORS)
	$(CXX) -std=c++17 -O2 -DCE_TEST_FFI -I../cpp/include -L. -o test_columnar_entropy_ffi ../cpp/test/columnar_entropy_test.cpp -lboom_lz
ifeq ($(UNAME_S),Darwin)
	DYLD_LIBRARY_PATH=. ./test_columnar_entropy_ffi $(CE_VECTORS)
else
	LD_LIBRARY_PATH=. ./test_columnar_entropy_ffi $(CE_VECTORS)
endif

clean:
	rm -f $(LIB_NAME) $(STATIC_LIB) boom_lz_ffi.o $(PPMD_OBJS) test_ffi test_bc7 test_ppmd test_quantum_vectors test_ppt_restore_mutation test_ppt_cmhx test_ppt_cmhx_mut test_ppt_budget test_ppt_budget_mut test_ppt_budget_vmut test_ppt_budget_gmut test_ppt_budget_lmut test_ppt_budget_cmut test_ppt_budget_wmut test_ppt_budget_vfail test_ppt_budget_emut test_ppt_budget_umut test_ppt_budget_throw test_ppt_budget_rmut test_ppt_budget_smut test_ppt_budget_jmut test_ppt_budget_kmut test_primed_budget_split test_primed_budget_split_mut test_bo_packed_uint8 test_bo_hostile_asan test_bo_hostile_ffi test_columnar_entropy_asan test_columnar_entropy_ffi boom_exports.map $(ENCODE_CLIS)
