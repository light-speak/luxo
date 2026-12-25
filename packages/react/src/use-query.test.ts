// @vitest-environment jsdom

import { describe, it, expect, vi } from 'vitest'
import { render, renderHook, waitFor, act } from '@testing-library/react'
import { createElement, startTransition, StrictMode, useLayoutEffect, type ReactNode } from 'react'
import { QueryClient } from './query-client'
import { useLuxoQuery } from './use-query'

describe('useLuxoQuery', () => {
  it.each([
    { cached: false, enabled: true },
    { cached: true, enabled: true },
    { cached: false, enabled: false },
  ])('reads only the new key from the first render (cached=$cached, enabled=$enabled)', async ({ cached, enabled }) => {
    const queryClient = new QueryClient({ gcTime: Infinity })
    if (!enabled) queryClient.setQueryData(['project', 'A'], 'A-data')
    if (cached) queryClient.setQueryData(['project', 'B'], 'B-cache')
    let finish!: (data: string) => void
    const read = vi.fn(() => new Promise<string>(resolve => { finish = resolve }))
    const frames: { data: string | null; loading: boolean; error: Error | null }[] = []
    const { result, rerender } = renderHook((project: string) => {
      const state = useLuxoQuery(read, [], {
        queryKey: ['project', project], queryClient, enabled,
      })
      if (project === 'B') frames.push(state)
      return state
    }, { initialProps: 'A' })
    if (enabled) await act(async () => { finish('A-data') })
    expect(result.current.data).toBe('A-data')

    rerender('B')
    expect(frames[0]).toMatchObject({ data: cached ? 'B-cache' : null, loading: enabled && !cached, error: null })
    expect(result.current).toMatchObject({ data: cached ? 'B-cache' : null, loading: enabled })
    expect(read).toHaveBeenCalledTimes(enabled ? 2 : 0)
    if (enabled) {
      await act(async () => { finish('B-data') })
      expect(result.current).toMatchObject({ data: 'B-data', loading: false, error: null })
    }
    expect(queryClient.getQueryData(['project', 'A'])).toBe('A-data')
  })

  it('keeps a disabled observer idle when another observer is already fetching', () => {
    const queryClient = new QueryClient()
    const queryKey = ['disabled']
    const read = vi.fn(() => new Promise<string>(() => {}))
    const active = renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey }))
    const idle = renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey, enabled: false }))
    expect(active.result.current.loading).toBe(true)
    expect(idle.result.current.loading).toBe(false)
    expect(read).toHaveBeenCalledOnce()
  })

  it('keeps a manual request loading when it starts before subscription', async () => {
    let finish!: (value: string) => void
    const read = vi.fn(() => new Promise<string>(resolve => { finish = resolve }))
    const { result } = renderHook(() => {
      const state = useLuxoQuery(read, [], { enabled: false })
      useLayoutEffect(() => { void state.refetch() }, [state.refetch])
      return state
    })
    expect(result.current.loading).toBe(true)
    await act(async () => { finish('manual') })
    expect(result.current).toMatchObject({ data: 'manual', loading: false })
    expect(read).toHaveBeenCalledOnce()
  })

  it('uses the latest committed query function for a layout refetch of the same key', async () => {
    const read = vi.fn(async (source: string) => source)
    const { result, rerender } = renderHook((source: string) => {
      const state = useLuxoQuery(() => read(source), [], { enabled: false })
      useLayoutEffect(() => {
        if (source === 'new') void state.refetch()
      }, [source, state.refetch])
      return state
    }, { initialProps: 'old' })
    rerender('new')
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(read).toHaveBeenCalledExactlyOnceWith('new')
    expect(result.current.data).toBe('new')
  })

  it('publishes the new source before a child refetches in its layout effect', async () => {
    const read = vi.fn(async (source: string) => source)
    function Child({ refetch, source }: { refetch: () => Promise<void>; source: string }) {
      useLayoutEffect(() => {
        if (source === 'new') void refetch()
      }, [source, refetch])
      return null
    }
    function Parent({ source }: { source: string }) {
      const { data, refetch } = useLuxoQuery(() => read(source), [], { enabled: false })
      return createElement('div', null, data, createElement(Child, { refetch, source }))
    }
    const view = render(createElement(Parent, { source: 'old' }))
    await act(async () => { view.rerender(createElement(Parent, { source: 'new' })) })
    expect(read).toHaveBeenCalledExactlyOnceWith('new')
    expect(view.container.textContent).toBe('new')
  })

  it('does not redirect a committed refetch to a suspended project', async () => {
    const queryClient = new QueryClient({ gcTime: Infinity })
    const suspended = new Promise<void>(() => {})
    const read = vi.fn(async (project: string) => project)
    let attempted = false
    const { result, rerender } = renderHook((project: string) => {
      const state = useLuxoQuery(() => read(project), [], {
        queryClient, queryKey: ['project', project], enabled: false,
      })
      if (project === 'B') {
        attempted = true
        throw suspended
      }
      return state
    }, { initialProps: 'A' })

    await act(async () => { startTransition(() => rerender('B')) })
    expect(attempted).toBe(true)
    await act(async () => { await result.current.refetch() })
    expect(read).toHaveBeenCalledExactlyOnceWith('A')
    expect(queryClient.getQueryData(['project', 'A'])).toBe('A')
    expect(queryClient.getQueryData(['project', 'B'])).toBeUndefined()
  })

  it('reports invalid options and recovers without carrying the error to a valid query', async () => {
    const read = vi.fn(async () => 'valid')
    const { result, rerender } = renderHook((staleTime: number) => useLuxoQuery(read, [], { staleTime }), {
      initialProps: -1,
    })
    expect(result.current.loading).toBe(false)
    expect(result.current.error).toBeInstanceOf(RangeError)
    expect(read).not.toHaveBeenCalled()
    rerender(0)
    await waitFor(() => expect(result.current.data).toBe('valid'))
    expect(result.current.error).toBeNull()
  })

  it('isolates the same key across clients, including a late previous request', async () => {
    const oldClient = new QueryClient({ gcTime: Infinity })
    const newClient = new QueryClient({ gcTime: Infinity })
    const key = ['project', 1]
    oldClient.setQueryData(key, 'old')
    let finishOld!: (data: string) => void
    const oldRead = new Promise<string>(resolve => { finishOld = resolve })
    const frames: (string | null)[] = []
    const { result, rerender } = renderHook((queryClient: QueryClient) => {
      const state = useLuxoQuery(() => queryClient === oldClient ? oldRead : new Promise<string>(() => {}), [], {
        queryKey: key, queryClient,
      })
      if (queryClient === newClient) frames.push(state.data)
      return state
    }, { initialProps: oldClient })
    expect(result.current).toMatchObject({ data: 'old', loading: true })
    rerender(newClient)
    await act(async () => { finishOld('old-late') })
    expect(oldClient.getQueryData(key)).toBe('old-late')
    expect(frames).not.toContain('old')
    expect(result.current).toMatchObject({ data: null, loading: true, error: null })
  })

  it('clears a previous error on the first render of a new hook-local dependency', async () => {
    const failure = new Error('A failed')
    const errors: (Error | null)[] = []
    const { result, rerender } = renderHook((project: string) => {
      const state = useLuxoQuery(() => project === 'A' ? Promise.reject(failure) : new Promise<string>(() => {}), [project])
      if (project === 'B') errors.push(state.error)
      return state
    }, { initialProps: 'A' })
    await waitFor(() => expect(result.current.error).toBe(failure))
    rerender('B')
    expect(errors[0]).toBeNull()
    expect(result.current).toMatchObject({ data: null, loading: true, error: null })
  })

  it('keeps the same structural key visible during refetch and ignores a cancelled response', async () => {
    const queryClient = new QueryClient({ staleTime: Infinity, gcTime: Infinity })
    const queryKey = ['project', { id: 7, region: 'east' }]
    queryClient.setQueryData(queryKey, 'original')
    let finish!: (data: string) => void
    const read = vi.fn(() => new Promise<string>(resolve => { finish = resolve }))
    const { result, rerender } = renderHook(() => useLuxoQuery(read, [], {
      queryKey: ['project', { region: 'east', id: 7 }], queryClient,
    }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(read).not.toHaveBeenCalled()
    let pending!: Promise<void>
    act(() => { pending = result.current.refetch() })
    rerender()
    expect(result.current).toMatchObject({ data: 'original', loading: true })
    act(() => queryClient.cancelQueries({ queryKey }))
    await act(async () => {
      finish('discarded')
      await pending
    })
    expect(read).toHaveBeenCalledOnce()
    expect(result.current).toMatchObject({ data: 'original', loading: false, error: null })
  })

  it('preserves adjacent int64 keys and distinguishes unselected from nullable fields', async () => {
    const maximum = 9223372036854775807n
    const queryClient = new QueryClient({ gcTime: Infinity })
    const queryFn = vi.fn(async (id: bigint) => ({ id, duration: -9223372036854775808n, nullable: null, unloaded: undefined }))
    const { result, unmount } = renderHook(() => ({
      first: useLuxoQuery(() => queryFn(maximum), [], { queryKey: ['metric', maximum], queryClient }),
      second: useLuxoQuery(() => queryFn(maximum - 1n), [], { queryKey: ['metric', maximum - 1n], queryClient }),
    }))

    await waitFor(() => expect(result.current.second.loading).toBe(false))
    expect(result.current.first.data).toEqual({ id: maximum, duration: -9223372036854775808n, nullable: null, unloaded: undefined })
    expect(result.current.second.data?.id).toBe(maximum - 1n)
    expect(queryFn).toHaveBeenCalledTimes(2)
    unmount()
    queryClient.clear()
  })

  it('deduplicates React StrictMode effect replay', async () => {
    const queryFn = vi.fn(() => Promise.resolve('ready'))
    const wrapper = ({ children }: { children: ReactNode }) => createElement(StrictMode, null, children)
    const { result } = renderHook(() => useLuxoQuery(queryFn, []), { wrapper })

    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.data).toBe('ready')
    expect(queryFn).toHaveBeenCalledOnce()
  })

  it('deduplicates explicit query keys across hook consumers', async () => {
    const client = new QueryClient()
    const queryFn = vi.fn(() => Promise.resolve('shared'))
    const { result } = renderHook(() => {
      const first = useLuxoQuery(queryFn, [], { queryKey: ['shared'], queryClient: client })
      const second = useLuxoQuery(queryFn, [], { queryKey: ['shared'], queryClient: client })
      return { first, second }
    })

    await waitFor(() => expect(result.current.second.loading).toBe(false))
    expect(result.current.first.data).toBe('shared')
    expect(result.current.second.data).toBe('shared')
    expect(queryFn).toHaveBeenCalledOnce()
  })

  it.each(['success', 'error', 'cancel'])('shares manual refetch state through %s', async outcome => {
    const queryClient = new QueryClient({ staleTime: Infinity, gcTime: Infinity })
    const queryKey = ['shared', 1]
    queryClient.setQueryData(queryKey, 'cached')
    let finish!: (value: string) => void
    let fail!: (reason: Error) => void
    const read = vi.fn(() => new Promise<string>((resolve, reject) => { finish = resolve; fail = reject }))
    const first = renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey }))
    const second = renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey: ['shared', 1] }))
    const idle = renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey, enabled: false }))
    expect(read).not.toHaveBeenCalled()

    let requested!: Promise<void>
    act(() => { requested = first.result.current.refetch() })
    for (const observer of [first, second]) {
      expect(observer.result.current).toMatchObject({ data: 'cached', loading: true, error: null })
    }
    expect(idle.result.current.loading).toBe(false)

    let joined!: Promise<void>
    act(() => { joined = second.result.current.refetch() })
    expect(read).toHaveBeenCalledOnce()

    const error = new Error('offline')
    if (outcome === 'cancel') {
      act(() => queryClient.cancelQueries({ queryKey, exact: true }))
      expect(first.result.current.loading).toBe(false)
      expect(second.result.current.loading).toBe(false)
    }
    await act(async () => {
      if (outcome === 'error') fail(error)
      else finish('updated')
      await Promise.all([requested, joined])
    })
    for (const observer of [first, second, idle]) {
      expect(observer.result.current).toMatchObject({
        data: outcome === 'success' ? 'updated' : 'cached',
        loading: false,
        error: outcome === 'error' ? error : null,
      })
    }
  })

  it('shows a pending shared refresh on the first render of a new observer', () => {
    const queryClient = new QueryClient({ staleTime: Infinity })
    const queryKey = ['shared']
    queryClient.setQueryData(queryKey, 'cached')
    const read = vi.fn(() => new Promise<string>(() => {}))
    const options = { queryClient, queryKey }
    const first = renderHook(() => useLuxoQuery(read, [], options))
    act(() => { void first.result.current.refetch() })

    const frames: boolean[] = []
    renderHook(() => {
      frames.push(useLuxoQuery(read, [], options).loading)
    })
    expect(frames[0]).toBe(true)
    expect(read).toHaveBeenCalledOnce()
  })

  it('refetches active queries after prefix invalidation', async () => {
    const client = new QueryClient({ gcTime: Infinity })
    const queryFn = vi.fn().mockResolvedValueOnce('old').mockResolvedValueOnce('new')
    const { result } = renderHook(() => useLuxoQuery(queryFn, [], {
      queryKey: ['project', 1],
      queryClient: client,
      staleTime: Infinity,
    }))
    await waitFor(() => expect(result.current.data).toBe('old'))

    act(() => client.invalidateQueries({ queryKey: ['project'] }))
    await waitFor(() => expect(result.current.data).toBe('new'))
    expect(queryFn).toHaveBeenCalledTimes(2)
  })

  it.each([true, false])('keeps disabled observers idle through invalidation (mounted first: %s)', async idleFirst => {
    const queryClient = new QueryClient({ staleTime: Infinity, gcTime: Infinity })
    const queryKey = ['shared', 'disabled']
    queryClient.setQueryData(queryKey, 'cached')
    let resolve!: (value: string) => void
    const read = vi.fn(() => new Promise<string>(done => { resolve = done }))
    const observe = (enabled: boolean) => renderHook(() => useLuxoQuery(read, [], { queryClient, queryKey, enabled }))
    const first = observe(!idleFirst)
    const second = observe(idleFirst)
    const [active, idle] = idleFirst ? [second, first] : [first, second]
    act(() => queryClient.invalidateQueries({ queryKey }))
    expect(read).toHaveBeenCalledOnce()
    expect(active.result.current).toMatchObject({ data: 'cached', loading: true })
    expect(idle.result.current).toMatchObject({ data: 'cached', loading: false })
    await act(async () => { resolve('fresh') })
    expect(idle.result.current).toMatchObject({ data: 'fresh', loading: false })
    let manual!: Promise<void>
    act(() => { manual = idle.result.current.refetch() })
    expect(idle.result.current.loading).toBe(true)
    await act(async () => { resolve('manual'); await manual })
    expect(active.result.current).toMatchObject({ data: 'manual', loading: false })
    expect(idle.result.current).toMatchObject({ data: 'manual', loading: false })
  })

  it('does not execute disabled queries', () => {
    const queryFn = vi.fn(() => Promise.resolve('never'))
    const { result } = renderHook(() => useLuxoQuery(queryFn, [], { enabled: false }))

    expect(result.current.loading).toBe(false)
    expect(queryFn).not.toHaveBeenCalled()
  })

  it('aborts an unobserved request after a real unmount', async () => {
    let signal: AbortSignal | undefined
    const { unmount } = renderHook(() => useLuxoQuery(context => {
      signal = context.signal
      return new Promise<string>(() => {})
    }, []))

    expect(signal?.aborted).toBe(false)
    unmount()
    await act(async () => { await Promise.resolve() })
    expect(signal?.aborted).toBe(true)
  })

  it('leaves loading state after external cancellation', async () => {
    const client = new QueryClient({ gcTime: Infinity })
    const { result } = renderHook(() => useLuxoQuery(
      () => new Promise<string>(() => {}),
      [],
      { queryKey: ['cancelled'], queryClient: client },
    ))
    expect(result.current.loading).toBe(true)

    act(() => client.cancelQueries({ queryKey: ['cancelled'], exact: true }))
    await waitFor(() => expect(result.current.loading).toBe(false))
  })

  it('starts in loading state', () => {
    const queryFn = vi.fn(() => new Promise<string>(() => {})) // never resolves
    const { result } = renderHook(() => useLuxoQuery(queryFn, []))

    expect(result.current.loading).toBe(true)
    expect(result.current.data).toBeNull()
    expect(result.current.error).toBeNull()
  })

  it('transitions from loading to data state', async () => {
    const queryFn = vi.fn(() => Promise.resolve({ id: 1, name: 'Alice' }))
    const { result } = renderHook(() => useLuxoQuery(queryFn, []))

    await waitFor(() => {
      expect(result.current.loading).toBe(false)
    })

    expect(result.current.data).toEqual({ id: 1, name: 'Alice' })
    expect(result.current.error).toBeNull()
  })

  it('handles error state', async () => {
    const queryFn = vi.fn(() => Promise.reject(new Error('fetch failed')))
    const { result } = renderHook(() => useLuxoQuery(queryFn, []))

    await waitFor(() => {
      expect(result.current.loading).toBe(false)
    })

    expect(result.current.data).toBeNull()
    expect(result.current.error).toBeInstanceOf(Error)
    expect(result.current.error!.message).toBe('fetch failed')
  })

  it('handles non-Error rejection', async () => {
    const queryFn = vi.fn(() => Promise.reject('string error'))
    const { result } = renderHook(() => useLuxoQuery(queryFn, []))

    await waitFor(() => {
      expect(result.current.loading).toBe(false)
    })

    expect(result.current.error).toBeInstanceOf(Error)
    expect(result.current.error!.message).toBe('string error')
  })

  it('refetch re-executes query', async () => {
    let callCount = 0
    const queryFn = vi.fn(() => Promise.resolve({ count: ++callCount }))
    const { result } = renderHook(() => useLuxoQuery(queryFn, []))

    await waitFor(() => {
      expect(result.current.loading).toBe(false)
    })
    expect(result.current.data).toEqual({ count: 1 })

    await act(async () => {
      await result.current.refetch()
    })

    expect(result.current.data).toEqual({ count: 2 })
    expect(queryFn).toHaveBeenCalledTimes(2)
  })

  it('re-fetches when deps change', async () => {
    let dep = 1
    const queryFn = vi.fn(() => Promise.resolve({ dep }))

    const { result, rerender } = renderHook(
      ({ d }) => useLuxoQuery(() => queryFn(), [d]),
      { initialProps: { d: 1 } },
    )

    await waitFor(() => {
      expect(result.current.loading).toBe(false)
    })
    expect(queryFn).toHaveBeenCalledTimes(1)

    dep = 2
    rerender({ d: 2 })

    await waitFor(() => {
      expect(queryFn).toHaveBeenCalledTimes(2)
    })
  })
})
