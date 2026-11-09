import { Badge, Box, Card, Flex, Grid, H2, Text, Tooltip } from '@traefik-labs/faency'
import { ReactNode, useMemo } from 'react'

import useTtdf, { TtdfConfig, TtdfConnHealth, TtdfNode, TtdfRecent, TtdfResponse } from 'hooks/use-ttdf'
import PageTitle from 'layout/PageTitle'

const fmt = (n?: number): string => (typeof n === 'number' ? n.toLocaleString() : '—')

const ago = (ms?: number): string => {
  if (!ms) return 'never'
  const secs = Math.max(0, Math.round((Date.now() - ms) / 1000))
  if (secs < 60) return `${secs}s ago`
  if (secs < 3600) return `${Math.round(secs / 60)}m ago`
  return `${Math.round(secs / 3600)}h ago`
}

// Responsive auto-fill grid: `min(100%, N)` guarantees a single column never exceeds the
// viewport, so the page has no horizontal scroll at phone width.
const autoGrid = (min: number): string => `repeat(auto-fill, minmax(min(100%, ${min}px), 1fr))`

// The eight submission counters, in reading order, each with a plain-language description. These
// are CUMULATIVE COUNTS since the traefik task started.
type CounterKey = keyof Pick<
  TtdfNode,
  'total' | 'monitor' | 'enforce' | 'deduped' | 'rateLimited' | 'suppressedWhitelist' | 'dropped' | 'apiError'
>

const COUNTERS: Array<{ key: CounterKey; label: string; desc: string; tone?: string }> = [
  { key: 'total', label: 'total', desc: 'Submission candidates that passed the whitelist and were queued to the background submit pipeline.' },
  { key: 'monitor', label: 'monitor', desc: 'Non-destructive ban events submitted to TTDF (evidence only — never a firewall block).' },
  { key: 'enforce', label: 'enforce', desc: 'Firewall-tier add_long_term_block submissions. ENFORCE mode only — always 0 in monitor.', tone: 'red' },
  {
    key: 'deduped',
    label: 'deduped',
    desc: 'Suppressed by the cluster-wide single-flight: another swarm task (or an earlier hit this window) already submitted this IP.',
  },
  { key: 'rateLimited', label: 'rate-limited', desc: 'Suppressed by the global per-minute submission cap.', tone: 'orange' },
  {
    key: 'suppressedWhitelist',
    label: 'whitelisted',
    desc: 'Never submitted — the resolved real IP is a trusted proxy / Wikimedia / configured CIDR. This is a HIT COUNT, not the whitelist size.',
  },
  {
    key: 'dropped',
    label: 'dropped',
    desc: 'Hot-path drop: the submit queue was full, or the real client IP could not be resolved. The request still passed — never blocked or delayed.',
    tone: 'orange',
  },
  {
    key: 'apiError',
    label: 'api-error',
    desc: 'Background submission failed (TTDF API error, breaker open, or valkey error). Fail-open: the request already passed.',
    tone: 'orange',
  },
]

const ModeBanner = ({ mode }: { mode: string }) => {
  const style =
    mode === 'enforce'
      ? { bg: '$red3', border: '1px solid $colors$red7', fg: '$red11', label: 'ENFORCE', sub: 'firewall-tier blocking active — pushes add_long_term_block' }
      : mode === 'monitor'
        ? {
            bg: '$orange3',
            border: '1px solid $colors$orange7',
            fg: '$orange11',
            label: 'MONITOR',
            sub: 'evidence-only · submits ban events, never a firewall block',
          }
        : {
            bg: '$grayBlue3',
            border: '1px solid $colors$grayBlue7',
            fg: '$grayBlue11',
            label: 'UNKNOWN',
            sub: 'mode not reported by /api/ttdf',
          }
  return (
    <Card data-testid="ttdf-mode-badge" css={{ p: '$3', backgroundColor: style.bg, border: style.border, width: '100%' }}>
      <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
        <Text css={{ fontSize: '$6', fontWeight: '$bold', letterSpacing: 1, color: style.fg }}>{style.label}</Text>
        <Text css={{ fontSize: '$3', color: style.fg }}>· {style.sub}</Text>
      </Flex>
    </Card>
  )
}

type LinkStyle = { badge: 'green' | 'orange' | 'red'; fg: string; bg: string; border: string; label: string }
const linkStyle = (state: string): LinkStyle => {
  switch (state) {
    case 'connected':
    case 'up':
      return { badge: 'green', fg: '$hiContrast', bg: 'transparent', border: '1px solid $colors$tableRowBorder', label: 'CONNECTED' }
    case 'degraded':
      return { badge: 'orange', fg: '$orange11', bg: '$orange3', border: '1px solid $colors$orange7', label: 'DEGRADED' }
    default:
      return { badge: 'red', fg: '$red11', bg: '$red3', border: '1px solid $colors$red7', label: 'DOWN' }
  }
}

