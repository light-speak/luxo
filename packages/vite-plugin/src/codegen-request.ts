import type { LuxoAPI, LuxoField, LuxoParam, LuxoSchema } from '@luxojs/client'
import { genJSONInputCodecs, genJSONParameters, jsonInputNames, needsStaticJSON } from './codegen-json-request'
import { appendQueryFields, appendQueryTypes } from './codegen-query'
import { genEmptySealedWriter, sealedFields } from './codegen-sealed'
import { inputFieldSource, inputMemberType, isScalar, luxoTypeToTS, rejectOwnObjectMethod, schemaEntry } from './codegen-response'

type Field = LuxoField | LuxoParam
type InputName = (name: string) => string
export const requestClass = (api: LuxoAPI): string => `$${api.name}Request`

function usesTextArena(field: Field): boolean {
  return !field.isList && !('list' in field && field.list) && (field.type === 'String' || field.type === 'Enum')
}

export function genRequests(schema: LuxoSchema, inputName: InputName, staticEncoding = false): string {
  const apis = Object.values(schema.apis).filter(api => !api.internal)
  let out = ''
  if (!apis.length) return out + 'export {}\n'
  const jsonAPIs = new Set(apis.filter(api => needsStaticJSON(api, schema)))
  const jsonInputs = jsonInputNames(schema, jsonAPIs)
  const runtime = new Set(staticEncoding ? [] : ['GeneratedRequest', 'readRequestControl'])
  const used = new Set<string>()
  const visit = (field: Field, nested: boolean, json: boolean): void => {
    if (field.type === 'Enum') runtime.add('enumRawValue')
    if (field.type === 'String' || field.type === 'Decimal' || (json && field.type === 'UUID')) runtime.add('stringFromJSON')
    if (json && field.type === 'DateTime') runtime.add('dateTimeFromJSON')
    if (field.type === 'Boolean') runtime.add('booleanFromJSON')
    if (nested && usesTextArena(field)) runtime.add('utf8Length')
    if (field.type !== 'Model' && field.type !== 'Sealed') return
    const name = field.typeName ?? ''
    if (used.has(name)) return
    const fields = inputFields(schema, name)
    used.add(name)
    for (const child of fields) visit(child, true, jsonInputs.has(name))
  }
  for (const api of apis) for (const param of api.params ?? []) visit(param, false, jsonAPIs.has(api))
  const types = ['PreparedSelection']
  appendQueryTypes(types, apis)
  types.push(staticEncoding ? 'RequestEncoder' : 'RequestValues')
  if (!staticEncoding || used.size) types.push('Encoder')
  if (jsonAPIs.size) types.push('JSONRequestWriter')
  if (runtime.size) out += `import { ${Array.from(runtime).join(', ')} } from '@luxojs/client'\n`
  out += `import type { ${types.join(', ')} } from '@luxojs/client'\n`
  if (used.size || runtime.has('enumRawValue')) out += "import type * as Types from './types.js'\n"
  out += '\n'
  for (const api of apis) out += genRequest(api, schema, inputName, staticEncoding, jsonAPIs.has(api))
  // With no structured fields, each parameter/list item is exactly one object.
  const trackDepth = [...used].some(name => Boolean(schemaEntry(schema.sealeds, name)) || inputFields(schema, name).some(field => field.type === 'Model' || field.type === 'Sealed'))
  for (const name of used) out += schemaEntry(schema.sealeds, name) ? genSealedInput(name, schema, inputName) : genInput(name, schema, inputName, trackDepth)
  if (jsonAPIs.size) out += genJSONInputCodecs(schema, jsonInputs, inputName)
  return out
}

function fieldType(field: Field, schema: LuxoSchema, inputName: InputName): string {
  const name = field.typeName ?? field.type
  let type = schemaEntry(schema.enums, name) ? `Types.${name}`
    : (field.type === 'Model' || field.type === 'Sealed') ? `Types.${inputName(name)}` : luxoTypeToTS(field.type)
  if (field.isList || ('list' in field && field.list)) type += '[]'
  return inputMemberType(field, field.nullable ? `${type} | null` : type)
}

