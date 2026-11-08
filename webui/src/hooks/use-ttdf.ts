import useSWR from 'swr'

// Mirrors the Go TTDFResponse served by GET /api/ttdf (pkg/api/handler_ttdf.go). The dashboard
// reads live valkey state swarm-wide (the backing store is shared), so these numbers are the
// whole fleet, not one node.

export type TtdfSubmits = {
  total: number
  monitor: number
  enforce: number
  deduped: number
  rateLimited: number
  suppressedWhitelist: number
  dropped: number
  apiError: number
}

export type TtdfNode = TtdfSubmits & {
  whitelistSize: number
  lastRefresh?: number // unix millis
}

export type TtdfRecent = {
  ip: string
  mode: string // 'monitor' | 'enforce'
  reason?: string
  source?: string
  node?: string
  ts: number // unix millis
}

// TtdfConnHealth is the per-node (and aggregate) TTDF-API link health, from the background-
// published heartbeat + cached circuit-breaker state (never a live probe).
export type TtdfConnHealth = {
  state: 'connected' | 'degraded' | 'down' | string
  breakerState: string // closed | open | half-open | unknown
  breakerOpenCount: number
  lastSubmitOkMs?: number
  lastFlushOkMs?: number
  lastErrorMs?: number
  lastError?: string
  heartbeatMs?: number
  stale: boolean
  endpoint?: string // valkey
  apiEndpoint?: string // TTDF intake
  mode?: string
}

// TtdfConfig echoes what the middleware is pointed at (never a secret).
export type TtdfConfig = {
  apiEndpoint: string
  endpoint: string // valkey
  db: number
  authConfigured: boolean
  apiKeyConfigured: boolean
  jail: string
  blockType: string
  rateLimitPerMin: number
  dedupeTtlSec: number
  killSwitch: boolean
  killSwitchLive: boolean
  dialTimeoutMs: number
  readTimeoutMs: number
  writeTimeoutMs: number
}

export type TtdfResponse = {
  degraded: boolean
  reason?: string
  enabled?: boolean // TTDFBlock middleware configured on this instance (gates the nav tab)
  timestamp: number
  mode: string // 'monitor' | 'enforce' | 'unknown'
  middleware?: string
  submits: TtdfSubmits
  recent: TtdfRecent[]
  dedupe: { activeWindowKeys: number; windowSeconds: number }
  nodes: Record<string, TtdfNode>
  totals: TtdfNode
  config: TtdfConfig
  connection: Record<string, TtdfConnHealth>
  connectionAgg: TtdfConnHealth
}

// Poll interval for the live TTDF view.
export const TTDF_POLL_INTERVAL = 5000

const useTtdf = (): { data?: TtdfResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<TtdfResponse>('/ttdf', {
    refreshInterval: TTDF_POLL_INTERVAL,
  })
  return { data, error, isLoading }
}

export default useTtdf

// useTtdfEnabled returns true only when a TTDFBlock middleware is configured on this traefik
// instance (GET /api/ttdf -> enabled). Gates the TTDF nav tab. One-shot (no polling) and strict:
// unknown/loading -> false, so the tab never flashes on an instance without the middleware.
export const useTtdfEnabled = (): boolean => {
  const { data } = useSWR<TtdfResponse>('/ttdf', { revalidateOnFocus: false })
  return data?.enabled === true
}
