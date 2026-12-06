# Go microservice RPC on Linux ARM64

Go 1.27.4 on Apple M4 Max with Colima. The fixed 4 KiB cleartext unary calls use TCP loopback within one network namespace. Direct paths have two client cores and two server cores. Two-hop paths have two client cores and a separate fixed core for each of the two services. Both services in each chain use the same framework.

Kitex v0.16.4 uses its generated Protobuf stubs with TTHeader and a long connection pool. Kratos v3.0.0 uses generated Protobuf over grpc-go v1.84.0 and a fixed endpoint with `pick_first`. The native controls use the Luxo LRPC runtime and grpc-go respectively. Kitex logged compatibility warnings from dynamicgo and sonic/ast under this Go toolchain. Requests use no TLS, compression, or authentication.

All 52,489,444 timed replies passed byte verification. Four rounds alternate the starting implementation. Each arm warms up for five seconds, then measures for ten seconds. Latency columns are medians of per-round percentiles.

[Replay the workloads](../../benchmark/compare/README.md#kitex-and-kratos-microservices) · [Per-round measurements](4891d13-framework-microservices.json)

## Throughput and latency

| Path | Workers | Implementation | Requests/s (median [min–max]) | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | ---: | --- | ---: | ---: | ---: | ---: |
| direct | 1 | Luxo LRPC | 24,130 [23,973–24,204] | 41.0 | 50.7 | 58.9 |
| direct | 1 | Kitex TTHeader | 16,721 [16,637–16,801] | 56.8 | 69.6 | 122.9 |
| direct | 1 | grpc-go | 14,172 [14,114–14,265] | 69.6 | 81.9 | 124.9 |
| direct | 1 | Kratos gRPC | 13,861 [13,797–14,029] | 71.7 | 84.0 | 141.3 |
| direct | 8 | Luxo LRPC | 185,013 [182,625–186,686] | 32.0 | 98.3 | 163.8 |
| direct | 8 | Kitex TTHeader | 127,019 [126,987–128,501] | 49.7 | 147.5 | 264.2 |
| direct | 8 | grpc-go | 72,864 [72,563–72,927] | 98.3 | 217.1 | 311.3 |
| direct | 8 | Kratos gRPC | 65,008 [64,738–65,642] | 109.6 | 241.7 | 335.9 |
| direct | 32 | Luxo LRPC | 220,023 [215,624–220,857] | 101.4 | 344.1 | 999.4 |
| direct | 32 | Kitex TTHeader | 171,929 [169,796–177,031] | 143.4 | 507.9 | 1081.3 |
| direct | 32 | grpc-go | 110,645 [106,635–112,161] | 274.4 | 528.4 | 745.5 |
| direct | 32 | Kratos gRPC | 96,110 [91,830–98,560] | 311.3 | 606.2 | 860.2 |
| two-hop | 8 | Luxo LRPC | 87,843 [84,468–88,714] | 81.9 | 157.7 | 323.6 |
| two-hop | 8 | Kitex TTHeader | 38,602 [38,464–39,503] | 163.8 | 368.6 | 589.8 |
| two-hop | 8 | grpc-go | 39,913 [39,735–40,289] | 184.3 | 393.2 | 581.6 |
| two-hop | 8 | Kratos gRPC | 29,760 [29,676–29,768] | 249.9 | 507.9 | 671.7 |

## Container resources

Values are client / server / downstream (when present). CPU is the median observed cores. Memory is the largest sampled working set.

| Path | Workers | Implementation | CPU cores | Working set (MiB) |
| --- | ---: | --- | ---: | ---: |
| direct | 1 | Luxo LRPC | 0.53 / 0.43 | 7.0 / 7.0 |
| direct | 1 | Kitex TTHeader | 0.55 / 0.50 | 12.6 / 12.6 |
| direct | 1 | grpc-go | 0.63 / 0.64 | 7.6 / 8.0 |
| direct | 1 | Kratos gRPC | 0.65 / 0.67 | 7.9 / 8.0 |
| direct | 8 | Luxo LRPC | 1.40 / 1.02 | 12.6 / 7.4 |
| direct | 8 | Kitex TTHeader | 1.57 / 1.34 | 16.3 / 15.0 |
| direct | 8 | grpc-go | 1.20 / 1.16 | 8.8 / 8.3 |
| direct | 8 | Kratos gRPC | 1.22 / 1.21 | 8.2 / 7.8 |
| direct | 32 | Luxo LRPC | 1.56 / 1.10 | 17.0 / 8.3 |
| direct | 32 | Kitex TTHeader | 1.79 / 1.40 | 20.0 / 18.3 |
| direct | 32 | grpc-go | 1.27 / 1.35 | 14.0 / 8.8 |
| direct | 32 | Kratos gRPC | 1.24 / 1.43 | 13.9 / 8.3 |
| two-hop | 8 | Luxo LRPC | 0.94 / 0.98 / 0.55 | 7.2 / 6.7 / 7.0 |
| two-hop | 8 | Kitex TTHeader | 0.71 / 0.87 / 0.45 | 14.7 / 14.6 / 14.2 |
| two-hop | 8 | grpc-go | 0.84 / 0.97 / 0.62 | 8.0 / 7.2 / 7.0 |
| two-hop | 8 | Kratos gRPC | 0.74 / 0.98 / 0.57 | 8.0 / 7.8 / 7.4 |

## Warm sockets and forwarding checks

Separate runs observed established sockets twice within each warm workload. The table lists the two observations. Each two-hop check also counted independent upstream and downstream handler calls. Loopback receive bytes are Linux interface counters across warm-up and validation, including connection setup and transport traffic.

| Path | Workers | Implementation | Upstream sockets | Downstream sockets | Verified calls | Loopback RX B/call |
| --- | ---: | --- | ---: | ---: | ---: | ---: |
| direct | 1 | Kitex TTHeader | 1 / 1 | — | 71,377 | 8,378 |
| direct | 8 | Kitex TTHeader | 8 / 8 | — | 492,710 | 8,378 |
| direct | 32 | Kitex TTHeader | 32 / 32 | — | 682,121 | 8,378 |
| two-hop | 8 | Kitex TTHeader | 8 / 8 | 8 / 8 | 162,170 | 16,756 |
| direct | 1 | Kratos gRPC | 1 / 1 | — | 58,672 | 8,599 |
| direct | 8 | Kratos gRPC | 1 / 1 | — | 281,821 | 8,388 |
| direct | 32 | Kratos gRPC | 1 / 1 | — | 380,255 | 8,342 |
| two-hop | 8 | Kratos gRPC | 1 / 1 | 1 / 1 | 115,726 | 16,808 |
| direct | 1 | Luxo LRPC | 1 / 1 | — | 102,227 | 8,316 |
| direct | 8 | Luxo LRPC | 8 / 8 | — | 731,761 | 8,316 |
| direct | 32 | Luxo LRPC | 32 / 32 | — | 865,042 | 8,316 |
| two-hop | 8 | Luxo LRPC | 8 / 8 | 8 / 8 | 349,878 | 16,632 |
| direct | 1 | grpc-go | 1 / 1 | — | 60,680 | 8,556 |
| direct | 8 | grpc-go | 1 / 1 | — | 322,998 | 8,387 |
| direct | 32 | grpc-go | 1 / 1 | — | 465,053 | 8,340 |
| two-hop | 8 | grpc-go | 1 / 1 | 1 / 1 | 160,558 | 16,815 |
