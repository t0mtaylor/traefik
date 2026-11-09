import { Badge, Card, Flex, Grid, H2, Text } from '@traefik-labs/faency'

// epBadge maps a usage entry to a protocol / entry-point badge so the UI distinguishes where a
// middleware is applied: TCP, HTTPS (http router with TLS) or HTTP (http router, no TLS).
const epBadge = (u: API.MiddlewareUsage): { variant?: 'green' | 'orange'; label: string } => {
  if (u.protocol === 'tcp') return { variant: 'orange', label: 'TCP' }
  if (u.tls) return { variant: 'green', label: 'HTTPS' }
  return { variant: undefined, label: 'HTTP' }
}

// MiddlewareUsageList renders the "Applied to (N)" list for one middleware, or a clear
// "Not attached to any router" when it has no usage.
export const MiddlewareUsageList = ({ usage, columns }: { usage?: API.MiddlewareUsage[]; columns?: boolean }) => {
  if (!usage || usage.length === 0) {
    return (
      <Text data-testid="mw-usage-empty" css={{ color: '$grayBlue9', fontSize: '$1', fontStyle: 'italic' }}>
        Not attached to any router
      </Text>
    )
  }
  const entries = usage.map((u, i) => {
    const b = epBadge(u)
    return (
      <Flex
        key={`${u.router}-${i}`}
        align="center"
        css={{ gap: '$2', flexWrap: 'wrap', minWidth: 0 }}
        data-testid="mw-usage-entry"
      >
        <Badge variant={b.variant} data-testid={`mw-usage-ep-${b.label}`}>
          {b.label}
        </Badge>
        <Text css={{ fontFamily: 'monospace', color: '$hiContrast', fontSize: '$1', wordBreak: 'break-all' }}>
          {u.service || u.router}
        </Text>
        {u.rule && (
          <Text css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-all' }}>
            {u.rule}
          </Text>
        )}
        {u.service && u.router && (
          <Text css={{ color: '$grayBlue9', fontSize: '$1', wordBreak: 'break-all' }}>({u.router})</Text>
        )}
      </Flex>
    )
  })
  return (
    <Flex direction="column" gap={1} css={{ minWidth: 0 }} data-testid="mw-usage">
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>
        Applied to ({usage.length})
      </Text>
      {columns ? (
        // Multi-column grid so the applied-to list uses the full card width instead of one column.
        <Grid css={{ gridTemplateColumns: 'repeat(auto-fill, minmax(min(100%, 300px), 1fr))', gap: '$1 $4' }}>{entries}</Grid>
      ) : (
        entries
      )}
    </Flex>
  )
}

const autoGridCols = 'repeat(auto-fill, minmax(min(100%, 320px), 1fr))'

// MiddlewareUsagePanel renders a "Middleware usage" section: one card per middleware name with its
// applied-to list. Used by the WAF + BOOM views (the AI-Bots view groups usage with its per-node
// heartbeat rows instead).
export const MiddlewareUsagePanel = ({
  usage,
  testid,
  title = 'Middleware usage',
}: {
  usage?: Record<string, API.MiddlewareUsage[]>
  testid?: string
  title?: string
}) => {
  const names = Object.keys(usage || {}).sort()
  if (names.length === 0) return null
  return (
    <Flex direction="column" gap={2} data-testid={testid || 'mw-usage-panel'}>
      <H2 css={{ fontSize: '$5', color: '$headingDefault' }}>{title}</H2>
      <Text css={{ color: '$grayBlue9', fontSize: '$2' }}>
        Which routers apply this middleware (config-derived, instance-wide — same across nodes).
      </Text>
      <Grid css={{ gridTemplateColumns: autoGridCols, gap: '$3' }}>
        {names.map((name) => (
          <Card key={name} css={{ p: '$3', minWidth: 0 }} data-testid={`mw-usage-card-${name}`}>
            <Flex direction="column" gap={2} css={{ minWidth: 0 }}>
              <Text css={{ fontFamily: 'monospace', fontWeight: '$semiBold', color: '$hiContrast', wordBreak: 'break-all' }}>
                {name}
              </Text>
              <MiddlewareUsageList usage={usage?.[name]} />
            </Flex>
          </Card>
        ))}
      </Grid>
    </Flex>
  )
}
