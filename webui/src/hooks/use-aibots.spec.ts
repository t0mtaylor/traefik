import { renderHook } from '@testing-library/react'
import useSWR from 'swr'

import useAibots, { AIBOTS_POLL_INTERVAL, AIBOTS_SWR_CONFIG, useAibotsEnabled } from 'hooks/use-aibots'

vi.mock('swr')

describe('useAibots', () => {
  afterEach(() => vi.clearAllMocks())

  it('fetches /aibots (→ /api/aibots) and polls on the interval', () => {
    vi.mocked(useSWR).mockReturnValue({ data: undefined, error: undefined, isLoading: true } as never)
    renderHook(() => useAibots())
    expect(useSWR).toHaveBeenCalledWith('/aibots', AIBOTS_SWR_CONFIG)
    expect(AIBOTS_POLL_INTERVAL).toBe(10000)
    expect(AIBOTS_SWR_CONFIG.revalidateOnFocus).toBe(false)
    expect(AIBOTS_SWR_CONFIG.refreshWhenHidden).toBe(false)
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

  it('uses the SAME /aibots key + shared config as useAibots (SWR dedupes, no conflicting options)', () => {
    vi.mocked(useSWR).mockReturnValue({ data: { enabled: true } } as never)
    renderHook(() => useAibotsEnabled())
    expect(useSWR).toHaveBeenCalledWith('/aibots', AIBOTS_SWR_CONFIG)
  })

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
