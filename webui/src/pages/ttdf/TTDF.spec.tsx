import useTtdf from 'hooks/use-ttdf'
import type { TtdfResponse } from 'hooks/use-ttdf'
import { TTDF } from 'pages/ttdf/TTDF'
import { renderWithProviders } from 'utils/test'

// Mock only the data hook so the render tests don't touch the network or SWR internals; the real
// SWRConfig provider in renderWithProviders is left intact.
vi.mock('hooks/use-ttdf', () => ({ __esModule: true, default: vi.fn(), TTDF_POLL_INTERVAL: 5000 }))

const sample: TtdfResponse = {
  degraded: false,
  enabled: true,
  timestamp: Date.now(),
  mode: 'monitor',
  middleware: 'ttdf@file',
  submits: { total: 20, monitor: 15, enforce: 0, deduped: 3, rateLimited: 1, suppressedWhitelist: 4, dropped: 0, apiError: 0 },
  recent: [{ ip: '198.51.100.5', mode: 'monitor', source: 'traefik-ttdfblock', node: 'mx01', ts: Date.now() - 1000 }],
  dedupe: { activeWindowKeys: 5, windowSeconds: 3600 },
  nodes: {
    mx01: {
      total: 20,
      monitor: 15,
      enforce: 0,
      deduped: 3,
      rateLimited: 1,
      suppressedWhitelist: 4,
      dropped: 0,
      apiError: 0,
      whitelistSize: 240,
      lastRefresh: Date.now() - 20000,
    },
  },
  totals: {
    total: 20,
    monitor: 15,
    enforce: 0,
    deduped: 3,
    rateLimited: 1,
    suppressedWhitelist: 4,
    dropped: 0,
    apiError: 0,
    whitelistSize: 240,
  },
  config: {
    apiEndpoint: 'https://ttdf.thetomtaylor.co.uk/api/webhook.php',
    endpoint: 'ttdf-valkey:6379',
    db: 0,
    authConfigured: true,
    apiKeyConfigured: true,
    jail: 'traefik',
    blockType: 'permanent',
    rateLimitPerMin: 30,
    dedupeTtlSec: 3600,
    killSwitch: false,
    killSwitchLive: false,
    dialTimeoutMs: 50,
    readTimeoutMs: 50,
    writeTimeoutMs: 50,
  },
  connection: {
    mx01: {
      state: 'connected',
      breakerState: 'closed',
      breakerOpenCount: 0,
      lastSubmitOkMs: Date.now() - 1000,
      lastFlushOkMs: Date.now() - 2000,
      heartbeatMs: Date.now() - 1000,
      stale: false,
      apiEndpoint: 'https://ttdf.thetomtaylor.co.uk/api/webhook.php',
      mode: 'monitor',
    },
  },
  connectionAgg: {
    state: 'connected',
    breakerState: 'closed',
    breakerOpenCount: 0,
    lastSubmitOkMs: Date.now() - 1000,
    lastFlushOkMs: Date.now() - 2000,
    heartbeatMs: Date.now() - 1000,
    stale: false,
    apiEndpoint: 'https://ttdf.thetomtaylor.co.uk/api/webhook.php',
    mode: 'monitor',
  },
}

afterEach(() => vi.clearAllMocks())

describe('<TTDF />', () => {
  it('renders the mode banner, per-node tile and recent submissions', () => {
    vi.mocked(useTtdf).mockReturnValue({ data: sample, error: undefined, isLoading: false })

    const { getByTestId, getByText } = renderWithProviders(<TTDF />)

    expect(getByTestId('ttdf page')).toBeInTheDocument()
    expect(getByTestId('ttdf-mode-badge')).toHaveTextContent('MONITOR')
    expect(getByTestId('ttdf-mode-badge')).toHaveTextContent('never a firewall block')
    expect(getByTestId('ttdf-node-mx01')).toBeInTheDocument()
    expect(getByTestId('ttdf-recent-table')).toBeInTheDocument()
    expect(getByText('198.51.100.5')).toBeInTheDocument()
  })

  it('makes ENFORCE mode unmistakable', () => {
    vi.mocked(useTtdf).mockReturnValue({
      data: { ...sample, mode: 'enforce', submits: { ...sample.submits, enforce: 9 } },
      error: undefined,
      isLoading: false,
    })
    const { getByTestId } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-mode-badge')).toHaveTextContent('ENFORCE')
    expect(getByTestId('ttdf-mode-badge')).toHaveTextContent('firewall-tier blocking active')
  })

  it('shows the TTDF link connection panel and configuration', () => {
    vi.mocked(useTtdf).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-connection')).toHaveTextContent('CONNECTED')
    expect(getByTestId('ttdf-connection')).toHaveTextContent('breaker: closed')
    const config = getByTestId('ttdf-config')
    expect(config).toHaveTextContent('ttdf.thetomtaylor.co.uk')
    expect(config).toHaveTextContent('30/min')
    expect(config).toHaveTextContent('permanent')
  })

  it('renders the degraded and down states', () => {
    vi.mocked(useTtdf).mockReturnValue({
      data: {
        ...sample,
        connectionAgg: { ...sample.connectionAgg, state: 'degraded', breakerState: 'open', breakerOpenCount: 4, lastError: 'dial tcp i/o timeout', lastErrorMs: Date.now() - 500 },
      },
      error: undefined,
      isLoading: false,
    })
    const { getByTestId, rerender } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-connection')).toHaveTextContent('DEGRADED')
    expect(getByTestId('ttdf-connection')).toHaveTextContent('dial tcp i/o timeout')

    vi.mocked(useTtdf).mockReturnValue({
      data: { ...sample, connectionAgg: { ...sample.connectionAgg, state: 'down' } },
      error: undefined,
      isLoading: false,
    })
    rerender(<TTDF />)
    expect(getByTestId('ttdf-connection')).toHaveTextContent('DOWN')
  })

  it('handles degraded:true gracefully', () => {
    vi.mocked(useTtdf).mockReturnValue({
      data: { ...sample, degraded: true, reason: 'valkey unreachable' },
      error: undefined,
      isLoading: false,
    })
    const { getByTestId } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-degraded')).toBeInTheDocument()
    expect(getByTestId('ttdf page')).toBeInTheDocument()
  })

  it('hides the view when not enabled on this instance', () => {
    vi.mocked(useTtdf).mockReturnValue({
      data: { ...sample, enabled: false },
      error: undefined,
      isLoading: false,
    })
    const { getByTestId } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-disabled')).toBeInTheDocument()
  })

  it('shows a loading state before data arrives', () => {
    vi.mocked(useTtdf).mockReturnValue({ data: undefined, error: undefined, isLoading: true })
    const { getByTestId } = renderWithProviders(<TTDF />)
    expect(getByTestId('ttdf-loading')).toBeInTheDocument()
  })
})
