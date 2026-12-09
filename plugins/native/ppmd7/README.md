# Vendored PPMd var.H (Ppmd7) — BOOM flag 0x1B method 0x02 decoder

This directory holds the PPMd variant H (Ppmd7) range-coder model from the
**7-Zip LZMA SDK** (Igor Pavlov, *public domain*; based on PPMd var.H (2001) by
Dmitry Shkarin; 7z range coder). BOOM uses it to **decode AND encode** method `0x02` of the PPMd-Text wire
format (flag `0x1B`). As of ffi 11200 `Ppmd7Enc.c` IS vendored and built (same
2017-04-03 public-domain SDK file as the decoder, redistributed verbatim in
pyppmd 1.3.1). The C encoder's stream is **byte-identical** to the JS reference
(`src/ppmd7.ts`) and to pyppmd for the same (order, memCode) — same 7-Zip range
coder over the same shared model (`Ppmd7.c`). Verified both directions on the
real top-sites corpus (C-encode == committed `../../pact/ppmd-vectors/intactH.boom1b`;
C-encode stream == JS-encode stream on 18 files; C/JS cross-decode byte-exact).

See `NOTICE` for the licensing split. The three `Ppmd7*` files are public
domain; `Ppmd.h`, `Arch.h`, `Interface.h` are reused from `../ppmd8/` (original
minimal rewrites written for BOOM / the public-domain shared header).

Unlike var.I (`../ppmd8/`), the 7-Zip Ppmd7 stream has **no EndMarker**: the
BOOM frame stores the uncompressed length and the decoder decodes exactly that
many symbols.

## Files

| File | Origin | SHA-256 |
|------|--------|---------|
| `Ppmd7.h`    | 7-Zip LZMA SDK (public domain) | `f64e6900daf73a3a099f855de74f441f5ed5bd5a187cea624e3d1bf7e1ea84b6` |
| `Ppmd7.c`    | 7-Zip LZMA SDK (public domain) | `86c9579d02440730dd78275b903a738fd0f02ddd24076eac6e310ca935731130` |
| `Ppmd7Dec.c` | 7-Zip LZMA SDK (public domain) | `cfde9dc1288dc37f615d91f4aecf5597f53388aca490a51d63625572bf4633ec` |
| `Ppmd7Enc.c` | 7-Zip LZMA SDK (public domain) | `c80ec30ad1ad64a8d020243f00695a19bebfa2297a1e3d06d2824ec7745c533a` |
| `Ppmd.h`         | reused from ../ppmd8/ (public-domain shared header) | — |
| `Arch.h`         | reused from ../ppmd8/ (written for BOOM) | — |
| `Interface.h`    | reused from ../ppmd8/ (written for BOOM) | — |
| `boom_ppmd7.c/.h`| written for BOOM (decode driver) | — |

Obtained from the pyppmd 1.3.1 source distribution (`src/lib/ppmd/`), which
redistributes these SDK files verbatim. The pyppmd *packaging* is LGPL-2.1, but
these three files carry their own upstream "Public domain" headers and are
vendored under that grant.
