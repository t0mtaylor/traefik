# BOOM foundation — design

This fork integrates the **BOOM binary format** (github.com/t0mtaylor/boom-format) as a first-class
foundation, mirroring the existing async-WAF feature's shape (a middleware + a read-only dashboard
API + a gated web-UI tab). It lands on branch `feature/boom-integration` (off `develop-376`, Traefik
base v3.7.17).

Companion benchmark: `/root/docs/boom-vs-json-valkey-benchmark-2026-11-08.md` (the source of the
dashboard "proof" numbers).

---

## 1. Pure-Go / CGO_ENABLED=0 decision

The fork always builds `CGO_ENABLED=0` (see `build/build-single-317.sh`). The BOOM library ships a
C++ fast path in `boom/text_lz_native.go`, which carries `//go:build cgo` and is therefore
**auto-excluded** at `CGO_ENABLED=0`. Its pure-Go paths — `boom.Encode` / `boom.Decode`,
`boom.TextEncode` / `boom.TextDecode`, `boom.IsValidBoom`, and the `boom/quantum` package — compile
and run fine without cgo (proved by the JSON-vs-BOOM benchmark harness at `/root/boom-bench`).

Consequences:

- The whole integration calls **only** pure-Go BOOM functions. Nothing references the `*Native`
  (cgo) encoders used by the reference Traefik plugin — those symbols do not exist at
  `CGO_ENABLED=0` and would not link.
