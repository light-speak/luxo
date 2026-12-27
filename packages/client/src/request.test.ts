import { describe, expect, it, vi } from 'vitest'
import { Encoder } from './codec'
import { GeneratedRequest, requestJSON, JSONRequestWriter, staticJSONParameters, generatedJSONParameters, jsonRequestFields } from './request'
import { prepareSelection } from './selection'
import type { RequestEncoder, RequestValues } from './request'
import { FetchTransport, encodeBinaryBody, encodeStaticRequestBody } from './transport'
import type { APISchema } from './transport'
import type { Filter, Sorter } from './types'

class GetUserRequest extends GeneratedRequest {
  readonly apiID = 7
  constructor(private readonly id: bigint) { super() }
  writeParameters(encoder: Encoder): void {
    encoder.writeVarint(3)
    encoder.writeSvarint(this.id)
  }
  toJSONParameters(): Record<string, unknown> { return { id: this.id } }
}

it('reports a missing native Base64 capability for generated JSON Bytes', () => {
  const original = Object.getOwnPropertyDescriptor(Uint8Array.prototype, 'toBase64')
  const writer = new JSONRequestWriter()
  try {
    Object.defineProperty(Uint8Array.prototype, 'toBase64', { configurable: true, value: undefined })
    expect(() => writer.writeBytes(Uint8Array.of(1, 2))).toThrow(
      'JSON Bytes require native Uint8Array.toBase64 support',
    )
    expect(writer.toString()).toBe('')
    writer.writeValue('ordinary JSON')
    expect(writer.toString()).toBe('"ordinary JSON"')
  } finally {
    if (original) Object.defineProperty(Uint8Array.prototype, 'toBase64', original)
    else Reflect.deleteProperty(Uint8Array.prototype, 'toBase64')
  }
})

it('preserves sealed static and legacy JSON controls and direct scalar writing', () => {
  const writer = new JSONRequestWriter()
  writer.writeValue('text'); writer.writeBytes(Uint8Array.of(1, 2))
  expect(writer.toString()).toBe('"text""AQI="')
  expect(() => writer.writeBytes(null as unknown as Uint8Array)).toThrow(/Bytes/)
  const codec: RequestEncoder<RequestValues> = { apiID: 1, initialCapacity: () => 8, writeParameters() {},
    writeJSONParameters(out) { out.writeRaw(',"value":{"Pending":{}}') } }
  const controls = { $filters: [{ field: 'id', op: 'eq' as const, value: 1 }], $sorters: [{ field: 'id', order: 'asc' as const }] }
  for (const $select of ['Pending', prepareSelection('Pending')]) {
    const parameters = { ...controls, $select }
    const legacy = new class extends GeneratedRequest {
      readonly apiID = 1
      writeParameters() {}
      toJSONParameters(): Record<string, unknown> { throw Error('static case was projected') }
      writeJSONParameters(out: JSONRequestWriter) { codec.writeJSONParameters!(out, parameters) }
      override get selection() { return $select }
      override get filters() { return controls.$filters }
      override get sorters() { return controls.$sorters }
    }()
    expect(generatedJSONParameters(legacy)).toBe(staticJSONParameters(codec, parameters))
    expect(generatedJSONParameters(legacy)).toContain('"$select":"Pending"')
    expect(generatedJSONParameters(legacy)).toContain('"$filters"')
    expect(generatedJSONParameters(legacy)).toContain('"$sorters"')
  }
  expect(staticJSONParameters({ apiID: 1, initialCapacity: () => 8, writeParameters() {} })).toBeUndefined()
  expect(generatedJSONParameters(new GetUserRequest(1n))).toBeUndefined()
})

