# Luxo

[简体中文](README_CN.md) · [Quick start](#quick-start) · [Reference](docs/reference.md) · [Benchmarks](docs/benchmarks.md)

Luxo generates typed Go APIs, a PostgreSQL data layer, and client SDKs from a single `.luxo` schema. Client field selection carries through to serialization and SQL.

<a name="quick-start"></a>[Install the CLI and run your first app with PostgreSQL](docs/reference.md#quick-start). SDKs are available for [TypeScript](packages/client), [Dart](packages/dart), [Kotlin](packages/kotlin), and [Swift](https://github.com/light-speak/luxo-swift).

<details><summary>Streaming example</summary>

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

<details><summary>Release tags and Swift revision</summary>

Go tags are `v1.0.0-beta.1`, `cmd/luxo/v1.0.0-beta.1`, `pkg/lux/pg/v1.0.0-beta.1`, `pkg/lux/nats/v1.0.0-beta.1`, `pkg/lux/cache/redis/v1.0.0-beta.1`, and `pkg/lux/storage/s3/v1.0.0-beta.1`. Swift CI pins `376b4ca299069c43c7343f2b9d9285ed26e85f0d`.

</details>

[Architecture](docs/reference.md#architecture) · [Release policy](docs/reference.md#release-and-stability-policy) · [Releases](https://github.com/light-speak/luxo/releases) · [Apache-2.0](LICENSE) · <a name="why-luxo"></a>[Why Luxo?](docs/reference.md#why-luxo) · <a name="the-language"></a>[The language](docs/reference.md#the-language) · <a name="why-not"></a>[Comparison](docs/reference.md#why-not)
