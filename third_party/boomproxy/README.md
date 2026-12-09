# `boomproxy` — the one BOOM strategy dispatch the proxies share

`integrations/proxies/shared` is the single checked-in implementation of the
CLAUDE.md "Server-Side Content Encoding Strategy" for the proxy integrations.

It exists because of `docs/plans/PROXY-INTEGRATIONS-ARE-MOCKS-2026-09-01.md`:
the same 178-line dispatch had been pasted into a `cat > cmd/proxy/main.go`
heredoc inside four different Dockerfiles, while the real integration sources
next to those Dockerfiles were built nowhere. Auditing the source told you
nothing about the shipped artifact, and vice versa.

## The rule

> A proxy integration owns its **transport** — SPOE frames, ICAP RESPMOD, an
> Envoy filter chain — and nothing else. Every byte-level decision lives here,
> is `COPY`'d into each image, and has its tests run **in-image**.

## API

```go
cfg := boomproxy.Config{Quality: 6, MinLength: 2048}.WithDefaults()

if !boomproxy.AcceptsBoom(req.Header.Get("Accept-Encoding")) { /* plain */ }

res := cfg.Encode(contentType, body)
if !res.OK() {
    // res.Reason says why; send the original body unchanged.
}
for k, v := range cfg.ResponseHeaders(res, "haproxy-spoe", contentType) {
    h.Set(k, v)
}
// res.Encoded, res.Format ("micro", "0x00", "0x01-dict", "0x81", …), res.Mode ("micro"|"buffered"|"streaming"|"quantum-boom")
```

`Encode` never returns an error: a body it cannot improve comes back as
`Encoded == nil` with a `Reason`, which always means "send the origin bytes".

## Strategy

| Body | Flag | `Mode` |
|---|---|---|
| starts with the BOOM magic | `0x26` Quantum BOOM Binary | `quantum-boom` |
| Content-Type not in `Types` | pass through | — |
| JSON `>= 10 KB` | `0x81` streaming Text LZ | `streaming` |
| JSON `<= MicroThreshold` (8192 B, inclusive) | BOOM Micro — self-framed `0xB1` coded / `0xB9` stored, no BOOM envelope | `micro` |
| JSON `< 10 KB` (incl. anything Micro declined, floor 16 B) | Binary Object — `0x01-dict` (version `0x01`, flag `0x01`, shared dictionary declared) or `0x00` | `buffered` |
| HTML/CSS/JS/XML/text `>= 10 KB` | `0x81` streaming Text LZ | `streaming` |
| text `< MinLength` (2048 B) | pass through | — |
| HTML/CSS/JS/XML/text `< 10 KB` | `0x01` buffered Text LZ (`0x06` store guard) | `buffered` |
| encoding fails or expands | pass through | — |

**Size is tested before content type, and `MinLength` gates text only.** Both
rows above are ordered the way the code is, deliberately. nginx tested content
type first until 2026-10-08 and therefore never streamed a JSON body that
reached its buffered path (−72.4 % left on three pact fixtures over a chunked
upstream, and one 368 KB response shipped completely uncompressed); and
`MinLength` — which exists for ~900 B of rANS frequency tables — used to gate
the JSON rows here too, so a sub-2 KB JSON body BOOM Micro declined went out
plain where the C servers shipped a Binary Object (`edge-cases.json`: 964 B
here, 510 B there, fixed 2026-10-09). Details:
`docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md`.

### BOOM Micro for small JSON

JSON bodies **up to and including `MicroThreshold`** (default 8192, inclusive)
take the BOOM Micro row instead of being skipped by `MinLength`. On the 156-payload
held-out corpus Micro is 58.4% smaller than brotli-11 (bytes; see CLAUDE.md
"BOOM Micro"), and `pact/fixtures/small.json` goes 236 B -> 86 B.

`MinLength` still gates Text LZ: its ~900 B rationale is a fact
about rANS frequency tables and says nothing about Micro, which has no rANS stage
(nor about Binary Object, which costs ~20 B — a JSON body inside the Micro window
uses the 16 B `JSONMinLength` floor so a Micro decline lands on Binary Object)
and shrinks every file in that corpus (the smallest, 19 B, goes to 11 B).

The Micro bound was EXCLUSIVE and equal to `MinLength` until 2026-10-08, so the
two rows abutted and adding Micro could not move a byte of any bucket that
already encoded. It is now **8192 and INCLUSIVE**, matching the C server modules
(`len <= micro_max_length`), and it moves the 2-8 KB JSON bucket off Binary
Object deliberately: **-51.0 %** over the 18 real 2-8 KB API bodies in
`benchmarks/micro-json/oversize` (24,728 B vs 50,467 B, smaller on 18 of 18,
byte-exact round-trip on all 18). Full record:
`docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md`. Set `MicroThreshold:
boomproxy.MicroDisabled` to turn the row off; `0` means "unset" and takes the
default.

A Micro frame is **self-framed**: byte 0 (`0xB1` coded, `0xB9` stored) is the
whole header — no 6-byte BOOM envelope, no registered flag. `Content-Encoding:
boom`, which `ResponseHeaders` always sets, is therefore what authorises a client
to decode it, and a client that does not know BOOM Micro must pass the body
through rather than guess.

The encoding itself is `boom.EncodeForHTTP` from `plugins/go`, which calls the
native C++ `libboom_lz` (`boom_binary_encode`, `boom_text_encode_streaming` —
the same functions every other server module calls) when built with
`-tags boom_native` and CGO, and the pure-Go Binary Object encoder otherwise.
**Text LZ has no pure-Go encoder**: without `libboom_lz` those rows pass through
uncompressed rather than emitting a foreign flag.

## Consumers

| Integration | Transport it owns |
|---|---|
| [`../haproxy`](../haproxy) | HAProxy SPOE agent (SPOP frames, `txn.boom.*` variables) |
| [`../squid`](../squid) | Squid ICAP RESPMOD server (RFC 3507 framing) |

## `cmd/origin`

`boom-test-origin` is the plain file server both images put behind the proxy: a
static document root with correct Content-Types and **no** compression of any
kind, so every BOOM byte in an end-to-end test comes from the proxy under test.

## Tests

Real payloads only (CLAUDE.md "Real-World Test Data (MANDATORY)"): the PACT JSON
fixtures, a real top-100 CSS file, the real BOOM test page. Every encoded body is
decoded again and compared with the origin bytes.

```bash
# Host (pure Go: the Text LZ rows skip, and say so)
cd integrations/proxies/shared && go test ./...

# In-image, with libboom_lz — this is what the Dockerfiles run
docker build -f integrations/proxies/haproxy/Dockerfile -t boom-haproxy .
```

Paths come from `BOOM_FIXTURES`, `BOOM_REAL_CONTENT` and `BOOM_TEST_PAGE` when
set (the Dockerfiles set all three), otherwise from the repo root.
