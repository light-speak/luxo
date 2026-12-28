import fs, { type Stats, type StatWatcher } from 'node:fs'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { basename, dirname, join, resolve } from 'node:path'
import { build, createServer, resolveConfig, transformWithEsbuild, type InlineConfig, type Rollup, type ViteDevServer } from 'vite'
import { expect, it, vi } from 'vitest'
import type { LuxoSchema } from '@luxojs/client'
import { luxo, type LuxoPluginOptions } from './index'

const packageRoot = resolve(import.meta.dirname, '..')
const temporaryRoot = resolve(packageRoot, '../../.tmp')

const originalSchema: LuxoSchema = {
  models: { User: { name: 'User', fields: [
    { id: 1, name: 'id', type: 'Int' },
    { id: 2, name: 'name', type: 'String' },
  ] } },
  apis: {},
}
const updatedSchema: LuxoSchema = { ...originalSchema, apis: {
  me: { id: 1, name: 'me', module: 'users', returnType: 'User' },
} }

function project(options: LuxoPluginOptions = {}) {
  mkdirSync(temporaryRoot, { recursive: true })
  const directory = mkdtempSync(join(temporaryRoot, 'vite-schema-watch-'))
  const root = join(directory, 'app')
  mkdirSync(root)
  symlinkSync(resolve(packageRoot, 'node_modules'), join(root, 'node_modules'), 'junction')
  const schema = join(directory, 'schema.json')
  const nextSchema = join(directory, 'schema.next.json')
  // Keep the initial publications behind the wall clock so the build watch test
  // can later exercise a single in-place write with a naturally newer timestamp.
  let schemaMtime = Math.floor(Date.now() / 1000) - 6
  const writeSchema = (contents: string | Buffer) => {
    writeFileSync(nextSchema, contents)
    // Publish each complete revision with a distinct timestamp even on a coarse clock.
    // Polling can otherwise discard a same-timestamp change after reading the file.
    schemaMtime += 2
    fs.utimesSync(nextSchema, schemaMtime, schemaMtime)
    renameSync(nextSchema, schema)
  }
  const save = (document: LuxoSchema) => writeSchema(JSON.stringify(document))
  const saveInPlace = (document: LuxoSchema) => {
    writeFileSync(schema, JSON.stringify(document))
    schemaMtime = Math.ceil(statSync(schema).mtimeMs / 1000)
  }
  save(originalSchema)
  writeFileSync(join(root, 'tsconfig.json'), JSON.stringify({ compilerOptions: {
    module: 'esnext', moduleResolution: 'bundler', target: 'esnext', strict: true,
  } }))
  writeFileSync(join(root, 'entry.ts'), `import type { LuxoClient } from './luxo/client'
if (import.meta.hot) import.meta.hot.accept()
export async function view(client: LuxoClient) { return (await client.me()).name }
`)
  writeFileSync(join(root, 'plain.ts'), 'export const value = 42')
  writeFileSync(join(root, 'runtime.ts'), `import { LuxoClient } from './luxo/client'
if (import.meta.hot) import.meta.hot.accept()
export const clientType = LuxoClient
`)
  const plugin = luxo({ schema: '../schema.json', outDir: 'luxo', ...options })
  let watcherReady = false
  const config: InlineConfig = {
    root, configFile: false, logLevel: 'silent', cacheDir: join(directory, 'vite-cache'),
    plugins: [{
      name: 'observe-schema-watcher-ready',
      enforce: 'pre',
      configureServer(server) {
        server.watcher.once('ready', () => { watcherReady = true })
      },
    }, plugin],
    optimizeDeps: { noDiscovery: true, include: [] },
  }
  const clientFile = join(root, 'luxo/client.ts')
  return {
    config, plugin, root, schema, save, saveInPlace, clientFile, writeSchema,
    get watcherReady() { return watcherReady },
    client: () => readFileSync(clientFile, 'utf8'),
    clean: () => rmSync(directory, { recursive: true, force: true }),
  }
}

