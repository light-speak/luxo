# Luxo

[English](README.md) · [快速开始](#快速开始) · [参考手册](docs/reference.zh.md) · [性能实测](docs/benchmarks.md)

Luxo 从一份 `.luxo` Schema 生成类型化的 Go API、PostgreSQL 数据访问层和客户端 SDK。客户端选择的字段贯穿响应序列化和 SQL 查询。

<a name="快速开始"></a>[安装 CLI，运行第一个 PostgreSQL 应用](docs/reference.zh.md#快速开始)。SDK 支持 [TypeScript](packages/client)、[Dart](packages/dart)、[Kotlin](packages/kotlin) 和 [Swift](https://github.com/light-speak/luxo-swift)。

<details><summary>安装 Luxo AI Skill</summary>

把下面一行发给 Codex，即可安装 [Luxo 官方 Skill](.agents/skills/luxo/SKILL.md)。

```text
$skill-installer 从 https://github.com/light-speak/luxo/tree/main/.agents/skills/luxo 安装 Luxo Skill
```

新会话里试试 `$luxo 做一个 PostgreSQL 工单系统，只允许用户访问自己的工单，并用生成的 TypeScript SDK 验证。` 直接描述 Luxo 任务时，Codex 也可以自动选用已安装的 Skill。把安装链接中的 `main` 换成提交 SHA 可以固定版本。Skill 会引导你安装匹配的 CLI 和 SDK，也提供[可运行示例](.agents/skills/luxo/references/quick-start.md#authenticated-example)。

</details>

<details><summary>实时流示例</summary>

### 实时流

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

Go 标签为 `v1.0.0-beta.1`、`cmd/luxo/v1.0.0-beta.1`、`pkg/lux/pg/v1.0.0-beta.1`、`pkg/lux/nats/v1.0.0-beta.1`、`pkg/lux/cache/redis/v1.0.0-beta.1` 和 `pkg/lux/storage/s3/v1.0.0-beta.1`。

主线的 Swift 兼容性测试固定使用 [`c060e3aeb75e5f5fdb7fb0c5cc6ed025c0d5cb42`](https://github.com/light-speak/luxo-swift/commit/c060e3aeb75e5f5fdb7fb0c5cc6ed025c0d5cb42)。WebSocket 摘流和按需恢复订阅需要配套的新版 SDK 和服务端，已发布的 Beta.1 包不含这些功能。

</details>

[架构](docs/reference.zh.md#架构) · [发布策略](docs/reference.zh.md#发布与稳定性规范) · [发行页](https://github.com/light-speak/luxo/releases) · [Apache-2.0](LICENSE) · [名称由来](docs/reference.zh.md#为什么叫-luxo) · [语言特性](docs/reference.zh.md#语言特性) · [框架对比](docs/reference.zh.md#为什么不用)
