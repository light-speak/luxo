import { stripTypeScriptTypes } from 'node:module'
import { parse } from '@babel/parser'
import { describe, expect, it } from 'vitest'
import { jsonRequestFields, prepareSelection, type LuxoSchema } from '@luxojs/client'
import { analyzeAndTransform, analyzeVerifiedCalls } from './analyzer'

const schema: LuxoSchema = {
  models: { User: { name: 'User', fields: [
    { id: 1, name: 'id', type: 'Int' },
    { id: 2, name: 'name', type: 'String' },
  ] } },
  apis: {
    getUser: { id: 1, name: 'getUser', module: 'user', returnType: 'User', params: [{ id: 1, name: 'id', type: 'Int' }] },
    me: { id: 2, name: 'me', module: 'user', returnType: 'User' },
    liveUsers: { id: 3, name: 'liveUsers', module: 'user', returnType: 'User', stream: true },
  },
}

type Params = { [jsonRequestFields]?: () => Params; id?: bigint; $select?: string | { text: string } }
type Options = { signal: AbortSignal }
type User = { id: bigint; name: string }

function executable<T>(source: string): T {
  const code = stripTypeScriptTypes(source.replace(/^import .*\n/gm, ''), { mode: 'strip' })
  const fields = /jsonRequestFields as (\w*\$\w+)/.exec(source)?.[1] ?? '$luxoSelectionFields'
  return new Function('$luxoSelectionPrepare', fields, code + '\nreturn view')(prepareSelection, jsonRequestFields) as T
}

