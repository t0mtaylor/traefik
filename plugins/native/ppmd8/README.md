# Vendored PPMd var.I (Ppmd8) — BOOM flag 0x1B decoder

This directory holds the PPMd variant I (Ppmd8) range-coder model from the
**7-Zip LZMA SDK** (Igor Pavlov, *public domain*; based on PPMd var.I (2002) by
Dmitry Shkarin and a carryless range coder (1999) by Dmitry Subbotin, both
public domain). BOOM uses it to **decode** the PPMd-Text wire format (flag
`0x1B`). Encode lives in the JS / other paths; `Ppmd8Enc.c` is deliberately
**not** vendored or built here.

See `NOTICE` for the licensing split. In short: the four `Ppmd*` files are
public domain; `Arch.h` and `Interface.h` are original minimal rewrites written
for BOOM (they replace the SDK's `CpuArch.h`/`7zTypes.h` integer and
stream/alloc typedefs) so nothing LGPL is copied in.

## Files

| File | Origin | SHA-256 |
|------|--------|---------|
| `Ppmd.h`     | 7-Zip LZMA SDK (public domain) | `13bdc7fe7a18888a56f8793fa468cac7abc54cc7657f5932088774a91af71d9c` |
| `Ppmd8.h`    | 7-Zip LZMA SDK (public domain) | `3b0dbd41453095992b98c1d42c7f20d1524b348bf02d1d50fce173b1ffca4553` |
| `Ppmd8.c`    | 7-Zip LZMA SDK (public domain) | `50b8dfd41e1c2fa724bdb2f37c8faf3dcc8e1a117c1e6db09efa0d815157d7fe` |
| `Ppmd8Dec.c` | 7-Zip LZMA SDK (public domain) | `5f5d7a10a14f62b35e9f8419fc969289671bd566c8ccf19727e5239b18f71335` |
| `Arch.h`         | written for BOOM | — |
| `Interface.h`    | written for BOOM | — |
| `boom_ppmd8.c/.h`| written for BOOM (decode driver) | — |

Obtained from the pyppmd 1.3.1 source distribution (`src/lib/ppmd/`), which
redistributes these SDK files verbatim. The pyppmd *packaging* is LGPL-2.1, but
these four files carry their own upstream "Public domain" headers and are
vendored under that grant.

## What BOOM built on top

* `boom_ppmd8.c` / `boom_ppmd8.h` — a thin C driver: an `IByteIn` over the input
  buffer, an `IAlloc` that is plain `malloc`/`free`, and a decode loop that runs
  to the codec's EndMarker while charging a **decompression-amplification
  budget** (output is grown only up to a caller-supplied cap). Returns `-3` when
  the cap is reached. Exposes `ppmd8_decode_alloc` / `ppmd8_free` (no `boom_`
  prefix, so the Linux `self-contained` export glob keeps them private).

The public FFI entry points `boom_ppmd_text_decode` /
`boom_ppmd_text_decode_frame` live in `../boom_lz_ffi.cpp`; the same two C
sources are also compiled to WebAssembly in `../../wasm/ppmd/`.

## Updating

Fetch a newer SDK's `Ppmd.h`/`Ppmd8.h`/`Ppmd8.c`/`Ppmd8Dec.c`, drop them in,
re-check the hashes above, confirm they still include `"Arch.h"` and
`"Interface.h"` (not `7zTypes.h`/`CpuArch.h`), and run `make test` plus the
reference-vector round-trip. The compressed bitstream is independent of the
`PPMD_32BIT` build switch, so a decoder change never needs new frames.
