import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { createServer, request, Agent } from 'node:http'
import { createWriteStream } from 'node:fs'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { gzipSync } from 'node:zlib'
import assert from 'node:assert/strict'

const work = import.meta.dirname
const ports = JSON.parse(await readFile(join(work, 'ports.json'), 'utf8'))
const engine = process.env.LUXO_BENCH_EDGE
assert(engine, 'set LUXO_BENCH_EDGE to an installed Edge executable')
const kinds = Object.keys(ports)
assert.deepEqual(kinds, ['luxo-binary', 'gin-gorm', 'ent-gin', 'gqlgen-pg', 'connect-pg'])
const variants = ['react', 'vue'].flatMap(app => kinds.map(kind => ({ app, kind })))
const launches = Number(process.argv[2] ?? 30)
assert(launches === 1 || launches >= variants.length && launches % variants.length === 0)
const connectRoutes = ['/benchmark.posts.v1.PostsService/ListPosts', '/benchmark.posts.v1.PostsService/GetPost']

const apps = new Map()
for (const app of ['react', 'vue']) {
  const raw = await readFile(join(work, 'dist', app + '.production.js'))
  apps.set(app, { body: gzipSync(raw), rawBytes: raw.byteLength,
    sha256: createHash('sha256').update(raw).digest('hex') })
}

const seen = []
const agent = new Agent({ keepAlive: true })
const proxy = createServer((req, res) => {
  const route = req.url.split('?')[0].split('/')
  if (route[1] === 'api' && Object.hasOwn(ports, route[2]) && req.method === 'POST') {
    const path = '/' + route.slice(3).join('/')
    const paths = route[2] === 'connect-pg' ? connectRoutes : ['/luvia', '/graphql', '/fair/listPosts', '/fair/getPost']
    if (!paths.includes(path)) {
      res.writeHead(404).end()
      return
    }
    const t = performance.now()
    const record = { kind: route[2], path, requestBytes: 0, responseBytes: 0,
      requestContentType: req.headers['content-type'] }
    seen.push(record)
    const headers = { 'Content-Type': req.headers['content-type'] ?? 'application/json' }
    for (const key of ['content-length', 'x-luxo-mode', 'x-luxo-protocol', 'connect-protocol-version', 'connect-timeout-ms']) {
      if (req.headers[key] !== undefined) headers[key] = req.headers[key]
    }
    const backend = request({ hostname: '127.0.0.1', port: ports[record.kind], path,
      method: 'POST', headers, agent }, response => {
      record.status = response.statusCode
      record.upstreamHTTP = response.httpVersion
      record.responseContentType = response.headers['content-type']
      res.setHeader('Cache-Control', 'no-store')
      for (const key of ['content-type', 'content-length', 'x-luxo-protocol']) {
        if (response.headers[key] !== undefined) res.setHeader(key, response.headers[key])
      }
      res.writeHead(response.statusCode)
      response.on('data', chunk => { record.responseBytes += chunk.length })
      response.on('end', () => { record.durationMs = performance.now() - t })
      response.pipe(res)
    })
    backend.on('error', error => {
      record.failure = String(error)
      if (!res.headersSent) res.writeHead(502)
      res.end()
    })
    req.on('data', chunk => { record.requestBytes += chunk.length })
    req.pipe(backend)
    return
  }
  if (route[1] === 'app' && apps.has(route[2])) {
    res.writeHead(200, { 'Content-Type': 'text/javascript', 'Content-Encoding': 'gzip',
      'Cache-Control': 'no-store' }).end(apps.get(route[2]).body)
    return
  }
  if (apps.has(route[1]) && Object.hasOwn(ports, route[2])) {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' })
      .end('<!DOCTYPE html><html lang="en"><meta charset="utf-8"><title>Posts</title>'
        + '<style>body{margin:20px;font:16px system-ui}button{padding:4px 8px}ul{padding-left:24px}</style>'
        + '<main id="app"></main><script type="module" src="/app/' + route[1] + '"></script>')
    return
  }
  res.writeHead(404).end()
})
await new Promise((resolve, reject) => { proxy.on('error', reject).listen(0, '127.0.0.1', resolve) })
const origin = 'http://127.0.0.1:' + proxy.address().port
const profile = join(work, 'edge-' + launches)
await mkdir(profile)
const edge = spawn(engine, ['--headless=new', '--remote-debugging-pipe', '--no-first-run',
  '--no-default-browser-check', '--disable-background-networking', '--disable-extensions',
  '--disable-features=Translate,MediaRouter', '--disable-background-timer-throttling',
  '--disable-renderer-backgrounding', '--window-size=1100,825', '--user-data-dir=' + profile,
  'about:blank'], { stdio: ['ignore', 'ignore', 'pipe', 'pipe', 'pipe'] })