const polling = { interval: 20, timeout: 6000 }
const watchOptions = {
  usePolling: true, interval: 20, atomic: false,
  awaitWriteFinish: { stabilityThreshold: 80, pollInterval: 20 },
}
const devOptions: InlineConfig['server'] = {
  middlewareMode: true, ws: false, watch: watchOptions,
}

async function waitForSchemaWatch(server: ViteDevServer, fixture: ReturnType<typeof project>) {
  const { schema } = fixture
  await vi.waitFor(() => {
    // Chokidar debounces writes with awaitWriteFinish only after the initial scan.
    expect(fixture.watcherReady).toBe(true)
    expect(server.watcher.getWatched()[dirname(schema)]).toContain(basename(schema))
  }, polling)
  // A registered path can precede its first stat sample. Wait for a real no-op edit event.
  const bytes = readFileSync(schema)
  let observed = false
  const change = (file: string) => { if (file === schema) observed = true }
  server.watcher.on('change', change)
  try {
    await vi.waitFor(() => {
      if (!observed) fixture.writeSchema(bytes)
      expect(observed).toBe(true)
    }, { ...polling, interval: 200 })
  } finally {
    server.watcher.off('change', change)
  }
}

it('reloads an external schema and retransforms a previously unknown SDK call on a running Vite server', async () => {
  const fixture = project()
  const server = await createServer({ ...fixture.config, server: devOptions })
  try {
    const app = () => server.transformRequest('/entry.ts')
    const hot = vi.spyOn(server.environments.client.hot, 'send')
    const reload = vi.spyOn(server.ws, 'send')
    const errors = vi.spyOn(server.config.logger, 'error')
    expect((await app())?.code).not.toContain('$select')
    await server.transformRequest('/runtime.ts')
    const client = () => server.transformRequest('/luxo/client.ts')
    expect((await client())?.code).not.toContain('  me(')
    const plain = await server.transformRequest('/plain.ts')
    expect(fixture.client()).not.toContain('  me<')
    await waitForSchemaWatch(server, fixture)
    fixture.save(updatedSchema)
    await vi.waitFor(() => expect(fixture.client()).toContain('  me<'), polling)
    expect((await app())?.code).toContain('$select')
    expect((await client())?.code).toContain('  me(')
    await vi.waitFor(() => expect(hot).toHaveBeenCalledWith(expect.objectContaining({
      type: 'update', updates: expect.arrayContaining([expect.objectContaining({ path: '/entry.ts' })]),
    })), polling)
    expect(await server.transformRequest('/plain.ts')).toBe(plain)
    const before = statSync(fixture.clientFile).mtimeMs
    const changes = vi.fn()
    server.watcher.on('change', file => { if (file === fixture.schema) changes() })
    fixture.save(updatedSchema)
    await vi.waitFor(() => expect(changes).toHaveBeenCalledOnce(), polling)
    fixture.writeSchema('{')
    await vi.waitFor(() => expect(errors).toHaveBeenCalledWith(expect.stringContaining('SyntaxError')), polling)
    expect(statSync(fixture.clientFile).mtimeMs).toBe(before)
    expect((await app())?.code).toContain('$select')
    const malformedMtime = statSync(fixture.schema).mtimeMs
    fixture.save({ ...updatedSchema, apis: { me: { ...updatedSchema.apis.me!, id: 0 } } })
    expect(statSync(fixture.schema).mtimeMs).toBeGreaterThan(malformedMtime)
    await vi.waitFor(() => expect(errors).toHaveBeenCalledWith(expect.stringContaining('ID must be an integer')), polling)
    expect(statSync(fixture.clientFile).mtimeMs).toBe(before)
    expect((await app())?.code).toContain('$select')
    expect(reload).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'full-reload' }))
    rmSync(fixture.schema)
    await vi.waitFor(() => expect(errors).toHaveBeenCalledWith(expect.stringContaining('ENOENT')), polling)
    fixture.save(originalSchema)
    await vi.waitFor(() => expect(fixture.client()).not.toContain('  me<'), polling)
    expect((await app())?.code).not.toContain('$select')
    const payloads: unknown[] = reload.mock.calls.map(([payload]) => payload)
    const reloads = payloads.filter(payload =>
      payload !== null && typeof payload === 'object' && 'type' in payload && payload.type === 'full-reload')
    expect(reloads).toEqual([{ type: 'full-reload', path: '*' }])
    await waitForSchemaWatch(server, fixture)
    fixture.save(updatedSchema)
    await vi.waitFor(() => expect(fixture.client()).toContain('  me<'), polling)
    expect((await app())?.code).toContain('$select')
  } finally {
    await server.close()
    fixture.clean()
  }
}, 22000)

