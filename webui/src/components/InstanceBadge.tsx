import { Badge, Flex, Text } from '@traefik-labs/faency'
import { useContext, useMemo } from 'react'

import { VersionContext } from 'contexts/version'

const MAX_LENGTH = 32

const truncate = (value: string): string => {
  const chars = Array.from(value)
  if (chars.length <= MAX_LENGTH) return value
  return chars.slice(0, MAX_LENGTH).join('') + '…'
}

// InstanceBadge shows which traefik instance this dashboard is, plus the provenance of the
// container that answered /version: tier · node · container · version. The label prefers the
// configured dashboard name, falling back to the served-by node name or tier so provenance is
// still shown on an instance with no dashboard name set.
const InstanceBadge = () => {
  const { dashboardName, servedBy } = useContext(VersionContext)

  const label = dashboardName || servedBy?.nodeName || servedBy?.tier || ''
  const display = useMemo(() => truncate(label), [label])

  // Served-by subline (visible, not hover-only, so it reads on touch devices).
  const subline = useMemo(
    () => (servedBy ? [servedBy.tier, servedBy.nodeName, servedBy.container, servedBy.version].filter(Boolean).join(' · ') : ''),
    [servedBy],
  )

  if (!label) return null

  return (
    <Flex direction="column" gap={1} css={{ minWidth: 0 }} data-testid="instance-provenance">
      <Badge
        size="small"
        data-testid="instance-badge"
        aria-label={`Instance: ${label}${subline ? ` — served by ${subline}` : ''}`}
        css={{ maxWidth: '100%', userSelect: 'none' }}
      >
        {display}
      </Badge>
      {subline && (
        <Text
          data-testid="instance-servedby"
          css={{ color: '$grayBlue9', fontSize: '$1', fontFamily: 'monospace', wordBreak: 'break-all', lineHeight: 1.3 }}
        >
          {subline}
        </Text>
      )}
    </Flex>
  )
}

export default InstanceBadge
