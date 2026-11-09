import useSWR from 'swr'

// Mirrors the Go AIBotsResponse served by GET /api/aibots (pkg/api/handler_aibots.go). The
// dashboard reads live valkey state swarm-wide (the backing store is shared), so these numbers
// are the whole fleet, not one node. The AI bots monitor is ADVISORY: a User-Agent is trivially
// spoofable, so the counts are an observation signal, not a security guarantee.

export type AibotsNode = {
  monitored: number
  matched: number
  blocked: number
  scoped: number
  listSize: number
  lastRefresh?: number
}

export type AibotsCategory = {
  category: string
  matched: number
  blocked: number
  highPriority: boolean // category contains a respect:No bot (ignores robots.txt) that matched
}

export type AibotsReferral = {
  host: string
  count: number
}

export type AibotsConnHealth = {
  state: 'connected' | 'degraded' | 'down' | string
  heartbeatMs?: number
  stale: boolean
  endpoint?: string
  refreshSource?: string
  lastError?: string
  lastErrorMs?: number
}

export type AibotsConfig = {
  endpoint: string
  db: number
  authConfigured: boolean
  statsPrefix: string
  listURL?: string
  refreshIntervalMs: number
}

export type AibotsResponse = {
  degraded: boolean
  reason?: string
  enabled?: boolean // AIBots middleware configured on this instance (gates the nav tab)
  timestamp: number
  mode: string // 'monitor' | 'block' | 'unknown'
  middleware?: string
  list: { size: number; lastRefresh?: number }
  totals: AibotsNode
  byCategory: AibotsCategory[]
  referrals: AibotsReferral[]
  nodes: Record<string, AibotsNode>
  connection: Record<string, AibotsConnHealth>
  connectionAgg: AibotsConnHealth
  config: AibotsConfig
}

// Poll interval for the live AI bots view.
export const AIBOTS_POLL_INTERVAL = 5000

const useAibots = (): { data?: AibotsResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<AibotsResponse>('/aibots', {
    refreshInterval: AIBOTS_POLL_INTERVAL,
  })
  return { data, error, isLoading }
}

export default useAibots

// useAibotsEnabled returns true only when an AIBots middleware is configured on this traefik
// instance (GET /api/aibots -> enabled). Gates the AI bots nav tab. One-shot (no polling) and
// strict: unknown/loading -> false, so the tab never flashes on an instance without the
// middleware.
export const useAibotsEnabled = (): boolean => {
  const { data } = useSWR<AibotsResponse>('/aibots', { revalidateOnFocus: false })
  return data?.enabled === true
}
