import useSWR from 'swr'

// Mirrors the Go BOOMResponse served by GET /api/boom (pkg/api/handler_boom.go). The dashboard
// reads cumulative BOOM-vs-JSON savings aggregated swarm-wide (per-node keys boom:savings:<node>
// in the shared valkey) plus this instance's live process counters.

export type BoomNode = {
  jsonBytes: number
  boomBytes: number
  savedBytes: number
  payloads: number
  // Provenance of the container that published this node's savings.
  nodeName?: string
  container?: string
  version?: string
}

// One content-type bucket (json|html|css|js|other). The per-type entries of an interface (or of the
// headline) sum exactly to its aggregate — BOOM over HTTP compresses HTML/CSS/JS, not only JSON.
export type BoomTypeStat = {
  jsonBytes: number
  boomBytes: number
  savedBytes: number
  savedPct: number
  payloads: number
}

// One interface (request Host: gamegearstation, ppr, betaradio, …) — aggregated swarm-wide across
// both tiers. intercepted = backend-emitted BOOM accepted/decoded here; encoded = bodies this
// middleware BOOM-encoded for a boom-capable client.
export type BoomIface = {
  jsonBytes: number
  boomBytes: number
  savedBytes: number
  savedPct: number
  payloads: number
  intercepted: number
  encoded: number
  byType?: Record<string, BoomTypeStat>
}

// One rolling window (10m/1h/1d/1w/1month): savings over the last N = cumulative now - cumulative
// at (now - N), broken down like the cumulative view. covered=false => no data spans the window
// yet (render "—"); partial=true => a node has less than a full window of history (under-reports).
export type BoomWindow = {
  label: string
  windowSeconds: number
  jsonBytes: number
  boomBytes: number
  savedBytes: number
  savedPct: number
  payloads: number
  byType?: Record<string, BoomTypeStat>
  interfaces?: Record<string, BoomIface>
  nodes?: Record<string, BoomNode>
  covered: boolean
  partial?: boolean
}

// The highest saved-% interface, for the headline "largest saving" callout.
export type BoomTopIface = {
  name: string
  savedBytes: number
  savedPct: number
  jsonBytes: number
  boomBytes: number
  payloads: number
}

export type BoomResponse = {
  degraded: boolean
  reason?: string
  snapshotSourced?: boolean // valkey down => cumulative rebuilt from durable per-node snapshot files
  enabled?: boolean // BoomHTTP middleware configured OR payloads>0 (gates the nav tab)
  timestamp: number
  jsonBytes: number
  boomBytes: number
  savedBytes: number
  savedPct: number
  payloads: number
  nodes: Record<string, BoomNode>
  // Per-interface (request Host) savings, aggregated swarm-wide across both tiers.
  interfaces?: Record<string, BoomIface>
  // HTTP plane broken down per content-type (json|html|css|js|other), summed across interfaces.
  byType?: Record<string, BoomTypeStat>
  // The single highest saved-% interface (strongest result), for the headline callout.
  topInterface?: BoomTopIface
  // Rolling-window savings (10m/1h/1d/1w/1month), distinct from the cumulative-since-restart totals.
  windows?: BoomWindow[]
  // The container/node/version that answered this request.
  servedBy?: API.ServedBy
  // usage maps each middleware name -> the routers that apply it (where it is used).
  usage?: Record<string, API.MiddlewareUsage[]>
}

// Poll interval for the live BOOM view (live but not realtime).
export const BOOM_POLL_INTERVAL = 10000

// Single shared SWR config for the '/boom' key — same key + same options in both hooks so SWR
// dedupes to one request (no conflicting-options churn); focus/hidden revalidation off.
export const BOOM_SWR_CONFIG = {
  refreshInterval: BOOM_POLL_INTERVAL,
  revalidateOnFocus: false,
  refreshWhenHidden: false,
}

const useBoom = (): { data?: BoomResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<BoomResponse>('/boom', BOOM_SWR_CONFIG)
  return { data, error, isLoading }
}

export default useBoom

// useBoomEnabled returns true only when BOOM is active on this traefik instance (GET /api/boom ->
// enabled). Gates the BOOM nav tab. One-shot (no polling) and strict: unknown/loading -> false,
// so the tab never flashes on an instance with no BOOM middleware and no recorded savings.
export const useBoomEnabled = (): boolean => {
  const { data } = useSWR<BoomResponse>('/boom', BOOM_SWR_CONFIG)
  return data?.enabled === true
}