function genRequest(api: LuxoAPI, schema: LuxoSchema, inputName: InputName, staticEncoding: boolean, staticJSON: boolean): string {
  const params = api.params ?? []
  const fields = params.map(p => `${JSON.stringify(p.name)}${p.hasDefault || (api.paginated && ['page', 'pageSize'].includes(p.name)) ? '?' : ''}: ${fieldType(p, schema, inputName)}`)
  fields.push('$select?: string | PreparedSelection')
  appendQueryFields(fields, api)
  if (staticEncoding) {
    let out = `export const ${requestClass(api)}: RequestEncoder<{ ${fields.join('; ')} }> = {\n  apiID: ${api.id},\n`
    out += capacityHint(api, true)
    out += `  writeParameters(${params.length ? 'enc, values' : ''}): void {\n`
    for (const param of params) out += writeField(param, inputFieldSource('values', param.name, true), true, true)
    out += '  },\n'
    if (staticJSON) out += genJSONParameters(api, true)
    return out + '}\n\n'
  }
  let out = `export class ${requestClass(api)} extends GeneratedRequest {\n  readonly apiID = ${api.id}\n`
  out += `  private readonly values: RequestValues & { ${fields.join('; ')} } | undefined\n`
  out += `  constructor(values?: { ${fields.join('; ')} }) { super(); this.values = values }\n`
  out += capacityHint(api)
  out += '  override get selection(): string | PreparedSelection | undefined { return this.values?.$select }\n'
  // Forward structurally compatible values so the server can check explicit controls.
  out += `  override get filters(): RequestValues["$filters"] { return readRequestControl(this.values, '$filters'${api.query?.filters?.length ? ', true' : ''}) }\n`
  out += `  override get sorters(): RequestValues["$sorters"] { return readRequestControl(this.values, '$sorters'${api.query?.sorters?.length ? ', true' : ''}) }\n`
  out += '  toJSONParameters(): { [key: string]: unknown } { return this.values ?? {} }\n'
  // Keep the public call signature even when there are no fields to write.
  if (!params.length) return out + '  writeParameters(enc: Encoder): void\n  writeParameters(): void {}\n}\n\n'
  out += '  writeParameters(enc: Encoder): void {\n'
  for (const param of params) out += writeField(param, inputFieldSource('this.values', param.name, true), true)
  out += '  }\n'
  if (staticJSON) out += genJSONParameters(api, false)
  return out + '}\n\n'
}

function capacityHint(api: LuxoAPI, staticEncoding = false): string {
  const params = api.params ?? []
  const fixed = new Set(['Int', 'Duration', 'Float', 'Boolean', 'UUID', 'DateTime', 'Bytes'])
  const signature = staticEncoding ? 'initialCapacity(values): number' : 'override get initialCapacity(): number'
  const end = staticEncoding ? ',' : ''
  if (staticEncoding && params.length > 4 && params.every(p => !p.isList && fixedWireSize[p.type] !== undefined)) {
    return `  initialCapacity(): number { return ${fixedCapacity(api, params, 1024)} },\n`
  }
  if (params.length > 4 || params.some(p => p.isList || !fixed.has(p.type))) {
    return staticEncoding ? '  initialCapacity(): number { return 1024 },\n' : ''
  }
  const bytes = params.filter(p => p.type === 'Bytes')
  if (bytes.length === 0) return `  ${staticEncoding ? 'initialCapacity(): number' : signature} { return ${fixedCapacity(api, params)} }${end}\n`
  let out = `  ${signature} {\n    let size = 64\n`
  for (const [index, param] of bytes.entries()) {
    out += `    const value${index} = ${staticEncoding ? 'values' : 'this.values'}?.[${JSON.stringify(param.name)}]\n`
    out += `    if (value${index} instanceof Uint8Array) size += Math.min(value${index}.byteLength, 65536)\n`
  }
  return out + `    return Math.min(size, 65536)\n  }${end}\n`
}

