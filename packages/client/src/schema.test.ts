import { readFileSync } from 'node:fs'
import { describe, expect, expectTypeOf, it } from 'vitest'
import type { LuxoComputedSource, LuxoSchema } from './index'
import { MAX_API_ID, MAX_PARAM_ID, MAX_SELECTION_FIELD_ID, validateSchemaIDs } from './schema'

describe('stable Schema IDs', () => {
  it('validates the separate sealed tag and payload field namespaces', () => {
    const fixture = JSON.parse(readFileSync(new URL('../../../pkg/lux/codec/testdata/sealed-v1.json', import.meta.url), 'utf8')) as { schema: LuxoSchema }
    expect(() => validateSchemaIDs(fixture.schema)).not.toThrow()
    const zeroTag = structuredClone(fixture.schema)
    zeroTag.sealeds!.Outcome!.variants[0]!.id = 0
    expect(() => validateSchemaIDs(zeroTag)).toThrow('ID')
    const duplicate = structuredClone(fixture.schema)
    duplicate.sealeds!.Outcome!.variants[1]!.id = 1
    expect(() => validateSchemaIDs(duplicate)).toThrow('duplicate')
    const badPayload = structuredClone(fixture.schema)
    badPayload.sealeds!.Outcome!.variants[0]!.fields[0]!.id = 65536
    expect(() => validateSchemaIDs(badPayload)).toThrow('ID')
  })
  it('accepts a parameterless API and valid pagination without rewriting metadata', () => {
    const params = [{ id: 7, name: 'page', type: 'Int' }, { id: 9, name: 'pageSize', type: 'Int' }]
    const schema: LuxoSchema = { models: {}, apis: {
      read: { id: 1, name: 'read', module: 'test' },
      browse: { id: 2, name: 'browse', module: 'test', paginated: true, params },
    } }
    expect(() => validateSchemaIDs(schema)).not.toThrow()
    expect(schema.apis.browse.params).toBe(params)
    expect(schema.apis.read.params).toBeUndefined()
    expect(() => validateSchemaIDs({ models: {}, apis: {
      browse: { id: 2, name: 'browse', module: 'test', paginated: true },
    } })).toThrow('pagination')
  })

  it.each(['page', 'pageSize'])('rejects a missing numbered pagination parameter %s', missing => {
    const schema: LuxoSchema = { models: {}, apis: { browse: {
      id: 1, name: 'browse', module: 'test', paginated: true,
      params: ['page', 'pageSize'].filter(name => name !== missing).map(name => ({ id: 7, name, type: 'Int' })),
    } } }
    expect(() => validateSchemaIDs(schema)).toThrow('pagination')
  })
  it.each([
    { type: 'String' }, { type: 'Int', nullable: true }, { type: 'Int', isList: true },
  ])('rejects malformed pagination type %j', invalid => {
    const schema: LuxoSchema = { models: {}, apis: { browse: {
      id: 1, name: 'browse', module: 'test', paginated: true,
      params: [{ id: 7, name: 'page', ...invalid }, { id: 9, name: 'pageSize', type: 'Int' }],
    } } }
    expect(() => validateSchemaIDs(schema)).toThrow('pagination')
  })
  it('rejects duplicate pagination names with distinct IDs', () => {
    expect(() => validateSchemaIDs({ models: {}, apis: { browse: {
      id: 1, name: 'browse', module: 'test', paginated: true,
      params: [{ id: 7, name: 'page', type: 'Int' }, { id: 8, name: 'page', type: 'Int' },
        { id: 9, name: 'pageSize', type: 'Int' }],
    } } })).toThrow('pagination')
  })
  it('keeps classified limits distinct from business integer ranges', () => {
    expect(MAX_SELECTION_FIELD_ID).toBe(65535)
    expect(MAX_API_ID).toBe(2147483647)
    expect(MAX_PARAM_ID).toBe(2147483645)
    validateSchemaIDs({ models: {}, apis: {} })
  })

  it('validates without mutating the caller directory', () => {
    const field = Object.freeze({ id: MAX_SELECTION_FIELD_ID, name: 'value', type: 'Int' })
    const schema: LuxoSchema = {
      models: { Value: { name: 'Value', fields: [field] } },
      types: { Input: { name: 'Input', fields: [field] } },
      apis: { read: { id: MAX_API_ID, name: 'read', module: 'test', params: [{ id: MAX_PARAM_ID, name: 'input', type: 'Int' }] } },
    }
    validateSchemaIDs(schema)
    expect(schema.models.Value.fields[0]).toBe(field)
    expect(schema.apis.read.id).toBe(MAX_API_ID)
  })

  it('rejects a non-boolean nested input default flag', () => {
    const schema: LuxoSchema = { models: {}, apis: {}, types: {
      Input: { name: 'Input', fields: [{ id: 1, name: 'value', type: 'Int' }] },
    } }
    Object.assign(schema.types!.Input!.fields[0], { hasDefault: 'true' })
    expect(() => validateSchemaIDs(schema)).toThrow('type Input.value.hasDefault must be a boolean')
  })

  it('rejects duplicates even when both values are in range', () => {
    const schema: LuxoSchema = { models: {}, apis: {
      read: { id: 1, name: 'read', module: 'test' },
      write: { id: 1, name: 'write', module: 'test' },
    } }
    expect(() => validateSchemaIDs(schema)).toThrow('duplicate ID 1')
  })

  it.each([0, -1, 65536, 1.5, NaN, Infinity])('rejects field ID %s', id => {
    expect(() => validateSchemaIDs({ models: {
      Value: { name: 'Value', fields: [{ id, name: 'value', type: 'Int' }] },
    }, apis: {} })).toThrow(RangeError)
  })
})

