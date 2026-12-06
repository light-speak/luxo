# SDK queries with direct and gateway routes

The same generated API returned 128 product names through either a direct TLS HTTP/2 request or a TLS HTTP/2 request to the generated gateway, which forwarded the call to the service over LRPC. Both query variants returned the same names. The full-row query selected every PostgreSQL column, including the 4 KiB description on each row. The projected query selected `name` and `id`. The SDK received a Binary response for both variants. [Luxo core `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27) · [Swift SDK `376b4ca`](https://github.com/light-speak/luxo-swift/commit/376b4ca299069c43c7343f2b9d9285ed26e85f0d)

The generated clients and Go 1.27.4 services ran on Apple M4 Max with macOS 27.2.1. PostgreSQL ran in Colima Linux ARM64 with a one-CPU, 512 MiB limit. Each route ran with one request in flight per client. Each module format warmed both query variants 20 times, then ran three alternating batches of 50 requests per variant. The timer includes client encoding, network, service execution, database work, and response decoding. Assertions ran after each measured call.

| Client | Route | Full row P50 / P95 / P99 (ms) | Projected P50 / P95 / P99 (ms) |
| --- | --- | ---: | ---: |
| Node ESM 26.9.0 | Direct | 1.711 / 1.965 / 2.158 | 0.575 / 0.638 / 0.698 |
| Node ESM 26.9.0 | Gateway | 1.731 / 2.134 / 2.842 | 0.623 / 0.711 / 1.047 |
| Dart AOT 3.13.4 | Direct | 1.574 / 1.854 / 1.957 | 0.445 / 0.482 / 0.497 |
| Dart AOT 3.13.4 | Gateway | 1.643 / 1.925 / 2.036 | 0.491 / 0.532 / 0.559 |
| Kotlin JVM on JDK 26.0.1 | Direct | 1.817 / 2.242 / 2.671 | 0.645 / 0.857 / 1.046 |
| Kotlin JVM on JDK 26.0.1 | Gateway | 1.860 / 2.251 / 2.782 | 0.697 / 0.900 / 1.118 |
| Swift 6.4.2 · LuxoNIO | Direct | 1.586 / 1.813 / 1.908 | 0.450 / 0.484 / 0.504 |
| Swift 6.4.2 · LuxoNIO | Gateway | 1.542 / 1.796 / 1.984 | 0.488 / 0.548 / 0.613 |

Percentiles use nearest rank across the 150 calls per cell. Routes ran in separate invocations on a shared host. P99 describes the observed tail in each cell. The dataset also contains Node CJS samples. Each of the 3,000 timed calls returned the expected names. The runner verified all 3,400 HTTP/2 calls including warmup, the exact SQL, and 1,700 LRPC forwards across the gateway runs.

[Download the raw latencies, SQL counts, and build digests](4891d13-sdk-projection.json) · [Run the SQL projection comparison](../../tests/sdk-interop/README.md#same-output-sql-projection-comparison)
