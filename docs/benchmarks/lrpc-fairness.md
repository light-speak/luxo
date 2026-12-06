# LRPC unary calls with long-lived streams

Go 1.27.4 on Colima Linux ARM64, hosted by an Apple M4 Max. The production LRPC client and server shared one process and communicated over TCP loopback. The container had two fixed vCPUs and 1 GiB of memory. The pool allowed 32 connections and reserved eight for unary calls. Each timed run used eight unary workers, 4 KiB echoes, five seconds of warmup, and ten seconds of measurement. The three scenarios rotated through every run position. [Core revision `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27)

| Concurrent streams | Unary requests/s [range] | P50 (µs) | P95 (µs) | P99 (µs) |
| --- | ---: | ---: | ---: | ---: |
| None | 185,940 [183,347–186,362] | 39.9 | 69.6 | 163.8 |
| 24 idle | 169,288 [169,254–171,235] | 42.0 | 102.4 | 159.7 |
| 24 sending at 50 Hz each | 168,690 [168,684–169,142] | 41.0 | 102.4 | 167.9 |

All 15,719,501 timed unary replies matched their payloads. The active streams delivered 36,001 verified messages, with P50/P95/P99 receive latencies of 27.6/221.2/753.7 µs. This interval includes queuing from the server's send timestamp to the client's receive timestamp. The table and stream percentiles report medians of three per-run statistics. The archived data identifies the original runner by hash. The updated runner also checks every subscription’s terminal result during teardown.

| Capacity check | 24 idle | 24 sending |
| --- | ---: | ---: |
| Excess-stream rejection P95 (µs) | 0.799 | 0.927 |
| Cancel to terminal observation (µs) | 24.8 | 18.6 |
| Cancel to first verified message on replacement (µs) | 136.1 | 125.0 |

Each saturated run held all eight reserved unary calls while issuing 16 extra subscription attempts. All 96 attempts returned the expected pool-full error. The client then cancelled one subscription, verified its replacement, and verified all eight unary replies. The capacity check ran before warmup. Its timings are separate from steady-state throughput.

The unary-only runs began timing with eight accepted connections. The stream runs had 33 cumulative accepts, including the replaced subscription. No run accepted another connection during measurement. The process recorded 26 file descriptors and 21 goroutines without streams, and 74 descriptors and 141 goroutines with streams. Median process CPU time across the timed interval was 15.57, 16.42, and 16.47 seconds for the three scenarios. Median peak RSS by the end of timing was 16.4, 23.2, and 21.4 MiB. These process-level observations include both client and server. [Per-run results, resource receipts, and build provenance](4891d13-lrpc-fairness.json) · [Runner commands](../../benchmark/compare/README.md#unary-calls-with-long-lived-lrpc-streams)
