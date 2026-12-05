# Luxo

[English](README.md) · [快速开始](#快速开始) · [参考手册](docs/reference.zh.md) · [性能实测](docs/benchmarks.md)

Luxo 从一份 `.luxo` Schema 生成类型化的 Go API、PostgreSQL 数据访问层和客户端 SDK。客户端选择的字段贯穿响应序列化和 SQL 查询。

## 快速开始

[快速开始与 CLI 安装](docs/reference.zh.md#快速开始)。下面的 API 示例无需数据库。

```luxo
api greet(name: String): String {
  "Hello, " + name
}
```

在[参考手册](docs/reference.zh.md#语言特性)里查看模型、查询和字段选择。SDK 源码见 [TypeScript](packages/client)、[Dart](packages/dart)、[Kotlin](packages/kotlin) 和 [Swift](https://github.com/light-speak/luxo-swift)。


<details>
<summary>实时流示例</summary>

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

## 架构

Luvia 网关通过 HTTP 和 WebSocket 支持 JSON 与 Luxo Binary。内嵌模式在一个 Go 进程运行网关和模块；集群模式分别部署，两者之间使用 Luxo RPC。当前支持 PostgreSQL。[架构详情](docs/reference.zh.md#架构)

## 性能实测

[查看吞吐、延迟和测试条件](docs/benchmarks.md)。报告覆盖 PostgreSQL 查询、Go HTTP/2、SDK 和浏览器应用。

## 发布状态

目标版本是 `v1.0.0-beta.1`。已发布产物以[发行页](https://github.com/light-speak/luxo/releases)为准。

<details>
<summary>Go 模块标签和 Swift 修订</summary>

候选版本使用根标签 `v1.0.0-beta.1` 及独立模块标签 `cmd/luxo/v1.0.0-beta.1`、`pkg/lux/pg/v1.0.0-beta.1`、`pkg/lux/nats/v1.0.0-beta.1`、`pkg/lux/cache/redis/v1.0.0-beta.1` 和 `pkg/lux/storage/s3/v1.0.0-beta.1`。CI 固定 Swift 修订 `376b4ca299069c43c7343f2b9d9285ed26e85f0d`。[发布策略](docs/reference.zh.md#发布与稳定性规范)

</details>

## 许可证

[Apache-2.0](LICENSE)