const fixedWireSize: Readonly<Record<string, number>> = {
  Int: 10, Duration: 10, Float: 8, Boolean: 1, UUID: 16, DateTime: 18,
}

/** Account for the encoder's maximum write reservation, not just the final byte count. */
function fixedCapacity(api: LuxoAPI, params: LuxoParam[], limit = 64): number {
  if (!api.returnType || !isScalar(api.returnType)) return 64
  const ids = [api.id, ...params.map(param => param.id)]
  if (ids.some(id => !Number.isSafeInteger(id) || id < 1 || id > 2147483647)) return 64
  const width = (id: number): number => Math.ceil(Math.log2(id + 1) / 7)
  let cursor = width(api.id) + 1
  let required = Math.max(cursor, api.id < 128 ? 1 : 8)
  for (const param of params) {
    const valueSize = fixedWireSize[param.type]
    if (valueSize === undefined) return 64
    required = Math.max(required, cursor + (param.id < 128 ? 1 : 8))
    cursor += width(param.id) + (param.nullable ? 1 : 0) + valueSize
    required = Math.max(required, cursor)
  }
  return Math.min(limit, Math.max(16, 2 ** Math.ceil(Math.log2(Math.max(required, cursor + 1)))))
}

function writeField(field: Field, expression: string, parameter: boolean, staticEncoding = false, requiredOwner?: string): string {
  const list = field.isList || ('list' in field && field.list)
  let out = `    { const value = ${expression}\n`
  if (requiredOwner) out += `      if (value === undefined) throw new TypeError(${JSON.stringify(`missing required ${requiredOwner}.${field.name}`)})\n`
  else out += '      if (value !== undefined) {\n'
  out += rejectOwnObjectMethod(field, '        ')
  out += `        enc.writeVarint(${field.id})\n`
  if (field.nullable) out += '        if (value === null) { enc.writeBool(false) } else {\n          enc.writeBool(true)\n'
  else if (parameter || field.type !== 'JSON' || list) out += `        if (value === null) throw new TypeError(${JSON.stringify(`${field.name} is not nullable`)})\n`
  if (list) {
    out += `        if (!Array.isArray(value)) throw new TypeError(${JSON.stringify(`${field.name} must be a list`)})\n`
    out += '        enc.writeArrayHeader(value.length)\n        for (const item of value) {\n'
    out += writeValue(field, 'item', parameter, staticEncoding)
    out += '        }\n'
  } else out += writeValue(field, 'value', parameter, staticEncoding)
  if (field.nullable) out += '        }\n'
  if (!requiredOwner) out += '      }\n'
  return out + '    }\n'
}

function writeValue(field: Field, value: string, parameter: boolean, staticEncoding: boolean): string {
  const statements: Record<string, string> = {
    Int: `enc.writeSvarint(${value})`, Duration: `enc.writeSvarint(${value})`,
    Float: `enc.writeFixed64(${value})`, Boolean: `enc.writeBool(booleanFromJSON(${value}))`,
    String: `enc.writeString(stringFromJSON(${value}))`, Decimal: `enc.writeString(stringFromJSON(${value}))`,
    Enum: `enc.writeString(enumRawValue(${value}, ${JSON.stringify(field.typeName)}))`,
    UUID: `enc.writeUUID(${value})`, DateTime: `enc.writeDateTime(${value})`,
    JSON: `${value} === null ? enc.writeJSONNull() : enc.writeJSON(${value})`,
    Bytes: `if (!(${value} instanceof Uint8Array)) throw new TypeError('Bytes requires Uint8Array'); enc.writeBytes(${value})`,
  }
  if (field.type === 'Sealed') {
    if (parameter && staticEncoding) return `          enc.writeDelimitedValue(${value}, write$${field.typeName})\n`
    return `          enc.writeDelimited(enc => write$${field.typeName}(enc, ${value}${parameter ? '' : ', depth + 1'}))\n`
  }
  if (field.type === 'Model') {
    if (parameter && staticEncoding) return `          enc.writeDelimitedValue(${value}, write$${field.typeName})\n`
    const call = `write$${field.typeName}(enc, ${value}${parameter ? '' : ', depth + 1'})`
    return `          ${parameter ? `enc.writeDelimited(enc => ${call})` : call}\n`
  }
  const statement = statements[field.type]
  if (!statement) throw new Error(`unsupported static request type ${field.type}`)
  return `          ${statement}\n`
}