it.each(['endpoint', 'fallback'] as const)('keeps %s source priority when the local schema is edited', async source => {
  const fixture = project({ endpoint: 'https://schema.example.invalid/' })
  const fetch = vi.fn().mockImplementation(async () =>
    source === 'endpoint' ? Response.json(updatedSchema) : Response.json({}, { status: 503 }))
  vi.stubGlobal('fetch', fetch)
  const server = await createServer({ ...fixture.config, server: { ...devOptions, hmr: false } })
  try {
    const before = fixture.client()
    expect(before.includes('  me<')).toBe(source === 'endpoint')
    const events = vi.fn()
    server.watcher.on('change', events)
    await waitForSchemaWatch(server, fixture)
    fixture.save({ ...updatedSchema, apis: { who: { ...updatedSchema.apis.me!, name: 'who' } } })
    await vi.waitFor(() => expect(events.mock.calls.some(([file]) => file === fixture.schema)).toBe(true), polling)
    if (source === 'fallback') {
      await vi.waitFor(() => expect(fixture.client()).toContain('  who<'), polling)
    } else {
      expect(fixture.client()).toBe(before)
    }
    expect(fetch).toHaveBeenCalledTimes(1)
  } finally {
    vi.unstubAllGlobals()
    await server.close()
    fixture.clean()
  }
}, 15000)

it('keeps earlier outputs when a later destination is blocked and recovers on the next schema change', async () => {
  const fixture = project()
  const server = await createServer({ ...fixture.config, server: { ...devOptions, hmr: false } })
  try {
    const errors = vi.spyOn(server.config.logger, 'error')
    const previousClient = fixture.client()
    const lastOutput = join(fixture.root, 'luxo/queries.ts')
    rmSync(lastOutput)
    mkdirSync(lastOutput)
    await waitForSchemaWatch(server, fixture)
    fixture.save(updatedSchema)
    await vi.waitFor(() => expect(errors).toHaveBeenCalledWith(expect.stringContaining('queries.ts')), polling)
    expect(statSync(lastOutput).isDirectory()).toBe(true)
    expect(fixture.client()).toBe(previousClient)
    rmSync(lastOutput, { recursive: true })
    fixture.writeSchema(JSON.stringify(updatedSchema, undefined, 2))
    await vi.waitFor(() => expect(statSync(lastOutput).isFile()).toBe(true), polling)
    expect(fixture.client()).toContain('  me<')
    expect((await server.transformRequest('/entry.ts'))?.code).toContain('$select')
  } finally {
    await server.close()
    fixture.clean()
  }
}, 15000)

function hasSchemaReadError(errors: readonly unknown[], matches: (cause: Error) => boolean): boolean {
  return errors.some(error => error instanceof AggregateError && error.errors.some((cause: unknown) =>
    cause instanceof Error && cause.cause instanceof Error && matches(cause.cause)))
}

it('registers the cached module hook only for Rollup build watch', async () => {
  const fixture = project()
  try {
    const { plugin } = fixture
    await resolveConfig(fixture.config, 'build')
    expect(plugin).not.toHaveProperty('shouldTransformCachedModule')
    await resolveConfig({ ...fixture.config, build: { watch: {} } }, 'build')
    expect(plugin.shouldTransformCachedModule).toBeTypeOf('function')
    // Rolldown-based Vite exposes the resolved options even when the project does not set them.
    const build = { watch: {}, rolldownOptions: {} }
    await resolveConfig({ ...fixture.config, build }, 'build')
    expect(plugin).not.toHaveProperty('shouldTransformCachedModule')
  } finally {
    fixture.clean()
  }
})

