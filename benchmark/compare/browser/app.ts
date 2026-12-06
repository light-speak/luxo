import { detail, list, type Detail, type Post } from './api'

export type Model = { rows: Post[]; focused?: Detail; finished: 'initial' | 'next' | 'detail' }
type View = (model: Model, next: () => void, open: (id: string) => void) => void
type Phase = Model['finished']
type APITiming = { apiStartedMs: number; dataReadyMs: number }
type PhaseTiming = APITiming & { commitMs: number; frameMs?: number }

export const results: Partial<Record<Phase, PhaseTiming>> = {}
const start = { initial: 0, next: 0, detail: 0 }
const apiTiming: Partial<Record<Phase, APITiming>> = {}
Object.assign(window, { results, failure: '' })
const fail = (error: unknown) => Object.assign(window, { failure: String(error) })

async function load<T>(phase: Phase, request: () => Promise<T>): Promise<T> {
  const apiStartedMs = performance.now()
  const value = await request()
  apiTiming[phase] = { apiStartedMs, dataReadyMs: performance.now() }
  return value
}

export function committed(kind: Phase) {
  if (results[kind]) return
  const timing = apiTiming[kind]
  if (!timing) throw new Error('Missing API timing for ' + kind)
  const measurement: PhaseTiming = { ...timing, commitMs: performance.now() - start[kind] }
  results[kind] = measurement
  requestAnimationFrame(() => requestAnimationFrame(() => {
    measurement.frameMs = performance.now() - start[kind]
  }))
}

export function run(render: View) {
  let rows: Post[] = []
  const next = () => {
    start.next = performance.now()
    void load('next', () => list(2)).then(value => {
      rows = value
      render({ rows, finished: 'next' }, next, open)
    }).catch(fail)
  }
  const open = (id: string) => {
    start.detail = performance.now()
    void load('detail', () => detail(id)).then(focused => {
      render({ rows, focused, finished: 'detail' }, next, open)
    }).catch(fail)
  }
  void load('initial', () => list(1)).then(value => {
    rows = value
    render({ rows, finished: 'initial' }, next, open)
  }).catch(fail)
}
