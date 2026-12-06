# Generated SDK echo on macOS

The clients ran on macOS 27.2.1 on an Apple M4 Max. The Go 1.27.4 servers ran in Colima Linux ARM64 with one CPU and 512 MiB of memory per server. Luxo used its dedicated HTTP/2 server and the generated clients, with Node over its HTTP/2 transport and Swift over LuxoNIO. The gRPC Swift server used fixed 8 MiB connection and stream windows. [Luxo core `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27) · [Swift SDK `376b4ca`](https://github.com/light-speak/luxo-swift/commit/376b4ca299069c43c7343f2b9d9285ed26e85f0d)

The comparison clients use `@grpc/grpc-js` 1.14.6, Dart `grpc` 5.2.0, grpc-java 1.85.1 with grpc-kotlin-stub 1.5.0, and gRPC Swift 2.4.4 with its SwiftNIO HTTP/2 transport 2.11.0.

## Warm connections

Each invocation warmed up with 8,000 calls and measured 40,000 calls with 4 KiB payloads and eight concurrent workers over TLS HTTP/2. Node, Dart, and Kotlin used four alternating rounds. Swift used six rounds covering all client orders. All 1,680,000 timed responses passed byte-for-byte verification. The table gives medians of the per-run metrics and the range of per-run throughput.

| Runtime | Client | Requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: |
| Node ESM 26.9.0 | Luxo SDK | 19,732 [19,625–20,003] | 388.6 | 537.3 | 861.8 |
| Node ESM 26.9.0 | gRPC SDK | 18,071 [17,812–18,170] | 423.1 | 617.4 | 930.6 |
| Dart AOT 3.13.4 | Luxo SDK | 15,442 [15,419–15,651] | 503.3 | 650.0 | 791.4 |
| Dart AOT 3.13.4 | gRPC SDK | 14,855 [14,825–14,890] | 515.6 | 658.3 | 778.4 |
| Kotlin JVM on JDK 26.0.1 | Luxo SDK | 19,360 [19,267–19,547] | 398.6 | 531.3 | 739.9 |
| Kotlin JVM on JDK 26.0.1 | gRPC SDK | 18,756 [18,644–18,874] | 415.1 | 544.9 | 687.4 |
| Swift 6.4.2 | LuxoNIO | 19,000 [18,815–19,084] | 410.7 | 534.6 | 733.5 |
| Swift 6.4.2 | gRPC SwiftNIO | 13,433 [13,234–13,589] | 579.0 | 743.8 | 988.1 |

The Swift URLSession configuration reached 8,988 requests/s [8,801–9,041], with P50/P95/P99 of 880.2/1,078.5/1,215.7 µs. It uses the same generated API and the same server as LuxoNIO.

## First verified response

The server remained ready across 24 balanced rounds. Timing starts when the runner spawns a fresh client process and ends when it receives confirmation of the first verified 4 KiB echo. It includes client startup, connection establishment, and the first TLS HTTP/2 call. The percentiles use nearest rank across launches.

| Client | P50 (ms) | P95 (ms) | P99 (ms) |
| --- | ---: | ---: | ---: |
| Node Luxo SDK | 109.141 | 115.738 | 119.940 |
| Node gRPC SDK | 119.470 | 121.713 | 123.258 |
| Dart Luxo SDK | 14.489 | 15.582 | 16.488 |
| Dart gRPC SDK | 36.271 | 37.425 | 39.931 |
| Kotlin Luxo SDK | 230.776 | 237.767 | 246.359 |
| Kotlin gRPC SDK | 692.475 | 782.578 | 805.106 |
| Swift LuxoNIO | 10.245 | 10.542 | 10.676 |
| Swift gRPC SwiftNIO | 11.921 | 12.214 | 12.294 |
| Swift URLSession | 18.990 | 19.591 | 19.910 |

The dataset includes all 42 warm runs, all 216 verified startup launches, image and input digests, and client CPU time and peak RSS for whole warm-run invocations. The SDK data covers the listed macOS runtimes. [Download the dataset](4891d13-sdk-echo.json) · [Run the SDK comparison](../../benchmark/compare/README.md#sdk-clients) · [Run the first-response measurement](../../benchmark/compare/README.md#sdk-startup-and-first-response)
