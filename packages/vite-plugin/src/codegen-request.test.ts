import { describe, expect, it, vi } from 'vitest'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'
import { resolve } from 'node:path'
import * as runtime from '@luxojs/client'
import type { LuxoAPI, LuxoSchema, GeneratedRequest } from '@luxojs/client'
import { encodeBinaryBody } from '@luxojs/client'
import { generateTypes } from './codegen'
import { analyzeAndTransform } from './analyzer'
import { genRequests } from './codegen-request'

function compile(schema: LuxoSchema): new (params: Record<string, unknown>) => GeneratedRequest {
  const source = genRequests(schema, name => name)
    .replace(/^import .*\n/gm, '').replace(/export class /g, 'class ')
  const js = stripTypeScriptTypes(source)
  const names = ['GeneratedRequest', 'readRequestControl', 'Encoder', 'enumRawValue', 'stringFromJSON', 'booleanFromJSON', 'encodeJSONParam', 'utf8Length'] as const
  // Only the test executes generated source dynamically.
  return new Function(...names, `${js}\nreturn $saveRequest`)(...names.map(name => runtime[name])) as
    new (params: Record<string, unknown>) => GeneratedRequest
}

function compileStatic(schema: LuxoSchema): runtime.RequestEncoder<Record<string, unknown>> {
  const source = genRequests(schema, name => name, true)
    .replace(/^import .*\n/gm, '').replace(/export const /g, 'const ')
  const names = ['Encoder', 'enumRawValue', 'stringFromJSON', 'booleanFromJSON', 'encodeJSONParam', 'utf8Length'] as const
  return new Function(...names, `${stripTypeScriptTypes(source)}\nreturn $saveRequest`)(...names.map(name => runtime[name])) as runtime.RequestEncoder<Record<string, unknown>>
}

function prototypeInputSchema(): LuxoSchema {
  const defaults = [{ id: 2, name: 'constructor', type: 'Int', hasDefault: true },
    { id: 3, name: 'toString', type: 'String', nullable: true, hasDefault: true }]
  return {
    models: {}, types: { Item: { name: 'Item', fields: [{ id: 1, name: 'count', type: 'Int' }, ...defaults] } },
    sealeds: { Op: { name: 'Op', variants: [{ id: 1, name: 'Edit', fields: defaults }] } },
    apis: {
      save: { id: 7, name: 'save', module: 'test', returnType: 'Item', params: [
        { id: 1, name: 'input', type: 'Model', typeName: 'Item' },
        ...defaults, { id: 4, name: 'op', type: 'Sealed', typeName: 'Op' },
      ] },
      observe: { id: 8, name: 'observe', module: 'test', returnType: 'Int', stream: true, params: defaults },
      strict: { id: 9, name: 'strict', module: 'test', returnType: 'Int',
        params: defaults.map(field => ({ ...field, hasDefault: false })) },
    },
  }
}

function strictSchemas(): Record<string, LuxoSchema> {
  const health = { id: 1, name: 'health', module: 'test', returnType: 'Int' }
  const save = { ...health, id: 2, name: 'save', params: [{ id: 1, name: 'id', type: 'Int' }] }
  const models = { Item: { name: 'Item', fields: [{ id: 1, name: 'score', type: 'Int' }] } }
  const page = { module: 'test', paginated: true, returnType: 'Item', returnList: true, params: [
    { id: 1, name: 'page', type: 'Int' }, { id: 2, name: 'pageSize', type: 'Int' },
  ] }
  const filters: NonNullable<LuxoAPI['query']>['filters'] = [{ field: 'score', type: 'Int', operators: ['eq'] }]
  const filter = { ...page, id: 3, name: 'filter', query: { filters, sorters: [] } }
  const sort = { ...page, id: 4, name: 'sort', query: { filters: [], sorters: ['score'] } }
  const fixture = new URL('../../../pkg/lux/codec/testdata/sealed-v1.json', import.meta.url)
  return {
    prototypeInputs: prototypeInputSchema(),
    filterOnly: { models, apis: { filter } },
    sortOnly: { models, apis: { sort } },
    controls: { models, apis: {
      save, filter, sort, custom: { ...page, id: 5, name: 'custom' },
      both: { ...page, id: 6, name: 'both', query: { filters, sorters: sort.query.sorters } },
    } },
    empty: { models: {}, apis: { health } },
    scalar: { models: {}, apis: { save } },
    mixed: { models: {}, apis: { health, save } },
    internal: { models: {}, apis: { health: { ...health, internal: true } } },
    stream: { models: {}, apis: { health: { ...health, stream: true } } },
    sealed: (JSON.parse(readFileSync(fixture, 'utf8')) as { schema: LuxoSchema }).schema,
    output: {
      models: {
        Blank: { name: 'Blank', fields: [] },
        Audit: { name: 'Audit', fields: [{ id: 1, name: 'at', type: 'DateTime' }] },
      },
      apis: { health: { ...health, returnType: 'Blank' }, save: { ...save, returnType: 'Audit' } },
    },
    sealedOutput: {
      models: {}, apis: { health: { ...health, returnType: 'Event' } },
      sealeds: { Event: { name: 'Event', variants: [
        { id: 1, name: 'Log', fields: [{ id: 1, name: 'lines', type: 'JSON', isList: true }] },
      ] } },
    },
    aliases: { models: {}, apis: { GeneratedRequest: { ...health, name: 'GeneratedRequest',
      params: [{ id: 1, name: 'enumRawValue', type: 'Int' }, { id: 2, name: 'utf8Length', type: 'String' }],
    } } },
    input: {
      models: {}, types: { Item: { name: 'Item', fields: [] } },
      sealeds: { Op: { name: 'Op', variants: [
        { id: 1, name: 'Clear', fields: [] }, { id: 2, name: 'Set', fields: save.params },
      ] } },
      apis: { save: { ...save, params: [
        { id: 1, name: 'op', type: 'Sealed', typeName: 'Op' },
        { id: 2, name: 'item', type: 'Model', typeName: 'Item' },
        { id: 3, name: 'id', type: 'UUID' }, { id: 4, name: 'time', type: 'DateTime' },
      ] } },
    },
  }
}

