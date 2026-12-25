/** Paginated list response */
export interface Page<T> {
  items: T[]
  total: bigint
  page: bigint
  pageSize: bigint
}

export type FilterOperator = 'eq' | 'ne' | 'gt' | 'gte' | 'lt' | 'lte' | 'contains' | 'startswith' | 'endswith' | 'match'

export interface Filter {
  field: string
  op: FilterOperator
  value: string | number | bigint | boolean
}

export interface Sorter {
  field: string
  order: 'asc' | 'desc'
}

/** Whether a structured schema type crosses an API input/output boundary. */
export type TypeUsage = 'input' | 'output' | 'inputOutput' | 'unused'

/**
 * A field-selected output value. `undefined` means the field was not selected;
 * nullable fields use `null` for an explicitly selected null value.
 */
export type Selected<T> = T | undefined

/** Luxo schema definition (from introspection) */
export interface LuxoSchema {
  models: Record<string, LuxoModel>
  apis: Record<string, LuxoAPI>
  enums?: Record<string, LuxoEnum>
  types?: Record<string, LuxoTypeDecl>
  sealeds?: Record<string, LuxoSealed>
}

export interface LuxoModel {
  name: string
  module?: string
  usage?: TypeUsage
  fields: LuxoField[]
  description?: string
  directives?: string[]
  computedSources?: Record<string, LuxoComputedSource>
  viaPaths?: Record<string, LuxoViaPath>
}

export interface LuxoComputedSource {
  model: string
  module?: string
}

export interface LuxoViaPath {
  collection: string
  member: string
}

export type LuxoRelationKind = 'belongsTo' | 'hasMany' | 'hasOne' | 'via'

export interface LuxoField {
  id: number
  name: string
  type: string
  typeName?: string // original Luxo type (User, MemberRole, etc.)
  nullable?: boolean
  hasDefault?: boolean
  isList?: boolean
  list?: boolean // alias for isList
  relation?: boolean // true if relation field (not DB column)
  computed?: boolean
  primaryKey?: boolean
  description?: string
  directives?: string[]
  relationKind?: LuxoRelationKind
  localKey?: string
  remoteKey?: string
  targetModule?: string
  module?: string
  foreignKey?: string
}

export interface LuxoEnum {
  name: string
  module?: string
  values: string[]
  description?: string
}

export interface LuxoTypeDecl {
  name: string
  module?: string
  usage?: TypeUsage
  fields: LuxoField[]
  description?: string
  directives?: string[]
}

export interface LuxoSealed {
  name: string
  module?: string
  usage?: TypeUsage
  description?: string
  variants: LuxoSealedVariant[]
}

export interface LuxoSealedVariant {
  id: number
  name: string
  fields: LuxoParam[]
  description?: string
}

export interface LuxoAPI {
  id: number
  name: string
  module: string
  internal?: boolean
  returnType?: string
  returnList?: boolean
  returnNullable?: boolean
  paginated?: boolean
  defaultPageSize?: number
  stream?: boolean
  params?: LuxoParam[]
  deprecated?: boolean
  deprecatedReason?: string
  description?: string
  directives?: string[]
  query?: {
    filters?: { field: string; type: string; operators: FilterOperator[] }[]
    sorters?: string[]
  }
}

export interface LuxoParam {
  id: number
  name: string
  type: string
  typeName?: string
  isList?: boolean // true for array params (in/notIn → [T])
  nullable?: boolean
  hasDefault?: boolean
  description?: string
}
