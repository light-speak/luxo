# Native Go RPC on Linux ARM64

Go 1.27.4 on Apple M4 Max with Colima. The client and server each had two fixed CPU cores and memory limits of 512 MiB and 1 GiB respectively. Each pair used four alternating rounds, with five seconds of warmup and ten seconds of measurement per arm. Authentication, request logging and compression were disabled.

The LRPC and dedicated HTTP/2 servers share the generated Luxo schema and echo handlers. The dedicated HTTP/2 client uses unpatched `net/http` with a request buffer pool, sized response reads and an 8 KiB connection read buffer. The grpc-go pair uses standard grpc-go with generated Protobuf values. [Core revision `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27) · [Runner commands](../../benchmark/compare/README.md#native-go-rpc) · [Per-run data](4891d13-native-rpc.json)

## Go direct RPC

67,389,667 measured replies passed byte-for-byte verification. Latency columns are medians of the per-round percentiles. Runs with the same payload and worker count can belong to different pairs.

| Transport | Payload | Workers | Implementation | Requests/s (median [min–max]) | P50 (µs) | P95 (µs) | P99 (µs) | Pair |
| --- | ---: | ---: | --- | ---: | ---: | ---: | ---: | --- |
| Cleartext | 4 KiB | 8 | grpc-go | 77,233 [76,760–78,205] | 92.2 | 204.8 | 299.0 | lrpc-grpc-cleartext-4096b-c8 |
| Cleartext | 4 KiB | 8 | Luxo LRPC | 183,390 [182,430–185,371] | 32.3 | 100.4 | 159.7 | lrpc-grpc-cleartext-4096b-c8 |
| Cleartext | 4 KiB | 8 | Dedicated Luxo HTTP/2 | 50,597 [47,280–52,268] | 135.2 | 323.6 | 483.3 | lrpc-http2-cleartext-4096b-c8 |
| Cleartext | 4 KiB | 8 | Luxo LRPC | 181,614 [180,437–184,867] | 32.3 | 101.4 | 165.9 | lrpc-http2-cleartext-4096b-c8 |
| Cleartext | 4 KiB | 1 | grpc-go | 15,142 [15,043–15,411] | 65.5 | 75.8 | 103.4 | lrpc-grpc-cleartext-4096b-c1 |
| Cleartext | 4 KiB | 1 | Luxo LRPC | 26,071 [25,222–26,468] | 38.9 | 47.6 | 57.9 | lrpc-grpc-cleartext-4096b-c1 |
| Cleartext | 4 KiB | 1 | Dedicated Luxo HTTP/2 | 16,248 [16,218–16,386] | 59.4 | 71.7 | 112.6 | lrpc-http2-cleartext-4096b-c1 |
| Cleartext | 4 KiB | 1 | Luxo LRPC | 25,946 [25,581–26,478] | 38.9 | 46.6 | 51.7 | lrpc-http2-cleartext-4096b-c1 |
| Cleartext | 4 KiB | 32 | grpc-go | 109,921 [108,372–110,810] | 278.5 | 540.7 | 745.5 | lrpc-grpc-cleartext-4096b-c32 |
| Cleartext | 4 KiB | 32 | Luxo LRPC | 217,406 [215,298–219,730] | 103.4 | 360.4 | 901.1 | lrpc-grpc-cleartext-4096b-c32 |
| Cleartext | 4 KiB | 32 | Dedicated Luxo HTTP/2 | 53,834 [53,676–54,744] | 557.1 | 1015.8 | 1278.0 | lrpc-http2-cleartext-4096b-c32 |
| Cleartext | 4 KiB | 32 | Luxo LRPC | 215,042 [213,962–218,150] | 104.4 | 364.5 | 942.1 | lrpc-http2-cleartext-4096b-c32 |
| Cleartext | 128 B | 8 | grpc-go | 75,553 [74,862–75,899] | 102.4 | 159.7 | 247.8 | lrpc-grpc-cleartext-128b-c8 |
| Cleartext | 128 B | 8 | Luxo LRPC | 259,877 [254,258–267,246] | 26.6 | 55.8 | 72.7 | lrpc-grpc-cleartext-128b-c8 |
| Cleartext | 64 KiB | 8 | grpc-go | 24,992 [24,828–25,213] | 311.3 | 516.1 | 688.1 | lrpc-grpc-cleartext-65536b-c8 |
| Cleartext | 64 KiB | 8 | Luxo LRPC | 29,317 [28,476–29,622] | 229.4 | 606.2 | 983.0 | lrpc-grpc-cleartext-65536b-c8 |
| TLS 1.3 | 4 KiB | 8 | grpc-go | 70,092 [69,603–70,630] | 104.4 | 210.9 | 294.9 | grpc-tls-stock |
| TLS 1.3 | 4 KiB | 8 | Dedicated Luxo HTTP/2 | 51,116 [50,541–51,772] | 135.2 | 307.2 | 462.8 | grpc-tls-stock |

### Container resource samples

CPU is the median number of cores over the daemon intervals covered by each round. Sampled working set is the largest observed container working-set sample across rounds.

| Pair | Implementation | Client CPU cores | Server CPU cores | Client sampled working set (MiB) | Server sampled working set (MiB) |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| lrpc-grpc-cleartext-4096b-c8 | grpc-go | 1.21 | 1.15 | 8.7 | 8.2 |
| lrpc-grpc-cleartext-4096b-c8 | Luxo LRPC | 1.40 | 1.01 | 14.6 | 7.5 |
| lrpc-http2-cleartext-4096b-c8 | Dedicated Luxo HTTP/2 | 1.25 | 1.04 | 10.3 | 8.2 |
| lrpc-http2-cleartext-4096b-c8 | Luxo LRPC | 1.40 | 1.02 | 14.3 | 7.8 |
| lrpc-grpc-cleartext-4096b-c1 | grpc-go | 0.62 | 0.64 | 7.8 | 8.1 |
| lrpc-grpc-cleartext-4096b-c1 | Luxo LRPC | 0.52 | 0.43 | 7.0 | 6.8 |
| lrpc-http2-cleartext-4096b-c1 | Dedicated Luxo HTTP/2 | 0.79 | 0.64 | 9.0 | 8.1 |
| lrpc-http2-cleartext-4096b-c1 | Luxo LRPC | 0.50 | 0.42 | 7.0 | 6.7 |
| lrpc-grpc-cleartext-4096b-c32 | grpc-go | 1.28 | 1.36 | 14.1 | 8.4 |
| lrpc-grpc-cleartext-4096b-c32 | Luxo LRPC | 1.59 | 1.09 | 16.6 | 8.1 |
| lrpc-http2-cleartext-4096b-c32 | Dedicated Luxo HTTP/2 | 1.39 | 1.03 | 13.4 | 8.2 |
| lrpc-http2-cleartext-4096b-c32 | Luxo LRPC | 1.57 | 1.08 | 15.1 | 7.9 |
| lrpc-grpc-cleartext-128b-c8 | grpc-go | 0.89 | 0.96 | 8.6 | 8.2 |
| lrpc-grpc-cleartext-128b-c8 | Luxo LRPC | 1.25 | 1.15 | 8.0 | 7.7 |
| lrpc-grpc-cleartext-65536b-c8 | grpc-go | 1.24 | 1.29 | 34.0 | 24.4 |
| lrpc-grpc-cleartext-65536b-c8 | Luxo LRPC | 1.49 | 0.80 | 15.9 | 7.8 |
| grpc-tls-stock | grpc-go | 1.21 | 1.18 | 9.2 | 8.6 |
| grpc-tls-stock | Dedicated Luxo HTTP/2 | 1.22 | 1.08 | 10.2 | 8.2 |

## Warm TCP connections

A separate instrumented TCP loopback diagnostic observed pooled LRPC connections and HTTP/2 multiplexing. All nine runs verified 1,024 responses each with zero new connections after warmup.

| Concurrent calls | Luxo LRPC connections | Dedicated Luxo HTTP/2 connections | grpc-go connections |
| ---: | ---: | ---: | ---: |
| 1 | 1 | 1 | 1 |
| 8 | 8 | 1 | 1 |
| 32 | 32 | 1 | 1 |

The subsequent Linux probe reproduced the cleartext counts above. With TLS 1.3, dedicated Luxo HTTP/2 and grpc-go also used one warm connection at each concurrency level, with no new connections during the 1,024 verified responses in each run. The instrumented data records per-call server writes, reads, and bytes written. [Connection diagnostic samples](4891d13-native-connections.json)
