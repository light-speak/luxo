import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import { LuxoClient } from './dist/client.js'

const [url, mode, statePath] = process.argv.slice(2)
const password = process.env.LUXO_EXAMPLE_PASSWORD
const title = 'Printer offline'
const description = 'Check the network port.'
assert.ok(url && statePath && ['seed', 'verify-migration'].includes(mode),
  'Pass the gateway API URL, mode (seed or verify-migration), and a state file path.')
assert.ok(password, 'Set LUXO_EXAMPLE_PASSWORD for this isolated test.')

const client = LuxoClient.create(url)

async function seed() {
  const suffix = randomUUID()
  const email = `alice-${suffix}@example.test`
  await client.createAccount({ email, password })
  await assert.rejects(client.signIn({ email, password: 'incorrect-' + suffix }), { code: 401 })
  client.setToken(await client.signIn({ email, password }))
  const ticket = await client.openTicket({ title, description, $select: 'id,title' })
  assert.match(ticket.id, /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i)
  assert.equal(ticket.title, title)
  assert.equal(Object.hasOwn(ticket, 'description'), false)

  const own = await client.readTicket({ ticketId: ticket.id, $select: 'id,title,description' })
  assert.equal(own?.description, description)
  client.setToken(null)
  await assert.rejects(client.readTicket({ ticketId: ticket.id, $select: 'id,title' }), { code: 401 })

  const otherToken = await client.createAccount({ email: `bob-${suffix}@example.test`, password })
  client.setToken(otherToken)
  assert.equal(await client.readTicket({ ticketId: ticket.id, $select: 'id,title' }), null)
  await writeFile(statePath, JSON.stringify({ email, ticketId: ticket.id }), { flag: 'wx' })
  console.log('Binary create/read, projection, authentication and ownership passed.')
}

async function verifyMigration() {
  const { email, ticketId } = JSON.parse(await readFile(statePath, 'utf8'))
  client.setToken(await client.signIn({ email, password }))
  const ticket = await client.readTicket({ ticketId, $select: 'id,title,description,priority' })
  assert.deepEqual(ticket, { id: ticketId, title, description, priority: 'normal' })
  console.log('Existing ticket ID and values survived the priority migration.')
}

await (mode === 'seed' ? seed() : verifyMigration())
