<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
    <img src="assets/logo.svg" width="240" alt="Luxo">
  </picture>
</h1>

<p align="center"><strong>一份 Schema，生成 Go API、PostgreSQL 查询和类型安全的客户端。</strong></p>

<p align="center">
  <a href="https://github.com/light-speak/luxo/actions/workflows/test.yml?query=branch%3Amain+event%3Apush"><img src="https://github.com/light-speak/luxo/actions/workflows/test.yml/badge.svg?branch=main&amp;event=push" alt="主分支测试"></a>
  <a href="https://codecov.io/gh/light-speak/luxo"><img src="https://codecov.io/gh/light-speak/luxo/branch/main/graph/badge.svg" alt="主分支覆盖率"></a>
  <a href="https://pkg.go.dev/github.com/light-speak/luxo/pkg/lux"><img src="https://pkg.go.dev/badge/github.com/light-speak/luxo/pkg/lux.svg" alt="Go API 文档"></a>
  <a href="https://go.dev/dl/"><img src="https://img.shields.io/badge/Go-1.27.4%2B-00ADD8?logo=go&amp;logoColor=white" alt="Go 1.27.4+"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache%202.0-blue.svg" alt="Apache-2.0"></a>
</p>

<p align="center">
  <a href="README.md">English</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="docs/reference.zh.md">参考手册</a> ·
  <a href="docs/benchmarks.md">性能实测</a> ·
  <a href="https://github.com/light-speak/luxo/releases">版本发布</a>
</p>

## 客户端选字段，SQL 只查需要的列

任务卡片只显示编号和标题，详情页还要显示完成状态。在 `.luxo` 文件里定义一次 `Todo`，两个页面就能共用同一个接口。

```ts
import { LuxoClient } from './generated/client.js'

const client = LuxoClient.create('http://localhost:8080/luvia')
const todo = await client.getTodo({ id: 1n, $select: 'id,title' })
console.log(todo)
```

生成的 TypeScript 客户端把字段选择传给 Go 服务。用下方的模型运行这次查询，PostgreSQL 收到的 SQL 只读取两列。

```sql
SELECT "id", "title" FROM "todos" WHERE "id" = $1 LIMIT $2
```

给 `$select` 加上 `done`，SQL 和响应就会同时多出这个字段。如果服务端业务逻辑还需要其他列，Luxo 会读取这些列，响应仍只返回客户端选中的字段。

## 快速开始

准备 **64 位 Go 1.27.4+** 和 **PostgreSQL**。