const dotColor = (state: string): string =>
  state === 'connected' || state === 'up' ? '#30a46c' : state === 'degraded' ? '#f76b15' : '#e5484d'

const StatusDot = ({ state }: { state: string }) => (
  <Box css={{ width: 10, height: 10, borderRadius: '$round', backgroundColor: dotColor(state), flexShrink: 0 }} />
)

// ConnectionPanel is the prominent TTDF-API link-health block: aggregate state banner + the
// breaker/heartbeat signals. All of it is from the cached heartbeat, never a live probe.
const ConnectionPanel = ({ agg, config }: { agg?: TtdfConnHealth; config?: TtdfConfig }) => {
  const state = agg?.state || 'down'
  const s = linkStyle(state)
  const breaker = agg?.breakerState || 'unknown'
  const lastSubmit = agg?.lastSubmitOkMs || 0
  const lastWrite = Math.max(agg?.lastFlushOkMs || 0, agg?.lastSubmitOkMs || 0)
  return (
    <Card css={{ p: '$3', backgroundColor: s.bg, border: s.border }} data-testid="ttdf-connection">
      <Flex direction="column" gap={3}>
        <Flex align="center" css={{ gap: '$2', flexWrap: 'wrap' }}>
          <StatusDot state={state} />
          <Text css={{ fontSize: '$4', fontWeight: '$bold', letterSpacing: 0.3, color: s.fg }}>TTDF link</Text>
          <Badge variant={s.badge}>{s.label}</Badge>
          <Badge variant={breaker === 'open' ? 'red' : breaker === 'half-open' ? 'orange' : 'green'}>
            breaker: {breaker}
          </Badge>
          {typeof agg?.breakerOpenCount === 'number' && agg.breakerOpenCount > 0 && (
            <Text css={{ color: s.fg, fontSize: '$2' }}>opened ×{fmt(agg.breakerOpenCount)}</Text>
          )}
        </Flex>
        <Grid css={{ gridTemplateColumns: autoGrid(150), gap: '$3' }}>
          <StatTile label="Last submit OK" value={lastSubmit ? ago(lastSubmit) : '—'} hint="last successful TTDF submission — proves the API link" />
          <StatTile label="Last valkey write" value={lastWrite ? ago(lastWrite) : '—'} hint="stats / health flush — proves the valkey link" />
          <StatTile label="Heartbeat" value={agg?.heartbeatMs ? ago(agg.heartbeatMs) : '—'} hint="most recent node heartbeat" />
          <StatTile label="Kill switch" value={config?.killSwitch || config?.killSwitchLive ? 'ON' : 'off'} hint={config?.killSwitchLive ? 'valkey ttdf:killswitch set' : 'config killSwitch'} />
        </Grid>
        {agg?.lastError && (
          <Text css={{ color: s.fg, fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-word' }}>
            error{agg.lastErrorMs ? ` (${ago(agg.lastErrorMs)})` : ''}: {agg.lastError}
          </Text>
        )}
      </Flex>
    </Card>
  )
}

const ConfigRow = ({ k, v }: { k: string; v: ReactNode }) => (
  <Flex justify="between" css={{ gap: '$3', minWidth: 0 }}>
    <Text css={{ color: '$grayBlue9', fontSize: '$2', flexShrink: 0 }}>{k}</Text>
    <Text css={{ color: '$hiContrast', fontSize: '$2', fontFamily: 'monospace', wordBreak: 'break-all', textAlign: 'right' }}>
      {v}
    </Text>
  </Flex>
)

const ConfigPanel = ({ config }: { config?: TtdfConfig }) => (
  <Card css={{ p: '$3' }} data-testid="ttdf-config">
    <Flex direction="column" gap={2}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>
        Configuration
      </Text>
      <ConfigRow k="TTDF endpoint" v={config?.apiEndpoint || '—'} />
      <ConfigRow k="api key" v={config?.apiKeyConfigured ? 'configured' : 'none'} />
      <ConfigRow k="jail" v={config?.jail || '—'} />
      <ConfigRow k="block type" v={config?.blockType || '—'} />
      <ConfigRow k="rate cap" v={config ? `${config.rateLimitPerMin}/min` : '—'} />
      <ConfigRow k="dedupe window" v={config ? `${config.dedupeTtlSec}s` : '—'} />
      <ConfigRow k="valkey" v={config?.endpoint || '—'} />
      <ConfigRow k="valkey auth" v={config?.authConfigured ? 'configured' : 'none'} />
      <ConfigRow
        k="timeouts (d/r/w)"
        v={config ? `${config.dialTimeoutMs}/${config.readTimeoutMs}/${config.writeTimeoutMs}ms` : '—'}
      />
    </Flex>
  </Card>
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
  <Card css={{ p: '$3' }} data-testid="ttdf-counter-legend">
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
        <Text
          css={{
            color: '$grayBlue9',
            fontSize: '$1',
            borderBottom: '1px dotted $colors$grayBlue7',
            display: 'inline-block',
            width: 'fit-content',
          }}
        >
          {label}
        </Text>
        <Text css={{ fontWeight: '$semiBold', color: toned ? `$${tone}11` : '$hiContrast', whiteSpace: 'nowrap' }}>
          {fmt(value)}
        </Text>
      </Box>
    </Tooltip>
  )
}

const NodeTile = ({ name, node, conn }: { name: string; node: TtdfNode; conn?: TtdfConnHealth }) => (
  <Card css={{ p: '$3', minWidth: 0 }} data-testid={`ttdf-node-${name}`}>
    <Flex direction="column" gap={3} css={{ minWidth: 0 }}>
      <Flex align="center" justify="between" css={{ gap: '$2' }}>
        <Text css={{ fontWeight: '$semiBold', color: '$hiContrast' }}>{name}</Text>
        {conn && (
          <Tooltip content={`TTDF ${conn.state}${conn.breakerState ? ` · breaker ${conn.breakerState}` : ''}`}>
            <Box as="span" css={{ display: 'flex', alignItems: 'center', gap: '$1', cursor: 'help' }}>
              <StatusDot state={conn.state} />
              <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>{conn.state}</Text>
            </Box>
          </Tooltip>
        )}
      </Flex>
      <Grid css={{ gridTemplateColumns: autoGrid(72), gap: '$3 $2' }}>
        {COUNTERS.map((c) => (
          <Metric key={c.key} label={c.label} value={node[c.key]} desc={c.desc} tone={c.tone} />
        ))}
      </Grid>
      <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>whitelist {fmt(node.whitelistSize)} · refreshed {ago(node.lastRefresh)}</Text>
    </Flex>
  </Card>
)

export const TtdfView = ({ data }: { data: TtdfResponse }) => {
  const nodeNames = useMemo(() => Object.keys(data.nodes || {}).sort(), [data.nodes])
  const enforce = data.mode === 'enforce'

  return (
    <Flex direction="column" gap={5} data-testid="ttdf page" css={{ width: '100%', maxWidth: '100%' }}>
      <Flex direction="column" gap={3}>
        <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
          <H2 css={{ fontSize: '$8', color: '$headingDefault' }}>TTDF blocker</H2>
          {data.middleware && (
            <Text css={{ color: '$grayBlue9', fontSize: '$2', fontFamily: 'monospace' }}>{data.middleware}</Text>
          )}
        </Flex>
        <ModeBanner mode={data.mode} />
        <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
          Pushes an offending client&apos;s resolved real IP to the fleet TTDF intake, which propagates to the firewall
          tier (the <code>blocklist</code> ipset on every node, ≈5–10 min). A trusted-proxy / Wikimedia / whitelisted IP
          is never submitted; the request path never waits on valkey or the TTDF API.
        </Text>
      </Flex>

      {data.degraded && (
        <Card css={{ p: '$3', backgroundColor: '$orange3', border: '1px solid $colors$orange7' }} data-testid="ttdf-degraded">
          <Text css={{ color: '$orange11' }}>
            TTDF data is degraded: {data.reason || 'valkey unreachable'}. Showing last-known / partial state.
          </Text>
        </Card>
      )}

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>TTDF link &amp; configuration</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
          Link health from the background heartbeat + circuit-breaker state (no live probe). Stale or absent heartbeat ⇒
          down; breaker open ⇒ degraded.
        </Text>
        <Grid css={{ gridTemplateColumns: autoGrid(320), gap: '$3' }}>
          <ConnectionPanel agg={data.connectionAgg} config={data.config} />
          <ConfigPanel config={data.config} />
        </Grid>
      </Flex>

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Submissions (cumulative, since task restart)</H2>
        <Grid css={{ gridTemplateColumns: autoGrid(190), gap: '$3' }}>
          <StatTile emphasis label={enforce ? 'Enforce blocks' : 'Monitor events'} value={fmt(enforce ? data.submits?.enforce : data.submits?.monitor)} hint={enforce ? 'add_long_term_block submitted' : 'ban events submitted (evidence only)'} />
          <StatTile label="Candidates (total)" value={fmt(data.submits?.total)} hint="passed whitelist, queued to submit" />
          <StatTile label="Deduped" value={fmt(data.submits?.deduped)} hint="single-flight: already submitted this window" />
          <StatTile label="Whitelisted" value={fmt(data.submits?.suppressedWhitelist)} hint="never submitted (trusted / Wikimedia / configured)" />
        </Grid>
      </Flex>

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Dedupe &amp; rate limiting</H2>
        <Grid css={{ gridTemplateColumns: autoGrid(190), gap: '$3' }}>
          <StatTile label="Active dedupe keys" value={fmt(data.dedupe?.activeWindowKeys)} hint={`IPs submitted in the current ${fmt(data.dedupe?.windowSeconds)}s window (one submission each, swarm-wide)`} />
          <StatTile label="Rate-limited" value={fmt(data.submits?.rateLimited)} hint={`suppressed by the ${fmt(data.config?.rateLimitPerMin)}/min global cap`} />
          <StatTile label="Dropped" value={fmt(data.submits?.dropped)} hint="hot-path queue-full / unresolved IP — request still passed" />
          <StatTile label="API errors" value={fmt(data.submits?.apiError)} hint="TTDF/valkey error or breaker open — fail-open" />
        </Grid>
      </Flex>

      <Flex direction="column" gap={3}>
        <Flex direction="column" gap={1}>
          <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Per-node</H2>
          <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
            Per-node submission counters since each traefik task last (re)started. Hover a counter for its meaning.
          </Text>
        </Flex>
        <CounterLegend />
        {nodeNames.length === 0 ? (
          <Text css={{ color: '$grayBlue9' }} data-testid="ttdf-no-nodes">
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

      <Flex direction="column" gap={2} css={{ minWidth: 0 }}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Recent submissions</H2>
        <RecentSubmissions recent={data.recent || []} />
      </Flex>
    </Flex>
  )
}

const RecentSubmissions = ({ recent }: { recent: TtdfRecent[] }) => {
  if (recent.length === 0) {
    return (
      <Text css={{ color: '$grayBlue9' }} data-testid="ttdf-no-recent">
        No recent submissions.
      </Text>
    )
  }
  return (
    <Card css={{ p: 0, overflow: 'hidden' }}>
      <Box css={{ overflowX: 'auto' }}>
        <Box as="table" css={{ width: '100%', borderCollapse: 'collapse' }} data-testid="ttdf-recent-table">
          <Box as="thead">
            <Box as="tr" css={{ textAlign: 'left', borderBottom: '1px solid $colors$tableRowBorder' }}>
              <Th>IP</Th>
              <Th>Mode</Th>
              <Th>Source</Th>
              <Th>Node</Th>
              <Th>When</Th>
            </Box>
          </Box>
          <Box as="tbody">
            {recent.map((r, i) => (
              <Box as="tr" key={`${r.ip}-${i}`} css={{ borderBottom: '1px solid $colors$tableRowBorder' }}>
                <Td mono>{r.ip}</Td>
                <Td>
                  <Badge variant={r.mode === 'enforce' ? 'red' : 'orange'}>{r.mode || '—'}</Badge>
                </Td>
                <Td>{r.source || '—'}</Td>
                <Td>{r.node || '—'}</Td>
                <Td>{ago(r.ts)}</Td>
              </Box>
            ))}
          </Box>
        </Box>
      </Box>
    </Card>
  )
}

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

export const TTDF = () => {
  const { data, error, isLoading } = useTtdf()

  return (
    <Flex direction="column" gap={5}>
      <PageTitle title="TTDF blocker" />
      {error && !data ? (
        <Card css={{ p: '$3', backgroundColor: '$red3', border: '1px solid $colors$red7' }} data-testid="ttdf-error">
          <Text css={{ color: '$red11' }}>Failed to load TTDF data: {String(error.message || error)}</Text>
        </Card>
      ) : !data ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="ttdf-loading">
          {isLoading ? 'Loading TTDF state…' : 'No TTDF data.'}
        </Text>
      ) : data.enabled === false ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="ttdf-disabled">
          TTDF blocker is not enabled on this Traefik instance.
        </Text>
      ) : (
        <TtdfView data={data} />
      )}
    </Flex>
  )
}

export default TTDF
