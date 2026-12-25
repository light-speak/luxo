import { useInsertionEffect, useMemo, useRef, useSyncExternalStore } from 'react'
import { hashQueryKey, type QueryClient, type QueryFunction, type QueryKey } from './query-client'
import { useQueryClient } from './provider'

export interface UseLuxoQueryResult<T> {
  data: T | null
  loading: boolean
  error: Error | null
  refetch: () => Promise<void>
}

export interface UseLuxoQueryOptions {
  queryKey?: QueryKey
  queryClient?: QueryClient
  enabled?: boolean
  staleTime?: number
  gcTime?: number
}

let nextHookID = 0

function dependenciesEqual(previous: readonly unknown[], next: readonly unknown[]): boolean {
  return previous.length === next.length && previous.every((value, index) => Object.is(value, next[index]))
}

type QuerySnapshot<T> = Omit<UseLuxoQueryResult<T>, 'refetch'>

function readSnapshot<T>(client: QueryClient, key: QueryKey, mode: 'initial' | 'idle' | 'current'): QuerySnapshot<T> {
  const state = client.getQueryState<T>(key)
  return {
    data: state.data ?? null,
    error: state.error ?? null,
    loading: mode === 'current' ? state.isFetching : mode === 'initial' && (state.isFetching || !state.hasData),
  }
}

// Keep each subscription, its in-flight work and its snapshot bound to one cache identity.
function createQueryStore<T>(
  queryClient: QueryClient, queryKey: QueryKey, queryFn: QueryFunction<T>,
  enabled: boolean, staleTime?: number, gcTime?: number,
) {
  let notify: (() => void) | undefined
  let snapshot = readSnapshot<T>(queryClient, queryKey, enabled ? 'initial' : 'idle')

  function sync(next = readSnapshot<T>(queryClient, queryKey, 'current')) {
    if (Object.is(next.data, snapshot.data) && next.error === snapshot.error && next.loading === snapshot.loading) return
    snapshot = next
    notify?.()
  }

  async function execute(force = false) {
    const previous = snapshot
    let request: Promise<T>
    try {
      request = queryClient.fetchQuery({ queryKey, queryFn, staleTime, gcTime, force })
    } catch (error) {
      // Invalid options fail before QueryClient can publish an event.
      sync({ ...snapshot, loading: false, error: error instanceof Error ? error : new Error(String(error)) })
      return
    }
    if (snapshot === previous) sync()
    // Only QueryClient knows whether a response survived cancellation or invalidation.
    // Its events publish both accepted results and errors, including shared requests.
    try { await request } catch { /* Reported through the store. */ }
  }

  function subscribe(listener: () => void) {
    notify = listener
    const unsubscribe = queryClient.subscribe(queryKey, event => {
      if (enabled && event.type === 'invalidated') void execute()
      else if (enabled) sync()
      else if (event.type !== 'fetching') sync(readSnapshot<T>(queryClient, queryKey, 'idle'))
    })
    if (enabled) void execute()
    // A layout effect can start a manual read before the subscription is installed.
    else sync(readSnapshot<T>(queryClient, queryKey, snapshot.loading ? 'current' : 'idle'))
    return () => {
      notify = undefined
      unsubscribe()
    }
  }

  return {
    subscribe,
    getSnapshot: () => snapshot,
    refetch: () => execute(true),
    setQueryFn: (next: QueryFunction<T>) => { queryFn = next },
  }
}

/**
 * React hook for Luxo API queries.
 * Works with generated clients from @luxojs/vite-plugin; use explicit selections
 * across hook callbacks where downstream field usage cannot be inferred.
 *
 * @example
 * ```tsx
 * const { data: user, loading } = useLuxoQuery(
 *   ({ signal }) => client.getUser({ id: 1n, $select: 'name' }, { signal }),
 *   [1n],
 * )
 * return <div>{user?.name}</div>
 * ```
 */
export function useLuxoQuery<T>(
  queryFn: QueryFunction<T>,
  deps: unknown[] = [],
  options: UseLuxoQueryOptions = {},
): UseLuxoQueryResult<T> {
  const contextClient = useQueryClient()
  const queryClient = options.queryClient ?? contextClient
  const enabled = options.enabled ?? true
  const hookID = useRef(0)
  if (hookID.current === 0) hookID.current = ++nextHookID
  const dependencyState = useRef({ values: deps as readonly unknown[], generation: 0 })
  if (!dependenciesEqual(dependencyState.current.values, deps)) {
    dependencyState.current = { values: deps, generation: dependencyState.current.generation + 1 }
  }
  const queryKey = options.queryKey ?? ['@luxo/hook', hookID.current, dependencyState.current.generation]
  const queryHash = hashQueryKey(queryKey)
  const store = useMemo(
    () => createQueryStore(queryClient, queryKey, queryFn, enabled, options.staleTime, options.gcTime),
    [queryClient, queryHash, enabled, options.staleTime, options.gcTime],
  )
  // Publish only the callback after React commits to this render, before a child
  // layout effect can refetch. This must not notify listeners or start a read.
  useInsertionEffect(() => { store.setQueryFn(queryFn) }, [store, queryFn])
  const { data, loading, error } = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot)
  return { data, loading, error, refetch: store.refetch }
}
