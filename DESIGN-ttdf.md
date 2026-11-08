# TTDF blocker middleware (`ttdfBlock`)

A fork-only HTTP middleware that lets Traefik push an **offending client's resolved real IP** to
the fleet **TTDF** (TT Co Defence Force) intake, which propagates it to the **firewall tier**. It
mirrors the async WAF (`wafqueue`) two-plane design so the request hot path never waits on valkey
or the TTDF API.

## Why

The fleet already feeds fail2ban bans into TTDF (`/usr/local/sbin/f2b-ttdf-report.sh` →
`batch_events`). This middleware gives Traefik the same reach: a request that hits a trap/abuse
router (or that another middleware escalates) results in the client's real IP being reported to
TTDF, which merges it into `blocklist-runtime.json` and, via `blocklist-consumer.sh` (every 5 min
on each node), into the `blocklist` ipset — **fleet-wide firewall enforcement, ≈5–10 min**.

## Two-plane architecture

**Hot path (request goroutine) — in-memory only, never blocks or delays:**

1. **Kill-switch** — static config `killSwitch` OR the cached valkey `ttdf:killswitch` (polled off
   the request path). If set, the request passes with zero work.
2. **Resolve the REAL client IP** (`realip.go`, copied from `wafqueue`) — trusted-proxy-gated. A
   header (`CF-Connecting-IP` → `X-Real-Ip` → `X-Forwarded-For`) is trusted **only** when the
   immediate peer is a `TrustedProxies` member; otherwise the peer address is used. NEVER the bare
   `RemoteAddr`/CDN edge. Ambiguity ⇒ drop the submit, pass.
3. **Whitelist CIDR trie check — always wins.** The trie is seeded from `TrustedProxies` ∪ built-in
   **Wikimedia** ranges ∪ `ResolveIPs`, refreshed with the valkey `WhitelistKeys`. A hit ⇒ never
   submitted, pass.
4. **Trigger gate.** Reaching this middleware IS the offense (it is attached to trap/abuse routers,
   like `waf-test` lists `waf-queue@file`). The optional `Escalator` seam lets another middleware
   (e.g. `wafqueue` on a would-block/block, or a future AI-bots detector) push a specific IP.
5. **Non-blocking channel send** + `next.ServeHTTP`. A full channel is a counted hot-path **drop**,
   the only backpressure the request can feel, and a constant-time send.

**Background plane (submit loop, 4 workers) — bounded, behind a circuit breaker:**

Per candidate: **breaker** → **global rate cap** (swarm-wide `INCR ttdf:rate:<epoch-min>`) →
**cluster-wide single-flight dedupe** (`SET ttdf:submitted:<ip> NX EX DedupeTTL` — only the winning
task of the 3 swarm submits reports the IP; the others count `deduped`) → **TTDF submission**.
Plus a whitelist refresher, a kill-switch poller, a stats flusher, and a health heartbeat.

## Verified TTDF API contract (reused exactly)

Source: `/opt/ttdf/ttdf-common.sh`, `/root/ttdf_deploy/api/public/webhook.php`, and the fleet's
`f2b-ttdf-report.sh`.

```
POST https://ttdf.thetomtaylor.co.uk/api/webhook.php?action=<a>&v=<ver>
headers: X-API-Key: <key>, X-TTDF-Version: <ver>, Content-Type: application/json
raw JSON body; connect-timeout 5s, bounded total ~8s
```

- **MONITOR** (evidence only, non-destructive) — `action=webhook`
  `{ip, jail, action:"ban", server_name, api_key}`
- **ENFORCE** (fast firewall-tier block, ≤5–10 min propagation) — `action=add_long_term_block`
  `{ip_address, block_type:"permanent", duration_days:0, reason}`

Firewall propagation path: `webhook`/`batch_events` → `fail2ban_events` + `ip_reputation` on the
TTDF master → merged into `blocklist-runtime.json` → pulled by `blocklist-consumer.sh` (every 5 min
per node) into the `blocklist` ipset = fleet-wide enforcement.

## Hard safety guardrails (fleet rules — a bug here must be impossible to turn into a mass self-ban)

