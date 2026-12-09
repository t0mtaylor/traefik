# Dict-primed Ppmd7 — the priming delta for BOOM flag 0x27

This directory holds the **only new engine code** for the dict-primed PPMd
large-JSON codec (wire flag `0x27`, `FLAG_JSON_PPMD_DICT`): two entry points that
warm-start a Ppmd7 var.H model on a preset dictionary and then code only the
payload. Everything else — the Ppmd7 model, range coder, allocator — is the
**shared engine** already shipped fleet-wide as the flag-`0x1B` decode path
(`plugins/native/ppmd7/`: `Ppmd7.c`, `Ppmd7Enc.c`, `Ppmd7Dec.c`, `boom_ppmd7.c`,
public-domain 7-Zip LZMA SDK). We deliberately do **not** duplicate those here.

## Why priming is byte-exact and ships no dictionary bytes

The Ppmd7 model update is driven only by the symbol stream and context
navigation — the range-coder calls in `Ppmd7_EncodeSymbol` emit bytes but never
feed back into the model. So:

1. **Both** encoder and decoder warm an identical model by running
   `Ppmd7_EncodeSymbol` over the preset dictionary into a **discard sink** (the
   decoder has the dictionary in plaintext as a versioned asset).
2. A **fresh** range coder then codes only the payload.

The dictionary's coded bytes are never emitted; the frame is the payload stream
alone (~5 B flush overhead). The model state entering the payload is identical on
both sides, so decode is exact. Verified byte-exact on the full real large-JSON
corpus (see `docs/plans/DICT-PRIMED-PPMD-BUILD-2026-11-13.md`).

## Files

| file | role |
|---|---|
| `boom_ppmd7_dict.c` / `.h` | `ppmd7_encode_primed` / `ppmd7_decode_primed` — the delta |
| `ppmd7dict_cli.c` | reference CLI (`enc/dec/encp/decp`) used to verify the codec |

## Build (reference / local verify)

Use the `Makefile` — point `PPMD7_DIR` at the shared engine (it is NOT vendored here):

```sh
make PPMD7_DIR=../ppmd7                # once the shared engine lands on this branch
# or, from another branch's checkout of the ppmd-engine-share engine:
make PPMD7_DIR=../../../.claude/worktrees/main-consolidate/plugins/native/ppmd7
./ppmd7dict_cli encp 16 256 dict.bin input.json payload.bin   # primed encode
./ppmd7dict_cli decp 16 256 dict.bin payload.bin out.json      # primed decode
```

The equivalent raw command (what the Makefile runs):

```sh
cc -O2 -I $PPMD7_DIR \
   $PPMD7_DIR/Ppmd7.c $PPMD7_DIR/Ppmd7Enc.c $PPMD7_DIR/Ppmd7Dec.c $PPMD7_DIR/boom_ppmd7.c \
   boom_ppmd7_dict.c ppmd7dict_cli.c -o ppmd7dict_cli
```

node callers (the routed bench + verification) wrap the CLI via
`scripts/lib/ppmd-dict-cli-coder.mjs`. The versioned preset dictionaries are built +
appended with `scripts/build-json-ppmd-dicts.mjs` and validated by
`scripts/check-json-ppmd-dict.mjs --check` (append-only).

## Production integration (16-language port, follow-up)

Export `ppmd7_encode_primed` / `ppmd7_decode_primed` from `libboom_lz` (its
export map is a `boom_*` glob — no map edit needed) and have each language's FFI
binding call them exactly as it already calls `ppmd7_encode_alloc` /
`ppmd7_decode_alloc` for flag 0x1B. The wire framing, varint `dictId`,
amplification bound and `min()` routing live in the language-agnostic reference
(`src/json-ppmd-dict.ts`). Decode is **all-16-required** (wire format); the
preset dictionary ships with the decoder, versioned via
`src/json-ppmd-dict-registry.json`. Buffered / at-rest only — PPMd has no
streaming form and decode is single-digit MB/s.