it('writes generated sealed JSON without projecting or serializing business cases', async () => {
  type Input = { readonly $case:'Success'; readonly value:bigint; toJSON(): never }
  type Values = RequestValues & { value:Input }
  const input:Input = { $case:'Success', value:7n, toJSON() { throw Error('business value serialized') } }
  const values:Values = Object.freeze({ value:input })
  const codec:RequestEncoder<Values> = {
    apiID:1, initialCapacity:()=>32, writeParameters() { throw Error('binary requested') },
    writeJSONParameters(writer, actual) {
      expect(actual).toBe(values)
      writer.writeRaw(',"value":{"Success":{"value":')
      writer.writeInt64(actual!.value.value)
      writer.writeRaw('}}')
    },
  }
  const writer = new JSONRequestWriter()
  writer.writeJSON({ safe: [] })
  expect(writer.toString()).toBe('{"safe":[]}')
  const fetchMock=vi.spyOn(globalThis,'fetch').mockResolvedValue(new Response('{"data":null}'))
  const transport=new FetchTransport('http://test.invalid')
  transport.setSchema({ echo:{ id:1, params:[{fieldID:1,name:'value',type:'Sealed',typeName:'Outcome'}],
    types:{ '@sealed:Outcome':{Success:{fieldID:1,type:'Model',typeName:'Outcome.Success'}},
      'Outcome.Success':{value:{fieldID:1,type:'Int'}} } } })
  try {
    await expect(transport.callGenerated('echo',codec,values)).resolves.toBeNull()
    expect(fetchMock.mock.lastCall?.[1]?.body).toBe('{"$api":"echo","value":{"Success":{"value":7}}}')
  } finally { fetchMock.mockRestore() }
})

it('retains the JSON plan while a static writer replaces Schema', async () => {
  const transport = new FetchTransport('http://test.invalid')
  transport.setSchema({ echo: { id: 1, params: [{ fieldID: 1, name: 'value', type: 'Sealed', typeName: 'Outcome' }], types: { '@sealed:Outcome': { Success: { fieldID: 1, type: 'Model', typeName: 'Outcome.Success' } }, 'Outcome.Success': {} } } })
  const codec: RequestEncoder<RequestValues> = {
    apiID: 1, initialCapacity: () => 8, writeParameters() {},
    writeJSONParameters(writer) {
      transport.setSchema({ echo: { id: 1, params: [{ fieldID: 1, name: 'value', type: 'JSON' }] } })
      writer.writeRaw(',"value":{"Future":{}}')
    },
  }
  const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response('{"data":true}'))
  try {
    await expect(transport.callGenerated('echo', codec)).rejects.toThrow(/unknown/)
    expect(fetchMock).not.toHaveBeenCalled()
    await expect(transport.call('echo', { value: { Future: {} } })).resolves.toBe(true)
  } finally { fetchMock.mockRestore() }
})

