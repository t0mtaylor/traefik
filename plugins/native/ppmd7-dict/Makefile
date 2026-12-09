# Makefile — reference build for the dict-primed Ppmd7 CLI (BOOM wire flag 0x27).
#
# The priming delta (boom_ppmd7_dict.c + ppmd7dict_cli.c) lives here; the Ppmd7
# var.H engine itself is the SHARED fleet engine already shipping as the flag-0x1B
# decode path (public-domain 7-Zip LZMA SDK: Ppmd7.c / Ppmd7Enc.c / Ppmd7Dec.c /
# boom_ppmd7.c + headers). We do NOT duplicate the engine here.
#
# Point PPMD7_DIR at the engine source directory, then `make`:
#
#   make PPMD7_DIR=../ppmd7                                  # once the engine lands on this branch
#   make PPMD7_DIR=../../../.claude/worktrees/main-consolidate/plugins/native/ppmd7   # consolidate worktree
#
# Produces ./ppmd7dict_cli with sub-commands:
#   ppmd7dict_cli enc|dec   <order> <memMB> <in> <out>          # cold (no dict)
#   ppmd7dict_cli encp|decp <order> <memMB> <dict> <in> <out>   # dict-primed
# encp/decp self-frame as [8B LE uncompressed-len][raw payload ppmd stream].
#
# node callers (bench + verify) wrap this via child_process; see
# docs/plans/DICT-PRIMED-PPMD-BUILD-2026-11-13.md.

CC      ?= cc
CFLAGS  ?= -O2
PPMD7_DIR ?= ../ppmd7

ENGINE_SRCS := $(PPMD7_DIR)/Ppmd7.c $(PPMD7_DIR)/Ppmd7Enc.c $(PPMD7_DIR)/Ppmd7Dec.c $(PPMD7_DIR)/boom_ppmd7.c
DICT_SRCS   := boom_ppmd7_dict.c ppmd7dict_cli.c

.PHONY: all clean check-engine
all: check-engine ppmd7dict_cli

check-engine:
	@if [ ! -f "$(PPMD7_DIR)/Ppmd7.c" ]; then \
	  echo "ERROR: Ppmd7 engine not found at PPMD7_DIR=$(PPMD7_DIR)."; \
	  echo "       The shared flag-0x1B engine lives in libboom_lz / the ppmd-engine-share branch."; \
	  echo "       Build with: make PPMD7_DIR=<path-to-plugins/native/ppmd7>"; \
	  exit 1; \
	fi

ppmd7dict_cli: $(ENGINE_SRCS) $(DICT_SRCS) boom_ppmd7_dict.h
	$(CC) $(CFLAGS) -I $(PPMD7_DIR) $(ENGINE_SRCS) $(DICT_SRCS) -o $@

clean:
	rm -f ppmd7dict_cli *.o