describe('schema computed sources', () => {
  it('keeps aggregate dependencies separate from field wire types', () => {
    const schema = {
      models: {
        User: {
          name: 'User',
          fields: [{ id: 1, name: 'postCount', type: 'Int' }],
          computedSources: { postCount: { model: 'Post', module: 'blog' } },
        },
        Plain: { name: 'Plain', fields: [] },
      },
      apis: {},
    } satisfies LuxoSchema
    expectTypeOf(schema.models.User.computedSources.postCount).toExtend<LuxoComputedSource>()
    expect(schema.models.User.computedSources.postCount.module).toBe('blog')
    expect(schema.models.User.fields[0]?.type).toBe('Int')
  })
})

it('exposes direct and via relation metadata on the public Schema', () => {
  const schema = {
    models: {
      Account: {
        name: 'Account',
        module: 'accounts',
        fields: [
          { id: 2, name: 'owner', type: 'Model', typeName: 'User', relation: true, relationKind: 'belongsTo',
            localKey: 'ownerId', remoteKey: 'id', targetModule: 'identity', module: 'accounts', foreignKey: 'ownerId' },
          { id: 3, name: 'teams', type: 'Model', typeName: 'Team', isList: true, relation: true, relationKind: 'via',
            localKey: 'id', targetModule: 'accounts' },
        ],
        viaPaths: { teams: { collection: 'memberships', member: 'team' } },
      },
      Team: { name: 'Team', fields: [{ id: 1, name: 'rank', type: 'Int', module: 'directory' }] },
    },
    apis: {},
  } satisfies LuxoSchema
  const introspection: LuxoSchema = schema
  validateSchemaIDs(introspection)
  const { Account, Team } = introspection.models
  const [owner, teams] = Account.fields
  expect(Account.module).toBe('accounts')
  expect(owner.localKey).toBe('ownerId')
  expect(owner.remoteKey).toBe('id')
  expect(owner.targetModule).toBe('identity')
  expect(owner.module).toBe('accounts')
  expect(owner.foreignKey).toBe('ownerId')
  expect(owner.relationKind).toBe('belongsTo')
  expect(Account.viaPaths?.teams).toEqual({ collection: 'memberships', member: 'team' })
  expect(teams.relationKind).toBe('via')
  expect(teams.localKey).toBe('id')
  expect(teams.remoteKey).toBeUndefined()
  expect(Team.module).toBeUndefined()
  expect(Team.viaPaths).toBeUndefined()
  expect(Team.fields[0].module).toBe('directory')
  expect(Team.fields[0].foreignKey).toBeUndefined()
  expectTypeOf(Account.module).toEqualTypeOf<string | undefined>()
  expectTypeOf(owner.localKey).toEqualTypeOf<string | undefined>()
  expectTypeOf(owner.remoteKey).toEqualTypeOf<string | undefined>()
  expectTypeOf(owner.targetModule).toEqualTypeOf<string | undefined>()
  expectTypeOf(owner.module).toEqualTypeOf<string | undefined>()
  expectTypeOf(owner.foreignKey).toEqualTypeOf<string | undefined>()
})

