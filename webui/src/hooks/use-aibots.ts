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

// AibotsBot is one bot NAME's swarm-wide counters (the actual bot names seen, not just category).
export type AibotsBot = {
  name: string
  category: string
  highPriority: boolean // bot ignores robots.txt (respect:no)
  matched: number
  blocked: number
}

export type AibotsConnHealth = {
  state: 'connected' | 'degraded' | 'down' | string
  heartbeatMs?: number
  stale: boolean
  endpoint?: string
  refreshSource?: string
  lastError?: string
  lastErrorMs?: number
  // Provenance of the container that published this node's heartbeat.
  nodeName?: string
  container?: string
  version?: string
}

// AibotsMiddleware is one aibots middleware heartbeat. The monitor and block middlewares run in
// the SAME process but publish to distinct health keys, so each appears here with its OWN mode
// (fixing the old "stuck on monitor" collapse).
export type AibotsMiddleware = {
  middleware: string
  node: string
  nodeName?: string
  container?: string
  version?: string
  mode: string // 'monitor' | 'block'
  state: string
  heartbeatMs?: number
  stale: boolean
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
  // byBot: actual bot names seen, swarm-wide, sorted blocked desc.
  byBot?: AibotsBot[]
  // blockedToday: swarm-wide total blocked since UTC midnight (resets daily).
  blockedToday?: number
  referrals: AibotsReferral[]
  nodes: Record<string, AibotsNode>
  connection: Record<string, AibotsConnHealth>
  connectionAgg: AibotsConnHealth
  config: AibotsConfig
  // Every aibots middleware (monitor AND block) with its own mode + provenance.
  middlewares?: AibotsMiddleware[]
  // The container/node/version that answered this request.
  servedBy?: API.ServedBy
  // usage maps each middleware name -> the routers that apply it (where it is used).
  usage?: Record<string, API.MiddlewareUsage[]>
}

// Poll interval for the live AI bots view. Live but not realtime, so 10s is plenty and roughly
// halves revalidation + re-render churn vs 5s.
export const AIBOTS_POLL_INTERVAL = 10000

// Single shared SWR config for the '/aibots' key. BOTH hooks below pass the SAME key AND the SAME
// options object so SWR dedupes them into one request/cache entry — mixing different options on
// one key is an SWR anti-pattern that triggers extra revalidation. revalidateOnFocus and
// refreshWhenHidden are off so a window refocus or a backgrounded tab never adds fetches/renders.
export const AIBOTS_SWR_CONFIG = {
  refreshInterval: AIBOTS_POLL_INTERVAL,
  revalidateOnFocus: false,
  refreshWhenHidden: false,
}

const useAibots = (): { data?: AibotsResponse; error?: Error; isLoading: boolean } => {
  const { data, error, isLoading } = useSWR<AibotsResponse>('/aibots', AIBOTS_SWR_CONFIG)
  return { data, error, isLoading }
}

export default useAibots

// useAibotsEnabled returns true only when an AIBots middleware is configured on this traefik
// instance (GET /api/aibots -> enabled). Gates the AI bots nav tab. One-shot (no polling) and
// strict: unknown/loading -> false, so the tab never flashes on an instance without the
// middleware.
export const useAibotsEnabled = (): boolean => {
  const { data } = useSWR<AibotsResponse>('/aibots', AIBOTS_SWR_CONFIG)
  return data?.enabled === true
}