describe('spread argument selection', () => {
  it.each([false, true])('materializes only present JSON fields and preserves nulls (prepared=%s)', async prepared => {
    const source = 'async function view(client, input) { const user = await client.getUser(input); return user.name }'
    const run = executable<(client: object, input: object) => Promise<string>>(
      analyzeAndTransform(source, 'present.ts', schema, prepared)!,
    )
    for (const input of [{}, { id: undefined }, { id: null }, { id: 0n }]) {
      const reads: string[] = []
      await run({ getUser(value: Params) {
        const fields = value[jsonRequestFields]!()
        const expected = input.id === undefined ? { $select: 'name' } : { $select: 'name', id: input.id }
        expect(fields).toStrictEqual(expected)
        expect(reads).toEqual(['id', 'selection', 'filters', 'sorters'])
        return { name: 'ok' }
      } }, {
        get id() { reads.push('id'); return input.id },
        get $select() { reads.push('selection'); return undefined },
        get $filters() { reads.push('filters'); return undefined },
        get $sorters() { reads.push('sorters'); return undefined },
      })
    }
  })

  it('forwards own object-method parameters without inventing inherited defaults', async () => {
    const withDefaults: LuxoSchema = { ...schema, apis: {
      lookup: { ...schema.apis.getUser!, name: 'lookup', params: [
        { id: 1, name: 'constructor', type: 'Int', hasDefault: true },
        { id: 2, name: 'toString', type: 'String', hasDefault: true },
      ] },
    } }
    const source = 'async function view(client, arg) { const user = await client.lookup(arg); return user.name }'
    const run = executable<(client: object, arg: object) => Promise<string>>(
      analyzeAndTransform(source, 'method-param.ts', withDefaults, true)!,
    )
    for (const input of [{ constructor: 9n, toString: 'text' }, {}]) {
      await run({ lookup(actual: Record<string, unknown>) {
        for (const key of ['constructor', 'toString'] as const) {
          const own = (item: object) => Object.hasOwn(item, key) ? item[key] : undefined
          expect(own(actual)).toBe(own(input))
          const view = (actual as Params)[jsonRequestFields]!()
          expect(own(view)).toBe(own(input))
          expect(Object.hasOwn(view, key)).toBe(Object.hasOwn(input, key))
        }
        return { name: 'success' }
      } }, input)
    }
  })

  it('forwards only the parameters of each operation in one file', async () => {
    const source = `async function view(client, input) {
      const one = await client.getUser(input)
      const two = await client.me(input)
      return [one.name, two.id]
    }`
    const run = executable<(client: object, input: object) => Promise<unknown>>(
      analyzeAndTransform(source, 'separate.ts', schema, true)!,
    )
    const input = { id: 42n }
    await run({
      getUser(value: Params) { expect((value[jsonRequestFields]?.() ?? value).id).toBe(42n); return { name: 'name' } },
      me(value: Params) { expect(value[jsonRequestFields]?.() ?? value).not.toHaveProperty('id'); return { id: 42n } },
    }, input)
  })

  it.each([false, true])('does not borrow undeclared query getters from a shared class (json=%s)', async json => {
    const lists: LuxoSchema = { ...schema, apis: {
      ...schema.apis,
      byName: { ...schema.apis.getUser!, name: 'byName', id: 4, paginated: true,
        query: { filters: [{ field: 'id', type: 'Int', operators: ['eq'] }] } },
      ordered: { ...schema.apis.getUser!, name: 'ordered', id: 5, paginated: true, query: { sorters: ['id'] } },
    } }
    for (const method of ['getUser', 'byName', 'ordered']) {
      const path = method === 'getUser' ? 'name' : 'items[0].name'
      const source = `async function view(client, input) { const user = await client.${method}(input); return user.${path} }`
      const run = executable<(client: object, input: object) => Promise<unknown>>(
        analyzeAndTransform(source, 'criteria.ts', lists, true)!,
      )
      const reads: string[] = []
      class Shared {
        id = 1n
        get $filters() { reads.push('filters'); return ['by id'] }
        get $sorters() { reads.push('sorters'); return ['ascending'] }
      }
      type Controls = Params & { $filters?: string[]; $sorters?: string[] }
      for (const own of [false, true]) {
        reads.length = 0
        const input = own ? { id: 1n, $filters: ['by id'], $sorters: ['ascending'] } : new Shared()
        await run({ [method](params: Controls) {
          const result = json ? params[jsonRequestFields]!() as Controls : params
          expect(result.$filters).toEqual(own || method === 'byName' ? ['by id'] : undefined)
          expect(result.$sorters).toEqual(own || method === 'ordered' ? ['ascending'] : undefined)
          return method === 'getUser' ? { name: 'result' } : { items: [{ name: 'result' }] }
        } }, input)
        expect(reads).toEqual(own || method === 'getUser' ? [] : [method === 'byName' ? 'filters' : 'sorters'])
      }
    }
  })

  it.each([false, true].flatMap(prepared => [false, true].map(tuple => ({ prepared, tuple }))))
  ('keeps receiver-bound request fields and selection (prepared=$prepared, tuple=$tuple)', async ({ prepared, tuple }) => {
    const source = `async function view(client, input, options) {
      const user = await client.getUser(${tuple ? '...[input]' : 'input'}, options())
      return user.items[0].name
    }`
    const lists: LuxoSchema = { ...schema, apis: {
      getUser: { ...schema.apis.getUser!, paginated: true,
        query: { filters: [{ field: 'id', type: 'Int', operators: ['eq'] }], sorters: ['id'] } },
    } }
    const output = analyzeAndTransform(source, 'class-params.ts', lists, prepared)!
    type Input = Params & { $filters?: readonly string[]; $sorters?: readonly string[] }
    const run = executable<(client: object, input: Input, options: () => Options) => Promise<string>>(output)
    const events: string[] = []
    class Criteria {
      #value = 42n
      get id() { events.push('id'); return this.#value }
      get $filters() { return [String(this.#value)] }
      get $sorters() { return [this.#value > 0 ? 'desc' : 'asc'] }
      get unrelated(): never { throw new Error('not a request parameter') }
    }
    class Manual extends Criteria {
      get $select() { return 'id,name' }
    }
    class Optional extends Criteria {
      get $select(): string | undefined { return undefined }
    }
    const options = { signal: new AbortController().signal }
    for (const input of [Object.freeze(new Criteria()), new Manual(), new Optional(), {
      get id() { events.push('id'); return 42n }, $filters: ['42'], $sorters: ['desc'],
    }]) {
      events.length = 0
      const result = await run({ getUser(actual: Input, provided: Options) {
        events.push('invoke')
        expect(provided).toBe(options)
        // Exercise the JSON projection separately from Binary property reads.
        const fields = (actual[jsonRequestFields]?.() ?? actual) as Input
        expect(fields.id).toBe(42n)
        expect(fields.$filters).toEqual(['42'])
        expect(fields.$sorters).toEqual(['desc'])
        const value = fields.$select
        expect(typeof value === 'string' ? value : value?.text).toBe(input instanceof Manual ? 'id,name' : 'name')
        return { items: [{ name: 'success' }] }
      } }, input, () => { events.push('options'); return options })
      expect(result).toBe('success')
      expect(events).toEqual(['options', 'invoke', 'id'])
      expect(Object.hasOwn(input, '$select')).toBe(false)
    }
  })

  it.each([false, true].flatMap(prepared => [
    '...args', '...args, options()', '...empty, ...args, options()', '...args, ...options()',
  ].map(argumentsSource => ({ prepared, argumentsSource }))))
  ('preserves call evaluation and options: $argumentsSource (prepared=$prepared)', async ({ prepared, argumentsSource }) => {
    const source = `async function view(client, args, empty, options) {
      const user = await client.getUser(${argumentsSource}); return user.name
    }`
    const result = analyzeAndTransform(source, 'spread.ts', schema, prepared)
    expect(result).not.toBeNull()
    const run = executable<(client: object, args: Iterable<unknown>, empty: [], options: () => unknown) => Promise<string>>(result!)
    const events: string[] = []
    const options = { signal: new AbortController().signal }
    const tupleHasOptions = argumentsSource === '...args'
    const params: Params = { id: 9007199254740993n }
    const args = { *[Symbol.iterator]() {
      events.push('iterate'); yield params
      if (tupleHasOptions) yield options
      events.push('exhausted')
    } }
    const client = { get getUser() {
      events.push('callee')
      return async function(this: object, actual: Params, actualOptions: Options) {
        expect(this).toBe(client)
        expect(actual.id).toBe(params.id)
        expect(actualOptions).toBe(options)
        const selected = actual.$select
        expect(typeof selected === 'string' ? selected : selected?.text).toBe('name')
        events.push('invoke'); return { id: params.id!, name: 'selected' }
      }
    } }
    const optionsValue = () => { events.push('options'); return argumentsSource.endsWith('...options()') ? [options] : options }
    expect(await run(client, args, [], optionsValue)).toBe('selected')
    expect(events).toEqual(['callee', 'iterate', 'exhausted', ...(tupleHasOptions ? [] : ['options']), 'invoke'])
    expect(params).toEqual({ id: 9007199254740993n })
  })

  it.each([false, true])('preserves an explicit selection inside a tuple (prepared=%s)', async prepared => {
    const source = 'async function view(client, args) { const user = await client.getUser(...args); return user.name }'
    const output = analyzeAndTransform(source, 'manual.ts', schema, prepared)
    const run = executable<(client: object, args: readonly [Params, Options]) => Promise<string>>(output!)
    const params = { id: 42n, $select: 'id' }
    const options = { signal: new AbortController().signal }
    expect(await run({ async getUser(actual: Params, actualOptions: Options) {
      expect(actual[jsonRequestFields]?.() ?? actual).toEqual(params); expect(actualOptions).toBe(options)
      return { id: 42n, name: 'manual' }
    } }, [params, options])).toBe('manual')
  })

  it.each(['...args', '...empty, ...args', '...args, /* keep 中文 */'])('handles an empty argument tuple: %s', async argumentsSource => {
    const source = `async function view(client, args, empty) { const user = await client.me(${argumentsSource}); return user.name }`
    const output = analyzeAndTransform(source, 'empty.ts', schema, true)
    const run = executable<(client: object, args: [], empty: []) => Promise<string>>(output!)
    expect(await run({ async me(params: Params) {
      expect(typeof params.$select === 'object' && params.$select.text).toBe('name')
      return { id: 42n, name: 'empty' }
    } }, [], [])).toBe('empty')
    if (argumentsSource.includes('keep')) expect(output).toContain('/* keep 中文 */')
  })

  it('keeps stream callbacks and observer positions intact', async () => {
    const source = 'async function view(client, args) { return await client.subscribeLiveUsers(...args) }'
    const output = analyzeAndTransform(source, 'stream.ts', schema, true)
    expect(output).not.toBeNull()
    const run = executable<(client: object, args: readonly [Params, (user: User) => void, object]) => Promise<() => void>>(output!)
    const values: User[] = []
    const onData = (user: User) => { values.push(user) }
    const observer = { onComplete() {} }
    const cancel = () => {}
    expect(await run({ async subscribeLiveUsers(params: Params, actualData: typeof onData, actualObserver: object) {
      expect(params.$select).toBeDefined()
      expect(actualData).toBe(onData); expect(actualObserver).toBe(observer)
      actualData({ id: 42n, name: 'event' }); return cancel
    } }, [{}, onData, observer])).toBe(cancel)
    expect(values).toEqual([{ id: 42n, name: 'event' }])
  })

  it('retains nested selection edits inside the spread expression', async () => {
    const source = `async function view(client) {
      const user = await client.getUser(...await (async () => {
        const seed = await client.getUser({ id: 42n }); return [{ id: seed.id }]
      })()); return user.name
    }`
    const output = analyzeAndTransform(source, 'nested-spread.ts', schema, true)
    const run = executable<(client: object) => Promise<string>>(output!)
    const selections: string[] = []
    expect(await run({ async getUser(params: Params) {
      const selected = params.$select
      selections.push(typeof selected === 'string' ? selected : selected!.text)
      return { id: params.id!, name: 'nested' }
    } })).toBe('nested')
    expect(selections).toEqual(['id', 'name'])
  })

  it('leaves an ordinary same-name spread call unchanged after identity verification', async () => {
    const source = 'const user = await ordinary.getUser(...args); consume(user.name)'
    expect(await analyzeVerifiedCalls(source, 'ordinary.ts', schema, async () => new Set())).toBeNull()
  })

  it('emits one helper and keeps directives and TSX syntax valid', () => {
    const source = `#!/usr/bin/env node
"use client";
async function view(client, args) {
  const first = await client.getUser(...args)
  const second = await client.getUser(...args)
  return <div>{first.id}{second.name}</div>
}`
    const output = analyzeAndTransform(source, 'component.tsx', schema, true)!
    expect(() => parse(output, { sourceType: 'module', plugins: ['typescript', 'jsx'] })).not.toThrow()
    expect(output.startsWith('#!/usr/bin/env node\n"use client";')).toBe(true)
    expect(output.match(/function \$luxoSelectionArgs</g)).toHaveLength(1)
    expect(output).toContain('Prepare("id")')
    expect(output).toContain('Prepare("name")')
  })

  it('avoids collisions with source helper names', async () => {
    const source = `const $luxoSelectionArgs = 'source';
async function view(client, args) { const user = await client.getUser(...args); return [user.name, $luxoSelectionArgs] }`
    const output = analyzeAndTransform(source, 'collision.ts', schema)!
    expect(output).toContain('function $luxoSelection_Args<')
    const run = executable<(client: object, args: readonly [Params]) => Promise<string[]>>(output)
    expect(await run({ async getUser(params: Params) {
      expect(params.$select).toBe('name'); return { id: 1n, name: 'result' }
    } }, [{ id: 1n }])).toEqual(['result', 'source'])
  })

  it('propagates iterator failures without invoking the SDK', async () => {
    const source = 'async function view(client, args) { const user = await client.getUser(...args); return user.name }'
    const output = analyzeAndTransform(source, 'iterator.ts', schema)!
    const run = executable<(client: object, args: Iterable<Params>) => Promise<string>>(output)
    const failure = new Error('iterator failed')
    let called = false
    const args = { *[Symbol.iterator](): Generator<Params> { throw failure } }
    await expect(run({ getUser() { called = true } }, args)).rejects.toBe(failure)
    expect(called).toBe(false)
  })
})
