import { Badge, Box, Card, Flex, Grid, H2, Text, Tooltip } from '@traefik-labs/faency'
import { ReactNode, useEffect, useMemo, useRef, useState } from 'react'

import { MiddlewareUsageList } from 'components/MiddlewareUsage'
import ServedByLine from 'components/ServedByLine'
import useAibots, {
  AibotsCategory,
  AibotsConfig,
  AibotsBot,
  AibotsConnHealth,
  AibotsMiddleware,
  AibotsNode,
  AibotsReferral,
  AibotsResponse,
} from 'hooks/use-aibots'
import PageTitle from 'layout/PageTitle'

const fmt = (n?: number): string => (typeof n === 'number' ? n.toLocaleString() : '—')

const ago = (ms?: number): string => {
  if (!ms) return 'never'
  const secs = Math.max(0, Math.round((Date.now() - ms) / 1000))
  if (secs < 60) return `${secs}s ago`
  if (secs < 3600) return `${Math.round(secs / 60)}m ago`
  return `${Math.round(secs / 3600)}h ago`
}

const autoGrid = (min: number): string => `repeat(auto-fill, minmax(min(100%, ${min}px), 1fr))`

// The per-node hot-path counters, in reading order. These are CUMULATIVE HIT COUNTS since the
// traefik task started — NOT list sizes.
type CounterKey = 'matched' | 'monitored' | 'blocked' | 'scoped'

const COUNTERS: Array<{ key: CounterKey; label: string; desc: string; tone?: string }> = [
  { key: 'matched', label: 'matched', desc: 'Requests whose User-Agent matched a known AI bot token.' },
  {
    key: 'monitored',
    label: 'monitored',
    desc: 'Matched while in MONITOR mode — observed and passed to the backend, never blocked.',
  },
  { key: 'blocked', label: 'blocked', desc: 'Matched and blocked. BLOCK mode only — always 0 in monitor.', tone: 'red' },
  { key: 'scoped', label: 'scoped', desc: 'Skipped — static / stream / health path, not inspected.' },
]

const nodeValue = (node: AibotsNode, key: CounterKey): number => {
  switch (key) {
    case 'matched':
      return node.matched
    case 'monitored':
      return node.monitored
    case 'blocked':
      return node.blocked
    case 'scoped':
      return node.scoped
  }
}

// ModeBanner is the prominent mode indicator: MONITOR is amber/observe-only, BLOCK is red.
const ModeBanner = ({ mode }: { mode: string }) => {
  const style =
    mode === 'block'
      ? { bg: '$red3', border: '1px solid $colors$red7', fg: '$red11', label: 'BLOCK', sub: 'matched AI bots are blocked' }
      : mode === 'monitor'
        ? {
            bg: '$orange3',
            border: '1px solid $colors$orange7',
            fg: '$orange11',
            label: 'MONITOR',
            sub: 'observe-only · never blocks',
          }
        : {
            bg: '$grayBlue3',
            border: '1px solid $colors$grayBlue7',
            fg: '$grayBlue11',
            label: 'UNKNOWN',
            sub: 'mode not reported by /api/aibots',
          }
  return (
    <Card data-testid="aibots-mode-badge" css={{ p: '$3', backgroundColor: style.bg, border: style.border, width: '100%' }}>
      <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
        <Text css={{ fontSize: '$6', fontWeight: '$bold', letterSpacing: 1, color: style.fg }}>{style.label}</Text>
        <Text css={{ fontSize: '$3', color: style.fg }}>· {style.sub}</Text>
      </Flex>
    </Card>
  )
}

const dotColor = (state: string): string =>
  state === 'connected' || state === 'up' ? '#30a46c' : state === 'degraded' ? '#f76b15' : '#e5484d'

const StatusDot = ({ state }: { state: string }) => (
  <Box css={{ width: 10, height: 10, borderRadius: '$round', backgroundColor: dotColor(state), flexShrink: 0 }} />
)

