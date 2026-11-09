import useSWR from 'swr'

// Mirrors the Go WAFResponse served by GET /api/waf (pkg/api/handler_waf.go). The dashboard
// reads live valkey state swarm-wide (the backing store is shared), so these numbers are the
// whole fleet, not one node.

export type WafBan = {
  ip: string
  source?: string
  ttl: number // seconds remaining
  expiresAt: number // unix millis
}

export type WafNode = {
  pass: number
  whitelist: number
  wouldBlock: number
  block: number
  scoped: number
  enqueue: number
  failOpen: number
  dropped: number
  blocklistSize: number
  whitelistSize: number
  lastRefresh?: number // unix millis
}

// WafConnHealth is the per-node (and aggregate) valkey link health, from the background-
// published heartbeat + cached circuit-breaker state (never a live ping).
export type WafConnHealth = {
  state: 'connected' | 'degraded' | 'down' | string
  breakerState: string // closed | open | half-open | unknown
  breakerOpenCount: number
  lastEnqueueOkMs?: number
  lastFlushOkMs?: number
  lastErrorMs?: number
  lastError?: string
  dropped: number
  heartbeatMs?: number
  stale: boolean
  endpoint?: string
  // Provenance of the container that published this node's heartbeat.
  nodeName?: string
  container?: string
  version?: string
}

// WafConfig echoes what the middleware is pointed at (never the password).
export type WafConfig = {
  endpoint: string
  streamKey: string
  streamMaxLen: number
  db: number
  authConfigured: boolean
  group: string
  dialTimeoutMs: number
  readTimeoutMs: number
  writeTimeoutMs: number
}

export type WafWorker = {
  group: string
  replicas: number
  pending: number
  lastConsumeMs: number
  heartbeatMs: number
  state: string // up | degraded | down
  processed1h: number
  processed24h: number
}

export type WafResponse = {
  degraded: boolean
  reason?: string
  timestamp: number
  enabled?: boolean // WafQueue middleware configured on this instance (gates the nav tab)
  mode: string // 'shadow' | 'enforce' | 'unknown'
  middleware?: string
  queue: { depth: number; pending: number; stream: string; group: string }
  bans: { active: number; recent: WafBan[] }
  lists: {
    blocklistSize: number
    whitelistSize: number
    blocklistKeys?: string[]
    whitelistKeys?: string[]
    lastRefresh?: number
  }
  nodes: Record<string, WafNode>
  totals: WafNode
  modsec: {
    available: boolean
    healthy: boolean | null
    state?: string // up | down | stale | unknown
    lastCheckMs?: number
    url?: string
    lastError?: string
  }
  config: WafConfig
  connection: Record<string, WafConnHealth>
  connectionAgg: WafConnHealth
  worker: WafWorker
  // The container/node/version that answered this request.
  servedBy?: API.ServedBy
  // usage maps each middleware name -> the routers that apply it (where it is used).
  usage?: Record<string, API.MiddlewareUsage[]>
}

// Poll interval for the live WAF view (live but not realtime).
export const WAF_POLL_INTERVAL = 10000

// Single shared SWR config for the '/waf' key — same key + same options in both hooks so SWR
// dedupes to one request (no conflicting-options churn); focus/hidden revalidation off.
export const WAF_SWR_CONFIG = {
  refreshInterval: WAF_POLL_INTERVAL,
  revalidateOnFocus: false,
  refreshWhenHidden: false,
}

const useWaf = (): { data?: WafResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<WafResponse>('/waf', WAF_SWR_CONFIG)
  return { data, error, isLoading }
}

export default useWaf

// useWafEnabled returns true only when a WafQueue middleware is configured on this traefik
// instance (GET /api/waf -> enabled). Gates the WAF nav tab. One-shot (no polling) and strict:
// unknown/loading -> false, so the tab never flashes on the internal (WAF-free) instance.
export const useWafEnabled = (): boolean => {
  const { data } = useSWR<WafResponse>('/waf', WAF_SWR_CONFIG)
  return data?.enabled === true
}