- **Resolved real IP only.** A CDN/CloudFront/Cloudflare/Wikimedia/shared IP is **never** submitted:
  the local precompiled whitelist trie (`TrustedProxies` ∪ Wikimedia ∪ `WhitelistKeys`) is checked
  before any submit and always wins. Enforces CLAUDE.md *"Never ban a CDN edge IP"* and *"Never
  IP-block Wikimedia"* (2nite `pic.php` proxies `upload.wikimedia.org`; wa is shared).
- **Default MONITOR.** `Monitor` is a pointer defaulting to `true` under every config provider (the
  file provider does not call `SetDefaults`). Monitor submits only the non-destructive ban event;
  `add_long_term_block` runs **only** when `Monitor=false`. A MONITOR middleware can never emit an
  enforce body (asserted in tests).
- **Kill switch** — config `killSwitch` or valkey `ttdf:killswitch` disables all submission.
- **Global rate cap** — `RateLimitPerMin` (default 30) bounds submissions swarm-wide.
- **Fail-open everywhere** — resolver ambiguity, valkey error, breaker open, full queue, or API
  error ⇒ the request passes, the submit is dropped, the outcome is counted. A dedupe-`SETNX` error
  fails **safe** (no submit — single-flight can't be guaranteed), never a storm.

## Swarm / BOOM

Shared `ttdf-valkey` (same instance as the WAF). Keys:

| key | op | purpose |
|---|---|---|
| `ttdf:submitted:<ip>` | `SET NX EX DedupeTTL` | cluster-wide single-flight (one submit per IP/window) |
| `ttdf:rate:<epoch-min>` | `INCR` + `EXPIRE` | global per-minute rate cap |
| `ttdf:stats:<node>:<field>` | `INCRBY` / `SET` | per-node counters + whitelist gauge |
| `ttdf:health:<node>` | `SET` TTL 30s | heartbeat (BOOM blob) — link health without a live probe |
| `ttdf:recent` | `LPUSH`+`LTRIM` cap 200 | recent-submission feed (BOOM blobs) |
| `ttdf:killswitch` | `GET` | out-of-band global kill |

`node` id = `TTDF_NODE` env → hostname. Health + recent blobs are encoded with
`pkg/boomcodec.Marshal` and decoded with `boomcodec.Unmarshal` (JSON fallback built in).

## Triggers

1. **Explicit per-router attach** — list `ttdf-block@file` on a trap/abuse router.
2. **`Escalator` seam** — `Escalate(ip netip.Addr, reason string)`. Wired only where present;
   `wafqueue` can call it on a would-block/block, and the seam is left open for an AI-bots detector.
   Escalate applies the same kill-switch + whitelist guardrails and is non-blocking. Per-IP dedupe +
   the window ensure a repeat offender escalates at most once per window.

## Dashboard

Read-only `GET /api/ttdf` (`pkg/api/handler_ttdf.go`) — fail-soft (a valkey error returns a 200
with `degraded:true`), `enabled = conn.found` (a `ttdfBlock` middleware is configured), never a live
probe of the TTDF API (link health comes from the cached heartbeat + breaker state). The webui
`TTDF` tab (gated by the single item-level `navSections` check in `SideNavBar.tsx`) shows the
monitor/enforce mode badge, submission counters with tooltips, a recent-submissions table, a
dedupe/rate-limit card, the TTDF-API connection-health panel, and per-node tiles.

## Files

- `pkg/config/dynamic/ttdfblock.go` (+ `middlewares.go`, `zz_generated.deepcopy.go`)
- `pkg/middlewares/ttdfblock/` — `ttdfblock.go`, `realip.go`, `trie.go`, `circuitbreaker.go`,
  `client.go`, `store.go`, `worker.go`, `stats.go`, `health.go`, `escalator.go`
- `pkg/server/middleware/middlewares.go` (construct `if config.TTDFBlock != nil`)
- `pkg/api/handler_ttdf.go` (+ route + `ttdfStore`/`ttdfMu` in `handler.go`)
- webui: `hooks/use-ttdf.ts`, `pages/ttdf/TTDF.tsx`, route/nav glue

## Rollout

Monitor on a low-risk router first (see `docs/ttdf-block-dyn-example.yml`), confirm submissions on
the dashboard + that TTDF received the evidence, then flip a **narrow** router to enforce. Never
enable enforce edge-wide, and keep the kill switch reachable.
