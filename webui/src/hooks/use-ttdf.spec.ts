import { renderHook } from '@testing-library/react'
import useSWR from 'swr'

import useTtdf, { TTDF_POLL_INTERVAL } from 'hooks/use-ttdf'

// This spec exercises the real hook, so it mocks SWR itself (no component tree / provider is
// rendered here, so mocking the whole swr module is safe).
vi.mock('swr')

describe('useTtdf', () => {
  afterEach(() => vi.clearAllMocks())

  it('fetches /ttdf (→ /api/ttdf) and polls on the TTDF interval', () => {
    vi.mocked(useSWR).mockReturnValue({ data: undefined, error: undefined, isLoading: true } as never)

    renderHook(() => useTtdf())

    expect(useSWR).toHaveBeenCalledWith('/ttdf', { refreshInterval: TTDF_POLL_INTERVAL })
    expect(TTDF_POLL_INTERVAL).toBe(5000)
  })

  it('passes through SWR data', () => {
    const data = { degraded: false } as never
    vi.mocked(useSWR).mockReturnValue({ data, error: undefined, isLoading: false } as never)

    const { result } = renderHook(() => useTtdf())
    expect(result.current.data).toBe(data)
    expect(result.current.isLoading).toBe(false)
  })
})
