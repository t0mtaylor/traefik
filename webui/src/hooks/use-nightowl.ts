import useSWR from 'swr'

// Mirrors the Go NightOwlResponse served by GET /api/nightowl (pkg/api/handler_nightowl.go).
// NightOwl runs in SHADOW on the request path (observe-only; it never blocks). The counters are
// read swarm-wide from the shared valkey store (per-node keys <statsPrefix><node>:<field>), so
// these numbers are the whole fleet, not one node.

export type NightOwlNode = {
  pass: number
  whitelist: number
  wouldBlock: number
  wouldQueue: number
  wouldCheck: number
  block: number
  scoped: number
  enqueue: number
  failOpen: number
  dropped: number
  blocklistSize: number
  whitelistSize: number
  lastRefresh?: number
}

export type NightOwlConnHealth = {
  state: 'connected' | 'down' | string
  endpoint?: string
  lastError?: string
}

export type NightOwlResponse = {
  degraded: boolean
  reason?: string
  timestamp: number
  enabled?: boolean // a NightOwl middleware is configured on this instance (gates the nav tab)
  mode: string // 'shadow' | 'enforce' | 'unknown'
  tier?: string
  middleware?: string
  endpoint?: string
  statsAvailable?: boolean
  totals: NightOwlNode
  nodes: Record<string, NightOwlNode>
  connection: NightOwlConnHealth
  servedBy?: API.ServedBy
  usage?: Record<string, API.MiddlewareUsage[]>
}

// Poll interval for the live NightOwl view (live but not realtime).
export const NIGHTOWL_POLL_INTERVAL = 10000

// Single shared SWR config for the '/nightowl' key so both hooks dedupe to one request.
export const NIGHTOWL_SWR_CONFIG = {
  refreshInterval: NIGHTOWL_POLL_INTERVAL,
  revalidateOnFocus: false,
  refreshWhenHidden: false,
}

const useNightowl = (): { data?: NightOwlResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<NightOwlResponse>('/nightowl', NIGHTOWL_SWR_CONFIG)
  return { data, error, isLoading }
}

export default useNightowl

// useNightowlEnabled returns true only when a NightOwl middleware is configured on this traefik
// instance (GET /api/nightowl -> enabled). Gates the NightOwl nav tab. Strict: unknown/loading
// -> false, so the tab never flashes on an instance that has no NightOwl middleware.
export const useNightowlEnabled = (): boolean => {
  const { data } = useSWR<NightOwlResponse>('/nightowl', NIGHTOWL_SWR_CONFIG)
  return data?.enabled === true
}
