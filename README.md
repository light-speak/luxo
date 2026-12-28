<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
    <img src="assets/logo.svg" width="240" alt="Luxo">
  </picture>
</h1>

<p align="center"><strong>One schema for your Go API, PostgreSQL queries, and typed clients.</strong></p>

<p align="center">
  <a href="https://github.com/light-speak/luxo/actions/workflows/test.yml?query=branch%3Amain+event%3Apush"><img src="https://github.com/light-speak/luxo/actions/workflows/test.yml/badge.svg?branch=main&amp;event=push" alt="Tests on main"></a>
  <a href="https://codecov.io/gh/light-speak/luxo"><img src="https://codecov.io/gh/light-speak/luxo/branch/main/graph/badge.svg" alt="Code coverage on main"></a>
  <a href="https://pkg.go.dev/github.com/light-speak/luxo/pkg/lux"><img src="https://pkg.go.dev/badge/github.com/light-speak/luxo/pkg/lux.svg" alt="Go reference"></a>
  <a href="https://go.dev/dl/"><img src="https://img.shields.io/badge/Go-1.27.4%2B-00ADD8?logo=go&amp;logoColor=white" alt="Go 1.27.4+"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache%202.0-blue.svg" alt="Apache-2.0"></a>
</p>

<p align="center">
  <a href="README_CN.md">简体中文</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="docs/reference.md">Reference</a> ·
  <a href="docs/benchmarks.md">Benchmarks</a> ·
  <a href="https://github.com/light-speak/luxo/releases">Releases</a>
</p>

## From a client call to SQL

A task card shows a title and an ID. The detail view also shows whether the task is done. Define `Todo` once in a `.luxo` file and use the same generated API for both views.

```ts
import { LuxoClient } from './generated/client.js'

const client = LuxoClient.create('http://localhost:8080/luvia')
const todo = await client.getTodo({ id: 1n, $select: 'id,title' })
console.log(todo)
```

The Go handler uses the TypeScript client's `$select` to build the SQL. For the model below, PostgreSQL selects just two columns.

```sql
SELECT "id", "title" FROM "todos" WHERE "id" = $1 LIMIT $2
```

Add `done` to `$select` and it appears in both the query and the response. If server logic needs extra columns, Luxo reads them without adding them to the response.

## Quick start

You’ll need **64-bit Go 1.27.4+** and **PostgreSQL**.