Beta.3 模块标签可用前，可按 [Beta.2 快速开始](https://github.com/light-speak/luxo/blob/v1.0.0-beta.2/README_CN.md#快速开始) 运行，或[从源码构建 CLI](.agents/skills/luxo/references/quick-start.md#find-a-matching-cli)。使用源码时跳过下面的安装代码块，完成第 1 步后在 `demo` 里[绑定本地核心与 PostgreSQL 模块](.agents/skills/luxo/references/quick-start.md#run-a-new-application)。

在 Bash 中安装后，确认版本为 `1.0.0-beta.3` 再创建项目。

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

**1. 创建项目，添加任务模块。**

```bash
luxo init demo
cd demo
luxo add todo
cp .env.example .env
```

**2. 用下面的模型替换 `origin/todo.luxo` 的内容。** `@crud` 会生成创建、单条查询、列表、更新和删除等接口。

```luxo
model Todo @crud {
  id: Int @serial
  title: String
  done: Boolean = false
}
```

在 `.env` 里设置 `DATABASE_PREFIX=demo_todo`，填好 PostgreSQL 连接信息。默认的嵌入模式直接用这个前缀作为库名。请用独立的空库，账号要能连接 `postgres` 库并在目标库执行迁移。目标库还不存在时，账号还需要建库权限。

**3. 生成 Go 代码和第一条迁移。**

```bash
luxo gen
luxo migrate diff initial
go mod tidy
```

先检查生成的 SQL。默认配置 `AUTO_MIGRATE=true` 会在启动时应用迁移。开发时可以打开 SQL 日志，观察每次调用读取了哪些列。

```bash
command -v luxo
DEBUG_SQL=true luxo run
```

**4. 创建并读取一个任务。** 保持服务运行，另开 Bash 进入 `demo/`。新终端不会继承上一步的 `PATH`。从 `luxo_bin=` 那行重新设置路径，源码构建则把同一份 `bin/` 目录加到 `PATH` 开头。

核对两个终端的 CLI 路径相同，版本为 `1.0.0-beta.3`。

```bash
command -v luxo
luxo --version
```

如果创建时返回的编号与 `1` 不同，请把第二条命令中的 `id` 换成实际编号。

```bash
luxo call createTodo 'title=Ship Luxo' --select id,title
luxo call getTodo id=1 --select id,title
```

```json
{"id":1,"title":"Ship Luxo"}
```

再试试 `luxo call getTodo id=1 --select id,title,done`。对比第一个终端里的两条查询，这次多查了一列，响应里也多了 `"done": false`。

想用 Node.js 运行开头的 TypeScript 示例，保持服务运行在 `8080` 端口。在与 `demo/` **同级**的客户端项目 `demo-client/` 里安装 [SDK 和生成器](packages/vite-plugin/README.md#install--安装)。将[独立生成脚本](packages/vite-plugin/README.md#standalone-sdk-generation)保存为 `generate.mjs`，把 `schema` 设为 `../demo/luxo.schema.json`，`outDir` 设为 `generated`。把 TypeScript 示例保存为同目录的 `main.mts`。在 `demo-client/` 里执行下面的命令。

```sh
node generate.mjs
pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir .tmp/luxo-example main.mts
node .tmp/luxo-example/main.mjs
```

## 继续开发

- **客户端** · [TypeScript](packages/client) · [React](packages/react) · [Vite](packages/vite-plugin) · [Dart](packages/dart) · [Kotlin](packages/kotlin) · [Swift](https://github.com/light-speak/luxo-swift)
- **服务端** · [语言特性](docs/reference.zh.md#语言特性) · [数据库迁移](docs/reference.zh.md#postgresql-迁移) · [架构](docs/reference.zh.md#架构)
- **项目** · [开发进度](docs/reference.zh.md#开发进度) · [参与贡献](docs/reference.zh.md#贡献) · [发布策略](docs/reference.zh.md#发布与稳定性规范)

<details><summary>安装 Luxo AI Skill</summary>

Beta.3 标签可用后，把下面一行发给 Codex，即可安装 [配套 Luxo Skill](.agents/skills/luxo/SKILL.md)。

```text
$skill-installer 从 https://github.com/light-speak/luxo/tree/v1.0.0-beta.3/.agents/skills/luxo 安装 Luxo Skill
```

新会话里试试 `$luxo 做一个 PostgreSQL 工单系统，只允许用户访问自己的工单，并用生成的 TypeScript SDK 验证。` 直接描述 Luxo 任务时，Codex 也可以自动选用已安装的 Skill。使用未打标签的构建时，把链接中的 `v1.0.0-beta.3` 换成对应的核心提交 SHA。Skill 会引导你安装匹配的 CLI 和 SDK，也提供[可运行示例](.agents/skills/luxo/references/quick-start.md#authenticated-example)。

</details>

<details><summary>实时流示例</summary>

### 实时流

本地单进程试跑时，先在 `.env` 里设置 `LUXO_EVENT_BACKEND=memory`，再执行 `luxo gen`。通知订阅使用标有 `@withAuth(stores: [id])` 的 `User` 模型，`id` 类型为 `Int`。比分流由 Go 实现，只试前两个例子时可以去掉最后一条声明。

```luxo
type DanmakuSnapshot { roomId: Int text: String }
type NotificationSnapshot { userId: Int text: String }
type ScoreEvent { matchId: Int score: Int }
event DanmakuSent(roomId: Int, danmaku: DanmakuSnapshot)
event NotificationCreated(userId: Int, notification: NotificationSnapshot)
// 事件驱动 + 过滤器
api watchDanmaku(roomId: Int): DanmakuSnapshot @stream(DanmakuSent) {
  it.roomId == roomId
}

// 身份过滤
api watchNotifications: NotificationSnapshot @stream(NotificationCreated) @auth(subject: User) {
  it.userId == my.id
}
// Go 完全控制
api watchLiveScore(matchId: Int): ScoreEvent @stream @native
```

</details>

<details><summary>发布标签和 Swift 修订</summary>

Beta.3 的 Go 标签为 `v1.0.0-beta.3`、`cmd/luxo/v1.0.0-beta.3`、`pkg/lux/pg/v1.0.0-beta.3`、`pkg/lux/nats/v1.0.0-beta.3`、`pkg/lux/cache/redis/v1.0.0-beta.3` 和 `pkg/lux/storage/s3/v1.0.0-beta.3`。

当前源码的 Swift 互通测试固定使用 [`06c549997b7805d03b95afc169e77fb50e6d6abe`](https://github.com/light-speak/luxo-swift/commit/06c549997b7805d03b95afc169e77fb50e6d6abe)。SDK 和服务端配套使用。锁 v3、LRPC v5 和存量数据的处理步骤见 [Beta.3 升级说明](docs/releases/1.0.0-beta.3.zh.md#从-beta2-升级)。

</details>

[名称由来](docs/reference.zh.md#为什么叫-luxo) · [框架对比](docs/reference.zh.md#为什么不用) · [Apache-2.0](LICENSE)
