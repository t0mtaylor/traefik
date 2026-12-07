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

  it('renders per-content-type boxes, the largest-saving callout, and per-interface type badges', () => {
    const withTypes: BoomResponse = {
      ...sample,
      jsonBytes: 685982,
      boomBytes: 129863,
      savedBytes: 556119,
      savedPct: 36.2,
      payloads: 15,
      interfaces: {
        'ggs-int.example': {
          jsonBytes: 326593,
          boomBytes: 43719,
          savedBytes: 282874,
          savedPct: 86.6,
          payloads: 3,
          intercepted: 3,
          encoded: 0,
          byType: { html: { jsonBytes: 300000, boomBytes: 40000, savedBytes: 260000, savedPct: 86.7, payloads: 2 } },
        },
      },
      byType: {
        html: { jsonBytes: 658389, boomBytes: 125744, savedBytes: 532645, savedPct: 80.9, payloads: 4 },
        css: { jsonBytes: 26593, boomBytes: 3719, savedBytes: 22874, savedPct: 86.0, payloads: 1 },
      },
      topInterface: { name: 'ggs-int.example', savedBytes: 282874, savedPct: 86.6, jsonBytes: 326593, boomBytes: 43719, payloads: 3 },
    }
    vi.mocked(useBoom).mockReturnValue({ data: withTypes, error: undefined, isLoading: false })
    const { getByTestId } = renderWithProviders(<Boom />)
    // Per-content-type boxes (not just JSON).
    expect(getByTestId('boom-bytype')).toBeInTheDocument()
    expect(getByTestId('boom-type-html')).toHaveTextContent('HTML')
    expect(getByTestId('boom-type-css')).toHaveTextContent('CSS')
    // Largest-saving callout names the strongest interface.
    expect(getByTestId('boom page')).toHaveTextContent('Largest saving')
    expect(getByTestId('boom page')).toHaveTextContent('ggs-int.example')
    // Per-interface content-type badges, each with saved bytes + payload count for that type.
    expect(getByTestId('boom-iface-types-ggs-int.example')).toHaveTextContent('HTML')
    expect(getByTestId('boom-iface-types-ggs-int.example-html')).toHaveTextContent('2p')

    // "BOOM HTTP" totals badge row (one badge per content type, across all interfaces).
    expect(getByTestId('boom page')).toHaveTextContent('BOOM HTTP')
    expect(getByTestId('boom-http-totals')).toBeInTheDocument()
    expect(getByTestId('boom-http-totals-html')).toHaveTextContent('HTML')
    expect(getByTestId('boom-http-totals-html')).toHaveTextContent('4p') // 4 html payloads across ifaces
    expect(getByTestId('boom-http-totals-css')).toHaveTextContent('CSS')

    // Per-node (wire) rows carry an honest typeless badge, NOT a faked per-type split.
    expect(getByTestId('boom-node-wire-mx01')).toHaveTextContent('wire (typeless)')
  })
})
