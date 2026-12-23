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
```

生成的 TypeScript 客户端把字段选择传给 Go 服务。用下方的模型运行这次查询，PostgreSQL 收到的 SQL 只读取两列。

```sql
SELECT "id", "title" FROM "todos" WHERE "id" = $1 LIMIT $2
```

给 `$select` 加上 `done`，SQL 和响应就会同时多出这个字段。如果服务端业务逻辑还需要其他列，Luxo 会读取这些列，响应仍只返回客户端选中的字段。

## 快速开始

用 CLI 就能复现上面的查询。准备 **64 位 Go 1.27.4+** 和一个运行中的 **PostgreSQL** 实例。将 `GOBIN` 目录加入 `PATH`，默认是 `$(go env GOPATH)/bin`。以下示例使用 [v1.0.0-beta.2](https://github.com/light-speak/luxo/releases/tag/v1.0.0-beta.2)。

**1. 创建项目，添加任务模块。**

```bash
go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.2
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
DEBUG_SQL=true luxo run
```

**4. 新开终端，进入 `demo/`，创建并读取一个任务。** 如果创建时返回的编号不是 `1`，请把查询中的 `id` 换成实际编号。

```bash
luxo call createTodo 'title=Ship Luxo' --select id,title
luxo call getTodo id=1 --select id,title
```

```json
{"id":1,"title":"Ship Luxo"}
```

再试试 `luxo call getTodo id=1 --select id,title,done`。对比第一个终端里的两条查询，这次多查了一列，响应里也多了 `"done": false`。

想运行开头的 TypeScript 示例，可以把 `demo/luxo.schema.json` 交给 [SDK 生成器](packages/vite-plugin/README.md#standalone-sdk-generation)，将客户端项目的 `outDir` 设为 `generated`。示例使用默认开发端口 `8080`。

## 继续开发

- **客户端** · [TypeScript](packages/client) · [React](packages/react) · [Vite](packages/vite-plugin) · [Dart](packages/dart) · [Kotlin](packages/kotlin) · [Swift](https://github.com/light-speak/luxo-swift)
- **服务端** · [语言特性](docs/reference.zh.md#语言特性) · [数据库迁移](docs/reference.zh.md#postgresql-迁移) · [架构](docs/reference.zh.md#架构)
- **项目** · [开发进度](docs/reference.zh.md#开发进度) · [参与贡献](docs/reference.zh.md#贡献) · [发布策略](docs/reference.zh.md#发布与稳定性规范)

<details><summary>安装 Luxo AI Skill</summary>

把下面一行发给 Codex，即可安装 [Luxo 官方 Skill](.agents/skills/luxo/SKILL.md)。

```text
$skill-installer 从 https://github.com/light-speak/luxo/tree/main/.agents/skills/luxo 安装 Luxo Skill
```

新会话里试试 `$luxo 做一个 PostgreSQL 工单系统，只允许用户访问自己的工单，并用生成的 TypeScript SDK 验证。` 直接描述 Luxo 任务时，Codex 也可以自动选用已安装的 Skill。把安装链接中的 `main` 换成提交 SHA 可以固定版本。Skill 会引导你安装匹配的 CLI 和 SDK，也提供[可运行示例](.agents/skills/luxo/references/quick-start.md#authenticated-example)。

</details>

<details><summary>实时流示例</summary>

### 实时流

其中，通知订阅需要项目已定义用于身份验证的 `User` 模型。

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
api watchNotifications: NotificationSnapshot @stream(NotificationCreated) @auth {
  it.userId == my.id
}
// Go 完全控制
api watchLiveScore(matchId: Int): ScoreEvent @stream @native
```

</details>

<details><summary>发布标签和 Swift 修订</summary>

Go 标签为 `v1.0.0-beta.2`、`cmd/luxo/v1.0.0-beta.2`、`pkg/lux/pg/v1.0.0-beta.2`、`pkg/lux/nats/v1.0.0-beta.2`、`pkg/lux/cache/redis/v1.0.0-beta.2` 和 `pkg/lux/storage/s3/v1.0.0-beta.2`。

当前源码的 Swift 互通测试固定使用 [`f6ca30f46896a293b3f6d778a792e27a9eb2c8db`](https://github.com/light-speak/luxo-swift/commit/f6ca30f46896a293b3f6d778a792e27a9eb2c8db)。使用 WebSocket 平滑下线和按需恢复订阅时，请将 SDK 和服务端一起升级到 Beta.2。切换到[新版锁文件](docs/reference.zh.md#wire-兼容性)时须一起重新生成客户端、网关和服务。

</details>

[名称由来](docs/reference.zh.md#为什么叫-luxo) · [框架对比](docs/reference.zh.md#为什么不用) · [Apache-2.0](LICENSE)
