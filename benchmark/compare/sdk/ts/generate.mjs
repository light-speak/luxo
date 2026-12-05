import { cpSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { spawnSync } from 'node:child_process'
import { pathToFileURL } from 'node:url'

const [schemaFile, output] = process.argv.slice(2)
if (!schemaFile || !output) throw new Error('schema.json output-directory required')
const root = resolve(output)
const core = resolve(import.meta.dirname, '../../../../luxo')
const plugin = join(core, 'packages/vite-plugin')
function run(command, args, cwd) {
  const result = spawnSync(command, args, { cwd, encoding: 'utf8' })
  if (result.error) throw result.error
  if (result.status !== 0) throw new Error(result.stdout + result.stderr)
}
function runtime(target) {
  mkdirSync(target, { recursive: true })
  const source = join(core, 'packages/client')
  cpSync(join(source, 'dist'), join(target, 'dist'), { recursive: true })
  cpSync(join(source, 'package.json'), join(target, 'package.json'))
}
run('pnpm', ['build'], join(core, 'packages/client'))
run(join(plugin, 'node_modules/.bin/tsdown'), ['src/codegen.ts', '--no-config',
  '--no-dts', '--format', 'esm', '--deps.never-bundle', '@luxojs/client',
  '--out-dir', join(root, 'generator')], plugin)
runtime(join(root, 'node_modules/@luxojs/client'))
const { generateTypes } = await import(pathToFileURL(join(root, 'generator/codegen.mjs')).href)
const schema = JSON.parse(readFileSync(schemaFile, 'utf8'))
for (const format of ['cjs', 'esm']) {
  const dir = join(root, format)
  runtime(join(dir, 'node_modules/@luxojs/client'))
  await generateTypes(schema, dir)
  writeFileSync(join(dir, 'node-client.ts'), `import { NodeHTTP2Transport } from '@luxojs/client/node'
import { LuxoClient } from './client.js'
export function createNodeClient(endpoint: string): LuxoClient {
  return new LuxoClient(new NodeHTTP2Transport(endpoint, { mode: 'binary' }))
}
`)
  writeFileSync(join(dir, 'package.json'), JSON.stringify({ type: format === 'esm' ? 'module' : 'commonjs' }))
  writeFileSync(join(dir, 'tsconfig.json'), JSON.stringify({ compilerOptions: {
    target: 'ES2022', module: 'NodeNext', moduleResolution: 'NodeNext', strict: true,
    outDir: 'out', skipLibCheck: false,
  }, include: ['*.ts'] }))
  run(join(plugin, 'node_modules/.bin/tsc'), ['-p', dir], plugin)
}
console.log('CJS/ESM generated and strictly compiled from the benchmark schema')
