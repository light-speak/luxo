import { createClient } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import { FetchTransport } from '@luxojs/client'
import { PostsService } from './generated/posts_pb.js'
import { LuxoClient } from './generated/client.js'

export type Post = { id: string; title: string; user: { name: string } }
export type Detail = Post & { summary: string | null; published: boolean }
const $select = 'id,title,user{name}'
const $sorters = [{ field: 'id', order: 'asc' as const }]
const detailSelection = 'id,title,summary,published,user{name}'
const backend = location.pathname.split('/')[2]
const client = backend === 'luxo-binary'
  ? new LuxoClient(new FetchTransport('/api/' + backend + '/luvia', { mode: 'binary' }))
  : undefined
const connect = backend === 'connect-pg'
  ? createClient(PostsService, createConnectTransport({ baseUrl: location.origin + '/api/connect-pg', useBinaryFormat: true }))
  : undefined
const listPaths = ['id', 'title', 'user.name']
const detailPaths = ['id', 'title', 'summary', 'published', 'user.name']

async function request<T>(route: string, params: object, query?: string, key?: string): Promise<T> {
  const response = await fetch('/api/' + backend + (query ? '/graphql' : '/fair/' + route), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(query ? { query, variables: params } : params),
  })
  if (!response.ok) throw new Error('Request failed with ' + response.status)
  const result = await response.json()
  if (result.errors?.length) throw new Error(JSON.stringify(result.errors))
  return key ? result.data[key] : result.data
}

type RawPost = { id?: string | number | bigint; title?: string; user?: { name?: string } | null }
type RawDetail = RawPost & { summary?: string | null; published?: boolean }

function normalize(row: RawPost): Post {
  if (row.id === undefined || typeof row.title !== 'string' || typeof row.user?.name !== 'string') {
    throw new Error('Incomplete post projection')
  }
  return { id: String(row.id), title: row.title, user: { name: row.user.name } }
}

export async function list(page: number): Promise<Post[]> {
  if (client) {
    const result = await client.listPosts({ page: BigInt(page), pageSize: 100n, $select, $sorters })
    return result.items.map(normalize)
  }
  if (connect) {
    const result = await connect.listPosts({ page, pageSize: 100, readMask: { paths: listPaths }, sorters: $sorters })
    return result.items.map(normalize)
  }
  const result = backend === 'gqlgen-pg'
    ? await request<{ items: RawPost[] }>('listPosts', { page, size: 100, sorters: $sorters },
      'query($page:Int!,$size:Int!,$sorters:[SorterInput!]) { listPosts(page:$page,pageSize:$size,sorters:$sorters) { items { id title user { name } } total page pageSize } }',
      'listPosts')
    : await request<{ items: RawPost[] }>('listPosts', { page, pageSize: 100, $select, $sorters })
  return result.items.map(normalize)
}

export async function detail(id: string): Promise<Detail> {
  let row: RawDetail
  if (client) row = await client.getPost({ id: BigInt(id), $select: detailSelection })
  else if (connect) {
    const response = await connect.getPost({ id: BigInt(id), readMask: { paths: detailPaths } })
    row = { ...response, summary: response.summary && (response.summary.value ?? null) }
  }
  else if (backend === 'gqlgen-pg') row = await request<RawDetail>('getPost', { id: Number(id) },
      'query($id:Int64!) { getPost(id:$id) { id title summary published user { name } } }', 'getPost')
  else row = await request<RawDetail>('getPost', { id: Number(id), $select: detailSelection })
  if (typeof row.published !== 'boolean' || (row.summary !== null && typeof row.summary !== 'string')) {
    throw new Error('Incomplete post detail')
  }
  return { ...normalize(row), summary: row.summary, published: row.published }
}
