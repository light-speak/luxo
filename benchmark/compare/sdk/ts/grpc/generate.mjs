import { mkdirSync, symlinkSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { dirname, resolve, relative, isAbsolute } from 'node:path'

const directory = dirname(fileURLToPath(import.meta.url))
const root = resolve(directory, '../../../../..')
const output = resolve(process.argv[2] ?? '')
const within = relative(resolve(root, '.tmp'), output)
if (!process.argv[2] || !within || within.startsWith('..') || isAbsolute(within)) {
  throw new Error('a new directory inside project .tmp is required')
}
mkdirSync(output)
const result = spawnSync(process.execPath, [
  resolve(directory, 'node_modules/grpc-tools/bin/protoc.js'),
  `--proto_path=${resolve(directory, '../../../fixture')}`,
  `--js_out=import_style=commonjs,binary:${output}`,
  `--grpc_out=grpc_js:${output}`,
  resolve(directory, '../../../fixture/echo.proto'),
], { stdio: 'inherit' })
if (result.error) throw result.error
if (result.status !== 0) throw new Error(`protoc failed: ${result.status}`)
symlinkSync(relative(output, resolve(directory, 'node_modules')), resolve(output, 'node_modules'))
