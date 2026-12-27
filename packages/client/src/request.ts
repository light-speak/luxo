import { PreparedSelection } from './selection'
import type { Encoder } from './codec'
import type { Filter, Sorter } from './types'
import type { APISchema } from './transport'
import { assertInt64 } from './int64'
import { encodeBoundedLuxoJSON, encodeJSONBytes, encodeLuxoJSON } from './json'

/** Shared controls remain on the original generated parameter object. */
export interface RequestValues {
  readonly [name: string]: unknown
  readonly $select?: string | PreparedSelection
  readonly $filters?: readonly Filter[]
  readonly $sorters?: readonly Sorter[]
}

/** One immutable encoder per API, never a per-call wrapper. */
export interface RequestEncoder<P extends RequestValues> {
  readonly apiID: number
  readonly initialCapacity: (values: P | undefined) => number
  readonly writeParameters: (encoder: Encoder, values: P | undefined) => void
  readonly writeJSONParameters?: (writer: JSONRequestWriter, values: P | undefined) => void
}

/** Generated JSON codecs write known fields directly into the wire document. */
export class JSONRequestWriter {
  private source = ''
  writeRaw(source: string): void { this.source += source }
  writeValue(value: unknown): void { this.source += encodeLuxoJSON(value) }
  writeInt64(value: bigint): void { assertInt64(value); this.source += value.toString() }
  writeJSON(value: unknown): void { this.source += encodeBoundedLuxoJSON(value) }
  writeBytes(value: Uint8Array): void {
    if (!(value instanceof Uint8Array)) throw new TypeError('Bytes requires Uint8Array')
    this.writeValue(encodeJSONBytes(value))
  }
  toString(): string { return this.source }
}

/** Generated code owns parameter types and wire IDs; transports own network I/O. */
export abstract class GeneratedRequest {
  abstract readonly apiID: number
  /** A bounded allocation hint, never a substitute for parameter validation. */
  get initialCapacity(): number { return 1024 }
  get selection(): string | PreparedSelection | undefined { return undefined }
  get filters(): readonly Filter[] | undefined { return undefined }
  get sorters(): readonly Sorter[] | undefined { return undefined }
  abstract writeParameters(encoder: Encoder): void
  abstract toJSONParameters(): Record<string, unknown>
}

/** Optional static codec capability; declaration merging adds no instance slot. */
export interface GeneratedRequest {
  writeJSONParameters?(writer: JSONRequestWriter): void
}

/** Dynamic callers such as Studio explicitly retain schema-driven encoding. */
export type RequestParameters = GeneratedRequest | Record<string, unknown>

/** Generated parameter views expose their named fields to JSON without copying on the Binary path. */
export const jsonRequestFields = Symbol.for('@luxojs/client/jsonRequestFields')

type RequestView = Record<string, unknown> & { [jsonRequestFields]?(): Record<string, unknown> }
type JSONRequestMeta = Pick<APISchema, 'params' | 'queryFilters' | 'querySorters'>
const dynamicRequestMeta: JSONRequestMeta = Object.freeze({})

export function readRequestControl<P extends RequestValues, K extends '$filters' | '$sorters'>(
  values: P | undefined, field: K, declared?: boolean,
): P[K] | undefined {
  if (values == null) return undefined
  if (declared === true || Object.hasOwn(values, field)) return values[field]
  // The generated view already checked the ownership on the original input.
  // Its own prototype accessor can forward an otherwise undeclared control.
  if (typeof (values as RequestView)[jsonRequestFields] === 'function') {
    const source: object | null = Object.getPrototypeOf(values)
    if (source !== null && source !== Object.prototype && Object.hasOwn(source, field)) return values[field]
  }
  return undefined
}

export function requestJSON(request?: RequestParameters, meta?: JSONRequestMeta): Record<string, unknown> | undefined {
  const values: RequestView | undefined = request instanceof GeneratedRequest ? request.toJSONParameters() : request
  if (!values) return undefined
  const view = values[jsonRequestFields]?.()
  const params = view ? { ...view } : meta ? snapshotJSONFields(values, meta) : values
  const selection = params.$select
  if (selection instanceof PreparedSelection) {
    if (params === values) return { ...params, $select: selection.text }
    params.$select = selection.text
  }
  return params
}

// Give the transport an owned snapshot even for dynamic calls without a schema.
export function jsonRequestBody(request?: RequestParameters, meta: JSONRequestMeta = dynamicRequestMeta): Record<string, unknown> {
  return requestJSON(request, meta) ?? {}
}

// Validation and the final JSON document must observe the same getter results.
// Spread materializes own enumerable fields. Only read missing named properties.
function snapshotJSONFields(values: RequestView, meta: JSONRequestMeta): Record<string, unknown> {
  const fields: Record<string, unknown> = { ...values }
  if (meta.params) {
    for (const { name } of meta.params) {
      if (Object.hasOwn(fields, name)) continue
      if (Object.hasOwn(Object.prototype, name) && !Object.hasOwn(values, name)) continue
      setJSONField(fields, name, values[name])
    }
  }
  if (!Object.hasOwn(fields, '$select')) setJSONField(fields, '$select', values.$select)
  if (!Object.hasOwn(fields, '$filters')) setJSONField(fields, '$filters', readRequestControl(values, '$filters', meta.queryFilters))
  if (!Object.hasOwn(fields, '$sorters')) setJSONField(fields, '$sorters', readRequestControl(values, '$sorters', meta.querySorters))
  return fields
}

function setJSONField(fields: Record<string, unknown>, name: string, value: unknown): void {
  if (value !== undefined) Object.defineProperty(fields, name, { value, enumerable: true, configurable: true, writable: true })
}

export function staticJSONParameters<P extends RequestValues>(codec: RequestEncoder<P>, params?: P, meta?: APISchema): string | undefined {
  if (!codec.writeJSONParameters) return undefined
  const writer = new JSONRequestWriter()
  codec.writeJSONParameters(writer, params)
  writeJSONControls(writer, params?.$select, readRequestControl(params, '$filters', meta?.queryFilters),
    readRequestControl(params, '$sorters', meta?.querySorters))
  return writer.toString()
}

export function generatedJSONParameters(request?: RequestParameters): string | undefined {
  if (!(request instanceof GeneratedRequest) || !request.writeJSONParameters) return undefined
  const writer = new JSONRequestWriter()
  request.writeJSONParameters(writer)
  writeJSONControls(writer, request.selection, request.filters, request.sorters)
  return writer.toString()
}

function writeJSONControls(writer: JSONRequestWriter, select?: string | PreparedSelection, filters?: readonly Filter[], sorters?: readonly Sorter[]): void {
  if (select !== undefined) {
    writer.writeRaw(',"$select":')
    writer.writeValue(select instanceof PreparedSelection ? select.text : select)
  }
  if (filters !== undefined) { writer.writeRaw(',"$filters":'); writer.writeValue(filters) }
  if (sorters !== undefined) { writer.writeRaw(',"$sorters":'); writer.writeValue(sorters) }
}