- The BOOM module is vendored into `third_party/boom-format-plugins-go/` (its own nested Go module,
  so the fork's `./...` does not descend into its `cmd/` binaries). `go.mod` carries:
  ```
  require github.com/t0mtaylor/boom-format/plugins/go v0.0.0
  replace github.com/t0mtaylor/boom-format/plugins/go => ./third_party/boom-format-plugins-go
  ```
- **klauspost/compress:** the fork already requires a newer version than the BOOM module's
  `v1.17.4`. Under MVS the newer wins; BOOM compiles against it unchanged (no fix needed).

---

## 2. Codec contract — `pkg/boomcodec`

The stable, minimal API other planes code against (do not deviate):

```go
func Marshal(v any) ([]byte, error)           // BOOM-encode; also JSON-encode to MEASURE savings
func Unmarshal(data []byte) (any, error)       // BOOM-decode if valid BOOM, else JSON fallback
func Savings() (jsonBytes, boomBytes, payloads uint64)
func AddHTTPSavings(originalBytes, compressedBytes int)  // fold an external compression result in
```

- `Marshal` encodes with `boom.Encode(v)`, **also** `json.Marshal(v)` to measure the
  counterfactual, and (when both succeed) atomically adds `len(jsonOut)` / `len(boomOut)` /
  `+1 payload` to process-global `sync/atomic` counters. It returns the **BOOM** bytes. The second
  (JSON) encode is only ever paid on **background planes**, so it is acceptable.
- `Unmarshal` uses `boom.IsValidBoom(data)` to pick BOOM-decode vs a `json.Unmarshal` fallback, so
  a consumer transparently accepts either wire format.
- `AddHTTPSavings` lets a plane that compresses raw bytes directly (the boomhttp middleware) record
  its real original-vs-compressed delta into the same counters, so HTTP-plane savings show on the
  dashboard alongside codec savings.
- `Savings` reads the atomics.

Tests: round-trip map + array, the JSON-fallback decode path, and counter increments.

---

## 3. Stats API — `GET /api/boom`

`pkg/api/handler_boom.go`, registered in `pkg/api/handler.go` under the same API router as the rest
of the dashboard (inherits its auth + host; never a new public route). Mirrors `handler_waf.go`:
strictly read-only against valkey (**SCAN + GET only**) and **fail-soft** — always `200`, with
`{"degraded": true, ...}` on any valkey error, so a valkey outage can never take the dashboard down.

Response:

```json
{ "enabled": true, "timestamp": 0, "jsonBytes": 0, "boomBytes": 0, "savedBytes": 0,
  "savedPct": 0.0, "payloads": 0, "nodes": { "<node>": { "jsonBytes":0,"boomBytes":0,"savedBytes":0,"payloads":0 } } }
```

- **Swarm-wide aggregation:** SCAN `boom:savings:<node>` keys (JSON `{jsonBytes,boomBytes,payloads}`
  published by the middleware), then **overlay this process's live `boomcodec.Savings()`** onto its
  own node id (env `BOOM_NODE` → hostname), so the local figure is always fresh and never
  double-counted against its own (possibly stale) valkey key. Totals are summed across nodes.
- **`enabled`** is true when a `boomHttp` middleware is configured in this instance's
  `runtimeConfiguration` **OR** `payloads > 0` — mirrors WAF's `wafConn().found`, so the tab shows
  on the instance actually doing BOOM work and stays hidden otherwise.

The valkey connection is taken from the live `BoomHTTP` middleware config, with
`BOOM_VALKEY_ADDR` / `_SENTINELS` / `_MASTER` / `_PASSWORD` env fallbacks.

---

## 4. HTTP compression middleware — `pkg/middlewares/boomhttp`

A native fork middleware port of `integrations/proxies/traefik/boom.go` (the application/boom spec
is `docs/BOOM-HTTP-COMPRESSION-PIPELINE.md`).

- **Config** is `dynamic.BoomHTTP` (mirrors `dynamic.WafQueue`: fields + `SetDefaults` + hand-written
  `DeepCopy`), registered in `pkg/config/dynamic/middlewares.go` + `zz_generated.deepcopy.go`, and
  wired in `pkg/server/middleware/middlewares.go` (`if config.BoomHTTP != nil`).
  - `Quality` 1-11 (default 6), `MinLength` default 2048, `Types` default list, plus optional
    valkey fields + `SavingsPrefix` (default `boom:savings:`) and `Node` override.
- **Behaviour:** when the client sends `Accept-Encoding: boom`, the response is buffered; if the body
  is an eligible `Content-Type` and ≥ `MinLength` bytes it is re-encoded (JSON → `boom.Encode` of the
  parsed value; other text → `boom.TextEncode`) and the required headers are set
  (`Content-Encoding: boom`, `Vary: Accept-Encoding`, `X-Boom-Source/-Original-Content-Type/-Quality/
  -Original-Size/-Compressed-Size`, corrected `Content-Length`). Anything else — no boom hint, too
  small, wrong type, encode error, or a body that would expand — **passes through byte-for-byte**. It
  never blocks or errors the request.
- **Savings:** each compressed response feeds its original-vs-compressed delta into
  `boomcodec.AddHTTPSavings`. A background goroutine (tied to the middleware's build ctx) publishes
  this node's `boomcodec.Savings()` to valkey `boom:savings:<node>` (JSON, **30s TTL**) every **5s**,
  reusing the wafqueue valkey pattern (go-redis, 50 ms timeouts, no retries, fail-soft). All valkey
  I/O is **off the request hot path**.

Tests (httptest): eligible type+size → body compressed, correct headers, round-trips via
`boom.Decode`; below `MinLength` → passthrough unmodified; non-eligible `Content-Type` → passthrough;
no boom hint → passthrough.

### application/boom HTTP spec (what the middleware implements)

- Negotiation: client advertises `Accept-Encoding: boom` (also accepts `boom;q=…`).
- Response identifies BOOM with `Content-Encoding: boom` and sets `Vary: Accept-Encoding` so caches
  key on it. The body is a BOOM binary (magic `BOOM`), decodable with `boom.Decode` / `boomcodec`.
- `X-Boom-*` metadata headers carry the source, original content-type, quality, and the pre/post
  sizes for observability.

---

## 5. Web UI

Mirrors the WAF tab and its gate:

- `webui/src/hooks/use-boom.ts` — `useBoom` (5s poll) + `useBoomEnabled` (strict one-shot gate).
- `webui/src/pages/boom/Boom.tsx` — live cumulative totals (JSON/BOOM/saved bytes, saved %, payloads,
  per-node) **and** a static "proof" comparison table of the real measured benchmark numbers plus the
  verdict line, clearly labelled live-vs-proof.
- `routes.tsx` adds a **BOOM** item under the existing **Security** section; `App.tsx` adds the
  `/boom` route; `pages/index.ts` exports `Boom`; `SideNavBar.tsx` gates the Security section (shown
  when WAF **or** BOOM is enabled) and each item individually (`useBoomEnabled` for the BOOM item).

---

## Hot-path guarantee

The request hot path does no BOOM work that can block: the middleware only buffers and (for boom
clients) compresses in-process, and **all** valkey I/O — publish and dashboard read — happens on
background goroutines / the API router, fail-soft with tiny timeouts. A down valkey degrades the
dashboard to local-only; it never affects request serving.

## 6. `BOOM_WIRE` — two-phase wire migration for inter-instance payloads

Some background-plane payloads are shared between fork instances through valkey as JSON blobs.
The first is the async WAF's per-node health heartbeat (`waf:health:<node>`, written by
`pkg/middlewares/wafqueue` and read by `GET /api/waf`), plus the worker heartbeat
(`waf:health:worker:<consumer>`). Re-encoding these with BOOM lets WAF's byte savings aggregate
onto the `/api/boom` dashboard alongside the HTTP middleware's.

Flipping a shared wire format across a swarm cannot be atomic — a `docker service update` rolls
tasks one at a time, so for a while old tasks (JSON) and new tasks (BOOM) coexist and read each
other's keys. A naive swap would make a JSON-only reader choke on a peer's BOOM key (or vice
versa). The fix is an **asymmetric flag** and a **read-both decoder**, in `pkg/boomcodec`:

- `WireEnabled()` reads env `BOOM_WIRE` (`1`/`true`/`yes`/`on`, case-insensitive; **default OFF**).
- `MarshalWire(v)` — **writers**: BOOM via `Marshal` (records bytes-saved) **only when the flag is
  on**; otherwise plain `json.Marshal`, byte-for-byte as before BOOM. Structs are normalised to a
  generic map first (boom.Encode takes only maps/slices/scalars) via a json round-trip, so BOOM
  keys match the type's json tags. Any BOOM error falls back to JSON — a write is never lost.
- `UnmarshalWire(data, out)` — **readers**: **always reads-both**, independent of the flag. BOOM
  bytes are BOOM-decoded, anything else JSON-decoded (`Unmarshal`), then mapped into the typed
  `out`. This unconditional read-both is the migration's safety guarantee.

**Rollout:**

1. **Phase 1 — deploy with `BOOM_WIRE` off (or unset).** Every task now *reads both* formats but
   still *writes JSON*. Nothing on the wire changes; a mixed old/new fleet is safe because new
   tasks read exactly what old tasks write.
2. **Phase 2 — flip `BOOM_WIRE` on fleet-wide** (all tasks already read-both). As each task
   restarts it begins writing BOOM; peers still on JSON decode it fine, and this task decodes
   their JSON fine. WAF's bytes-saved then start folding onto `/api/boom`.

Never flip Phase 2 before Phase 1 has fully rolled — a BOOM writer in front of a JSON-only reader
is the one unsafe ordering, and keeping the decoder read-both-from-Phase-1 is what forecloses it.

The INCRBY stat counters (`waf:stats:<node>:<field>`) are **not** JSON and are untouched — they
stay plain integer `INCRBY`/`SET`. This is a background-plane encoding change only; the request
hot path does no BOOM work.
