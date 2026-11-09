import useBoom from 'hooks/use-boom'
import type { BoomResponse } from 'hooks/use-boom'
import { Boom } from 'pages/boom/Boom'
import { renderWithProviders } from 'utils/test'

// Mock only the data hook so the render tests don't touch the network or SWR internals.
vi.mock('hooks/use-boom', () => ({ __esModule: true, default: vi.fn(), BOOM_POLL_INTERVAL: 5000 }))

const sample: BoomResponse = {
  degraded: false,
  enabled: true,
  timestamp: Date.now(),
  jsonBytes: 1000,
  boomBytes: 400,
  savedBytes: 600,
  savedPct: 60,
  payloads: 10,
  nodes: {
    mx01: {
      jsonBytes: 1000,
      boomBytes: 400,
      savedBytes: 600,
      payloads: 10,
      nodeName: 'mx01',
      container: 'c0ffee123456',
      version: 'v3.7.17',
    },
  },
  servedBy: { node: 'mx01', nodeName: 'mx01', tier: 'ext', container: 'c0ffee123456', version: 'v3.7.17' },
  usage: {
    'boom@file': [
      { router: 'api-http@file', protocol: 'http', entryPoints: ['http'], tls: false, rule: 'Host(`api.example`)', service: 'api', status: 'enabled' },
    ],
  },
}

afterEach(() => vi.clearAllMocks())

describe('<Boom />', () => {
  it('shows the middleware usage panel with an HTTP entrypoint badge', () => {
    vi.mocked(useBoom).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<Boom />)
    const panel = getByTestId('boom-middlewares')
    expect(panel).toHaveTextContent('api')
    expect(panel).toHaveTextContent('HTTP')
    expect(getByTestId('mw-usage-card-boom@file')).toBeInTheDocument()
  })

  it('renders totals, per-node savings and served-by provenance', () => {
    vi.mocked(useBoom).mockReturnValue({ data: sample, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<Boom />)
    expect(getByTestId('boom page')).toBeInTheDocument()
    expect(getByTestId('boom-node-mx01')).toBeInTheDocument()
    expect(getByTestId('served-by')).toHaveTextContent('mx01')
    // Per-node provenance (container + version) renders on the node tile.
    expect(getByTestId('boom-node-mx01')).toHaveTextContent('c0ffee123456')
    expect(getByTestId('boom-node-mx01')).toHaveTextContent('v3.7.17')
  })
})
