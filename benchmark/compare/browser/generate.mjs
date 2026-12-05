import { readFileSync, writeFileSync } from 'node:fs'
import { generateTypes } from './codegen.mjs'
const [schema, target, environment] = process.argv.slice(2)
await generateTypes(JSON.parse(readFileSync(schema, 'utf8')), target)
if (environment === 'node') {
  writeFileSync(target + '/node-client.ts', 'import { NodeHTTP2Transport } from "@luxojs/client/node"\nimport { LuxoClient } from "./client.js"\nexport function createNodeClient(endpoint: string): LuxoClient { return new LuxoClient(new NodeHTTP2Transport(endpoint, {mode:"binary"})); }\n')
  writeFileSync(target + '/package.json', '{"type":"module"}\n')
}
