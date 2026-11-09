import useAibots from 'hooks/use-aibots'
import type { AibotsResponse } from 'hooks/use-aibots'
import { AIBots } from 'pages/aibots/AIBots'
import { renderWithProviders } from 'utils/test'

vi.mock('hooks/use-aibots', () => ({ __esModule: true, default: vi.fn(), AIBOTS_POLL_INTERVAL: 5000 }))

const sample: AibotsResponse = {
  degraded: false,
  timestamp: Date.now(),
  mode: 'monitor',
  middleware: 'aibots@file',
  list: { size: 203, lastRefresh: Date.now() - 20000 },
  totals: { monitored: 150, matched: 150, blocked: 0, scoped: 50, listSize: 203, lastRefresh: Date.now() - 20000 },
  byCategory: [
    { category: 'ai-training', matched: 120, blocked: 0, highPriority: true },
    { category: 'ai-search', matched: 30, blocked: 0, highPriority: false },
  ],
  referrals: [
    { host: 'openai.com', count: 15 },
    { host: 'claude.ai', count: 1 },
  ],
  nodes: {
    mx01: { monitored: 100, matched: 100, blocked: 0, scoped: 40, listSize: 203, lastRefresh: Date.now() - 20000 },
    mx02: { monitored: 50, matched: 50, blocked: 0, scoped: 10, listSize: 203, lastRefresh: Date.now() - 20000 },
  },
  connection: {
    mx01: { state: 'connected', stale: false, heartbeatMs: Date.now() - 1000, refreshSource: 'embedded', nodeName: 'mx01', container: 'c0ffee123456', version: 'v3.7.17' },
    mx02: { state: 'connected', stale: false, heartbeatMs: Date.now() - 1000, refreshSource: 'embedded' },
  },
  connectionAgg: { state: 'connected', stale: false, heartbeatMs: Date.now() - 1000, refreshSource: 'embedded' },
  config: {
    endpoint: 'ttdf-valkey-master:6379',
    db: 0,
    authConfigured: true,
    statsPrefix: 'aibots:stats:',
    listURL: 'https://raw.githubusercontent.com/ai-robots-txt/ai.robots.txt/main/robots.json',
    refreshIntervalMs: 86400000,
  },
  middlewares: [
    { middleware: 'ai-bots', node: 'mx01', nodeName: 'mx01', container: 'c0ffee123456', version: 'v3.7.17', mode: 'monitor', state: 'connected', heartbeatMs: Date.now() - 1000, stale: false },
    { middleware: 'ai-bots-block', node: 'mx01', nodeName: 'mx01', container: 'c0ffee123456', version: 'v3.7.17', mode: 'block', state: 'connected', heartbeatMs: Date.now() - 1000, stale: false },
  ],
  servedBy: { node: 'mx01', nodeName: 'mx01', tier: 'ext', container: 'c0ffee123456', version: 'v3.7.17' },
  usage: {
    'ai-bots': [
      { router: 'web-https@file', protocol: 'http', entryPoints: ['https'], tls: true, rule: 'Host(`a.example`)', service: 'web', status: 'enabled' },
    ],
    'ai-bots-block': [],
  },
  byBot: [
    { name: 'Bytespider', category: 'ai-training', highPriority: true, matched: 20, blocked: 15 },
    { name: 'GPTBot', category: 'ai-training', highPriority: false, matched: 17, blocked: 8 },
  ],
  blockedToday: 23,
}

afterEach(() => vi.clearAllMocks())

describe('<AIBots />', () => {
  it('shows the by-bot table (real bot names + priority) and the blocked-rate panel', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    const bots = getByTestId('aibots-bot-table')
    expect(bots).toHaveTextContent('Bytespider')
    expect(bots).toHaveTextContent('GPTBot')
    expect(bots).toHaveTextContent('high') // Bytespider ignores robots.txt
    const rate = getByTestId('aibots-rate')
    expect(rate).toHaveTextContent('Blocked today')
    expect(rate).toHaveTextContent('23')
    // sparkline starts empty on the first render (needs >=2 polls for a rate)
    expect(getByTestId('aibots-rate-empty')).toBeInTheDocument()
  })

  it('groups each middleware once and shows where it is applied (entrypoint badge + empty state)', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId, getAllByTestId } = renderWithProviders(<AIBots />)
    const monCard = getByTestId('aibots-mw-ai-bots')
    expect(monCard).toHaveTextContent('Applied to (1)')
    expect(monCard).toHaveTextContent('HTTPS')
    expect(monCard).toHaveTextContent('web')
    // a middleware with no usage shows the empty state
    expect(getByTestId('aibots-mw-ai-bots-block')).toHaveTextContent('Not attached to any router')
    // grouped ONCE per middleware name (not duplicated per node)
    expect(getAllByTestId('aibots-mw-ai-bots').length).toBe(1)
  })

  it('shows served-by provenance and BOTH the monitor and block middleware rows', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('served-by')).toHaveTextContent('mx01')
    expect(getByTestId('aibots-middlewares')).toBeInTheDocument()
    expect(getByTestId('aibots-mw-ai-bots')).toHaveTextContent('MONITOR')
    expect(getByTestId('aibots-mw-ai-bots-block')).toHaveTextContent('BLOCK')
  })

  it('renders the per-node tiles, by-category table and referrals', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId, getByText } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots page')).toBeInTheDocument()
    expect(getByTestId('aibots-node-mx01')).toBeInTheDocument()
    expect(getByTestId('aibots-node-mx02')).toBeInTheDocument()
    expect(getByTestId('aibots-category-table')).toBeInTheDocument()
    expect(getByTestId('aibots-referrals')).toBeInTheDocument()
    expect(getByText('openai.com')).toBeInTheDocument()
  })

  it('shows the monitor mode banner and the advisory caption', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-mode-badge')).toHaveTextContent('MONITOR')
    expect(getByTestId('aibots-mode-badge')).toHaveTextContent('never blocks')
    expect(getByTestId('aibots-advisory')).toHaveTextContent(/advisory/i)
    expect(getByTestId('aibots-advisory')).toHaveTextContent(/spoofable/i)
  })

  it('flags a high-priority category in the by-category table', () => {
    vi.mocked(useAibots).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-category-table')).toHaveTextContent('ai-training')
    // scope to the category table: the by-bot table also renders a "high" badge now
    expect(getByTestId('aibots-category-table')).toHaveTextContent('high')
  })

  it('renders the block mode banner', () => {
    vi.mocked(useAibots).mockReturnValue({ data: { ...sample, mode: 'block' }, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-mode-badge')).toHaveTextContent('BLOCK')
  })

  it('shows the disabled notice when enabled===false', () => {
    vi.mocked(useAibots).mockReturnValue({ data: { ...sample, enabled: false }, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-disabled')).toBeInTheDocument()
  })

  it('handles degraded:true gracefully', () => {
    vi.mocked(useAibots).mockReturnValue({
      data: { ...sample, degraded: true, reason: 'valkey unreachable' },
      error: undefined,
      isLoading: false,
    })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-degraded')).toBeInTheDocument()
    expect(getByTestId('aibots page')).toBeInTheDocument()
  })

  it('shows a loading state before data arrives', () => {
    vi.mocked(useAibots).mockReturnValue({ data: undefined, error: undefined, isLoading: true })
    const { getByTestId } = renderWithProviders(<AIBots />)
    expect(getByTestId('aibots-loading')).toBeInTheDocument()
  })
})