describe('static encoder with original parameters', () => {
  type Values = RequestValues & { id: bigint }
  const schema: APISchema = { id: 7, params: [{ name: 'id', type: 'Int', fieldID: 3 }] }
  const codec: RequestEncoder<Values> = {
    apiID: 7,
    initialCapacity: () => 16,
    writeParameters(encoder, values) {
      if (values === undefined) throw new TypeError('missing parameters')
      encoder.writeVarint(3)
      encoder.writeSvarint(values.id)
    },
  }
  it('passes the original object without schema traversal or JSON conversion', () => {
    const values: Values = Object.freeze({ id: 9007199254740993n })
    const guarded: APISchema = { id: 7, get params(): APISchema['params'] { throw Error('schema scanned') } }
    const checking: RequestEncoder<Values> = { ...codec, writeParameters(encoder, actual) {
      expect(actual).toBe(values)
      codec.writeParameters(encoder, actual)
    } }
    expect(encodeStaticRequestBody(guarded, checking, values)).toEqual(encodeBinaryBody(schema, values))
  })
  it('encodes each computed query control once on the static Binary path', () => {
    const filters: Filter[] = [{ field: 'id', op: 'eq', value: 42n }]
    const sorters: Sorter[] = [{ field: 'id', order: 'desc' }]
    const reads: string[] = []
    const bytes = encodeStaticRequestBody(schema, codec, {
      id: 42n,
      get $filters() { reads.push('filters'); return filters },
      get $sorters() { reads.push('sorters'); return sorters },
    })
    expect(bytes).toEqual(encodeBinaryBody(schema, { id: 42n, $filters: filters, $sorters: sorters }))
    expect(reads).toEqual(['filters', 'sorters'])
  })
  it('preserves exact integers, controls and independent output ownership', () => {
    for (const id of [0n, -(1n << 63n), (1n << 63n) - 1n]) {
      const values: Values = { id, $filters: [{ field: 'id', op: 'eq', value: id }], $sorters: [{ field: 'id', order: 'desc' }] }
      const bytes = encodeStaticRequestBody(schema, codec, values)
      expect(bytes).toEqual(encodeBinaryBody(schema, values))
      const copy = bytes.slice()
      values.id = 1n
      encodeStaticRequestBody(schema, codec, values)
      expect(bytes).toEqual(copy)
    }
  })
  it('rejects mismatched IDs and invalid values without fallback', () => {
    expect(() => encodeStaticRequestBody({ id: 8 }, codec, { id: 1n })).toThrow(/ID/)
    expect(() => encodeStaticRequestBody(schema, codec, { id: 1n << 63n })).toThrow()
    expect(() => encodeStaticRequestBody(schema, codec, { id: 1n, $filters: [{ field: 'x', op: 'eq', value: NaN }] })).toThrow()
  })
  it('sends original parameters through the dedicated HTTP entry in either mode', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch')
    try {
      for (const mode of ['binary', 'json'] as const) {
        const events: string[] = []
        const transport = new FetchTransport('http://test.invalid', { mode, observer: event => events.push(event.status) })
        transport.setSchema({ getUser: schema })
        const values = Object.freeze({ id: 9007199254740993n })
        fetchMock.mockResolvedValueOnce(new Response(mode === 'binary' ? new Uint8Array([84]) : '{"data":42}'))
        await transport.callGenerated('getUser', codec, values)
        const body = fetchMock.mock.lastCall?.[1]?.body
        if (mode === 'binary') expect(new Uint8Array(body as ArrayBuffer)).toEqual(encodeBinaryBody(schema, values))
        else expect(body).toBe('{"id":9007199254740993,"$api":"getUser"}')
        expect(events).toEqual(['success'])
      }
    } finally { fetchMock.mockRestore() }
  })
  it('rejects cancelled or mismatched HTTP requests before sending', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch')
    try {
      const transport = new FetchTransport('http://test.invalid', { mode: 'binary' })
      transport.setSchema({ getUser: schema })
      await expect(transport.callGenerated('getUser', codec, { id: 1n }, { signal: AbortSignal.abort() })).rejects.toMatchObject({ error: 'CancelledError' })
      await expect(transport.callGenerated('getUser', { ...codec, apiID: 8 }, { id: 1n })).rejects.toMatchObject({ error: 'ConfigError' })
      await expect(transport.callGenerated('missing', codec, { id: 1n })).rejects.toMatchObject({ error: 'ConfigError' })
      expect(fetchMock).not.toHaveBeenCalled()
    } finally { fetchMock.mockRestore() }
  })
  it('retains binary request bytes and mode during a refresh retry', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch')
    try {
      const values = { id: 42n }
      let writes = 0
      const counting: RequestEncoder<typeof values> = { ...codec, writeParameters(enc, params) {
        writes++
        codec.writeParameters(enc, params)
      } }
      const transport = new FetchTransport('http://test.invalid', { mode: 'binary', onTokenExpired: async () => {
        values.id = 99n
        transport.setMode('json')
        return 'new-token'
      } })
      transport.setSchema({ getUser: schema })
      const error = new Encoder()
      error.writeFieldInt(1, 401n)
      error.writeFieldString(2, 'Unauthorized')
      error.writeFieldString(3, 'expired')
      error.writeEnd()
      fetchMock.mockResolvedValueOnce(new Response(error.bytes(), { status: 401 }))
        .mockResolvedValueOnce(new Response(new Uint8Array([84])))
      expect(await transport.callGenerated('getUser', counting, values)).toEqual(new Uint8Array([84]))
      expect(writes).toBe(1)
      expect(fetchMock.mock.calls[1][1]?.body).toBe(fetchMock.mock.calls[0][1]?.body)
    } finally { fetchMock.mockRestore() }
  })
  it('preserves structured field selection and rejects omission', () => {
    const selected: APISchema = { ...schema, fields: { id: { fieldID: 1, type: 'Int' } } }
    const values: Values = { id: 42n, $select: 'id' }
    expect(encodeStaticRequestBody(selected, codec, values)).toEqual(encodeBinaryBody(selected, values))
    expect(() => encodeStaticRequestBody(selected, codec, { id: 42n })).toThrow(/\$select/)
  })
  it('keeps distinct call-site selections isolated through the same static encoder', () => {
    const fields = {
      id: { fieldID: 1, type: 'Int' },
      name: { fieldID: 2, type: 'String' },
      child: { fieldID: 3, type: 'Model', typeName: 'Result' },
    }
    const selected: APISchema = { ...schema, fields, types: { Result: fields } }
    const selections = ['id', 'name', 'id,name', 'id,child { name }']
    const outputs = selections.map($select => {
      const values: Values = { id: 42n, $select }
      const bytes = encodeStaticRequestBody(selected, codec, values)
      expect(bytes).toEqual(encodeBinaryBody(selected, values))
      return bytes
    })
    for (let index = 1; index < outputs.length; index++) {
      expect(outputs[index]).not.toEqual(outputs[index - 1])
    }
    expect(encodeStaticRequestBody(selected, codec, { id: 42n, $select: 'id' })).toEqual(outputs[0])
    for (const $select of ['', 'unknown', 'child { unknown }']) {
      expect(() => encodeStaticRequestBody(selected, codec, { id: 42n, $select })).toThrow()
    }
  })
})