it('exposes declaration descriptions, deprecated APIs, and pagination metadata', () => {
  const schema: LuxoSchema = {
    models: {
      Team: {
        name: 'Team', description: 'Team description', directives: ['noTime'],
        fields: [
          { id: 1, name: 'id', type: 'Int', primaryKey: true, description: 'Identifier', directives: ['id'] },
          { id: 2, name: 'memberCount', type: 'Int', computed: true },
        ],
      },
    },
    apis: {
      browse: {
        id: 1, name: 'browse', module: 'club', description: 'Browse teams',
        directives: ['paginate', 'deprecated'], deprecated: true, deprecatedReason: 'Use search',
        paginated: true, defaultPageSize: 50,
        params: [{ id: 1, name: 'page', type: 'Int' }, { id: 2, name: 'pageSize', type: 'Int' }],
        query: { filters: [{ field: 'id', type: 'Int', operators: ['eq'] }], sorters: ['id'] },
      },
      search: { id: 2, name: 'search', module: 'club' },
    },
    enums: { State: { name: 'State', module: 'club', description: 'Team status', values: ['OPEN'] } },
    types: {
      Input: { name: 'Input', module: 'club', description: 'Team filter', directives: ['test'], fields: [] },
    },
    sealeds: {
      Result: { name: 'Result', description: 'Team search result', variants: [
        { id: 1, name: 'Match', description: 'Team found', fields: [{ id: 1, name: 'id', type: 'Int', description: 'Team ID' }] },
      ] },
    },
  }
  validateSchemaIDs(schema)
  const team = schema.models.Team
  expect(team.description).toBe('Team description')
  expect(team.directives).toEqual(['noTime'])
  expect(team.fields[0]).toMatchObject({ primaryKey: true, description: 'Identifier', directives: ['id'] })
  expect(team.fields[1].computed).toBe(true)
  const browse = schema.apis.browse
  expect(browse.description).toBe('Browse teams')
  expect(browse.directives).toEqual(['paginate', 'deprecated'])
  expect(browse.deprecated).toBe(true)
  expect(browse.deprecatedReason).toBe('Use search')
  expect(browse.defaultPageSize).toBe(50)
  expect(browse.query?.filters?.[0].operators).toEqual(['eq'])
  expect(browse.query?.sorters).toEqual(['id'])
  expect(schema.apis.search.deprecated).toBeUndefined()
  expect(schema.apis.search.deprecatedReason).toBeUndefined()
  expect(schema.apis.search.defaultPageSize).toBeUndefined()
  expect(schema.enums?.State).toMatchObject({ module: 'club', description: 'Team status' })
  expect(schema.types?.Input).toMatchObject({ module: 'club', description: 'Team filter', directives: ['test'] })
  expect(schema.sealeds?.Result?.variants[0].description).toBe('Team found')
})
