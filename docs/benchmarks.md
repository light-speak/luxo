# Luxo benchmarks

**Snapshot** · `1.0.0-beta.1` candidate [`01ca34a`](https://github.com/light-speak/luxo/commit/01ca34a018a131314c9d3b154ffc889f6a40bbc9) · Go 1.27.4 · Apple M4 Max, macOS 27.2.1

The server benchmarks ran in a Colima Linux ARM64 VM. SDK and browser clients ran on the macOS host. Every timed API response was checked. Follow-up cohorts identify their source revisions separately.

[Go HTTP/2](#go-http2) · [Native Go RPC](benchmarks/native-rpc.md) · [PostgreSQL queries](#postgresql-queries) · [SDK clients](#sdk-clients) · [Swift transports](#swift-transports-on-macos) · [Browser applications](#browser-applications) · [Sample data](#sample-data)

## Go HTTP/2

4 KiB echo, eight concurrent requests over warm connections, five seconds of warmup and ten seconds of measurement per run. The server and load client each had two CPUs, with 1 GiB and 512 MiB of memory, respectively. The workload uses loopback with authentication, request logging and compression disabled. REST JSON includes JSON and Base64 encoding. Connect 1.21.0 and grpc-go 1.84.0 use Protobuf. The Luxo rows labeled “standard clients” use Go's standard HTTP/2 client with the dedicated Luxo HTTP/2 server.

| Scenario | Implementation | Requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: |
| H2C, standard clients | Luxo HTTP/2 | 51,185 [49,995–51,623] | 135.2 | 315.4 | 471.0 |
| H2C, standard clients | grpc-go | 79,378 [75,867–79,894] | 90.1 | 198.7 | 286.7 |
| H2C, standard clients | REST JSON | 23,009 [22,634–23,467] | 319.5 | 671.7 | 852.0 |
| H2C, standard clients | Connect | 29,324 [28,404–29,669] | 251.9 | 516.1 | 712.7 |
| TLS 1.3, standard clients | grpc-go | 68,367 [64,738–70,560] | 106.5 | 219.1 | 311.3 |
| TLS 1.3, standard clients | Luxo HTTP/2 | 49,832 [47,474–51,805] | 137.2 | 319.5 | 483.3 |
| H2C, tuned Luxo benchmark client | grpc-go | 79,598 [79,217–79,979] | 90.1 | 196.6 | 278.5 |
| H2C, tuned Luxo benchmark client | Luxo HTTP/2 | 74,657 [74,284–75,029] | 94.2 | 219.1 | 356.4 |
| TLS 1.3, tuned Luxo benchmark client | grpc-go | 69,193 [67,832–70,553] | 105.5 | 217.1 | 307.2 |
| TLS 1.3, tuned Luxo benchmark client | Luxo HTTP/2 | 69,860 [69,163–70,558] | 101.4 | 225.3 | 368.6 |

The standard-client cohorts had four runs per implementation. The tuned cohorts had two. The tuned Luxo benchmark client changes read-buffer reuse, write coalescing and flow-control updates. The Luxo server binary stays the same, and grpc-go uses its ordinary client in both cohorts.

The [Go microservice report](benchmarks/framework-microservices.md) measures Luxo LRPC, Kitex TTHeader, grpc-go, and Kratos gRPC over direct and two-hop paths.

## PostgreSQL queries

Five implementations each returned the same 100 articles from PostgreSQL 16.14. The request determines the projection. Narrow selects `id`, `title` and `user.name`. Wide adds `content`, `summary`, `views` and `published`. Connect-Go accepts a Protobuf FieldMask over the article fields and the nested author, and shares its pgx store with gqlgen. The database, server and client each had one fixed CPU. The database connection pool was capped at two. Requests ran with eight concurrent calls over cleartext HTTP/2. All 3,550,820 timed responses passed byte-for-byte validation across 100 runs. [Source revision `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27)

![Requests per second and P95 latency for five PostgreSQL implementations across both fixtures and projections](benchmarks/postgresql-4891d13.svg)

### Original fixture

The original fixture contains 128 articles and 16 users. Each implementation occupied each run position once for each projection. The two projections account for 1,726,761 timed requests.

| Implementation | Narrow requests/s | Wide requests/s | Narrow P95 (ms) | Wide P95 (ms) | Narrow body | Wide body |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Luxo Binary | 9,111 | 2,647 | 1.21 | 3.60 | 2,249 B | 311,004 B |
| Connect-Go + Protobuf | 8,648 | 2,345 | 1.34 | 4.13 | 2,507 B | 311,807 B |
| Gin + Ent | 3,802 | 1,207 | 3.60 | 10.75 | 5,548 B | 319,998 B |
| Gin + GORM | 3,506 | 1,182 | 3.93 | 11.01 | 5,548 B | 319,998 B |
| gqlgen + pgx | 1,317 | 513 | 7.73 | 19.40 | 5,562 B | 320,012 B |

### Mixed-width fixture

The mixed fixture preserves the schema, indexes, and ordering. It uses distinct article bodies of 96, 512, 2,048 and 6,144 bytes, with 60 of the first 100 articles assigned to one author. The two projections account for 1,824,059 timed requests across the same five-round schedule.

| Implementation | Narrow requests/s | Wide requests/s | Narrow P95 (ms) | Wide P95 (ms) | Narrow body | Wide body |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Luxo Binary | 9,206 | 2,722 | 1.18 | 3.47 | 2,249 B | 149,064 B |
| Connect-Go + Protobuf | 8,807 | 2,661 | 1.28 | 3.60 | 2,507 B | 149,867 B |
| Gin + Ent | 3,908 | 1,616 | 3.47 | 8.26 | 5,548 B | 158,078 B |
| Gin + GORM | 3,618 | 1,594 | 3.74 | 8.39 | 5,548 B | 158,078 B |
| gqlgen + pgx | 1,341 | 787 | 7.60 | 12.58 | 5,562 B | 158,092 B |

The timer covers the database work, encoding, transfer, and byte validation of the complete response. Narrow reads three article columns and wide reads seven. Each list issues three SQL statements, including the total and batched author query. The table reports medians of per-run statistics. The data file also includes P50, P99, the throughput range, SQL statements, and the original measurements. [Replay commands](../benchmark/compare/README.md#postgresql-and-browser) · [Per-run data and build provenance](benchmarks/4891d13-postgresql.json)

The builds use Go 1.27.4 and each implementation retains its database stack. The linked pgx versions are 5.13.0 for Luxo, 5.10.0 for Connect-Go and gqlgen, 5.9.1 for Ent, and 5.6.0 for GORM. Connect-Go 1.21.0 uses Protobuf 1.36.12.

### Protobuf and JSON with identical SQL

The same Connect-Go executable serves both codecs using the same FieldMask and original fixture. The verifier checks that both codecs execute the same three SQL statements for each projection. The timing uses eight concurrent requests over cleartext HTTP/2. The server, load client, and database each have one CPU, and the database pool is capped at two. Four alternating rounds per projection account for 745,878 byte-verified requests.

| Projection | Codec | Requests/s | P50 (ms) | P95 (ms) | P99 (ms) | Request body | Response body |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Narrow | Protobuf | 8,713 | 0.868 | 1.311 | 1.442 | 37 B | 2,507 B |
| Narrow | JSON | 5,913 | 1.212 | 1.884 | 2.015 | 92 B | 5,741 B |
| Wide | Protobuf | 2,331 | 3.408 | 4.096 | 4.522 | 73 B | 311,807 B |
| Wide | JSON | 1,663 | 4.850 | 5.833 | 6.423 | 124 B | 320,791 B |

The latencies cover the database, server encoding, transfer, and response byte validation. The body sizes come from the timing runs. The dataset also records the separate contract exchanges and the JSON preflight digests used for byte validation. [Per-run data and matching SQL](benchmarks/4891d13-postgresql.json)

The input hashes describe the measured build. The published runner checks the same query options in a separate validation function before dispatch.

<details>
<summary>Earlier four-implementation benchmark on `01ca34a`</summary>

Each request returns 100 articles from a warm PostgreSQL 16.14 fixture with 128 articles and 16 related users. Narrow selects `id`, `title` and `user.name`. Wide adds `content`, `summary`, `views` and `published`. The query harness uses eight concurrent H2C requests and four rounds with rotating implementation order. The server, client and database each had one CPU, with a database connection pool capped at two.

![PostgreSQL throughput and P95 latency for narrow and wide projections](benchmarks/postgresql-01ca34a.png)

| Workload | Implementation | Requests/s [range] | P50 (ms) | P95 (ms) | P99 (ms) |
| --- | --- | ---: | ---: | ---: | ---: |
| Narrow projection | Luxo Binary | 8,001 [6,861–9,127] | 0.96 | 1.51 | 1.90 |
| Narrow projection | Gin + GORM | 3,406 [3,056–3,514] | 2.29 | 4.06 | 5.11 |
| Narrow projection | Gin + Ent | 3,768 [3,731–4,013] | 2.10 | 3.57 | 4.52 |
| Narrow projection | gqlgen + pgx | 1,270 [1,160–1,439] | 6.29 | 8.26 | 9.31 |
| Wide projection | Luxo Binary | 2,573 [2,539–2,631] | 3.11 | 3.70 | 4.03 |
| Wide projection | Gin + GORM | 1,164 [1,146–1,214] | 6.55 | 11.27 | 14.02 |
| Wide projection | Gin + Ent | 1,186 [1,170–1,253] | 6.49 | 11.14 | 13.50 |
| Wide projection | gqlgen + pgx | 501 [499–517] | 15.99 | 19.66 | 21.50 |

The clients validate the response body. SDK decoding is measured separately below. The workload uses synthetic, compressible text and warm reads. The comparison uses Gin 1.12.0, GORM 1.31.1, Ent 0.14.6 and gqlgen 0.17.97.

</details>

## SDK clients

[Candidate `4891d13` SDK echo and first-response measurements](benchmarks/sdk-echo.md).

4 KiB echo over warm TLS HTTP/2 connections with eight concurrent calls. The Node, Dart, and Kotlin results below use four paired rounds in alternating order with fresh processes. Each process warmed up with 8,000 calls and measured 40,000, checking every response byte. Latency ends at full decoding. Throughput includes validation. Each Go service ran with one CPU.

| Client runtime | Implementation | Requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: |
| Node ESM 26.9.0 | Luxo SDK | 19,807 [19,799–19,896] | 387.4 | 531.6 | 830.5 |
| Node ESM 26.9.0 | gRPC SDK | 18,041 [17,675–18,207] | 424.0 | 614.3 | 955.5 |
| Dart AOT 3.13.4 | Luxo SDK | 15,274 [15,207–15,394] | 509.0 | 661.4 | 808.0 |
| Dart AOT 3.13.4 | gRPC SDK | 14,587 [14,518–14,725] | 525.0 | 675.4 | 805.6 |
| Kotlin JVM, JDK 26.0.1 | Luxo SDK | 17,493 [15,695–18,088] | 431.6 | 673.7 | 948.7 |
| Kotlin JVM, JDK 26.0.1 | gRPC SDK | 14,723 [11,010–15,831] | 499.1 | 850.3 | 1,204.6 |

The Luxo TypeScript (`@luxojs/client`), Dart (`luxo_client`) and Kotlin (`com.luxo:luxo-client`) builds all use `1.0.0-beta.1` from core commit `01ca34a`. The comparison SDKs are `@grpc/grpc-js` 1.14.6, Dart `grpc` 5.2.0, and grpc-java 1.85.1 with grpc-kotlin-stub 1.5.0.

### Swift transports on macOS

All three clients used Swift 6.4.2 on Apple M4 Max with macOS 27.2.1. The workload was 4 KiB echo over warm TLS 1.3 HTTP/2 with eight concurrent calls. Six rounds covered all six client orders. Each invocation used a fresh client process, warmed up with 8,000 calls, and timed 40,000 byte-verified responses. All 720,000 timed calls succeeded.

Both Luxo clients used the same generated API, SDK commit [`376b4ca`](https://github.com/light-speak/luxo-swift/commit/376b4ca299069c43c7343f2b9d9285ed26e85f0d), and dedicated Go HTTP/2 server. The URLSession client used the original benchmark build and certificate delegate. The LuxoNIO client linked the SDK's `LuxoNIO` product and used `NIOHTTPTransport.connect` with the test CA. gRPC Swift 2.4.4 used the SwiftNIO HTTP/2 transport 2.11.0. Each Go service ran with one CPU and a 512 MiB limit. The gRPC server used fixed 8 MiB connection and stream windows. This is a macOS SDK measurement.

| Implementation | Requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | ---: | ---: | ---: | ---: |
| Luxo SDK · URLSession | 8,935 [8,895–8,995] | 886.4 | 1,069.1 | 1,202.0 |
| Luxo SDK · LuxoNIO | 18,826 [18,637–18,958] | 414.5 | 535.5 | 731.2 |
| gRPC Swift · SwiftNIO | 13,385 [13,073–13,556] | 582.0 | 738.7 | 994.9 |

Values are medians across runs. The request-rate range is the minimum and maximum across the six runs. The public `swift-transports` profile builds all three clients and runs the six orders. [Run the Swift transport comparison](../benchmark/compare/README.md#swift-transports-on-macos) · [Swift per-run measurements and build provenance](benchmarks/01ca34a-swift-transports.json)

<details>
<summary>Earlier four-round Swift cohort</summary>

| Client runtime | Implementation | Requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: |
| Swift macOS | Luxo SDK · URLSession | 8,918 [8,732–8,935] | 887.8 | 1,074.7 | 1,218.9 |
| Swift macOS | gRPC Swift · SwiftNIO | 13,096 [12,497–13,261] | 595.3 | 764.2 | 985.7 |

That cohort used Swift 6.4.2 for Luxo URLSession and Swift 6.3.3 for the gRPC build. Its samples are in [the original full dataset](benchmarks/01ca34a-runs.json).

</details>

## SDK queries

[Generated SDK queries with direct and gateway routes](benchmarks/sdk-projection.md) records the latency of full-row reads and database projection while returning the same fields.

## Browser applications

React 19.2.5 and Vue 3.4.3 ran in headless Edge 158.0.4370.45. Each journey loads a 100-row first page, opens the 28-row second page and opens the same article detail. Each of the eight combinations completed 24 journeys in balanced order. Both frontends used identical interactions and verified page contents. Luxo used its generated TypeScript SDK. The comparison APIs used Fetch. A same-origin loopback proxy used HTTP/1.1 on both legs.

| Frontend | Backend | Initial P50 / P95 (ms) | Next page P50 / P95 (ms) | Detail P50 / P95 (ms) |
| --- | --- | ---: | ---: | ---: |
| React | Gin + Ent | 37.8 / 47.4 | 43.6 / 46.8 | 47.6 / 49.1 |
| React | Gin + GORM | 44.5 / 47.0 | 42.8 / 46.9 | 46.4 / 48.8 |
| React | gqlgen + pgx | 46.3 / 52.5 | 42.5 / 48.4 | 45.9 / 49.1 |
| React | Luxo Binary | 40.9 / 47.4 | 43.6 / 47.2 | 47.5 / 49.0 |
| Vue | Gin + Ent | 38.6 / 47.1 | 44.1 / 48.2 | 47.0 / 49.2 |
| Vue | Gin + GORM | 45.6 / 47.8 | 42.8 / 47.4 | 46.8 / 49.1 |
| Vue | gqlgen + pgx | 46.2 / 47.6 | 44.6 / 48.4 | 48.0 / 49.2 |
| Vue | Luxo Binary | 43.5 / 46.9 | 44.4 / 47.4 | 47.7 / 49.1 |

Timing starts at navigation or in the click handler and ends at the second `requestAnimationFrame` callback after DOM commit. This measures the time to a paint opportunity, including frame scheduling.

The [four-API browser remeasure](benchmarks/browser-phases.md) records API request, decode, DOM commit and frame timings for all 192 timed journeys.

The [five-API browser remeasure](benchmarks/browser-connect.md) adds generated Connect-Web clients and reports the measured API, DOM, and frame timings for 300 verified React and Vue journeys.

## Sample data

[Per-run measurements for `01ca34a`](benchmarks/01ca34a-runs.json). The file contains 32 Go HTTP/2 runs, 32 PostgreSQL runs, 32 SDK runs and 192 browser journeys.

Use these measurements to recompute the published tables and figure. Rerunning the workloads requires the archived comparison harness, fixtures and build inputs.

The network tables report medians of per-run statistics and the minimum and maximum observed throughput. Go HTTP/2 and PostgreSQL latency quantiles come from histogram bucket upper bounds. SDK quantiles use nearest rank within each run. Browser P50 is the median and P95 is nearest rank across the 24 journeys in each cell. Browser samples include DOM commit and frame timing in milliseconds. Network samples report latency in nanoseconds and throughput in verified requests per second.

[Swift transport follow-up](benchmarks/01ca34a-swift-transports.json). The file contains 18 Swift runs from the six-round cohort above.