describe('generated request boundary', () => {
  const schema: APISchema = { id: 7, params: [{ name: 'id', type: 'Int', fieldID: 3 }] }
  it('writes the same wire without reading parameter schema or materializing JSON', () => {
    const request = new GetUserRequest(9007199254740993n)
    const expected = encodeBinaryBody(schema, { id: 9007199254740993n })
    const noParameters: APISchema = { id: 7, get params(): APISchema['params'] { throw new Error('parameter schema scanned') } }
    request.toJSONParameters = () => { throw new Error('JSON materialized in Binary') }
    expect(encodeBinaryBody(noParameters, request)).toEqual(expected)
  })
  it('does not fall back on schema mismatch or encoding failure', () => {
    expect(() => encodeBinaryBody({ id: 8 }, new GetUserRequest(42n))).toThrow(/ID/)
    expect(() => encodeBinaryBody(schema, new GetUserRequest(1n << 63n))).toThrow()
  })
  it('only materializes JSON when explicitly requested', () => {
    expect(requestJSON(new GetUserRequest(42n))).toEqual({ id: 42n })
    const dynamic = { id: 42n }
    expect(requestJSON(dynamic)).toBe(dynamic)
    expect(requestJSON(undefined)).toBeUndefined()
  })
  it('materializes a typed parameter view exactly once and only when JSON needs it', () => {
    const read = vi.fn(() => ({ id: 42n, $select: prepareSelection('id') }))
    class Input {
      readonly [key: string]: unknown
      get id() { return 42n }
      [jsonRequestFields]() { return read() }
    }
    const input = new Input()
    const legacy = new GetUserRequest(42n)
    legacy.toJSONParameters = () => input
    encodeBinaryBody(schema, legacy)
    expect(read).not.toHaveBeenCalled()
    expect(requestJSON(input)).toEqual({ id: 42n, $select: 'id' })
    expect(requestJSON(legacy)).toEqual({ id: 42n, $select: 'id' })
    expect(read).toHaveBeenCalledTimes(2)
    const direct = { id: 1n, jsonRequestFields: 'ordinary' }
    expect(requestJSON(direct)).toBe(direct)
  })
  it('preserves control wire and validation on the typed request path', () => {
    class Controls extends GetUserRequest {
      override get filters(): Filter[] { return filters }
      override get sorters(): Sorter[] { return sorters }
    }
    const filters: Filter[] = [
      { field: 'id', op: 'eq', value: 9007199254740993n },
      { field: 'name', op: 'contains', value: '中文' },
    ]
    const sorters: Sorter[] = [{ field: 'id', order: 'desc' }]
    const request = new Controls(42n)
    expect(encodeBinaryBody(schema, request)).toEqual(encodeBinaryBody(schema,
      { id: 42n, $filters: filters, $sorters: sorters }))
    filters[0] = { field: 'score', op: 'eq', value: NaN }
    expect(() => encodeBinaryBody(schema, request)).toThrow()
    filters.length = 1001
    expect(() => encodeBinaryBody(schema, request)).toThrow()
    filters.length = 0
    sorters.length = 101
    expect(() => encodeBinaryBody(schema, request)).toThrow()
  })
})

