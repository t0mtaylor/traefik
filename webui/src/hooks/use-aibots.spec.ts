import { renderHook } from '@testing-library/react'
import useSWR from 'swr'

import useAibots, { AIBOTS_POLL_INTERVAL, useAibotsEnabled } from 'hooks/use-aibots'

vi.mock('swr')

describe('useAibots', () => {
  afterEach(() => vi.clearAllMocks())

  it('fetches /aibots (→ /api/aibots) and polls on the interval', () => {
    vi.mocked(useSWR).mockReturnValue({ data: undefined, error: undefined, isLoading: true } as never)
    renderHook(() => useAibots())
    expect(useSWR).toHaveBeenCalledWith('/aibots', { refreshInterval: AIBOTS_POLL_INTERVAL })
    expect(AIBOTS_POLL_INTERVAL).toBe(5000)
  })

  it('passes through SWR data', () => {
    const data = { degraded: false } as never
    vi.mocked(useSWR).mockReturnValue({ data, error: undefined, isLoading: false } as never)
    const { result } = renderHook(() => useAibots())
    expect(result.current.data).toBe(data)
  })
})

describe('useAibotsEnabled', () => {
  afterEach(() => vi.clearAllMocks())

  it('is strict: only true when enabled===true', () => {
    vi.mocked(useSWR).mockReturnValue({ data: { enabled: true } } as never)
    const { result } = renderHook(() => useAibotsEnabled())
    expect(result.current).toBe(true)
  })

  it('is false when enabled is absent/unknown', () => {
    vi.mocked(useSWR).mockReturnValue({ data: undefined } as never)
    const { result } = renderHook(() => useAibotsEnabled())
    expect(result.current).toBe(false)
  })
})