it('keeps cached transforms on the generated schema revision when build watch invalidates first', async () => {
  const fixture = project()
  // Rollup can rebuild on its ordinary watcher before its transform-dependency watcher invalidates entry.ts.
  const { rollup } = createRequire(import.meta.resolve('vite'))('rollup') as { rollup: typeof Rollup.rollup }
  const entry = join(fixture.root, 'entry.ts')
  const plain = join(fixture.root, 'plain.ts')
  const transformed = vi.fn((code: string, id: string) => transformWithEsbuild(code, id, { loader: 'ts' }))
  let cache: Rollup.RollupCache | undefined
  const rebuild = async () => {
    const result = await rollup({
      input: { entry, plain }, cache, plugins: [fixture.plugin,
        { name: 'compile-and-count-transforms', transform: transformed }],
    })
    try {
      const { output } = await result.generate({ format: 'es' })
      const bundle = output.find(chunk => chunk.type === 'chunk' && chunk.facadeModuleId === entry)
      if (!bundle || bundle.type !== 'chunk') throw new Error('expected a bundle for entry.ts')
      cache = result.cache
      return bundle.code
    } finally {
      await result.close()
    }
  }
  const expectOnlyEntry = () => expect(transformed.mock.calls.map(([, id]) => id)).toEqual([entry])
  try {
    await resolveConfig({ ...fixture.config, build: { watch: {} } }, 'build')
    expect(await rebuild()).not.toContain('$select')
    expect(fixture.client()).not.toContain('  me<')

    transformed.mockClear()
    fixture.save(updatedSchema)
    const updated = await rebuild()
    expect(fixture.client()).toContain('  me<')
    expect(updated).toContain('$select')
    expectOnlyEntry()

    transformed.mockClear()
    const generatedAt = statSync(fixture.clientFile).mtimeMs
    fixture.save(updatedSchema)
    expect(await rebuild()).toBe(updated)
    expect(statSync(fixture.clientFile).mtimeMs).toBe(generatedAt)
    expect(transformed).not.toHaveBeenCalled()

    rmSync(fixture.schema)
    await expect(rebuild()).rejects.toThrow('No schema available')
    expect(fixture.client()).toContain('  me<')
    expect(transformed).not.toHaveBeenCalled()

    fixture.save(originalSchema)
    expect(await rebuild()).not.toContain('$select')
    expect(fixture.client()).not.toContain('  me<')
    expectOnlyEntry()
  } finally {
    fixture.clean()
  }
})

async function waitForSchemaPolling(file: string, registered: () => StatWatcher | undefined) {
  const mode = statSync(file).mode & 0o777
  let subscription: StatWatcher | undefined
  let sampled = false
  const observe = (current: Stats, previous: Stats) => {
    if (current.mode !== previous.mode && current.mtimeMs === previous.mtimeMs && current.size === previous.size) sampled = true
  }
  try {
    await vi.waitFor(() => {
      const latest = registered()
      expect(latest).toBeDefined()
      if (subscription !== latest) {
        subscription?.off('change', observe)
        subscription = latest
        subscription?.on('change', observe)
        sampled = false
      }
      // A permission-only change witnesses a real poll while leaving the schema revision intact.
      if (!sampled) fs.chmodSync(file, statSync(file).mode & 0o200 ? mode & ~0o222 : mode | 0o200)
      expect(sampled).toBe(true)
    }, { ...polling, interval: 100 })
  } finally {
    subscription?.off('change', observe)
    fs.chmodSync(file, mode)
  }
}