describe('generated request controls with prototype getters', () => {
  const meta = {
    id: 7,
    params: [{ name: 'id', type: 'Int', fieldID: 3 }],
    queryFilters: true,
    querySorters: true,
  }
  const codec: RequestEncoder<RequestValues & { id: bigint }> = {
    apiID: 7,
    initialCapacity: () => 64,
    writeParameters(encoder, values) {
      if (!values) throw new Error('missing request')
      encoder.writeVarint(3)
      encoder.writeSvarint(values.id)
    },
  }
  const filters: Filter[] = [{ field: 'id', op: 'eq', value: 9007199254740993n }]
  const sorters: Sorter[] = [{ field: 'id', order: 'desc' }]

  it.each(['object', 'view', 'dynamic'] as const)('encodes each JSON getter once on the %s path', async kind => {
    let ids = 0
    let selections = 0
    const values = Object.freeze({
      get id() { return ++ids === 1 ? 41n : 42n },
      get $select() { return ++selections === 1 ? 'id' : 'name' },
    })
    const transport = new FetchTransport('http://test.invalid', { mode: 'json' })
    if (kind !== 'dynamic') transport.setSchema({ listUsers: meta })
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response('{"data":null}'))
    try {
      const input = kind !== 'view' ? values : Object.freeze({
        get id(): bigint { throw new Error('must use the JSON view') },
        [jsonRequestFields]() { return values },
      })
      if (kind === 'dynamic') await transport.call('listUsers', input)
      else await transport.callGenerated('listUsers', codec, input)
      expect(fetchMock.mock.lastCall?.[1]?.body).toBe('{"id":41,"$select":"id","$api":"listUsers"}')
      expect([ids, selections]).toEqual([1, 1])
    } finally { fetchMock.mockRestore() }
  })

  it.each(['binary', 'json'] as const)('encodes declared getters from the original receiver once in %s', async mode => {
    const reads: string[] = []
    class Criteria {
      readonly [key: string]: unknown
      #id = 9007199254740993n
      get id() { reads.push('id'); return this.#id }
      get $filters() { reads.push('filters'); return this.#id === filters[0].value ? filters : [] }
      get $sorters() { reads.push('sorters'); return sorters }
      get unrelated(): never { throw new Error('unrelated getter') }
    }
    const transport = new FetchTransport('http://test.invalid', { mode })
    transport.setSchema({ listUsers: meta })
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(mode === 'binary'
      ? new Uint8Array([84]) : '{"data":null}'))
    try {
      await transport.callGenerated('listUsers', codec, Object.freeze(new Criteria()))
      const body = fetchMock.mock.lastCall?.[1]?.body
      if (mode === 'binary') expect(new Uint8Array(body as ArrayBuffer)).toEqual(encodeBinaryBody(meta, {
        id: 9007199254740993n, $filters: filters, $sorters: sorters,
      }))
      else expect(body).toBe('{"id":9007199254740993,"$filters":[{"field":"id","op":"eq","value":9007199254740993}],"$sorters":[{"field":"id","order":"desc"}],"$api":"listUsers"}')
      expect(reads).toEqual(['id', 'filters', 'sorters'])
    } finally { fetchMock.mockRestore() }
  })

  it.each(['binary', 'json'] as const)('omits only undeclared inherited controls in %s', async mode => {
    const target = { ...meta, queryFilters: false, querySorters: false }
    const transport = new FetchTransport('http://test.invalid', { mode })
    transport.setSchema({ listUsers: target })
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => new Response(mode === 'binary'
      ? new Uint8Array([84]) : '{"data":null}'))
    let inheritedReads = 0
    let ownReads = 0
    const previous = Object.getOwnPropertyDescriptor(Object.prototype, '$filters')
    const values = { id: 7n, get $sorters() { ownReads++; return sorters } }
    try {
      let pending: Promise<unknown>
      try {
        Object.defineProperty(Object.prototype, '$filters', {
          configurable: true, get() { inheritedReads++; return filters },
        })
        pending = transport.callGenerated('listUsers', codec, values)
      } finally {
        if (previous) Object.defineProperty(Object.prototype, '$filters', previous)
        else Reflect.deleteProperty(Object.prototype, '$filters')
      }
      await pending
      const body = fetchMock.mock.lastCall?.[1]?.body
      if (mode === 'binary') expect(new Uint8Array(body as ArrayBuffer)).toEqual(encodeBinaryBody(target, {
        id: 7n, $sorters: sorters,
      }))
      else expect(body).toBe('{"id":7,"$sorters":[{"field":"id","order":"desc"}],"$api":"listUsers"}')
      expect([inheritedReads, ownReads]).toEqual([0, 1])
    } finally { fetchMock.mockRestore() }
  })
})
