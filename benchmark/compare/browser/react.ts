import { createElement as h, useLayoutEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { committed, run, type Model } from './app'

const root = createRoot(document.getElementById('app')!)

type Props = { model: Model; next: () => void; open: (id: string) => void }

function App({ model, next, open }: Props) {
  const { rows, focused, finished } = model
  useLayoutEffect(() => committed(finished), [finished])
  return h('main', null,
    h('button', { id: 'next', onClick: next }, 'Next page'),
    focused && h('article', null, focused.title + ' / ' + focused.user.name + ' / ' + focused.summary + ' / ' + focused.published),
    h('ul', null, rows.map(row => h('li', { key: row.id },
      h('button', { onClick: () => open(row.id), 'data-row': row.id }, row.title + ' / ' + row.user.name)))))
}
run((model, next, open) => root.render(h(App, { model, next, open })))
