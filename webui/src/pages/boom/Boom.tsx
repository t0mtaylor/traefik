import { Badge, Box, Card, Flex, Grid, H2, Text } from '@traefik-labs/faency'
import { ReactNode, useMemo } from 'react'

import { MiddlewareUsagePanel } from 'components/MiddlewareUsage'
import ServedByLine from 'components/ServedByLine'
import useBoom, { BoomIface, BoomNode, BoomResponse, BoomTypeStat, BoomWindow } from 'hooks/use-boom'
import PageTitle from 'layout/PageTitle'

const fmt = (n?: number): string => (typeof n === 'number' ? n.toLocaleString() : '—')

// Human-readable byte size.
const bytes = (n?: number): string => {
  if (typeof n !== 'number') return '—'
  if (Math.abs(n) < 1024) return `${n} B`
  const units = ['KB', 'MB', 'GB', 'TB', 'PB']
  let v = n / 1024
  let i = 0
  while (Math.abs(v) >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(1)} ${units[i]}`
}

const pct = (n?: number): string => (typeof n === 'number' ? `${n.toFixed(1)}%` : '—')

const autoGrid = (min: number): string => `repeat(auto-fill, minmax(min(100%, ${min}px), 1fr))`

const StatTile = ({
  label,
  value,
  hint,
  emphasis,
}: {
  label: string
  value: ReactNode
  hint?: string
  emphasis?: boolean
}) => (
  <Card css={emphasis ? { p: '$3', minWidth: 0, borderLeft: '3px solid #3b82f6' } : { p: '$3', minWidth: 0 }}>
    <Flex direction="column" gap={1} css={{ minWidth: 0 }}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>{label}</Text>
      <Text
        css={{ fontSize: emphasis ? '$8' : '$6', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-word' }}
      >
        {value}
      </Text>
      {hint && <Text css={{ color: '$grayBlue9', fontSize: '$1', lineHeight: 1.4 }}>{hint}</Text>}
    </Flex>
  </Card>
)

const Th = ({ children, right }: { children: ReactNode; right?: boolean }) => (
  <Box
    as="th"
    css={{ p: '$2 $3', color: '$grayBlue9', fontSize: '$1', fontWeight: '$semiBold', textAlign: right ? 'right' : 'left' }}
  >
    {children}
  </Box>
)

const Td = ({ children, mono, right }: { children: ReactNode; mono?: boolean; right?: boolean }) => (
  <Box
    as="td"
    css={{
      p: '$2 $3',
      fontFamily: mono ? 'monospace' : undefined,
      color: '$hiContrast',
      textAlign: right ? 'right' : 'left',
      whiteSpace: 'nowrap',
    }}
  >
    {children}
  </Box>
)

// ---- STATIC proof table: REAL measured numbers from the BOOM-vs-JSON valkey benchmark
// (/root/docs/boom-vs-json-valkey-benchmark-2026-11-08.md). Do NOT alter these numbers. The
// percentage is the encoded size as a share of the JSON baseline (lower is smaller). ----
type Proof = { name: string; json: number; boom: number; boomPct: number; q: number; qPct: number }
const PROOF: Proof[] = [
  { name: 'heartbeat', json: 322, boom: 274, boomPct: 85, q: 224, qPct: 70 },
  { name: 'stats', json: 160, boom: 145, boomPct: 91, q: 138, qPct: 86 },
  { name: 'bans ×50', json: 4683, boom: 1439, boomPct: 31, q: 534, qPct: 11 },
  { name: 'bans ×500', json: 47341, boom: 11188, boomPct: 24, q: 2784, qPct: 6 },
]

const ProofTable = () => (
  <Card css={{ p: 0, overflow: 'hidden' }} data-testid="boom-proof-table">
    <Box css={{ overflowX: 'auto' }}>
      <Box as="table" css={{ width: '100%', borderCollapse: 'collapse' }}>
        <Box as="thead">
          <Box as="tr" css={{ textAlign: 'left', borderBottom: '1px solid $colors$tableRowBorder' }}>
            <Th>payload</Th>
            <Th right>JSON</Th>
            <Th right>plain BOOM</Th>
            <Th right>Quantum</Th>
          </Box>
        </Box>
        <Box as="tbody">
          {PROOF.map((p) => (
            <Box as="tr" key={p.name} css={{ borderBottom: '1px solid $colors$tableRowBorder' }}>
              <Td>{p.name}</Td>
              <Td mono right>
                {fmt(p.json)} B
              </Td>
              <Td mono right>
                {fmt(p.boom)} B <Badge variant="green">{p.boomPct}%</Badge>
              </Td>
              <Td mono right>
                {fmt(p.q)} B <Badge>{p.qPct}%</Badge>
              </Td>
            </Box>
          ))}
        </Box>
      </Box>
    </Box>
  </Card>
)

const NodeTile = ({ name, node }: { name: string; node: BoomNode }) => {
  const savedPct = node.jsonBytes > 0 ? (node.savedBytes / node.jsonBytes) * 100 : 0
  return (
    <Card css={{ p: '$3', minWidth: 0 }} data-testid={`boom-node-${name}`}>
      <Flex direction="column" gap={2} css={{ minWidth: 0 }}>
        <Text css={{ fontWeight: '$semiBold', color: '$hiContrast' }}>{name}</Text>
        <Flex css={{ gap: '$1', flexWrap: 'wrap' }}>
          {/* The per-node plane is the wire/control plane (Marshal heartbeats) — it carries no
              Content-Type, so there is no honest per-type split here (don't fake one). */}
          <Badge data-testid={`boom-node-wire-${name}`}>wire (typeless)</Badge>
        </Flex>
        <Flex justify="between" css={{ gap: '$2' }}>
          <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>JSON</Text>
          <Text css={{ fontFamily: 'monospace' }}>{bytes(node.jsonBytes)}</Text>
        </Flex>
        <Flex justify="between" css={{ gap: '$2' }}>
          <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>BOOM</Text>
          <Text css={{ fontFamily: 'monospace' }}>{bytes(node.boomBytes)}</Text>
        </Flex>
        <Flex justify="between" css={{ gap: '$2' }}>
          <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>saved</Text>
          <Text css={{ fontFamily: 'monospace' }}>
            {bytes(node.savedBytes)} <Badge variant="green">{pct(savedPct)}</Badge>
          </Text>
        </Flex>
        <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>{fmt(node.payloads)} payloads</Text>
        {(node.nodeName || node.container || node.version) && (
          <Text
            data-testid="node-provenance"
            css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-all', lineHeight: 1.3 }}
          >
            {[node.nodeName, node.container, node.version].filter(Boolean).join(' \u00b7 ')}
          </Text>
        )}
      </Flex>
    </Card>
  )
}

// Canonical content-type display order + labels (json|html|css|js|xml|rss|txt|other).
const KIND_ORDER = ['json', 'html', 'css', 'js', 'xml', 'rss', 'txt', 'other']
const KIND_LABEL: Record<string, string> = { json: 'JSON', html: 'HTML', css: 'CSS', js: 'JS', xml: 'XML', rss: 'RSS', txt: 'TXT', other: 'Other' }

const orderedTypes = (byType?: Record<string, BoomTypeStat>): [string, BoomTypeStat][] => {
  if (!byType) return []
  return KIND_ORDER.filter((k) => byType[k] && byType[k].payloads > 0).map((k): [string, BoomTypeStat] => [k, byType[k]])
}

// Compact per-content-type badges — each shows bytes saved vs original (% of original) and the
// payload count for that content type. Only types with payloads>0 render (orderedTypes filters),
// so a JSON-only interface shows no empty CSS/JS badges. BOOM over HTTP is not just JSON. Used on
// each interface row AND as the "BOOM HTTP" totals row; per-badge testids are namespaced by the
// group testid so the same type can appear on many rows without a testid collision.
const TypeBadges = ({ byType, testid }: { byType?: Record<string, BoomTypeStat>; testid: string }) => {
  const types = orderedTypes(byType)
  if (types.length === 0) return null
  return (
    <Flex css={{ gap: '$1', flexWrap: 'wrap' }} data-testid={testid}>
      {types.map(([k, ts]) => (
        <Badge key={k} variant="green" data-testid={`${testid}-${k}`}>
          {KIND_LABEL[k] || k} {bytes(ts.savedBytes)} ({pct(ts.savedPct)}) · {fmt(ts.payloads)}p
        </Badge>
      ))}
    </Flex>
  )
}

// A per-content-type stat box (bytes saved + % + payloads) for the live-totals breakdown.
const TypeBox = ({ kind, ts }: { kind: string; ts: BoomTypeStat }) => (
  <Card css={{ p: '$3', minWidth: 0 }} data-testid={`boom-type-${kind}`}>
    <Flex direction="column" gap={1} css={{ minWidth: 0 }}>
      <Flex align="center" css={{ gap: '$2' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>
          {KIND_LABEL[kind] || kind}
        </Text>
        <Badge variant="green">{pct(ts.savedPct)}</Badge>
      </Flex>
      <Text css={{ fontSize: '$6', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-word' }}>
        {bytes(ts.savedBytes)}
      </Text>
      <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>
        {bytes(ts.jsonBytes)} → {bytes(ts.boomBytes)} · {fmt(ts.payloads)} payloads
      </Text>
    </Flex>
  </Card>
)

// Friendly labels for the rolling windows.
const WINDOW_LABEL: Record<string, string> = {
  '10m': 'Last 10 min',
  '1h': 'Last 1 hour',
  '1d': 'Last 1 day',
  '1w': 'Last 1 week',
  '1month': 'Last 1 month',
}

// One rolling-window card: headline saved (or "—" when uncovered) + per-content-type badges.
const WindowCard = ({ w }: { w: BoomWindow }) => (
  <Card css={{ p: '$3', minWidth: 0 }} data-testid={`boom-window-${w.label}`}>
    <Flex direction="column" gap={1} css={{ minWidth: 0 }}>
      <Flex align="center" css={{ gap: '$2', flexWrap: 'wrap' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>
          {WINDOW_LABEL[w.label] || w.label}
        </Text>
        {w.covered && w.partial && (
          <Badge variant="orange" data-testid={`boom-window-${w.label}-partial`}>
            partial
          </Badge>
        )}
      </Flex>
      {w.covered ? (
        <>
          <Text css={{ fontSize: '$6', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-word' }}>
            {bytes(w.savedBytes)}
          </Text>
          <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>
            {pct(w.savedPct)} smaller · {fmt(w.payloads)} payloads
          </Text>
          <TypeBadges byType={w.byType} testid={`boom-window-${w.label}-types`} />
        </>
      ) : (
        <Text css={{ fontSize: '$6', fontWeight: '$semiBold', color: '$grayBlue9' }} data-testid={`boom-window-${w.label}-empty`}>
          —
        </Text>
      )}
    </Flex>
  </Card>
)

const IfaceTile = ({ name, iface }: { name: string; iface: BoomIface }) => (
  <Card css={{ p: '$3', minWidth: 0 }} data-testid={`boom-iface-${name}`}>
    <Flex direction="column" gap={2} css={{ minWidth: 0 }}>
      <Text css={{ fontFamily: 'monospace', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-all' }}>
        {name}
      </Text>
      <Flex css={{ gap: '$2', flexWrap: 'wrap' }}>
        <Badge variant="green">accept/intercept {fmt(iface.intercepted)}</Badge>
        {iface.encoded > 0 && <Badge>encode {fmt(iface.encoded)}</Badge>}
      </Flex>
      <TypeBadges byType={iface.byType} testid={`boom-iface-types-${name}`} />
      <Flex justify="between" css={{ gap: '$2' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>JSON</Text>
        <Text css={{ fontFamily: 'monospace' }}>{bytes(iface.jsonBytes)}</Text>
      </Flex>
      <Flex justify="between" css={{ gap: '$2' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>BOOM</Text>
        <Text css={{ fontFamily: 'monospace' }}>{bytes(iface.boomBytes)}</Text>
      </Flex>
      <Flex justify="between" css={{ gap: '$2' }}>
        <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>saved vs JSON</Text>
        <Text css={{ fontFamily: 'monospace' }}>
          {bytes(iface.savedBytes)} <Badge variant="green">{pct(iface.savedPct)}</Badge>
        </Text>
      </Flex>
      <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>{fmt(iface.payloads)} payloads</Text>
    </Flex>
  </Card>
)

export const BoomView = ({ data }: { data: BoomResponse }) => {
  const nodeNames = useMemo(() => Object.keys(data.nodes || {}).sort(), [data.nodes])
  const ifaceNames = useMemo(
    () =>
      Object.keys(data.interfaces || {}).sort(
        (a, b) => (data.interfaces?.[b]?.savedBytes || 0) - (data.interfaces?.[a]?.savedBytes || 0),
      ),
    [data.interfaces],
  )

  return (
    <Flex direction="column" gap={5} data-testid="boom page" css={{ width: '100%', maxWidth: '100%' }}>
      <Flex direction="column" gap={3}>
        <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
          <H2 css={{ fontSize: '$8', color: '$headingDefault' }}>BOOM</H2>
          <Badge variant="green">pure-Go · CGO_ENABLED=0</Badge>
        </Flex>
        <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
          Cumulative BOOM-vs-JSON byte savings, measured on background planes (the boomhttp middleware and the
          boomcodec), aggregated swarm-wide from the per-node keys <code>boom:savings:&lt;node&gt;</code> plus this
          instance&apos;s live counters. BOOM encoding never touches the request hot path in a blocking way.
        </Text>
        <ServedByLine servedBy={data.servedBy} />
      </Flex>

      {data.degraded && (
        <Card css={{ p: '$3', backgroundColor: '$orange3', border: '1px solid $colors$orange7' }} data-testid="boom-degraded">
          <Text css={{ color: '$orange11' }}>
            BOOM data is degraded: {data.reason || 'valkey unreachable'}.{' '}
            {data.snapshotSourced
              ? 'Showing the last durable per-node snapshot (shared filesystem) plus this instance\u2019s live counters \u2014 real data that may lag, not a hard 0.'
              : 'Showing local / partial state.'}
          </Text>
        </Card>
      )}

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Live totals (cumulative, since task restart)</H2>
        <Grid css={{ gridTemplateColumns: autoGrid(190), gap: '$3' }}>
          <StatTile emphasis label="Saved" value={bytes(data.savedBytes)} hint={`${pct(data.savedPct)} smaller than original`} />
          <StatTile label="Original bytes" value={bytes(data.jsonBytes)} hint="pre-BOOM size (JSON/HTML/CSS/JS)" />
          <StatTile label="BOOM bytes" value={bytes(data.boomBytes)} hint="actual encoded size on the wire" />
          <StatTile label="Payloads" value={fmt(data.payloads)} hint="node wire + per-interface HTTP" />
          {data.topInterface && (
            <StatTile
              emphasis
              label="Largest saving"
              value={pct(data.topInterface.savedPct)}
              hint={`${data.topInterface.name} · ${bytes(data.topInterface.savedBytes)} saved`}
            />
          )}
        </Grid>
        {orderedTypes(data.byType).length > 0 && (
          <Flex direction="column" gap={2}>
            <Flex align="center" css={{ gap: '$2', flexWrap: 'wrap' }}>
              <Text css={{ color: '$hiContrast', fontSize: '$2', fontWeight: '$semiBold' }}>
                BOOM HTTP — totals by content type
              </Text>
              <Badge>HTTP termination plane</Badge>
            </Flex>
            {/* Total badges, one per content type, aggregated across ALL interfaces (saved vs
                original + payload count). This is the HTTP plane only. */}
            <TypeBadges byType={data.byType} testid="boom-http-totals" />
            <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
              BOOM compresses HTML/CSS/JS as well as JSON. These totals sum to the per-interface total — NOT the full
              headline, which also includes the typeless wire/control plane (the per-node heartbeats).
            </Text>
            <Grid css={{ gridTemplateColumns: autoGrid(190), gap: '$3' }} data-testid="boom-bytype">
              {orderedTypes(data.byType).map(([k, ts]) => (
                <TypeBox key={k} kind={k} ts={ts} />
              ))}
            </Grid>
          </Flex>
        )}
      </Flex>

      {data.windows && data.windows.length > 0 && (
        <Flex direction="column" gap={2}>
          <Flex align="center" css={{ gap: '$3', flexWrap: 'wrap' }}>
            <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Rolling windows</H2>
            <Badge>saved in the last N</Badge>
          </Flex>
          <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
            Savings over a trailing window (cumulative now − cumulative at the start of the window), persisted across
            task restarts via valkey + a shared-filesystem snapshot. These are DISTINCT from the cumulative-since-restart
            Live totals above. Each keeps the headline identity (node wire + interface http) and the per-content-type
            split. &quot;—&quot; = not enough history for that window yet; &quot;partial&quot; = less than a full window of
            history (under-reports).
          </Text>
          <Grid css={{ gridTemplateColumns: autoGrid(170), gap: '$3' }} data-testid="boom-windows">
            {data.windows.map((w) => (
              <WindowCard key={w.label} w={w} />
            ))}
          </Grid>
        </Flex>
      )}

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Per node (live)</H2>
        {nodeNames.length === 0 ? (
          <Text css={{ color: '$grayBlue9' }} data-testid="boom-no-nodes">
            No per-node savings yet (nothing encoded, or the middleware has not published).
          </Text>
        ) : (
          <Grid css={{ gridTemplateColumns: autoGrid(220), gap: '$3' }}>
            {nodeNames.map((name) => (
              <NodeTile key={name} name={name} node={data.nodes[name]} />
            ))}
          </Grid>
        )}
      </Flex>

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Per interface (live)</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
          BOOM accepted/intercepted from each backend interface (request host), decoded before the client is served,
          with the encoded volume and bytes saved vs JSON. Aggregated swarm-wide across both tiers; passive and
          opt-in (BOOM is never forced onto a client that cannot decode it).
        </Text>
        {ifaceNames.length === 0 ? (
          <Text css={{ color: '$grayBlue9' }} data-testid="boom-no-ifaces">
            No per-interface BOOM yet (no backend has emitted BOOM through an attached router).
          </Text>
        ) : (
          <Grid css={{ gridTemplateColumns: autoGrid(260), gap: '$3' }}>
            {ifaceNames.map((name) => (
              <IfaceTile key={name} name={name} iface={(data.interfaces || {})[name]} />
            ))}
          </Grid>
        )}
      </Flex>

      <MiddlewareUsagePanel usage={data.usage} testid="boom-middlewares" />

      <Flex direction="column" gap={2}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Proof: measured BOOM vs JSON</H2>
        <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
          Static reference measurements (not live) from the BOOM-vs-JSON valkey benchmark. Percentages are the
          encoded size as a share of the JSON baseline — lower is smaller. Plain BOOM is shown alongside the Quantum
          (bulk) codec.
        </Text>
        <ProofTable />
        <Text css={{ color: '$hiContrast', fontSize: '$2', fontStyle: 'italic', lineHeight: 1.5 }} data-testid="boom-verdict">
          plain BOOM: 15–76% smaller AND 2–4× faster than JSON; Quantum best size but heavy CPU, reserved for bulk.
        </Text>
      </Flex>
    </Flex>
  )
}

export const Boom = () => {
  const { data, error, isLoading } = useBoom()

  return (
    <Flex direction="column" gap={5}>
      <PageTitle title="BOOM" />
      {error && !data ? (
        <Card css={{ p: '$3', backgroundColor: '$red3', border: '1px solid $colors$red7' }} data-testid="boom-error">
          <Text css={{ color: '$red11' }}>Failed to load BOOM data: {String(error.message || error)}</Text>
        </Card>
      ) : !data ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="boom-loading">
          {isLoading ? 'Loading BOOM state…' : 'No BOOM data.'}
        </Text>
      ) : data.enabled === false ? (
        <Text css={{ color: '$grayBlue9' }} data-testid="boom-disabled">
          BOOM is not enabled on this Traefik instance.
        </Text>
      ) : (
        <BoomView data={data} />
      )}
    </Flex>
  )
}

export default Boom
