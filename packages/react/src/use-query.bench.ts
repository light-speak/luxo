// @vitest-environment jsdom

import { act, renderHook } from '@testing-library/react'
import { expect, test } from 'vitest'
import { QueryClient } from './query-client'
import { useLuxoQuery } from './use-query'

// Keep both records fresh so this measures renders and subscription changes without I/O.
test('render cached useLuxoQuery results', async ({ bench }) => {
  const queryClient = new QueryClient({ gcTime: Infinity, staleTime: Infinity })
  const key = (id: number) => ['project', { id, filter: 'open' }]
  queryClient.setQueryData(key(0), 'A')
  queryClient.setQueryData(key(1), 'B')
  let reads = 0
  const { result, rerender, unmount } = renderHook((id: number) => useLuxoQuery(
    async () => { reads++; return 'uncached' },
    [], { queryKey: key(id), queryClient },
  ), { initialProps: 0 })
  let id = 0
  try {
    await bench('same structural key', () => rerender(0)).run()
    await bench('switch cached projects', () => {
      id = 1 - id
      rerender(id)
    }).run()
    expect(reads).toBe(0)
    expect(result.current.data).toBe(id === 0 ? 'A' : 'B')
  } finally {
    unmount()
    queryClient.clear()
  }
})

test('refresh a populated query shared by two components', async ({ bench }) => {
  const queryClient = new QueryClient({ staleTime: Infinity, gcTime: Infinity })
  const queryKey = ['project', 1, { range: '1h' }]
  let reads = 0
  queryClient.setQueryData(queryKey, 0)
  const read = async () => ++reads
  const useProject = () => useLuxoQuery(read, [], { queryKey, queryClient })
  const first = renderHook(useProject)
  const second = renderHook(useProject)
  try {
    await bench('shared manual refresh', async () => {
      await act(async () => { await first.result.current.refetch() })
    }).run()
    expect(reads).toBeGreaterThan(0)
    for (const hook of [first, second]) {
      expect(hook.result.current).toMatchObject({ data: reads, loading: false, error: null })
    }
  } finally {
    first.unmount()
    second.unmount()
    queryClient.clear()
  }
})