edge.stderr.pipe(createWriteStream(join(work, 'edge-' + launches + '.log')))
const waiting = new Map()
const loads = new Set()
let key = 0
let remaining = ''
const abort = error => {
  for (const [, { reject }] of waiting) reject(error)
  waiting.clear()
}
process.once('SIGINT', () => abort(new Error('Browser measurement interrupted')))
process.once('SIGTERM', () => abort(new Error('Browser measurement terminated')))
edge.on('error', abort)
edge.stdio[3].on('error', abort)
edge.stdio[4].on('error', abort)
edge.on('exit', (code, signal) => abort(new Error('Edge exited ' + code + ' ' + signal)))
edge.stdio[4].setEncoding('utf8').on('data', data => {
  remaining += data
  let boundary
  while ((boundary = remaining.indexOf('\0')) >= 0) {
    const response = JSON.parse(remaining.slice(0, boundary))
    remaining = remaining.slice(boundary + 1)
    if (response.method === 'Page.lifecycleEvent' && response.params.name === 'DOMContentLoaded') {
      loads.add(response.params.loaderId)
    }
    const recipient = waiting.get(response.id)
    if (!recipient) continue
    waiting.delete(response.id)
    if (response.error) recipient.reject(new Error(JSON.stringify(response.error)))
    else recipient.resolve(response.result)
  }
})
function send(method, params = {}, sessionId) {
  return new Promise((resolve, reject) => {
    const id = ++key
    const timer = setTimeout(() => {
      waiting.delete(id)
      reject(new Error('CDP timeout for ' + method))
    }, 12000)
    waiting.set(id, {
      resolve: value => { clearTimeout(timer); resolve(value) },
      reject: error => { clearTimeout(timer); reject(error) },
    })
    const command = { id, method, params, sessionId }
    edge.stdio[3].write(JSON.stringify(command) + '\0', error => {
      if (error) {
        const active = waiting.get(id)
        waiting.delete(id)
        active?.reject(error)
      }
    })
  })
}

