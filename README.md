# Luxo

[简体中文](README_CN.md) · [Quick start](#quick-start) · [Reference](docs/reference.md) · [Benchmarks](docs/benchmarks.md)

Luxo generates typed Go APIs, a PostgreSQL data layer, and client SDKs from a single `.luxo` schema. Client field selection carries through to serialization and SQL.

<a name="quick-start"></a>[Install the CLI and run your first app with PostgreSQL](docs/reference.md#quick-start). SDKs are available for [TypeScript](packages/client), [Dart](packages/dart), [Kotlin](packages/kotlin), and [Swift](https://github.com/light-speak/luxo-swift).

<details><summary>Install the Luxo AI Skill</summary>

Paste one line into Codex to install the [official Luxo Skill](.agents/skills/luxo/SKILL.md).

```text
$skill-installer Install the Luxo skill from https://github.com/light-speak/luxo/tree/main/.agents/skills/luxo
```

In a new session, try `$luxo Build a PostgreSQL help desk with account-owned tickets and verify it with a generated TypeScript client.` Codex can also select the installed Skill when your prompt describes a Luxo task. For a pinned Skill, replace `main` in the URL with a commit SHA. The Skill guides installation of the matching CLI and SDK and includes a [working example](.agents/skills/luxo/references/quick-start.md#authenticated-example).

</details>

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

Go tags are `v1.0.0-beta.1`, `cmd/luxo/v1.0.0-beta.1`, `pkg/lux/pg/v1.0.0-beta.1`, `pkg/lux/nats/v1.0.0-beta.1`, `pkg/lux/cache/redis/v1.0.0-beta.1`, and `pkg/lux/storage/s3/v1.0.0-beta.1`.

On `main`, Swift compatibility tests pin [`9e032df5201aa55ab8bc6530a62b74bc6504f33a`](https://github.com/light-speak/luxo-swift/commit/9e032df5201aa55ab8bc6530a62b74bc6504f33a). WebSocket drain and opt-in subscription recovery require the newer SDK and server. The published Beta.1 packages do not include them.

</details>

[Architecture](docs/reference.md#architecture) · [Release policy](docs/reference.md#release-and-stability-policy) · [Releases](https://github.com/light-speak/luxo/releases) · [Apache-2.0](LICENSE) · <a name="why-luxo"></a>[Why Luxo?](docs/reference.md#why-luxo) · <a name="the-language"></a>[The language](docs/reference.md#the-language) · <a name="why-not"></a>[Comparison](docs/reference.md#why-not)
