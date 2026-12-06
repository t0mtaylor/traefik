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
}

export type BoomResponse = {
  degraded: boolean
  reason?: string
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
