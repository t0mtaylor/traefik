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
        xml: { jsonBytes: 50000, boomBytes: 8000, savedBytes: 42000, savedPct: 84.0, payloads: 1 },
        rss: { jsonBytes: 40000, boomBytes: 7000, savedBytes: 33000, savedPct: 82.5, payloads: 1 },
        txt: { jsonBytes: 10000, boomBytes: 2000, savedBytes: 8000, savedPct: 80.0, payloads: 1 },
      },
      topInterface: { name: 'ggs-int.example', savedBytes: 282874, savedPct: 86.6, jsonBytes: 326593, boomBytes: 43719, payloads: 3 },
      windows: [
        {
          label: '10m', windowSeconds: 600, jsonBytes: 2000, boomBytes: 400, savedBytes: 1600, savedPct: 80, payloads: 4,
          covered: true, byType: { html: { jsonBytes: 2000, boomBytes: 400, savedBytes: 1600, savedPct: 80, payloads: 4 } },
        },
        {
          label: '1h', windowSeconds: 3600, jsonBytes: 4000, boomBytes: 800, savedBytes: 3200, savedPct: 80, payloads: 8,
          covered: true, partial: true, byType: { html: { jsonBytes: 4000, boomBytes: 800, savedBytes: 3200, savedPct: 80, payloads: 8 } },
        },
        { label: '1d', windowSeconds: 86400, jsonBytes: 0, boomBytes: 0, savedBytes: 0, savedPct: 0, payloads: 0, covered: false },
        { label: '1w', windowSeconds: 604800, jsonBytes: 0, boomBytes: 0, savedBytes: 0, savedPct: 0, payloads: 0, covered: false },
        { label: '1month', windowSeconds: 2592000, jsonBytes: 0, boomBytes: 0, savedBytes: 0, savedPct: 0, payloads: 0, covered: false },
      ],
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
    // xml/rss/txt content-type badges (feeds + plain text), distinct from the generic 'other'.
    expect(getByTestId('boom-http-totals-xml')).toHaveTextContent('XML')
    expect(getByTestId('boom-http-totals-rss')).toHaveTextContent('RSS')
    expect(getByTestId('boom-http-totals-txt')).toHaveTextContent('TXT')

    // Per-node (wire) rows carry an honest typeless badge, NOT a faked per-type split.
    expect(getByTestId('boom-node-wire-mx01')).toHaveTextContent('wire (typeless)')

    // Rolling windows (10m/1h/1d/1w/1month), distinct from the cumulative Live totals.
    expect(getByTestId('boom page')).toHaveTextContent('Rolling windows')
    expect(getByTestId('boom-windows')).toBeInTheDocument()
    expect(getByTestId('boom-window-10m')).toHaveTextContent('Last 10 min')
    expect(getByTestId('boom-window-10m-types')).toHaveTextContent('HTML')
    // 1h window under-reports (less than a full window of history) -> partial marker.
    expect(getByTestId('boom-window-1h-partial')).toHaveTextContent('partial')
    // 1d has no spanning data yet -> renders em dash, not a fake zero headline.
    expect(getByTestId('boom-window-1d-empty')).toHaveTextContent('—')
  })
})
