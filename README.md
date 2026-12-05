# Luxo

[简体中文](README_CN.md) · [Quick start](#quick-start) · [Reference](docs/reference.md) · [Benchmarks](docs/benchmarks.md)

Luxo generates typed Go APIs, a PostgreSQL data layer, and client SDKs from a single `.luxo` schema. Client field selection carries through to serialization and SQL.

## Quick start

[Install the CLI and run your first app with PostgreSQL](docs/reference.md#quick-start). SDKs are available for [TypeScript](packages/client), [Dart](packages/dart), [Kotlin](packages/kotlin), and [Swift](https://github.com/light-speak/luxo-swift).

<details>
<summary>Streaming example</summary>

### Real-time Streams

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
api watchNotifications: NotificationSnapshot @stream(NotificationCreated) @auth {
  it.userId == my.id
}

// Go-controlled stream
api watchLiveScore(matchId: Int): ScoreEvent @stream @native
```

</details>

[Architecture](docs/reference.md#architecture) · [Release policy](docs/reference.md#release-and-stability-policy) · [Releases](https://github.com/light-speak/luxo/releases) · [Apache-2.0](LICENSE)
· <a name="why-luxo"></a>[Why Luxo?](docs/reference.md#why-luxo) · <a name="the-language"></a>[The language](docs/reference.md#the-language) · <a name="why-not"></a>[Comparison](docs/reference.md#why-not)
