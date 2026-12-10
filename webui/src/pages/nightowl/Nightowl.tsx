import { Badge, Card, Flex, Grid, H2, Text } from '@traefik-labs/faency'

import ServedByLine from 'components/ServedByLine'
import useNightowl, { NightOwlNode } from 'hooks/use-nightowl'
import PageTitle from 'layout/PageTitle'

const fmt = (n?: number): string => (typeof n === 'number' ? n.toLocaleString() : '—')

// Responsive auto-fill grid: `min(100%, N)` keeps a single column inside the viewport.
const autoGrid = (min: number): string => `repeat(auto-fill, minmax(min(100%, ${min}px), 1fr))`

type CounterKey =
  | 'pass'
  | 'whitelist'
  | 'wouldBlock'
  | 'wouldQueue'
  | 'wouldCheck'
  | 'scoped'
  | 'enqueue'
  | 'dropped'
  | 'failOpen'
  | 'block'

const COUNTERS: Array<{ key: CounterKey; label: string; hint: string; tone?: 'red' | 'orange' }> = [
  { key: 'pass', label: 'pass', hint: 'Inspected and passed to the backend (in shadow every request passes).' },
  { key: 'whitelist', label: 'whitelist', hint: 'Skipped — trusted CDN / owner / CGNAT CIDR. A HIT COUNT, not the list size.' },
  { key: 'wouldBlock', label: 'would-block', hint: 'SHADOW preview: what enforce mode WOULD have blocked (BAN tier). Nothing is actually blocked in shadow.' },
  { key: 'wouldQueue', label: 'would-queue', hint: 'SHADOW preview: what enforce mode WOULD have sent to the QUEUE waiting room (429). Not served in shadow.' },
  { key: 'wouldCheck', label: 'would-check', hint: 'SHADOW preview: what enforce mode WOULD have challenged with the JS CHECK interstitial (503). Not served in shadow.' },
  { key: 'scoped', label: 'scoped', hint: 'Skipped — static / stream / health path, not inspected.' },
  { key: 'enqueue', label: 'enqueue', hint: 'Queued to the async worker for out-of-band inspection.' },
  { key: 'dropped', label: 'dropped', hint: 'Inspection job dropped (queue full / valkey slow). The request still passed.', tone: 'orange' },
  { key: 'failOpen', label: 'fail-open', hint: 'valkey / worker unavailable, request passed anyway (NightOwl never blocks on error).', tone: 'orange' },
  { key: 'block', label: 'block', hint: 'Blocked. Enforce mode only — always 0 in shadow.', tone: 'red' },
]

const StatTile = ({
  label,
  value,
  hint,
  tone,
}: {
  label: string
  value: string
  hint: string
  tone?: 'red' | 'orange'
}) => (
  <Card css={{ p: '$3' }}>
    <Flex direction="column" gap={1}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
        {label}
      </Text>
      <Text
        css={{
          fontSize: '$6',
          fontWeight: 600,
          color: tone === 'red' ? '$red11' : tone === 'orange' ? '$orange11' : '$hiContrast',
        }}
      >
        {value}
      </Text>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', lineHeight: 1.4 }}>{hint}</Text>
    </Flex>
  </Card>
)

const ModeBanner = ({ mode }: { mode?: string }) => {
  const shadow = mode !== 'enforce'
  return (
    <Card css={{ p: '$3' }}>
      <Flex css={{ alignItems: 'center', gap: '$3' }}>
        <Badge variant={shadow ? 'orange' : 'red'}>{shadow ? 'SHADOW' : 'ENFORCE'}</Badge>
        <Text css={{ color: '$hiContrast', fontSize: '$2' }}>
          {shadow
            ? 'NightOwl is observing only — every request is passed to the backend; the verdicts below are previews.'
            : 'NightOwl is enforcing — requests may be challenged or blocked.'}
        </Text>
      </Flex>
    </Card>
  )
}

export const Nightowl = () => {
  const { data, error, isLoading } = useNightowl()

  return (
    <Flex direction="column" gap={5}>
      <PageTitle title="NightOwl" />
      <Flex justify="between" css={{ alignItems: 'center', flexWrap: 'wrap', gap: '$3' }}>
        <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>NightOwl</H2>
        <Flex css={{ alignItems: 'center', gap: '$2' }}>
          {data?.tier ? <Badge variant="green">tier: {data.tier}</Badge> : null}
          <Badge variant={data?.connection?.state === 'connected' ? 'green' : 'red'}>
            valkey: {data?.connection?.state || 'unknown'}
          </Badge>
          {data?.degraded ? <Badge variant="orange">degraded</Badge> : null}
        </Flex>
      </Flex>

      {error && !data ? (
        <Card css={{ p: '$3', backgroundColor: '$red3', border: '1px solid $colors$red7' }}>
          <Text css={{ color: '$red11' }}>Failed to load NightOwl data: {String(error.message || error)}</Text>
        </Card>
      ) : !data ? (
        <Text css={{ color: '$grayBlue9' }}>{isLoading ? 'Loading NightOwl state…' : 'No NightOwl data.'}</Text>
      ) : data.enabled === false ? (
        <Text css={{ color: '$grayBlue9' }}>NightOwl is not enabled on this Traefik instance.</Text>
      ) : (
        <>
          <ModeBanner mode={data.mode} />
          {data.degraded && data.reason ? (
            <Text css={{ color: '$orange11', fontSize: '$2' }}>{data.reason}</Text>
          ) : null}

          <Flex direction="column" gap={2}>
            <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>Verdicts (cumulative, since task restart)</H2>
            <Text css={{ color: '$grayBlue9', fontSize: '$2', lineHeight: 1.5 }}>
              Swarm-wide shadow counters mirrored from valkey. In shadow every request passes;{' '}
              <strong>would-block</strong> is the enforce-mode preview.
            </Text>
            <Grid css={{ gridTemplateColumns: autoGrid(180), gap: '$3' }}>
              {COUNTERS.map((c) => (
                <StatTile key={c.key} label={c.label} value={fmt(data.totals?.[c.key])} hint={c.hint} tone={c.tone} />
              ))}
            </Grid>
          </Flex>

          {data.nodes && Object.keys(data.nodes).length > 0 ? (
            <Flex direction="column" gap={2}>
              <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>
                Per-node ({Object.keys(data.nodes).length})
              </H2>
              <Grid css={{ gridTemplateColumns: autoGrid(240), gap: '$3' }}>
                {Object.entries(data.nodes).map(([node, n]: [string, NightOwlNode]) => (
                  <Card key={node} css={{ p: '$3' }}>
                    <Flex direction="column" gap={1}>
                      <Text css={{ color: '$hiContrast', fontWeight: 600 }}>{node}</Text>
                      <Text css={{ color: '$grayBlue9', fontSize: '$1' }}>
                        pass {fmt(n.pass)} · wl {fmt(n.whitelist)} · would-block {fmt(n.wouldBlock)} · enq{' '}
                        {fmt(n.enqueue)}
                      </Text>
                    </Flex>
                  </Card>
                ))}
              </Grid>
            </Flex>
          ) : (
            <Text css={{ color: '$grayBlue9' }}>No per-node stats yet (middleware has not flushed counters).</Text>
          )}

          {data.servedBy ? <ServedByLine servedBy={data.servedBy} /> : null}
        </>
      )}
    </Flex>
  )
}

export default Nightowl
