# AI Bots monitor (fork-only)

A hot-path Traefik middleware that inspects the request `User-Agent` against the MIT
[ai.robots.txt](https://github.com/ai-robots-txt/ai.robots.txt) list and, by default, **only
counts and logs** AI-bot traffic. It is the direct sibling of the async WAF (`wafqueue`) and the
BOOM foundation (`boomhttp`): same two-plane shape, same read-only fail-soft dashboard endpoint,
same nav-tab gating.

## Why monitor by default

A `User-Agent` is trivially spoofable, so an AI-bot match is an **advisory signal**, not a
security control. The middleware therefore defaults to `monitor` mode (observe-only, never
blocks). `block` mode exists for routes where answering a declared AI crawler with a `403` is
desirable (e.g. the mail router), but it must be opted into explicitly — exactly like the WAF's
`shadow: false`.

`Mode` is a pointer for the same reason `WafQueue.Shadow` is: the file/yaml provider does not run
`SetDefaults` on nested dynamic structs, so a plain string would default to the zero value and a
bug could silently enable blocking. `nil` or anything other than `"block"` ⇒ monitor
(`IsMonitor()`).

## Two planes

**Hot path (request-synchronous, in-memory only, never touches valkey):**

1. kill switch (`AIBOTS_KILL=1`) → pass.
2. scope-skip regexes (static/stream/health/well-known/autodiscovery) → pass + count `scoped`.
3. **one** precompiled-matcher pass over the UA (truncated to 256 bytes, zero-alloc).
4. on a match: `atomic.Add` the counters; **monitor** ⇒ log + `monitored` + `next`; **block** ⇒
   `blocked` + `writeBlock(BlockStatus)`.
5. no match: optional Referer/Origin referral accounting (advisory, never blocks) + pass.

**Background plane:** a stats flusher mirrors the atomic counters into valkey as per-node keys
(`aibots:stats:<node>:<field>`), a health heartbeat (`aibots:health:<node>`, 30s TTL,
**boomcodec-encoded**) publishes link/mode/list state, and a daily refresher overlays a fresher
copy of the list from `ListURL` — falling back to the embedded copy and **never emptying a
populated matcher**. All valkey ops use 50ms timeouts / `MaxRetries=-1`, so a down valkey can
never stall a worker and the hot path is unaffected.

## The two-tier matcher

Built from the list behind an `atomic.Pointer`, swapped wholesale on refresh:

- **Tier 1 — Aho-Corasick substring, longest-match.** Long / distinctive tokens (those containing
  a digit, a `-`/`_`, or the literal `bot`) are matched as case-insensitive substrings in a single
  automaton pass. Longest match wins, so `Applebot-Extended` beats `Applebot` and `Google-Extended`
  is attributed over `Googlebot`.
- **Tier 2 — word-boundary regex.** Short dictionary-like tokens (`Operator`, `Spider`, `Code`) are
  anchored on word boundaries so they never false-positive inside a longer word (`Operator` must not
  match inside `Cooperator`, `Code` not inside `Barcode`).

## The list

`robots.json` is vendored (`//go:embed`) as an always-present fallback and parsed in its native
shape (object keyed by token → `{operator, respect, function, …}`). Each entry gets:

- a derived **category** — `ai-training` / `ai-search` / `ai-assistant` / `search` (from the
  free-form `function` text);
- the **`respect`** flag — `respect: No` bots ignore `robots.txt` and are flagged **high priority**.

Per-attachment `Categories` / `Tokens` / `AllowList` select which tokens this instance acts on
(`AllowList` tokens are dropped from the matcher entirely).

## Dashboard — `GET /api/aibots`

Read-only, fail-soft (200 `{degraded:true}` on a valkey outage, never a 500), aggregated
swarm-wide. `enabled` = an `AIBots` middleware exists in the runtime config (gates the nav tab,
strict). Heartbeats are decoded with `boomcodec.Unmarshal` (BOOM-or-JSON). Payload:
`{enabled, degraded, timestamp, mode, middleware, list{size,lastRefresh}, totals, byCategory[],
referrals[], nodes, connection, connectionAgg, config}`.

The web UI (`/aibots`, Security section) shows the mode banner, the advisory caption, a counter
legend, a by-category table (with the high-priority flag), per-node tiles, and a separate **AI
referrals** panel.

## Safety invariants

- Monitor **never** blocks; the hot path **never** touches valkey; everything **fails open**.
- A failed/parsed-empty list refresh keeps the last-good matcher — never empties it.
- The valkey password is never serialised into any dashboard payload or heartbeat.
