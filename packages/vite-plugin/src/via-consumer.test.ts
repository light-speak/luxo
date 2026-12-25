import { execFile } from 'node:child_process'
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { join, resolve, sep } from 'node:path'
import { promisify } from 'node:util'
import { expect, it } from 'vitest'
import { generateTypes } from './codegen'
import { generateSDK } from './index'

const runFile = promisify(execFile)
const fixture = (name: string) => readFileSync(join(import.meta.dirname, 'fixtures', name), 'utf8')

it('generates and compiles a via selection that uses ordinary JSON and Binary wire fields', async () => {
  const root = resolve(import.meta.dirname, '../../..')
  const scratch = join(root, '.tmp')
  mkdirSync(scratch, { recursive: true })
  const output = mkdtempSync(join(scratch, 'ts-via-'))
  try {
    const schema = await generateSDK({ schema: join(import.meta.dirname, 'fixtures', 'via-schema.json'), outDir: '.' }, output)
    const account = schema.models.Account
    expect(account.module).toBe('accounts')
    expect(account.viaPaths?.teams).toEqual({ collection: 'memberships', member: 'team' })
    expect(account.fields.find(field => field.name === 'teams')).toMatchObject({
      relationKind: 'via', relation: true, isList: true, typeName: 'Team',
    })
    expect(schema.models.Membership.fields.find(field => field.name === 'team')).toMatchObject({
      relationKind: 'belongsTo', localKey: 'teamId', remoteKey: 'id', targetModule: 'accounts',
    })

    const projected = new Map(readdirSync(output).map(name => {
      const file = join(output, name)
      return [file, readFileSync(file, 'utf8')]
    }))
    const ordinary = structuredClone(schema)
    delete ordinary.models.Account.viaPaths
    const teams = ordinary.models.Account.fields.find(field => field.name === 'teams')
    if (!teams) throw new Error('expected the teams field')
    teams.relationKind = 'hasMany'
    const team = ordinary.models.Membership.fields.find(field => field.name === 'team')
    if (!team) throw new Error('expected the team field')
    team.localKey = 'accountId'
    const wireOnly = new Map<string, string>()
    await generateTypes(ordinary, output, { onWrite: (name, contents) => wireOnly.set(name, contents) })
    expect(wireOnly).toEqual(projected)

    const scope = join(output, 'node_modules', '@luxojs')
    mkdirSync(scope, { recursive: true })
    symlinkSync(join(root, 'packages/client'), join(scope, 'client'), 'dir')
    writeFileSync(join(output, 'consumer.ts'), fixture('via-consumer.ts.txt'))
    writeFileSync(join(output, 'package.json'), JSON.stringify({ type: 'module' }))
    writeFileSync(join(output, 'tsconfig.json'), JSON.stringify({
      compilerOptions: { target: 'ES2022', module: 'NodeNext', moduleResolution: 'NodeNext',
        lib: ['ES2025', 'DOM', 'DOM.Iterable'], strict: true, outDir: 'out', types: [] },
      include: ['*.ts'],
    }))
    await runFile(process.execPath, [join(root, 'packages/vite-plugin/node_modules/typescript/bin/tsc'), '-p', output])
    const result = await runFile(process.execPath, [join(output, 'out/consumer.js')])
    expect(result.stdout.trim()).toBe('via JSON and Binary passed')
  } finally {
    if (!output.startsWith(scratch + sep + 'ts-via-')) throw new Error('Unsafe fixture cleanup')
    rmSync(output, { recursive: true, force: true })
  }
}, 60000)