const StatTile = ({ label, value, hint, emphasis }: { label: string; value: ReactNode; hint?: string; emphasis?: boolean }) => (
  <Card css={emphasis ? { p: '$3', minWidth: 0, borderLeft: '3px solid #3b82f6' } : { p: '$3', minWidth: 0 }}>
    <Flex direction="column" gap={1} css={{ minWidth: 0 }}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>{label}</Text>
      <Text css={{ fontSize: emphasis ? '$8' : '$6', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-word' }}>
        {value}
      </Text>
      {hint && <Text css={{ color: '$grayBlue9', fontSize: '$1', lineHeight: 1.4 }}>{hint}</Text>}
    </Flex>
  </Card>
)

const CounterLegend = () => (
  <Card css={{ p: '$3' }} data-testid="aibots-counter-legend">
    <Grid css={{ gridTemplateColumns: autoGrid(220), gap: '$2 $4' }}>
      {COUNTERS.map((c) => (
        <Flex key={c.key} css={{ gap: '$2', minWidth: 0 }}>
          <Text css={{ fontFamily: 'monospace', fontWeight: '$semiBold', color: '$hiContrast', whiteSpace: 'nowrap', flexShrink: 0 }}>
            {c.label}
          </Text>
          <Text css={{ color: '$grayBlue9', fontSize: '$1', lineHeight: 1.4 }}>{c.desc}</Text>
        </Flex>
      ))}
    </Grid>
  </Card>
)

const Metric = ({ label, value, desc, tone }: { label: string; value: number; desc: string; tone?: string }) => {
  const toned = tone && value > 0
  return (
    <Tooltip content={desc} multiline>
      <Box as="span" css={{ display: 'flex', flexDirection: 'column', minWidth: 0, cursor: 'help' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1', borderBottom: '1px dotted $colors$grayBlue7', display: 'inline-block', width: 'fit-content' }}>
          {label}
        </Text>
        <Text css={{ fontWeight: '$semiBold', color: toned ? `$${tone}11` : '$hiContrast', whiteSpace: 'nowrap' }}>{fmt(value)}</Text>
      </Box>
    </Tooltip>
  )
}

const NodeTile = ({ name, node, conn }: { name: string; node: AibotsNode; conn?: AibotsConnHealth }) => (
  <Card css={{ p: '$3', minWidth: 0 }} data-testid={`aibots-node-${name}`}>
    <Flex direction="column" gap={3} css={{ minWidth: 0 }}>
      <Flex align="center" justify="between" css={{ gap: '$2' }}>
        <Text css={{ fontWeight: '$semiBold', color: '$hiContrast' }}>{name}</Text>
        {conn && (
          <Tooltip content={`valkey ${conn.state}`}>
            <Box as="span" css={{ display: 'flex', alignItems: 'center', gap: '$1', cursor: 'help' }}>
              <StatusDot state={conn.state} />
              <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>{conn.state}</Text>
            </Box>
          </Tooltip>
        )}
      </Flex>
      <Grid css={{ gridTemplateColumns: autoGrid(72), gap: '$3 $2' }}>
        {COUNTERS.map((c) => (
          <Metric key={c.key} label={c.label} value={nodeValue(node, c.key)} desc={c.desc} tone={c.tone} />
        ))}
      </Grid>
      <Provenance nodeName={conn?.nodeName} container={conn?.container} version={conn?.version} />
      <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>counters refreshed: {ago(node.lastRefresh)}</Text>
    </Flex>
  </Card>
)

const Th = ({ children }: { children: ReactNode }) => (
  <Box as="th" css={{ p: '$2 $3', color: '$grayBlue9', fontSize: '$1', fontWeight: '$semiBold' }}>
    {children}
  </Box>
)

const Td = ({ children, mono }: { children: ReactNode; mono?: boolean }) => (
  <Box as="td" css={{ p: '$2 $3', fontFamily: mono ? 'monospace' : undefined, color: '$hiContrast' }}>
    {children}
  </Box>
)

const CategoryTable = ({ rows }: { rows: AibotsCategory[] }) => {
  if (rows.length === 0) {
    return (
      <Text css={{ color: '$grayBlue9' }} data-testid="aibots-no-categories">
        No matches yet.
      </Text>
    )
  }
  return (
    <Card css={{ p: 0, overflow: 'hidden' }}>
      <Box css={{ overflowX: 'auto' }}>
        <Box as="table" css={{ width: '100%', borderCollapse: 'collapse' }} data-testid="aibots-category-table">
          <Box as="thead">
            <Box as="tr" css={{ textAlign: 'left', borderBottom: '1px solid $colors$tableRowBorder' }}>
              <Th>Category</Th>
              <Th>Matched</Th>
              <Th>Blocked</Th>
              <Th>Priority</Th>
            </Box>
          </Box>
          <Box as="tbody">
            {rows.map((r) => (
              <Box as="tr" key={r.category} css={{ borderBottom: '1px solid $colors$tableRowBorder' }}>
                <Td mono>{r.category}</Td>
                <Td>{fmt(r.matched)}</Td>
                <Td>{fmt(r.blocked)}</Td>
                <Td>
                  {r.highPriority ? (
                    <Tooltip content="This category includes a bot that ignores robots.txt (respect: No).">
                      <Box as="span" css={{ cursor: 'help' }}>
                        <Badge variant="red">high</Badge>
                      </Box>
                    </Tooltip>
                  ) : (
                    <Badge>normal</Badge>
                  )}
                </Td>
              </Box>
            ))}
          </Box>
        </Box>
      </Box>
    </Card>
  )
}

const ReferralsPanel = ({ referrals }: { referrals: AibotsReferral[] }) => (
  <Flex direction="column" gap={2} css={{ minWidth: 0 }} data-testid="aibots-referrals">
    <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>AI referrals</H2>
    <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
      Requests referred from an AI product (Referer / Origin). Advisory signal only — referrals are never blocked.
    </Text>
    {referrals.length === 0 ? (
      <Text css={{ color: '$grayBlue9' }} data-testid="aibots-no-referrals">
        No AI referrals observed.
      </Text>
    ) : (
      <Card css={{ p: '$3' }}>
        <Flex direction="column" gap={2}>
          {referrals.map((r) => (
            <Flex key={r.host} justify="between" css={{ gap: '$2' }}>
              <Text css={{ fontFamily: 'monospace', wordBreak: 'break-all' }}>{r.host}</Text>
              <Badge variant="green">{fmt(r.count)}</Badge>
            </Flex>
          ))}
        </Flex>
      </Card>
    )}
  </Flex>
)

const ConfigRow = ({ k, v }: { k: string; v: ReactNode }) => (
  <Flex justify="between" css={{ gap: '$3', minWidth: 0 }}>
    <Text css={{ color: '$grayBlue9', fontSize: '$2', flexShrink: 0 }}>{k}</Text>
    <Text css={{ color: '$hiContrast', fontSize: '$2', fontFamily: 'monospace', wordBreak: 'break-all', textAlign: 'right' }}>{v}</Text>
  </Flex>
)

const ConfigPanel = ({ config, agg }: { config?: AibotsConfig; agg?: AibotsConnHealth }) => (
  <Card css={{ p: '$3' }} data-testid="aibots-config">
    <Flex direction="column" gap={2}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>Configuration</Text>
      <ConfigRow k="endpoint" v={config?.endpoint || '—'} />
      <ConfigRow k="db" v={typeof config?.db === 'number' ? config.db : '—'} />
      <ConfigRow k="auth" v={config?.authConfigured ? 'configured' : 'none'} />
      <ConfigRow k="stats prefix" v={config?.statsPrefix || '—'} />
      <ConfigRow k="list source" v={config?.listURL || 'embedded'} />
      <ConfigRow k="refresh" v={config ? `${Math.round((config.refreshIntervalMs || 0) / 3600000)}h` : '—'} />
      <ConfigRow k="refresh source" v={agg?.refreshSource || '—'} />
    </Flex>
  </Card>
)

const ConnectionPanel = ({ agg }: { agg?: AibotsConnHealth }) => {
  const state = agg?.state || 'down'
  const label = state === 'connected' ? 'CONNECTED' : state === 'degraded' ? 'DEGRADED' : 'DOWN'
  const badge = state === 'connected' ? 'green' : state === 'degraded' ? 'orange' : 'red'
  return (
    <Card css={{ p: '$3' }} data-testid="aibots-connection">
      <Flex direction="column" gap={3}>
        <Flex align="center" css={{ gap: '$2', flexWrap: 'wrap' }}>
          <StatusDot state={state} />
          <Text css={{ fontSize: '$4', fontWeight: '$bold', letterSpacing: 0.3, color: '$hiContrast' }}>valkey</Text>
          <Badge variant={badge}>{label}</Badge>
          {agg?.heartbeatMs ? <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>heartbeat {ago(agg.heartbeatMs)}</Text> : null}
        </Flex>
        {agg?.lastError && (
          <Text css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-word' }}>
            list refresh error{agg.lastErrorMs ? ` (${ago(agg.lastErrorMs)})` : ''}: {agg.lastError}
          </Text>
        )}
      </Flex>
    </Card>
  )
}

// Provenance renders a node's container identity: nodeName · container · version.
const Provenance = ({ nodeName, container, version }: { nodeName?: string; container?: string; version?: string }) => {
  const parts = [nodeName, container, version].filter(Boolean)
  if (parts.length === 0) return null
  return (
    <Text
      data-testid="node-provenance"
      css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-all', lineHeight: 1.3 }}
    >
      {parts.join(' \u00b7 ')}
    </Text>
  )
}

const mwModeStyle = (mode: string): { variant?: 'red' | 'orange'; label: string } =>
  mode === 'block'
    ? { variant: 'red', label: 'BLOCK' }
    : mode === 'monitor'
      ? { variant: 'orange', label: 'MONITOR' }
      : { variant: undefined, label: (mode || 'unknown').toUpperCase() }

// MiddlewaresPanel groups by middleware name. Full-width cards (one per middleware) use the whole
// page: header + mode badge, a compact row of node-heartbeat chips, and the "Applied to" list laid
// out as a multi-column grid instead of one cramped column.
const MiddlewaresPanel = ({
  middlewares,
  usage,
}: {
  middlewares?: AibotsMiddleware[]
  usage?: Record<string, API.MiddlewareUsage[]>
}) => {
  // Memoize the grouping so a 10s poll (new data identity each tick) doesn't rebuild these every
  // render: byName groups the per-node heartbeats once; names is the sorted union of heartbeat
  // names + usage keys.
  const { names, byName } = useMemo(() => {
    const byName: Record<string, AibotsMiddleware[]> = {}
    for (const m of middlewares || []) {
      if (!byName[m.middleware]) byName[m.middleware] = []
      byName[m.middleware].push(m)
    }
    const names = Array.from(new Set([...Object.keys(byName), ...Object.keys(usage || {})].filter(Boolean))).sort()
    return { names, byName }
  }, [middlewares, usage])
  if (names.length === 0) return null
  return (
    <Flex direction="column" gap={3} data-testid="aibots-middlewares" css={{ width: '100%' }}>
      <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Middlewares</H2>
      <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
        Each aibots middleware on this instance with its live mode, the nodes reporting it, and where it is applied.
        The monitor and block middlewares are tracked separately, so both show their real mode.
      </Text>
      <Flex direction="column" gap={3} css={{ width: '100%' }}>
        {names.map((name) => {
          const rows = byName[name] || []
          const mode = rows.find((r) => r.mode)?.mode || ''
          const st = mwModeStyle(mode)
          return (
            <Card key={name} css={{ p: '$3', width: '100%', minWidth: 0 }} data-testid={`aibots-mw-${name}`}>
              <Flex direction="column" gap={3} css={{ minWidth: 0 }}>
                <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
                  <Text css={{ fontFamily: 'monospace', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-all' }}>
                    {name || '\u2014'}
                  </Text>
                  <Badge variant={st.variant}>{st.label}</Badge>
                  {rows.length > 0 && (
                    <Flex css={{ gap: '$2', flexWrap: 'wrap' }} data-testid="aibots-mw-nodes">
                      {rows.map((r, i) => (
                        <Flex
                          key={`${r.node}-${i}`}
                          align="center"
                          css={{ gap: '$1', px: '$2', py: '$1', borderRadius: '$2', backgroundColor: '$grayBlue3', minWidth: 0 }}
                          data-testid="aibots-mw-node"
                        >
                          <StatusDot state={r.state} />
                          <Text css={{ color: '$hiContrast', fontSize: '$1' }}>{r.nodeName || r.node}</Text>
                          {r.container && (
                            <Text css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace' }}>{r.container}</Text>
                          )}
                          {r.heartbeatMs ? (
                            <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>{ago(r.heartbeatMs)}</Text>
                          ) : null}
                        </Flex>
                      ))}
                    </Flex>
                  )}
                </Flex>
                <MiddlewareUsageList usage={usage?.[name]} columns />
              </Flex>
            </Card>
          )
        })}
      </Flex>
    </Flex>
  )
}

// ByBotTable lists the actual bot NAMES seen (swarm-wide), sorted by blocked desc. This is the
// detail the user asked for — real bot names that were blocked, not just the category rollup.
const ByBotTable = ({ rows }: { rows: AibotsBot[] }) => {
  if (rows.length === 0) {
    return (
      <Text css={{ color: '$grayBlue9' }} data-testid="aibots-no-bots">
        No bot matches yet.
      </Text>
    )
  }
  return (
    <Card css={{ p: 0, overflow: 'hidden' }}>
      <Box css={{ overflowX: 'auto' }}>
        <Box as="table" css={{ width: '100%', borderCollapse: 'collapse' }} data-testid="aibots-bot-table">
          <Box as="thead">
            <Box as="tr" css={{ textAlign: 'left', borderBottom: '1px solid $colors$tableRowBorder' }}>
              <Th>Bot</Th>
              <Th>Category</Th>
              <Th>Matched</Th>
              <Th>Blocked</Th>
              <Th>Priority</Th>
            </Box>
          </Box>
          <Box as="tbody">
            {rows.map((b) => (
              <Box as="tr" key={b.name} css={{ borderBottom: '1px solid $colors$tableRowBorder' }}>
                <Td mono>{b.name}</Td>
                <Td mono>{b.category || '\u2014'}</Td>
                <Td>{fmt(b.matched)}</Td>
                <Td>{fmt(b.blocked)}</Td>
                <Td>
                  {b.highPriority ? (
                    <Tooltip content="This bot ignores robots.txt (respect: No).">
                      <Box as="span" css={{ cursor: 'help' }}>
                        <Badge variant="red">high</Badge>
                      </Box>
                    </Tooltip>
                  ) : (
                    <Badge>normal</Badge>
                  )}
                </Td>
              </Box>
            ))}
          </Box>
        </Box>
      </Box>
    </Card>
  )
}

// RATE_SAMPLES bounds the rolling sparkline window (30 polls x 10s = ~5 min).
const RATE_SAMPLES = 30

// useBlockedRate derives, from successive /api/aibots polls, the live blocks/sec and a rolling
// history of blocked-per-interval. It keeps the previous cumulative sample in a ref and appends on
// each new poll (keyed on timestamp+cumulative, both primitives) inside an effect — no
// setState-in-render, no per-second ticker. Counter resets (task restart -> lower cumulative) are
// treated as 0 for that interval rather than a negative spike.
function useBlockedRate(timestamp?: number, cumulativeBlocked?: number): { ratePerSec: number; history: number[] } {
  const [history, setHistory] = useState<number[]>([])
  const [ratePerSec, setRatePerSec] = useState(0)
  const last = useRef<{ t: number; blocked: number } | null>(null)
  useEffect(() => {
    if (typeof timestamp !== 'number' || typeof cumulativeBlocked !== 'number') return
    const prev = last.current
    last.current = { t: timestamp, blocked: cumulativeBlocked }
    if (!prev) return
    const dt = (timestamp - prev.t) / 1000
    if (dt <= 0) return
    const delta = cumulativeBlocked - prev.blocked
    const perInterval = delta > 0 ? delta : 0
    setRatePerSec(perInterval / dt)
    setHistory((h) => [...h, perInterval].slice(-RATE_SAMPLES))
  }, [timestamp, cumulativeBlocked])
  return { ratePerSec, history }
}

// BlockedSparkline is a lightweight inline-SVG bar sparkline of blocked-per-poll. Single series, so
// no legend; the heading + aria-label carry identity. Danger-red marks, baseline-anchored.
const BlockedSparkline = ({ values }: { values: number[] }) => {
  const H = 48
  const n = values.length
  if (n === 0) {
    return (
      <Text data-testid="aibots-rate-empty" css={{ color: '$grayBlue9', fontSize: '$1' }}>
        Collecting rate data… (updates every poll)
      </Text>
    )
  }
  const max = Math.max(1, ...values)
  const slot = 10
  const gap = 2
  const W = n * slot
  const latest = values[n - 1]
  return (
    <svg
      data-testid="aibots-rate-spark"
      role="img"
      aria-label={`Blocked per 10s poll over the last ${n} polls; latest ${latest}`}
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
      width="100%"
      height={H}
      style={{ display: 'block' }}
    >
      {values.map((v, i) => {
        const bh = Math.max(1, (v / max) * (H - 2))
        return <rect key={i} x={i * slot} y={H - bh} width={slot - gap} height={bh} rx={1.5} fill="#e5484d" />
      })}
    </svg>
  )
}

// BlockedRatePanel shows live blocks/sec (poll deltas), blocked-today (UTC, backend day bucket),
// cumulative blocked, and the rolling sparkline.
const BlockedRatePanel = ({ data }: { data: AibotsResponse }) => {
  const { ratePerSec, history } = useBlockedRate(data.timestamp, data.totals?.blocked)
  return (
    <Flex direction="column" gap={2} data-testid="aibots-rate" css={{ width: '100%' }}>
      <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Blocked rate</H2>
      <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
        Live blocks/sec computed client-side from successive polls (10s), total blocked since UTC midnight, and the
        cumulative total since task restart.
      </Text>
      <Grid css={{ gridTemplateColumns: autoGrid(190), gap: '$3' }}>
        <StatTile emphasis label="Blocks / sec" value={ratePerSec.toFixed(2)} hint="from poll deltas (10s)" />
        <StatTile label="Blocked today" value={fmt(data.blockedToday)} hint="since UTC midnight · resets daily" />
        <StatTile label="Blocked (cumulative)" value={fmt(data.totals?.blocked)} hint="since task restart, swarm-wide" />
      </Grid>
      <Card css={{ p: '$3' }}>
        <Flex direction="column" gap={1} css={{ minWidth: 0 }}>
          <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>
            Blocked per 10s poll (last {history.length})
          </Text>
          <BlockedSparkline values={history} />
        </Flex>
      </Card>
    </Flex>
  )
}

export const AIBotsView = ({ data }: { data: AibotsResponse }) => {
  const nodeNames = useMemo(() => Object.keys(data.nodes || {}).sort(), [data.nodes])

  return (
    <Flex direction="column" gap={5} data-testid="aibots page" css={{ width: '100%', maxWidth: '100%' }}>
      <Flex direction="column" gap={3}>
        <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
          <H2 css={{ fontSize: '$8', color: '$headingDefault' }}>AI Bots</H2>
          {data.middleware && <Text css={{ color: '$grayBlue9', fontSize: '$2', fontFamily: 'monospace' }}>{data.middleware}</Text>}
        </Flex>
        <ModeBanner mode={data.mode} />
        <ServedByLine servedBy={data.servedBy} />
        <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }} data-testid="aibots-advisory">
          This is an <strong>advisory</strong> signal: a User-Agent is trivially spoofable, so the counts show declared
          AI-bot traffic, not a security guarantee. Monitor mode never blocks.
        </Text>
      </Flex>

      {data.degraded && (
        <Card css={{ p: '$3', backgroundColor: '$orange3', border: '1px solid $colors$orange7' }} data-testid="aibots-degraded">
          <Text css={{ color: '$orange11' }}>
            AI bots data is degraded: {data.reason || 'valkey unreachable'}. Showing last-known / partial state.
          </Text>
        </Card>
      )}

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Valkey connection &amp; configuration</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
          Link health from the background heartbeat (no live ping). Stale or absent heartbeat ⇒ down.
        </Text>
        <Grid css={{ gridTemplateColumns: autoGrid(320), gap: '$3' }}>
          <ConnectionPanel agg={data.connectionAgg} />
          <ConfigPanel config={data.config} agg={data.connectionAgg} />
        </Grid>
      </Flex>

      <MiddlewaresPanel middlewares={data.middlewares} usage={data.usage} />

      <BlockedRatePanel data={data} />

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Totals (swarm-wide)</H2>
        <Grid css={{ gridTemplateColumns: autoGrid(180), gap: '$3' }}>
          <StatTile emphasis label="Matched" value={fmt(data.totals?.matched)} hint="AI-bot UA matches across the fleet" />
          <StatTile label="Monitored" value={fmt(data.totals?.monitored)} hint="matched + passed (monitor mode)" />
          <StatTile label="Blocked" value={fmt(data.totals?.blocked)} hint="matched + blocked (block mode)" />
          <StatTile label="List size" value={fmt(data.list?.size)} hint={`active tokens · refreshed ${ago(data.list?.lastRefresh)}`} />
        </Grid>
      </Flex>

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>By category</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
          Derived from the ai.robots.txt list. &quot;high&quot; priority means the category includes a bot that ignores
          robots.txt.
        </Text>
        <CategoryTable rows={data.byCategory || []} />
      </Flex>

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>By bot</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
          The actual AI-bot names seen, sorted by most blocked. &quot;high&quot; priority means the bot ignores
          robots.txt.
        </Text>
        <ByBotTable rows={data.byBot || []} />
      </Flex>

      <Flex direction="column" gap={3}>
        <Flex direction="column" gap={1}>
          <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Requests (cumulative, since task restart)</H2>
          <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
            Per-node hit counters since each traefik task last (re)started — <strong>not list sizes</strong>. Hover a
            counter for its meaning.
          </Text>
        </Flex>
        <CounterLegend />
        {nodeNames.length === 0 ? (
          <Text css={{ color: '$grayBlue9' }} data-testid="aibots-no-nodes">
            No per-node stats yet (middleware has not flushed counters).
          </Text>
        ) : (
          <Grid css={{ gridTemplateColumns: autoGrid(260), gap: '$3' }}>
            {nodeNames.map((name) => (
              <NodeTile key={name} name={name} node={data.nodes[name]} conn={data.connection?.[name]} />
            ))}
          </Grid>
        )}
      </Flex>

      <ReferralsPanel referrals={data.referrals || []} />
    </Flex>
  )
}

export const AIBots = () => {
  const { data, error, isLoading } = useAibots()

  return (
    <Flex direction="column" gap={5}>
      <PageTitle title="AI Bots" />
      {error && !data ? (
        <Card css={{ p: '$3', backgroundColor: '$red3', border: '1px solid $colors$red7' }} data-testid="aibots-error">
          <Text css={{ color: '$red11' }}>Failed to load AI bots data: {String(error.message || error)}</Text>
        </Card>
      ) : !data ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="aibots-loading">
          {isLoading ? 'Loading AI bots state…' : 'No AI bots data.'}
        </Text>
      ) : data.enabled === false ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="aibots-disabled">
          The AI bots monitor is not enabled on this Traefik instance.
        </Text>
      ) : (
        <AIBotsView data={data} />
      )}
    </Flex>
  )
}

export default AIBots