const rows = []
try {
  const versions = await send('Browser.getVersion')
  if (process.env.LUXO_BENCH_EDGE_VERSION) {
    assert.equal(versions.product, 'Edg/' + process.env.LUXO_BENCH_EDGE_VERSION)
  }
  const context = await send('Target.createBrowserContext')
  const { targetId } = await send('Target.createTarget', { url: 'about:blank',
    browserContextId: context.browserContextId })
  const { sessionId } = await send('Target.attachToTarget', { targetId, flatten: true })
  const command = (name, params = {}) => send(name, params, sessionId)
  await command('Network.enable')
  await command('Network.setCacheDisabled', { cacheDisabled: true })
  await command('Runtime.enable')
  await command('Page.enable')
  await command('Page.setLifecycleEventsEnabled', { enabled: true })
  await command('Page.bringToFront')

  const validate = async (phase, range) => {
    const execution = await command('Runtime.evaluate', {
      expression: `new Promise((resolve, reject) => {
        const deadline = performance.now() + 6000;
        function check() {
          if (window.failure) return reject(new Error(window.failure));
          const sample = window.results?.[${JSON.stringify(phase)}];
          if (sample?.frameMs !== undefined) {
            const entries = performance.getEntriesByType('resource').filter(entry =>
              entry.name.startsWith(location.origin + '/api/') &&
              entry.startTime >= sample.apiStartedMs && entry.startTime <= sample.dataReadyMs);
            if (entries.length !== 1) return reject(new Error('Expected one API resource timing'));
            const { requestStart, responseEnd, nextHopProtocol } = entries[0];
            if (requestStart <= 0 || requestStart > responseEnd || responseEnd > sample.dataReadyMs) {
              return reject(new Error('API resource timing is out of order'));
            }
            const timing = { ...sample, requestToBodyMs: responseEnd - requestStart,
              bodyToReadyMs: sample.dataReadyMs - responseEnd, requestAndDecodeMs: sample.dataReadyMs - sample.apiStartedMs };
            return resolve({ sample: timing, apiProtocol: nextHopProtocol,
              count: document.querySelectorAll('[data-row]').length,
              rows: [...document.querySelectorAll('[data-row]')].map(node => [node.dataset.row, node.innerText]),
              detail: document.querySelector('article')?.innerText,
              visible: (() => { const box = document.querySelector('article')?.getBoundingClientRect();
                return box ? box.height > 0 && box.top >= 0 && box.bottom <= innerHeight : false; })(),
              jsProtocol: performance.getEntriesByType('resource').find(entry => entry.name.includes('/app/'))?.nextHopProtocol });
          }
          if (performance.now() >= deadline) return reject(new Error('Timed out waiting for page phase ' + location.href));
          setTimeout(check, 10);
        }
        check();
      })`, awaitPromise: true, returnByValue: true,
    })
    if (execution.exceptionDetails) throw new Error(execution.exceptionDetails.exception?.description ?? 'document failed')
    const val = execution.result.value
    assert.equal(val.count, range[1] - range[0] + 1)
    for (let i = range[0]; i <= range[1]; i++) {
      assert.deepEqual(val.rows[i - range[0]], [String(i),
        'post-' + String(i).padStart(3, '0') + ' / user-' + String((i - 1) % 16 + 1).padStart(2, '0')])
    }
    if (phase === 'detail') {
      assert.equal(val.detail, 'post-102 / user-06 / 摘要 / true')
      assert(val.visible)
    }
    assert.equal(val.jsProtocol, 'http/1.1')
    assert.equal(val.apiProtocol, 'http/1.1')
    assert(val.sample.commitMs >= 0 && val.sample.frameMs >= val.sample.commitMs)
    return val.sample
  }
  const click = async selector => {
    const { result } = await command('Runtime.evaluate', {
      expression: `(() => {
        const node = document.querySelector(${JSON.stringify(selector)});
        node.scrollIntoView({block:'center'});
        const box = node.getBoundingClientRect();
        return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
      })()`, returnByValue: true,
    })
    for (const type of ['mousePressed', 'mouseReleased']) {
      await command('Input.dispatchMouseEvent', { type, ...result.value, button: 'left', clickCount: 1 })
    }
  }
  const measure = async (variant, number, position) => {
    const { app, kind } = variant
    const seenBefore = seen.length
    const navigation = await command('Page.navigate', { url: origin + '/' + app + '/' + kind + '?round=' + number })
    assert(navigation.loaderId && !navigation.errorText)
    const deadline = performance.now() + 5000
    while (!loads.delete(navigation.loaderId)) {
      if (performance.now() > deadline) throw new Error('Page load timed out')
      await delay(5)
    }
    const initial = await validate('initial', [1, 100])
    await click('#next')
    const next = await validate('next', [101, 128])
    await click('[data-row="102"]')
    const detail = await validate('detail', [101, 128])
    const requests = seen.slice(seenBefore)
    assert.equal(requests.length, 3)
    if (kind === 'connect-pg') {
      assert.deepEqual(requests.map(req => req.path), [connectRoutes[0], connectRoutes[0], connectRoutes[1]])
      for (const req of requests) {
        assert.equal(req.requestContentType, 'application/proto')
        assert.equal(req.responseContentType, 'application/proto')
      }
    }
    for (const req of requests) {
      assert.equal(req.kind, kind)
      assert.equal(req.status, 200)
      assert.equal(req.upstreamHTTP, '1.1')
      assert(req.responseBytes > 0 && req.requestBytes > 0 && req.durationMs > 0 && !req.failure)
    }
    return { number, position, app, kind, initial, next, detail, requests }
  }

  for (const variant of variants) await measure(variant, 0, 0)
  // Alternate low and high indices to balance position and carry-over across rotations.
  const sequence = Array.from({ length: variants.length }, (_, position) =>
    position % 2 === 0 ? (variants.length - position / 2) % variants.length : (position + 1) / 2)
  for (let number = 1; number <= launches; number++) {
    for (let position = 0; position < sequence.length; position++) {
      const variant = variants[(sequence[position] + number - 1) % variants.length]
      rows.push(await measure(variant, number, position))
    }
    if (number % 4 === 0) console.log('verified browser rounds', number)
  }
  await writeFile(join(work, 'measurements-' + launches + '.json'), JSON.stringify({
    versions, rows, bundles: Object.fromEntries([...apps].map(([app, { body, ...meta }]) =>
      [app, { ...meta, gzipBytes: body.byteLength }])),
  }, null, 2) + '\n')
  await send('Target.disposeBrowserContext', { browserContextId: context.browserContextId })
} finally {
  const completion = new Promise(resolve => edge.once('exit', resolve))
  if (edge.exitCode === null && edge.signalCode === null) {
    void send('Browser.close').catch(() => {})
    await Promise.race([completion, delay(1000, null, { ref: false })])
  }
  if (edge.exitCode === null && edge.signalCode === null) edge.kill('SIGTERM')
  agent.destroy()
  proxy.closeAllConnections()
  await new Promise(resolve => proxy.close(resolve))
}
