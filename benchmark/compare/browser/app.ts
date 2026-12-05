import { detail, list, type Detail, type Post } from './api'

export type Model = { rows: Post[]; focused?: Detail; finished: 'initial' | 'next' | 'detail' }
type View = (model: Model, next: () => void, open: (id: string) => void) => void

export const results: Record<string, { commitMs: number; frameMs?: number }> = {}
const start = { initial: 0, next: 0, detail: 0 }
Object.assign(window, { results, failure: '' })
const fail = (error: unknown) => Object.assign(window, { failure: String(error) })

export function committed(kind: Model['finished']) {
  if (results[kind]) return
  const measurement: (typeof results)[string] = { commitMs: performance.now() - start[kind] }
  results[kind] = measurement
  requestAnimationFrame(() => requestAnimationFrame(() => {
    measurement.frameMs = performance.now() - start[kind]
  }))
}

export function run(render: View) {
  let rows: Post[] = []
  const next = () => {
    start.next = performance.now()
    void list(2).then(value => {
      rows = value
      render({ rows, finished: 'next' }, next, open)
    }).catch(fail)
  }
  const open = (id: string) => {
    start.detail = performance.now()
    void detail(id).then(focused => {
      render({ rows, focused, finished: 'detail' }, next, open)
    }).catch(fail)
  }
  void list(1).then(value => {
    rows = value
    render({ rows, finished: 'initial' }, next, open)
  }).catch(fail)
}
