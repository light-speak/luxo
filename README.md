# Luxo

[简体中文](README_CN.md) · [Quick start](#quick-start) · [Reference](docs/reference.md) · [Benchmarks](docs/benchmarks.md)

Luxo generates typed Go APIs, a PostgreSQL data layer, and client SDKs from a single `.luxo` schema. Client field selection carries through to serialization and SQL.

## Quick start

[Quick start and CLI installation](docs/reference.md#quick-start). The example below runs without a database.

```luxo
api greet(name: String): String {
  "Hello, " + name
}
```

Use the [reference](docs/reference.md#the-language) to explore models, queries, and field selection. SDK sources live in [TypeScript](packages/client), [Dart](packages/dart), [Kotlin](packages/kotlin), and [Swift](https://github.com/light-speak/luxo-swift).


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

## Architecture

The Luvia gateway supports JSON and Luxo Binary over HTTP and WebSocket. In embedded mode the gateway and modules run in one Go process. Cluster mode deploys them separately and uses Luxo RPC between modules. PostgreSQL is the supported database backend. [Architecture details](docs/reference.md#architecture)

## Benchmarks

[Read measured throughput, latency, and test conditions](docs/benchmarks.md). The report covers PostgreSQL queries, Go HTTP/2, SDKs, and browser applications.

## Release status

The target is `v1.0.0-beta.1`. Consult [releases](https://github.com/light-speak/luxo/releases) for published artifacts.

<details>
<summary>Go module tags and Swift revision</summary>

The candidate uses root tag `v1.0.0-beta.1` and independent module tags `cmd/luxo/v1.0.0-beta.1`, `pkg/lux/pg/v1.0.0-beta.1`, `pkg/lux/nats/v1.0.0-beta.1`, `pkg/lux/cache/redis/v1.0.0-beta.1`, and `pkg/lux/storage/s3/v1.0.0-beta.1`. CI pins Swift to `376b4ca299069c43c7343f2b9d9285ed26e85f0d`. See the [release policy](docs/reference.md#release-and-stability-policy).

</details>

## License

[Apache-2.0](LICENSE)
