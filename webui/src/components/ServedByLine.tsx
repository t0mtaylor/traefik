import { Badge, Flex, Text } from '@traefik-labs/faency'

// ServedByLine renders the provenance of the container that answered the dashboard API request:
// which node (mx01/mx02/mx03), which tier (ext/int), which container id, and which version. It
// is additive and renders nothing when the backend did not supply servedBy (older build).
const ServedByLine = ({ servedBy }: { servedBy?: API.ServedBy }) => {
  if (!servedBy) return null
  const { nodeName, container, version, tier } = servedBy
  if (!nodeName && !container && !version && !tier) return null

  return (
    <Flex data-testid="served-by" align="center" css={{ gap: '$2', flexWrap: 'wrap', minWidth: 0 }}>
      <Text css={{ color: '$grayBlue9', fontSize: '$1', textTransform: 'uppercase', letterSpacing: 0.2 }}>Served by</Text>
      {nodeName && (
        <Badge data-testid="served-by-node" css={{ userSelect: 'none' }}>
          {nodeName}
        </Badge>
      )}
      {tier && (
        <Badge variant={tier === 'ext' ? 'green' : undefined} data-testid="served-by-tier">
          {tier}
        </Badge>
      )}
      {container && (
        <Text data-testid="served-by-container" css={{ fontFamily: 'monospace', fontSize: '$1', color: '$hiContrast', wordBreak: 'break-all' }}>
          {container}
        </Text>
      )}
      {version && (
        <Text data-testid="served-by-version" css={{ fontFamily: 'monospace', fontSize: '$1', color: '$grayBlue9' }}>
          {version}
        </Text>
      )}
    </Flex>
  )
}

export default ServedByLine