it('rebuilds generated files and cached app transforms for a schema-only change in Vite build watch', async () => {
  const fixture = project()
  const registration = vi.spyOn(fs, 'watchFile')
  const written: { bundle: string, client?: string }[] = []
  const readBundle = () => readFileSync(join(fixture.root, 'dist/app.mjs'), 'utf8')
  const bundle = () => written.at(-1)?.bundle
  const outputFor = (from: number, hasMe: boolean) => vi.waitFor(() => {
    const output = written.find((build, index) => index >= from && build.client?.includes('  me<') === hasMe)
    if (!output) throw new Error(`No completed build with the expected generated client after output ${from}`)
    return output.bundle
  }, polling)
  let watchBuild: Awaited<ReturnType<typeof build>> | undefined
  try {
    const watcher = watchBuild = await build({
      ...fixture.config,
      plugins: [...(fixture.config.plugins ?? []), {
        name: 'observe-written-watch-bundle',
        // Capture the bundle and its generated client before another rebuild starts.
        writeBundle() {
          const client = existsSync(fixture.clientFile) ? fixture.client() : undefined
          written.push({ bundle: readBundle(), client })
        },
      }],
      build: {
        watch: { chokidar: watchOptions }, minify: false, lib: { entry: 'entry.ts', formats: ['es'], fileName: 'app' },
      },
    })
    if (!('on' in watcher)) throw new Error('expected Vite build watcher')
    let ended = 0
    let previousEnd = 0
    const errors: unknown[] = []
    watcher.on('event', event => {
      if (event.code === 'ERROR') errors.push(event.error)
      if (event.code === 'END') ended++
    })
    const nextSave = async () => {
      await vi.waitFor(() => expect(ended).toBeGreaterThan(previousEnd), polling)
      previousEnd = ended
      // Rollup reports END before its asynchronous file watch can establish the next baseline.
      await waitForSchemaPolling(fixture.schema, () => {
        const { calls, results } = registration.mock
        for (let index = calls.length - 1; index >= 0; index--) {
          if (calls[index]?.[0] !== fixture.schema) continue
          const result = results[index]
          return result?.type === 'return' ? result.value : undefined
        }
      })
    }
    expect(await outputFor(0, false)).not.toContain('$select')
    const before = written.length
    await nextSave()
    // An unchanged save can finish another build before the new schema is saved.
    fixture.save(originalSchema)
    expect(await outputFor(before, false)).not.toContain('$select')
    await nextSave()
    const previous = statSync(fixture.schema)
    fixture.saveInPlace(updatedSchema)
    const updated = statSync(fixture.schema)
    expect(updated.ino).toBe(previous.ino)
    expect(updated.mtimeMs).toBeGreaterThan(previous.mtimeMs)
    expect(await outputFor(before, true)).toContain('$select')
    expect(errors).toEqual([])
    await nextSave()
    const rendered = written.length
    rmSync(fixture.clientFile)
    expect(existsSync(fixture.clientFile)).toBe(false)
    fixture.save(updatedSchema)
    expect(await outputFor(rendered, true)).toContain('$select')
    await nextSave()
    const beforeMalformed = bundle()
    fixture.writeSchema('{')
    await vi.waitFor(() => expect(hasSchemaReadError(errors, cause => cause instanceof SyntaxError)).toBe(true), polling)
    await nextSave()
    expect(fixture.client()).toContain('  me<')
    expect(readBundle()).toBe(beforeMalformed)
    const failed = written.length
    fixture.save(originalSchema)
    expect(await outputFor(failed, false)).not.toContain('$select')
    const beforeReplace = written.length
    await nextSave()
    fixture.save(updatedSchema)
    expect(await outputFor(beforeReplace, true)).toContain('$select')
    const previousClient = fixture.client()
    const previousBundle = bundle()
    await nextSave()
    const beforeDelete = ended
    rmSync(fixture.schema)
    await vi.waitFor(() => expect(hasSchemaReadError(errors, cause => cause.message.includes('ENOENT'))).toBe(true), polling)
    await vi.waitFor(() => expect(ended).toBeGreaterThan(beforeDelete), polling)
    expect(fixture.client()).toBe(previousClient)
    expect(readBundle()).toBe(previousBundle)
  } finally {
    try {
      if (watchBuild && 'on' in watchBuild) await watchBuild.close()
    } finally {
      registration.mockRestore()
      fixture.clean()
    }
  }
}, 30000)