describe('generated parameter writers', () => {
  it.each([true, false])('encodes only provided prototype-named arguments (static=%s)', staticRequest => {
    const schema = prototypeInputSchema()
    const codec = compileStatic(schema), Request = compile(schema)
    for (const sample of [
      { args: { input: { count: 0n }, op: { $case: 'Edit' } },
        bytes: [1, 4, 0, 1, 0, 0, 4, 4, 1, 2, 0, 0],
        json: ',"input":{"count":0},"op":{"Edit":{}}' },
      { args: { input: { count: 0n, constructor: 0n, toString: null }, constructor: 0n, toString: null,
        op: { $case: 'Edit', constructor: 0n, toString: null } },
        bytes: [1, 8, 0, 1, 0, 2, 0, 3, 0, 0, 2, 0, 3, 0, 4, 8, 1, 6, 0, 2, 0, 3, 0, 0],
        json: ',"input":{"count":0,"constructor":0,"toString":null},"constructor":0,"toString":null,"op":{"Edit":{"constructor":0,"toString":null}}' },
    ]) {
      const enc = new runtime.Encoder(), writer = new runtime.JSONRequestWriter()
      if (staticRequest) {
        codec.writeParameters(enc, sample.args)
        codec.writeJSONParameters!(writer, sample.args)
      } else {
        const request = new Request(sample.args)
        request.writeParameters(enc)
        request.writeJSONParameters!(writer)
      }
      expect(Array.from(enc.bytes())).toEqual(sample.bytes)
      expect(writer.toString()).toBe(sample.json)
    }
  })

  it.each([true, false])('rejects own functions before dispatch even without a sealed input (static=%s)', async staticRequest => {
    const schema = prototypeInputSchema()
    const save = schema.apis.save
    save.params = save.params!.filter(field => field.type !== 'Sealed')
    const codec = compileStatic(schema), Request = compile(schema)
    const values: Record<string, unknown>[] = [
      { input: { count: 0n }, constructor: Object },
      { input: { count: 0n, toString: Object.prototype.toString } },
    ]
    const fetch = vi.spyOn(globalThis, 'fetch').mockRejectedValue(new Error('unexpected HTTP request'))
    try {
      const transport = new runtime.FetchTransport('http://localhost/api')
      transport.setSchema({ save: { id: save.id } })
      for (const mode of ['json', 'binary'] as const) {
        transport.setMode(mode)
        for (const args of values) {
          const pending = staticRequest ? transport.callGenerated('save', codec, args) : transport.call('save', new Request(args))
          await expect(pending).rejects.toThrow(mode === 'json' ? /constructor|toString/ : TypeError)
        }
      }
      expect(fetch).not.toHaveBeenCalled()
    } finally {
      fetch.mockRestore()
    }
  })

  it.each(['static', 'class'])('reads each input once when sizing and encoding %s requests', (mode) => {
    const fields = [{ id: 1, name: 'text', type: 'String' },
      { id: 2, name: 'constructor', type: 'Int', hasDefault: true }]
    const schema: LuxoSchema = {
      models: {}, types: { Item: { name: 'Item', fields } },
      sealeds: { Op: { name: 'Op', variants: [{ id: 1, name: 'Edit', fields }] } },
      apis: { save: { id: 7, name: 'save', module: 'test', params: [
        { id: 1, name: 'item', type: 'Model', typeName: 'Item' },
        { id: 2, name: 'op', type: 'Sealed', typeName: 'Op' },
      ] } },
    }
    const codec = compileStatic(schema), Request = compile(schema)
    const expected = new runtime.Encoder()
    codec.writeParameters(expected, { item: { text: 'A', constructor: undefined }, op: { $case: 'Edit', text: 'B', constructor: undefined } })
    for (const json of [false, true]) {
      const reads = [0, 0, 0, 0]
      const args = {
        get item() { reads[0]++; return { get text() { return ++reads[1] === 1 ? 'A' : 'changed' } } },
        get op() { reads[2]++; return { $case: 'Edit', get text() { return ++reads[3] === 1 ? 'B' : 'changed' } } },
      }
      if (json) {
        const writer = new runtime.JSONRequestWriter()
        if (mode === 'static') codec.writeJSONParameters!(writer, args)
        else new Request(args).writeJSONParameters!(writer)
        expect(writer.toString()).toBe(',"item":{"text":"A"},"op":{"Edit":{"text":"B"}}')
      } else {
        const enc = new runtime.Encoder()
        if (mode === 'static') codec.writeParameters(enc, args)
        else new Request(args).writeParameters(enc)
        expect(enc.bytes()).toEqual(expected.bytes())
      }
      expect(reads).toEqual([1, 1, 1, 1])
    }
  })

  it('keeps nested defaults optional, explicit values on the wire, and selected outputs independent', async () => {
    const fields = [
      { id: 1, name: 'encoder', type: 'Int', nullable: true },
      { id: 2, name: 'value', type: 'Int', hasDefault: true },
      { id: 3, name: 'states', type: 'Enum', typeName: 'State', isList: true, nullable: true, hasDefault: true },
      { id: 4, name: 'kind', type: 'Enum', typeName: 'State', hasDefault: true },
      { id: 5, name: 'constructor', type: 'Int', hasDefault: true },
    ]
    const params = [{ id: 1, name: 'input', type: 'Model', typeName: 'Input' }]
    const schema: LuxoSchema = { models: {}, types: {
      Input: { name: 'Input', fields, usage: 'inputOutput' },
      InputInput: { name: 'InputInput', fields: [], usage: 'output' },
      Unused: { name: 'Unused', fields, usage: 'unused' },
    }, enums: { State: { name: 'State', values: ['OPEN'] } },
    apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Input', params } } }
    const Request = compile(schema), codec = compileStatic(schema)
    const cases = [
      { input: { encoder: null }, bytes: [1, 4, 0, 1, 0, 0] },
      { input: { encoder: 0n, value: 0n, states: null }, bytes: [1, 9, 0, 1, 1, 0, 2, 0, 3, 0, 0] },
      { input: { encoder: null, states: [] }, bytes: [1, 7, 0, 1, 0, 3, 1, 0, 0] },
      { input: { encoder: null, states: ['OPEN'], kind: 'OPEN' },
        bytes: [1, 18, 4, 1, 0, 3, 1, 1, 4, 79, 80, 69, 78, 4, 4, 79, 80, 69, 78, 0] },
    ]
    for (const { input, bytes } of cases) {
      const wrapped = new runtime.Encoder(), staticWriter = new runtime.Encoder()
      new Request({ input }).writeParameters(wrapped)
      codec.writeParameters(staticWriter, { input })
      expect(Array.from(wrapped.bytes())).toEqual(bytes)
      expect(Array.from(staticWriter.bytes())).toEqual(bytes)
    }
    expect(() => codec.writeParameters(new runtime.Encoder(), { input: {} })).toThrow('encoder')
    expect(() => codec.writeParameters(new runtime.Encoder(), { input: { encoder: null, value: null } })).toThrow('value')
    mkdirSync('.tmp', { recursive: true })
    const directory = mkdtempSync(resolve('.tmp/request-defaults-'))
    try {
      await generateTypes(schema, directory)
      const types = readFileSync(resolve(directory, 'types.ts'), 'utf8')
      expect(types).toContain('export interface LuxoInputInput')
      expect(types).toContain('  encoder: bigint | null')
      expect(types).toContain('  value?: bigint')
      expect(types).toContain('  states?: State[] | null')
      expect(types).toContain('  value: true extends Selection ? Selected<bigint> : bigint')
      expect(types).not.toContain('interface Unused')
    } finally {
      rmSync(directory, { recursive: true })
    }
  })

  it('preserves model input omissions governed by the server', () => {
    const schema: LuxoSchema = { models: { Input: { name: 'Input', fields: [
      { id: 1, name: 'serverField', type: 'Int' },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', params: [
      { id: 1, name: 'input', type: 'Model', typeName: 'Input' },
    ] } } }
    const encoder = new runtime.Encoder()
    compileStatic(schema).writeParameters(encoder, { input: {} })
    expect(Array.from(encoder.bytes())).toEqual([1, 2, 0, 0])
  })

  it('compiles generated SDKs with unused locals and parameters checked in both request modes', async () => {
    const schemas = strictSchemas()
    mkdirSync('.tmp', { recursive: true })
    const directory = mkdtempSync(resolve('.tmp/request-'))
    try {
      for (const mode of ['default', 'class']) {
        for (const [name, schema] of Object.entries(schemas)) {
          const target = resolve(directory, mode, name)
          await generateTypes(schema, target, mode === 'default' ? undefined : { staticRequests: false })
          if (name === 'controls') writeFileSync(resolve(target, 'consumer.ts'), `import type { LuxoClient } from './client.js'
import { $customRequest, $saveRequest, $filterRequest, $sortRequest, $bothRequest } from './requests.js'
declare const client: LuxoClient
client.custom({ page: 2n })
client.filter({ $filters: [] })
client.sort({ $sorters: [] })
client.both({ $filters: [], $sorters: [] })
// @ts-expect-error Pagination does not grant filters.
client.custom({ page: 1n, $filters: [] })
// @ts-expect-error Pagination does not grant sorting.
client.custom({ $sorters: [] })
// @ts-expect-error Filter-only route.
client.filter({ $sorters: [] })
// @ts-expect-error Sort-only route.
client.sort({ $filters: [] })
type Input<T> = T extends { writeParameters: (encoder: never, values: infer V) => void }
  ? NonNullable<V> : T extends new (values?: infer V) => unknown ? NonNullable<V> : never
const both: Input<typeof $bothRequest> = { $filters: [], $sorters: [] }
export { both }
// @ts-expect-error A custom request has no filters.
export const custom: Input<typeof $customRequest> = { $filters: [] }
// @ts-expect-error A mutation does not accept sorting.
export const save: Input<typeof $saveRequest> = { id: 2n, $sorters: [] }
// @ts-expect-error An empty sorter list in the Schema grants no sort control.
export const filter: Input<typeof $filterRequest> = { $sorters: [] }
// @ts-expect-error An empty filter list in the Schema grants no filter control.
export const sort: Input<typeof $sortRequest> = { $filters: [] }
`)
          if (name === 'output') writeFileSync(resolve(target, 'consumer.ts'), `import type { Blank } from './types.js'
export type BothSelections = [Blank<true>, Blank<false>]
`)
          if (name === 'sealed') writeFileSync(resolve(target, 'consumer.ts'), `import type { EmptyOutcome, Outcome$Pending$3 } from './types.js'
export type BothSelections = [EmptyOutcome<true>, EmptyOutcome<false>, Outcome$Pending$3<true>, Outcome$Pending$3<false>]
`)
          if (name === 'prototypeInputs') writeFileSync(resolve(target, 'consumer.ts'), `import type { LuxoClient } from './client.js'
import type { ItemInput, Op } from './types.js'
declare const client: LuxoClient
const input: ItemInput = { count: 0n }
const op: Op = { $case: 'Edit' }
client.save({ input, op }).then(item => {
  const fields: [bigint, string | null] = [item.constructor, item.toString]
  return fields
})
client.save({ input: { count: 0n, constructor: 0n, toString: null }, op: { $case: 'Edit', constructor: 0n }, constructor: 0n, toString: null })
client.subscribeObserve({}, () => {})
client.strict({ constructor: 0n, toString: null })
// @ts-expect-error Required fields retain their value type.
client.strict({ constructor: Object, toString: null })
// @ts-expect-error Required fields cannot be omitted.
client.strict({ toString: null })
// @ts-expect-error An optional parameter still rejects an incompatible value.
client.save({ input, op, constructor: '0' })
// @ts-expect-error Nested inputs still require their mandatory fields.
client.save({ input: {}, op })
// @ts-expect-error An optional nested field still rejects an incompatible value.
client.save({ input: { count: 0n, toString: 1n }, op })
// @ts-expect-error Sealed payload fields reject incompatible values.
client.save({ input, op: { $case: 'Edit', constructor: '0' } })
`)
          if (name === 'empty') writeFileSync(resolve(target, 'consumer.ts'), `import { Encoder } from '@luxojs/client'
import { $healthRequest } from './requests.js'
${mode === 'default' ? '$healthRequest.writeParameters(new Encoder(), undefined)' : 'new $healthRequest().writeParameters(new Encoder())'}
`)
        }
      }
      writeFileSync(resolve(directory, 'tsconfig.json'), JSON.stringify({ compilerOptions: {
        target: 'ES2023', module: 'ESNext', moduleResolution: 'Bundler', verbatimModuleSyntax: true,
        strict: true, noUnusedLocals: true, noUnusedParameters: true, noEmit: true, skipLibCheck: true, types: [],
      } }))
      const compiled = spawnSync(resolve('node_modules/.bin/tsc'), ['-p', directory], { encoding: 'utf8', timeout: 60000 })
      if (compiled.error) throw compiled.error
      expect(compiled.status, compiled.stdout + compiled.stderr).toBe(0)
    } finally {
      rmSync(directory, { recursive: true })
    }
  })

  it.each([false, true])('reads a Bytes getter once for sizing and encoding (static=%s)', async useStatic => {
    const schema: LuxoSchema = {
      models: { File: { name: 'File', fields: [{ id: 1, name: 'id', type: 'Int' }] } },
      apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'File', params: [
        { id: 1, name: 'data', type: 'Bytes' }, { id: 2, name: 'thumbnail', type: 'Bytes', hasDefault: true },
      ] } },
    }
    const source = 'async function open(client, input) { const file = await client.save(input); return file.id }'
    const code = analyzeAndTransform(source, 'upload.ts', schema, false)!.replace(/^import .*\n/gm, '')
    const run = new Function('$luxoSelectionFields', stripTypeScriptTypes(code) + '\nreturn open')(runtime.jsonRequestFields) as
      (client: object, input: object) => Promise<bigint>
    const meta = { id: 7, fields: { id: { fieldID: 1, type: 'Int' } } }
    const Request = compile(schema), codec = compileStatic(schema)
    const encode = (input: Record<string, unknown>) => useStatic
      ? runtime.encodeStaticRequestBody(meta, codec, input) : encodeBinaryBody(meta, new Request(input))
    const bytes = new Uint8Array([1, 2, 3])
    const expected = encode({ data: bytes, $select: 'id' })
    let reads = 0, thumbnails = 0
    const input = { get data() { reads++; return bytes }, get thumbnail() { thumbnails++; return undefined } }
    for (let invocation = 1; invocation <= 2; invocation++) {
      await run({ save(values: Record<string, unknown>) {
        expect(encode(values)).toEqual(expected)
        return { id: 12n }
      } }, input)
      expect([reads, thumbnails]).toEqual([invocation, invocation])
    }
  })

  it('keeps the empty request wire and query controls in both encoders', () => {
    const schema: LuxoSchema = { models: {}, apis: { save: { id: 7, name: 'save', module: 'test' } } }
    const Request = compile(schema), codec = compileStatic(schema)
    for (const values of [{}, { $select: 'id' }]) {
      const meta = values.$select ? { id: 7, fields: { id: { fieldID: 1, type: 'Int' } } } : { id: 7 }
      const request = new Request(values)
      const wire = encodeBinaryBody(meta, values)
      expect(encodeBinaryBody(meta, request)).toEqual(wire)
      expect(runtime.encodeStaticRequestBody(meta, codec, values)).toEqual(wire)
      expect(request.toJSONParameters()).toEqual(values)
      expect(codec.writeJSONParameters).toBeUndefined()
    }
  })

  it.each([false, true].flatMap(staticJSON => ['none', 'filters', 'sorters'].map(advertised => ({ staticJSON, advertised }))))
  ('forwards class request controls for server validation (static JSON=$staticJSON, advertised=$advertised)', async ({ staticJSON, advertised }) => {
    const params: NonNullable<LuxoAPI['params']> = [{ id: 1, name: 'page', type: 'Int' }]
    if (staticJSON) params.push({ id: 2, name: 'constructor', type: 'Int', hasDefault: true })
    const query: LuxoAPI['query'] = advertised === 'none' ? undefined : {
      filters: advertised === 'filters' ? [{ field: 'label', type: 'String', operators: ['eq'] }] : [],
      sorters: advertised === 'sorters' ? ['rank'] : [],
    }
    const save: LuxoAPI = { id: 7, name: 'save', module: 'test', paginated: true, params, query }
    const Request = compile({ models: {}, apis: { save } })
    const meta = { id: save.id, params: params.map(param => ({ ...param, fieldID: param.id })) }
    const transport = new runtime.FetchTransport('http://test.invalid', { mode: 'json' })
    transport.setSchema({ save: meta })
    const fetch = vi.spyOn(globalThis, 'fetch')
    try {
      for (const controls of [
        { $filters: [{ field: 'label', op: 'eq', value: 'red' }] },
        { $sorters: [{ field: 'rank', order: 'desc' }] },
      ]) {
        const values = { page: 1n, constructor: undefined, ...controls }
        const request = new Request(values)
        expect(request.writeJSONParameters !== undefined).toBe(staticJSON)
        fetch.mockResolvedValueOnce(new Response('{"data":null}'))
        await transport.call('save', request)
        const body = fetch.mock.lastCall?.[1]?.body
        expect.soft(runtime.decodeLuxoJSON(String(body))).toMatchObject(controls)
        expect.soft(encodeBinaryBody(meta, request)).toEqual(encodeBinaryBody(meta, values))
      }
    } finally {
      fetch.mockRestore()
    }
  })

  it.each([false, true].flatMap(staticRequest => [false, true].map(list => ({ staticRequest, list }))))
  ('bounds generated model inputs at 64 object layers ($staticRequest, $list)', ({ staticRequest, list }) => {
    const params = [{ id: 1, name: 'value', type: 'Model', typeName: 'Input' }]
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
      { id: 1, name: 'next', type: 'Model', typeName: 'Input', isList: list, nullable: true },
      { id: 2, name: 'json', type: 'JSON', hasDefault: true },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
    const Request = compile(schema), codec = compileStatic(schema)
    const meta = { id: 7, params: [{ ...params[0], fieldID: 1 }] }
    let json: unknown = {}
    for (let i = 1; i < 128; i++) json = { child: json }
    const input = (layers: number): Record<string, unknown> => {
      let value: Record<string, unknown> = { next: list ? [] : null, json }
      for (let i = 1; i < layers; i++) value = { next: list ? [value] : value }
      return value
    }
    const encode = (value: Record<string, unknown>): Uint8Array => staticRequest
      ? runtime.encodeStaticRequestBody(meta, codec, { value }) : encodeBinaryBody(meta, new Request({ value }))
    expect(encode(input(64)).byteLength).toBeGreaterThan(128)
    expect(() => encode(input(65))).toThrow(/model nesting exceeds 64 levels/)
    const cyclic: Record<string, unknown> = {}
    cyclic.next = list ? [cyclic] : cyclic
    expect(() => encode(cyclic)).toThrow(/model nesting exceeds 64 levels/)
    expect(encode(input(1)).byteLength).toBeGreaterThan(128)
  })

  it.each([false, true])('rejects oversized generated lists at top level and nested inputs (static=%s)', staticRequest => {
    for (const nested of [false, true]) {
      const params = [{ id: 1, name: 'value', type: nested ? 'Model' : 'Boolean', typeName: nested ? 'Input' : undefined, isList: !nested }]
      const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
        { id: 1, name: 'flags', type: 'Boolean', isList: true },
      ] } }, apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
      const meta = { id: 7, params: params.map(p => ({ ...p, fieldID: p.id })) }
      const Request = compile(schema), codec = compileStatic(schema)
      const list = Array<boolean>(1_000_001)
      const values = { value: nested ? { flags: list } : list }
      expect(() => staticRequest ? runtime.encodeStaticRequestBody(meta, codec, values)
        : encodeBinaryBody(meta, new Request(values))).toThrow(RangeError)
    }
  })

  it.each([false, true])('rejects arrays supplied as one generated input (static=%s)', (staticRequest) => {
    const params = [{ id: 1, name: 'value', type: 'Model', typeName: 'Input' }]
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
      { id: 1, name: 'enabled', type: 'Boolean', nullable: true },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
    const meta = { id: 7, params: [{ ...params[0], fieldID: 1 }] }
    const Request = compile(schema), codec = compileStatic(schema)
    for (const value of [[], Object.assign([], { enabled: true })]) {
      expect(() => staticRequest ? runtime.encodeStaticRequestBody(meta, codec, { value })
        : encodeBinaryBody(meta, new Request({ value }))).toThrow()
    }
  })

  it.each([false, true].flatMap(staticRequest => [false, 0, '', 'null'].map(payload => ({ staticRequest, payload }))))
  ('keeps non-null JSON payload distinct from null ($staticRequest, $payload)', ({ staticRequest, payload }) => {
    const params = [{ id: 1, name: 'value', type: 'Model', typeName: 'Input' }]
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
      { id: 1, name: 'payload', type: 'JSON' },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
    const meta = { id: 7, params: [{ ...params[0], fieldID: 1 }] }
    const Request = compile(schema), codec = compileStatic(schema)
    const values = { value: { payload } }
    const utf8 = vi.spyOn(TextEncoder.prototype, 'encode')
    let body: Uint8Array, utf8Calls: number
    try {
      body = staticRequest ? runtime.encodeStaticRequestBody(meta, codec, values) : encodeBinaryBody(meta, new Request(values))
      utf8Calls = utf8.mock.calls.length
    } finally {
      utf8.mockRestore()
    }
    expect(utf8Calls).toBe(0)
    const json = new TextEncoder().encode(JSON.stringify(payload))
    expect(body).toEqual(new Uint8Array([7, 0, 1, json.length + 4, 0, 1, json.length, ...json, 0, 0]))
  })

  it.each([[false, false], [true, false], [false, true], [true, true]])
  ('writes JSON null directly (static=%s, list=%s)', (staticRequest, list) => {
    const params = [{ id: 1, name: 'value', type: 'Model', typeName: 'Input' }]
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
      { id: 1, name: 'payload', type: 'JSON', isList: list },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
    const meta = { id: 7, params: [{ ...params[0], fieldID: 1 }] }
    const Request = compile(schema), codec = compileStatic(schema)
    const values = { value: { payload: list ? [null] : null } }
    const request = new Request(values)
    const serialize = vi.spyOn(JSON, 'stringify'), utf8 = vi.spyOn(TextEncoder.prototype, 'encode')
    let body: Uint8Array, jsonCalls: number, utf8Calls: number
    try {
      body = staticRequest ? runtime.encodeStaticRequestBody(meta, codec, values) : encodeBinaryBody(meta, request)
      jsonCalls = serialize.mock.calls.length
      utf8Calls = utf8.mock.calls.length
    } finally {
      serialize.mockRestore()
      utf8.mockRestore()
    }
    expect(body).toEqual(new Uint8Array([7, 0, 1, list ? 9 : 8, 0, 1,
      ...(list ? [1] : []), 4, 110, 117, 108, 108, 0, 0]))
    expect(jsonCalls).toBe(0)
    expect(utf8Calls).toBe(0)
  })

  it.each([[false, false], [true, false], [false, true], [true, true]])
  ('preserves JSON null within structured inputs (static=%s, list=%s)', (staticRequest, list) => {
    const params = [{ id: 1, name: 'value', type: 'Model', typeName: 'Input' }]
    const fields = [{ id: 1, name: 'payload', type: 'JSON', isList: list }]
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields } },
      apis: { save: { id: 7, name: 'save', module: 'test', returnType: 'Int', params } } }
    const meta = { id: 7, params: [{ ...params[0], fieldID: 1 }], types: {
      Input: { payload: { fieldID: 1, type: 'JSON', isList: list } },
    } }
    const values = { value: { payload: list ? [null] : null } }
    const expected = new Uint8Array([7, 0, 1, list ? 9 : 8, 0, 1,
      ...(list ? [1] : []), 4, 110, 117, 108, 108, 0, 0])
    const Request = compile(schema), codec = compileStatic(schema)
    const encode = (input: Record<string, unknown>) => staticRequest
      ? runtime.encodeStaticRequestBody(meta, codec, input) : encodeBinaryBody(meta, new Request(input))
    expect(encode(values)).toEqual(expected)
    expect(() => encode({ value: null })).toThrow()
    if (list) expect(() => encode({ value: { payload: null } })).toThrow()
  })

  it('preserves JSON null in the dynamic structured writer with the same exact wire', () => {
    const meta = { id: 7, params: [{ fieldID: 1, name: 'value', type: 'Model', typeName: 'Input' }],
      types: { Input: { payload: { fieldID: 1, type: 'JSON' } } } }
    const expected = new Uint8Array([7, 0, 1, 8, 0, 1, 4, 110, 117, 108, 108, 0, 0])
    expect(encodeBinaryBody(meta, { value: { payload: null } })).toEqual(expected)
    expect(() => encodeBinaryBody({ id: 7, params: [{ fieldID: 1, name: 'value', type: 'JSON' }] },
      { value: null })).toThrow()
  })

  it('writes nested static parameters without per-element capturing callbacks', () => {
    const schema: LuxoSchema = { models: {}, types: { Input: { name: 'Input', fields: [
      { id: 1, name: 'text', type: 'String' },
      { id: 2, name: 'child', type: 'Model', typeName: 'Input', nullable: true },
    ] } }, apis: { save: { id: 7, name: 'save', module: 'test', params: [
      { id: 3, name: 'inputs', type: 'Model', typeName: 'Input', isList: true },
      { id: 4, name: 'input', type: 'Model', typeName: 'Input', nullable: true },
    ] } } }
    const source = genRequests(schema, name => name, true)
    expect(source).toContain('enc.writeDelimitedValue(item, write$Input)')
    expect(source).toContain('enc.writeDelimitedValue(value, write$Input)')
    expect(source).not.toContain('enc =>')
    const Previous = compile(schema)
    const codec = compileStatic(schema)
    const child = { text: '中文'.repeat(64), child: null }
    for (const values of [{ inputs: [], input: null }, { inputs: [child, { text: 'parent', child }], input: child }]) {
      const previous = new runtime.Encoder(1)
      const current = new runtime.Encoder(1)
      new Previous(values).writeParameters(previous)
      codec.writeParameters(current, values)
      expect(current.bytes()).toEqual(previous.bytes())
    }
  })
  it('keeps static scalar/list/null/omission encoding identical to generated wrappers', () => {
    const types = ['Int', 'Duration', 'Float', 'Boolean', 'String', 'Decimal', 'UUID', 'DateTime', 'Bytes', 'JSON']
    const values = [9007199254740993n, -7n, -0, true, '中文😀', '1.234',
      '00112233-4455-6677-8899-aabbccddeeff', '2026-01-01T00:00:00.123456789Z', new Uint8Array([0, 255]), { a: 1 }]
    for (const [index, type] of types.entries()) for (const isList of [false, true]) {
      const schema: LuxoSchema = { models: {}, apis: { save: { id: 7, name: 'save', module: 'test',
        params: [{ id: 3, name: 'value', type, isList, nullable: true }],
      } } }
      const Previous = compile(schema)
      const codec = compileStatic(schema)
      for (const value of [undefined, null, isList ? [values[index], values[index]] : values[index]]) {
        const input = Object.freeze(value === undefined ? {} : { value })
        const oldRequest = new Previous(input)
        expect(codec.initialCapacity(input)).toBe(oldRequest.initialCapacity)
        const previous = new runtime.Encoder()
        const current = new runtime.Encoder()
        oldRequest.writeParameters(previous)
        codec.writeParameters(current, input)
        expect(current.bytes()).toEqual(previous.bytes())
      }
    }
  })
  it('emits a reusable static encoder without capturing request values', () => {
    const schema: LuxoSchema = { models: {}, apis: { save: {
      id: 7, name: 'save', module: 'test', returnType: 'Int', params: [{ id: 3, name: 'value', type: 'Int' }],
    } } }
    const source = genRequests(schema, name => name, true)
    expect(source).not.toContain('constructor(')
    expect(source).not.toContain('this.values')
    const js = stripTypeScriptTypes(source.replace(/^import .*\n/gm, '').replace(/export const /g, 'const '))
    const codec = new Function(`${js}\nreturn $saveRequest`)() as {
      apiID: number
      initialCapacity(values: { value: bigint }): number
      writeParameters(enc: runtime.Encoder, values: { value: bigint }): void
    }
    expect(codec.apiID).toBe(7)
    for (const value of [0n, -9223372036854775808n, 9223372036854775807n]) {
      const input = Object.freeze({ value })
      const enc = new runtime.Encoder(codec.initialCapacity(input))
      codec.writeParameters(enc, input)
      const expected = new runtime.Encoder()
      expected.writeVarint(3)
      expected.writeSvarint(value)
      expect(enc.bytes()).toEqual(expected.bytes())
    }
  })
  it('sizes fixed scalar requests from wire bounds without shrinking selectable responses', () => {
    for (const id of [1, 2147483647]) for (const nullable of [false, true]) {
      const param = { id, name: 'value', type: 'Int', nullable }
      const api = { id, name: 'save', module: 'test', returnType: 'Int', params: [param] }
      const Request = compile({ models: {}, apis: { save: api } })
      const meta = { id, params: [{ ...param, fieldID: id }] }
      for (const value of [0n, -9223372036854775808n, 9223372036854775807n, ...(nullable ? [null] : [])]) {
        const request = new Request({ value })
        expect(request.initialCapacity).toBe(id === 1 ? 16 : 32)
        const body = encodeBinaryBody(meta, request)
        expect(body).toEqual(encodeBinaryBody(meta, { value }))
        expect(body.length).toBeLessThanOrEqual(request.initialCapacity)
      }
      const Selectable = compile({ models: { User: { name: 'User', fields: [] } }, apis: {
        save: { ...api, returnType: 'User' },
      } })
      expect(new Selectable({ value: 42n }).initialCapacity).toBe(64)
    }
  })

  it('bounds capacity hints without scanning nested inputs or trusting invalid Bytes', () => {
    const schema = (type: string): LuxoSchema => ({ models: {}, apis: { save: {
      id: 7, name: 'save', module: 'test', params: [{ id: 1, name: 'value', type }],
    } } })
    const Integer = compile(schema('Int'))
    expect(new Integer({ value: 42n }).initialCapacity).toBe(64)
    const Bytes = compile(schema('Bytes'))
    expect(new Bytes({ value: new Uint8Array(4096) }).initialCapacity).toBe(4160)
    expect(new Bytes({ value: new Uint8Array(70000) }).initialCapacity).toBe(65536)
    const invalid = { get byteLength(): number { throw new Error('untrusted size') } }
    expect(new Bytes({ value: invalid }).initialCapacity).toBe(64)
    expect(() => encodeBinaryBody({ id: 7 }, new Bytes({ value: invalid }))).toThrow()
    const StringRequest = compile(schema('String'))
    expect(new StringRequest({ value: 'text' }).initialCapacity).toBe(1024)
  })

  it('precomputes bounded capacity for wide static scalar requests', () => {
    for (const count of [5, 16, 128]) {
      const params = Array.from({ length: count }, (_, index) => ({
        id: index + 1, name: `v${index}`, type: 'Int',
      }))
      const schema: LuxoSchema = { models: {}, apis: { save: {
        id: 7, name: 'save', module: 'test', returnType: 'Int', params,
      } } }
      const codec = compileStatic(schema)
      const maximum = Object.fromEntries(params.map(param => [param.name, 9223372036854775807n]))
      const meta = { id: 7, params: params.map(param => ({ ...param, fieldID: param.id })) }
      const expectedCapacity = count === 5 ? 64 : count === 16 ? 256 : 1024
      expect(codec.initialCapacity(maximum)).toBe(expectedCapacity)
      for (const values of [maximum, {}]) {
        const encoded = runtime.encodeStaticRequestBody(meta, codec, values)
        expect(encoded).toEqual(encodeBinaryBody(meta, values))
        if (count === 128 && values === maximum) expect(encoded.byteLength).toBeGreaterThan(expectedCapacity)
        else expect(encoded.byteLength).toBeLessThanOrEqual(expectedCapacity)
      }
      expect(new (compile(schema))(maximum).initialCapacity).toBe(1024)
    }
  })

  it('preserves scalar, list, null and omitted wire values', () => {
    const types = ['Int', 'Duration', 'Float', 'Boolean', 'String', 'Decimal', 'UUID', 'DateTime', 'Bytes', 'JSON']
    const values = [9007199254740993n, -7n, -0, true, '中文😀', '1.234',
      '00112233-4455-6677-8899-aabbccddeeff', '2026-01-01T00:00:00.123456789Z', new Uint8Array([0, 255]), { a: 1 }]
    for (const [index, type] of types.entries()) for (const isList of [false, true]) {
      const params = [{ id: 3, name: 'value', type, isList, nullable: true }]
      const Request = compile({ models: {}, apis: { save: { id: 7, name: 'save', module: 'test', params } } })
      const meta = { id: 7, params: [{ ...params[0], fieldID: 3 }] }
      for (const value of [undefined, null, isList ? [values[index], values[index]] : values[index]]) {
        const input = value === undefined ? {} : { value }
        expect(encodeBinaryBody(meta, new Request(input))).toEqual(encodeBinaryBody(meta, input))
      }
    }
  })

  it('writes nested models directly with identical arena and delimiters', () => {
    const fields = [{ id: 1, name: 'text', type: 'String' }, { id: 2, name: 'id', type: 'Int' },
      { id: 3, name: 'child', type: 'Model', typeName: 'Input', nullable: true }]
    const params = [{ id: 5, name: 'inputs', type: 'Model', typeName: 'Input', isList: true }]
    const Request = compile({ models: {}, types: { Input: { name: 'Input', fields } },
      apis: { save: { id: 7, name: 'save', module: 'test', params } } })
    const meta = { id: 7, params: [{ ...params[0], fieldID: 5 }], types: { Input:
      Object.fromEntries(fields.map(field => [field.name, { ...field, fieldID: field.id }])) } }
    const input = { inputs: [{ text: '中文', id: -9223372036854775808n,
      child: { text: '😀', id: 9223372036854775807n, child: null } }] }
    expect(encodeBinaryBody(meta, new Request(input))).toEqual(encodeBinaryBody(meta, input))
    const generated = genRequests({ models: {}, types: { Input: { name: 'Input', fields } },
      apis: { save: { id: 7, name: 'save', module: 'test', params } } }, name => name)
    expect(generated).not.toMatch(/Object\.entries|encodeParam|JSON\.stringify/)
  })

  it('retains validation instead of sending malformed typed inputs', () => {
    for (const [type, invalid] of [['Int', 42], ['String', '\ud800'], ['Boolean', 'false'],
      ['Float', Infinity], ['Bytes', [1]], ['JSON', undefined]] as const) {
      const Request = compile({ models: {}, apis: { save: { id: 7, name: 'save', module: 'test',
        params: [{ id: 1, name: 'value', type }] } } })
      if (invalid !== undefined) expect(() => encodeBinaryBody({ id: 7 }, new Request({ value: invalid }))).toThrow()
      expect(() => encodeBinaryBody({ id: 7 }, new Request({ value: null }))).toThrow()
    }
  })
})
