import { createApp, h, nextTick, shallowRef } from 'vue'
import { committed, run, type Model } from './app'

const model = shallowRef<Model>()
let next: () => void
let open: (id: string) => void
createApp({
  setup: () => () => {
    if (!model.value) return null
    const { rows, focused } = model.value
    return h('main', [
      h('button', { id: 'next', onClick: next }, 'Next page'),
      focused && h('article', focused.title + ' / ' + focused.user.name + ' / ' + focused.summary + ' / ' + focused.published),
      h('ul', rows.map(row => h('li', { key: row.id }, [
        h('button', { onClick: () => open(row.id), 'data-row': row.id }, row.title + ' / ' + row.user.name),
      ]))),
    ])
  },
}).mount('#app')

run((value, nextPage, openPost) => {
  next = nextPage
  open = openPost
  model.value = value
  void nextTick(() => committed(value.finished))
})