Until the Beta.3 module tags are available, use the [Beta.2 quick start](https://github.com/light-speak/luxo/blob/v1.0.0-beta.2/README.md#quick-start) or [build the CLI from source](.agents/skills/luxo/references/quick-start.md#find-a-matching-cli). For a source build, skip the install block below and [bind the local core and PostgreSQL modules](.agents/skills/luxo/references/quick-start.md#run-a-new-application) inside `demo` after step 1.

Run this in Bash. Check for `1.0.0-beta.3` before creating the project.

```bash
go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.3
luxo_bin="$(go env GOBIN)"
if [ -z "$luxo_bin" ]; then
  gopath="$(go env GOPATH)"
  luxo_bin="${gopath%%:*}/bin"
fi
export PATH="$luxo_bin:$PATH"
luxo --version
```

**1. Create a project and a module.**

```bash
luxo init demo
cd demo
luxo add todo
cp .env.example .env
```

**2. Replace the contents of `origin/todo.luxo`.** `@crud` generates the create, read, list, update, and delete operations.

```luxo
model Todo @crud {
  id: Int @serial
  title: String
  done: Boolean = false
}
```

In `.env`, set `DATABASE_PREFIX=demo_todo` and enter your PostgreSQL connection settings. In the default embedded mode the prefix is the database name. Use a fresh database. The role needs access to `postgres`, permission to apply migrations, and permission to create the database if it doesn't exist.

**3. Generate the Go code and the first migration.**

```bash
luxo gen
luxo migrate diff initial
go mod tidy
```

Review the SQL before starting the app. The default `AUTO_MIGRATE=true` applies it on startup. Enable SQL logging locally to see which columns each call reads.

```bash
command -v luxo
DEBUG_SQL=true luxo run
```

**4. Create a task and read it back.** Leave the server running and open another Bash session in `demo/`. Repeat the PATH setup above starting at `luxo_bin=`. For a source build, put the same checkout’s `bin/` first on PATH.

Check that the CLI path matches the first terminal and the version is `1.0.0-beta.3`.

```bash
command -v luxo
luxo --version
```

If the first call returns a different ID, replace `1` in the second command.

```bash
luxo call createTodo 'title=Ship Luxo' --select id,title
luxo call getTodo id=1 --select id,title
```

```json
{"id":1,"title":"Ship Luxo"}
```

Now try `luxo call getTodo id=1 --select id,title,done`. Compare the two queries in the first terminal. The second response includes `"done": false`.

To try the TypeScript example on Node.js, keep the server running on port `8080`. Open a client project in `demo-client/` **beside** `demo/` and install the [SDK and generator](packages/vite-plugin/README.md#install--安装). Save the [standalone generator](packages/vite-plugin/README.md#standalone-sdk-generation) as `generate.mjs` with `schema` set to `../demo/luxo.schema.json` and `outDir` set to `generated`. Save the TypeScript example as `main.mts` next to `generate.mjs`. Run these commands in `demo-client/`.

```sh
node generate.mjs
pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir .tmp/luxo-example main.mts
node .tmp/luxo-example/main.mjs
```

## Build on this example

- **Clients** · [TypeScript](packages/client) · [React](packages/react) · [Vite](packages/vite-plugin) · [Dart](packages/dart) · [Kotlin](packages/kotlin) · [Swift](https://github.com/light-speak/luxo-swift)
- **Backend** · <a name="the-language"></a>[Language](docs/reference.md#the-language) · [Migrations](docs/reference.md#postgresql-migrations) · [Architecture](docs/reference.md#architecture)
- **Project** · [Roadmap](docs/reference.md#roadmap) · [Contributing](docs/reference.md#contributing) · [Release policy](docs/reference.md#release-and-stability-policy)

<details><summary>Install the Luxo AI Skill</summary>

Once the Beta.3 tag is available, paste this line into Codex to install the [matching Luxo Skill](.agents/skills/luxo/SKILL.md).

```text
$skill-installer Install the Luxo skill from https://github.com/light-speak/luxo/tree/v1.0.0-beta.3/.agents/skills/luxo
```

In a new session, try `$luxo Build a PostgreSQL help desk with account-owned tickets and verify it with a generated TypeScript client.` Codex can also select the installed Skill when your prompt describes a Luxo task. For an untagged build, replace `v1.0.0-beta.3` in the URL with the exact core commit SHA. The Skill guides installation of the matching CLI and SDK and includes a [working example](.agents/skills/luxo/references/quick-start.md#authenticated-example).

</details>

<details><summary>Streaming example</summary>

### Real-time Streams

For a local single-process example, set `LUXO_EVENT_BACKEND=memory` in `.env` before running `luxo gen`. Notifications use a `User` model with `@withAuth(stores: [id])` and an `Int` ID. Implement the native score stream in Go or omit that declaration.

```luxo
type DanmakuSnapshot { roomId: Int text: String }
type NotificationSnapshot { userId: Int text: String }
type ScoreEvent { matchId: Int score: Int }
event DanmakuSent(roomId: Int, danmaku: DanmakuSnapshot)
event NotificationCreated(userId: Int, notification: NotificationSnapshot)
// Event-driven stream with filter
api watchDanmaku(roomId: Int): DanmakuSnapshot @stream(DanmakuSent) {
  it.roomId == roomId
}

// Auth-filtered stream
api watchNotifications: NotificationSnapshot @stream(NotificationCreated) @auth(subject: User) {
  it.userId == my.id
}
// Go-controlled stream
api watchLiveScore(matchId: Int): ScoreEvent @stream @native
```

</details>

<details><summary>Release tags and Swift revision</summary>

The Beta.3 Go tags are `v1.0.0-beta.3`, `cmd/luxo/v1.0.0-beta.3`, `pkg/lux/pg/v1.0.0-beta.3`, `pkg/lux/nats/v1.0.0-beta.3`, `pkg/lux/cache/redis/v1.0.0-beta.3`, and `pkg/lux/storage/s3/v1.0.0-beta.3`.

This checkout tests Swift interoperability at [`e0b82f7027df16ff7820bc48ba645ae7125476ee`](https://github.com/light-speak/luxo-swift/commit/e0b82f7027df16ff7820bc48ba645ae7125476ee). Use the matching SDK and server. For lock v3, LRPC v5 and existing data, follow the [Beta.3 upgrade guide](docs/releases/1.0.0-beta.3.md#upgrade-from-beta2).

</details>

<a name="why-luxo"></a>[Why Luxo?](docs/reference.md#why-luxo) · <a name="why-not"></a>[Framework comparison](docs/reference.md#why-not) · [Apache-2.0](LICENSE)
