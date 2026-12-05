# Luxo

[English](README.md) · [快速开始](#快速开始) · [参考手册](docs/reference.zh.md) · [性能实测](docs/benchmarks.md)

Luxo 从一份 `.luxo` Schema 生成类型化的 Go API、PostgreSQL 数据访问层和客户端 SDK。客户端选择的字段贯穿响应序列化和 SQL 查询。

## 快速开始

[安装 CLI，运行第一个 PostgreSQL 应用](docs/reference.zh.md#快速开始)。SDK 支持 [TypeScript](packages/client)、[Dart](packages/dart)、[Kotlin](packages/kotlin) 和 [Swift](https://github.com/light-speak/luxo-swift)。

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

[架构](docs/reference.zh.md#架构) · [发布策略](docs/reference.zh.md#发布与稳定性规范) · [发行页](https://github.com/light-speak/luxo/releases) · [Apache-2.0](LICENSE)
· [名称由来](docs/reference.zh.md#为什么叫-luxo) · [语言特性](docs/reference.zh.md#语言特性) · [框架对比](docs/reference.zh.md#为什么不用)