function inputFields(schema: LuxoSchema, name: string): LuxoField[] {
  const model = schemaEntry(schema.types, name) ?? schemaEntry(schema.models, name)
  if (model) return model.fields
  const owner = schemaEntry(schema.sealeds, name)
  if (owner) return sealedFields(owner)
  throw new Error(`missing input type ${name}`)
}

function genInput(name: string, schema: LuxoSchema, inputName: InputName, trackDepth: boolean): string {
  const fields = inputFields(schema, name)
  const requireFields = schemaEntry(schema.types, name) !== undefined
  let out = `function write$${name}(enc: Encoder, value: Types.${inputName(name)}${trackDepth ? ', depth = 1' : ''}): void {\n`
  if (trackDepth) out += `  if (depth > 64) throw new RangeError('model nesting exceeds 64 levels')\n`
  out += `  if (typeof value !== 'object' || value === null || Array.isArray(value)) throw new TypeError(${JSON.stringify(`${name} must be an object`)})\n`
  out += writeInputFields(fields, requireFields ? name : undefined, '  ')
  return out + '  enc.writeEnd()\n}\n\n'
}

// The arena prefix and payload must describe the same strings, even when
// reading the input runs a getter. The generated code only needs local slots.
function writeInputFields(fields: readonly LuxoField[], requiredOwner: string | undefined, indent: string): string {
  let out = fields.length ? `${indent}const source = value\n` : ''
  const arena: string[] = []
  let body = ''
  for (const field of fields) {
    let expression = inputFieldSource('source', field.name)
    if (usesTextArena(field)) {
      const slot = `text${arena.length}`
      out += `${indent}const ${slot} = ${expression}\n`
      const text = field.type === 'Enum' ? `enumRawValue(${slot}, ${JSON.stringify(field.typeName)})` : `stringFromJSON(${slot})`
      arena.push(`(${slot} == null ? 0 : utf8Length(${text}))`)
      expression = slot
    }
    body += writeField(field, expression, false, false, field.hasDefault ? undefined : requiredOwner)
  }
  return out + `${indent}enc.writeVarint(${arena.join(' + ') || '0'})\n` + body
}

function genSealedInput(name: string, schema: LuxoSchema, inputName: InputName): string {
  const owner = schemaEntry(schema.sealeds, name)!
  if (!owner.variants.length) return genEmptySealedWriter(name, inputName(name), false)
  let out = `function write$${name}(enc: Encoder, value: Types.${inputName(name)}, depth = 1): void {\n`
  out += "  if (depth + 1 > 64) throw new RangeError('model nesting exceeds 64 levels')\n"
  out += `  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new TypeError('${name} must be a sealed value')\n`
  out += '  switch (value.$case) {\n'
  for (const variant of owner.variants) {
    out += `    case '${variant.name}': {\n`
    const nested = variant.fields.some(field => field.type === 'Model' || field.type === 'Sealed')
    out += `      enc.writeVarint(${variant.id})\n`
    if (nested) out += '      const payloadDepth = depth + 1\n'
    out += '      enc.writeDelimited(enc => {\n'
    if (nested) out += '        const depth = payloadDepth\n'
    out += writeInputFields(variant.fields, `${name}.${variant.name}`, '        ')
    out += '        enc.writeEnd()\n      })\n      return\n    }\n'
  }
  out += `    default: throw new TypeError('unknown ${name} sealed case')\n  }\n}\n\n`
  return out
}
