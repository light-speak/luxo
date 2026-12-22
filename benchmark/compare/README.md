# Luxo framework benchmarks

This suite reruns the workloads in the [beta.1 benchmark report](../../docs/benchmarks.md). The [profile](profile.json) identifies the core and Swift source revisions, PostgreSQL image, toolchains and measurement settings. Each run writes results to an isolated checkout under `.tmp/`.

## Prepare a workspace

Use a dedicated Mac with Docker on a native Linux VM and at least four CPUs visible to Docker. The Go and PostgreSQL timing runners read macOS CPU, swap and thermal information before measuring. Build and install dependencies before the timing runs.

Use Go 1.27.4 from a toolchain directory outside `GOMODCACHE` for the tuned Go client. Have Docker, Bash, Python 3.9+ and `rg` on `PATH`. From the public repository root, run these commands.

```sh
suite=benchmark/compare/run.py
workspace=.tmp/luxo-benchmark

python3 "$suite" prepare "$workspace"
python3 "$suite" build "$workspace" echo
```

`prepare` checks out the exact core commit in a separate directory, generates the echo fixtures, checks the pinned Go module graph and writes `release-source.json`. Use `--offline` after populating the Go module cache. For a shallow clone, fetch the profile commit or pass a local checkout that contains it with `--core-checkout`.

The two published core revisions (`01ca34a` and `4891d13`) use the frozen harness at `25381193bb8247cf6686c65f60d26a7644efca37`. Keep that commit in the runner checkout as well. This keeps the historical compiler and its fixture generator together. The current generator requires a v3 lock and LRPC v5.

## Native Go RPC

The same echo fixture exercises the production LRPC client and server over TCP.
Prepare a fresh workspace at the revision from the [native RPC report](../../docs/benchmarks/native-rpc.md).

```sh
suite=benchmark/compare/run.py
workspace=.tmp/luxo-native-rpc

python3 "$suite" prepare "$workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
python3 "$suite" build "$workspace" echo --stock-only
```

Set `observer` using the [Linux resource observer instructions](#go-http2).
If Docker cannot see the checkout, pass `--shared-scratch` with a Docker-visible directory to each measurement.
Each pair alternates its order across four rounds. The default payload is 4 KiB with
eight concurrent calls. The `--payload-bytes` option accepts 128, 4096 or 65536.
The `--concurrency` option accepts 1, 8 or 32. Result directories and runner argument
files include both settings. Both sides validate every response byte. LRPC uses
its connection pool. The stock HTTP/2 clients multiplex calls on their connections.
The dedicated HTTP/2 arm uses an unpatched Go `net/http.Transport` with the
benchmark's request buffer pool, sized response reads and 8 KiB connection read buffer.
LRPC and the dedicated HTTP/2 server share the generated Luxo schema and handlers.
grpc-go uses its normal client and server with a generated Protobuf payload and a unary echo adapter.

The full native matrix uses 4 KiB payloads at concurrency 1, 8, and 32 for
both cleartext pairs. The 128-byte and 64 KiB cleartext comparisons use LRPC
and grpc-go at concurrency 8. The TLS cohort compares the stock dedicated HTTP/2
path and grpc-go at 4 KiB and concurrency 8.

```sh
for workers in 8 1 32; do
  for pair in lrpc-grpc-cleartext lrpc-http2-cleartext; do
    python3 "$suite" measure "$workspace" "$pair" --concurrency "$workers" --resource-observer "$observer"
  done
done
for size in 128 65536; do
  python3 "$suite" measure "$workspace" lrpc-grpc-cleartext --payload-bytes "$size" --resource-observer "$observer"
done
python3 "$suite" measure "$workspace" grpc-tls-stock --resource-observer "$observer"
python3 benchmark/compare/transport_report.py "$workspace" --native-matrix > native-matrix.json
python3 benchmark/compare/transport_report.py "$workspace" --native-matrix --markdown > native-matrix.md
```

Export while the build artifacts are available. The exporter verifies the binary and payload digests, recomputes the summaries, and preserves run order and resources. The matrix export requires every cohort to pass with the same stock build. To export just one cohort, pass its directory name, such as `lrpc-grpc-cleartext-4096b-c8`, in place of `--native-matrix`.

Use the existing connection diagnostic from the prepared benchmark module on Linux ARM64.
It records accepted TCP connections and server-side `net.Conn` operations after warmup.
The TLS diagnostic exercises grpc-go and the dedicated Luxo HTTP/2 path with
the same TLS 1.3 certificate fixture at concurrency 1, 8, and 32.

```sh
(
  cd "$workspace/benchmark/compare"
  LUXO_IO_DIAGNOSTIC=1 GOWORK=off go test -count=1 -v ./internal/transport \
    -run '^(TestTransportConcurrencyConnections|TestTLSMultiplexedTransportConnections)$/^(grpc|luxo-rpc|luxo-h2-prototype)$'
)
```

## Go HTTP/2

The echo services validate the same 4 KiB response. Each run uses eight in-flight requests with five seconds of warmup and ten seconds of measurement. The stock and tuned builds share the Luxo server. The tuned Go load client uses a source-hashed overlay from [gohttp2/](gohttp2/).

The paired workloads require a Linux resource observer so Docker samples are stamped on the Docker host. Build `./cmd/runner` from the staged `benchmark/compare` directory for the Docker host. Set `observer` to an executable that starts the Linux binary there with `-resource-stream` and forwards stdin and stdout. Pass the same observer to the four-way and PostgreSQL runs to reproduce the archived Colima sampling.

For an ARM64 Docker VM, build the observer as follows. Place it at a path the guest can execute. The launcher can use SSH into the Docker VM with `-T -o BatchMode=yes` and `DOCKER_HOST=unix:///var/run/docker.sock`.

```sh
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go -C "$workspace/benchmark/compare" build -trimpath \
  -o "$PWD/$workspace/.tmp/resource-observer" ./cmd/runner
```

```sh
python3 "$suite" measure "$workspace" rest-h2c --resource-observer "$observer"
python3 "$suite" measure "$workspace" grpc-tls-stock --resource-observer "$observer"
python3 "$suite" measure "$workspace" optimized-grpc-h2c --resource-observer "$observer"
python3 "$suite" measure "$workspace" optimized-grpc-tls --resource-observer "$observer"
```

### Unary calls with long-lived LRPC streams

For the [published Linux ARM64 cohort](../../docs/benchmarks/lrpc-fairness.md),
build the fixture and load client as one process. They use the production pool
and communicate over TCP loopback inside the container.

```sh
suite=benchmark/compare/run.py
workspace=.tmp/luxo-lrpc-fairness
python3 "$suite" prepare "$workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
build_dir="$PWD/$workspace/.tmp/fairness-image"
mkdir -p "$build_dir"
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go -C "$workspace/benchmark/compare" build -mod=readonly -trimpath -buildvcs=false \
  -o "$build_dir/fairness" ./cmd/lrpc-fairness
cat > "$build_dir/Dockerfile" <<'EOF'
FROM scratch
COPY fairness /fairness
USER 65534:65534
ENTRYPOINT ["/fairness"]
EOF
tag="luxo-benchmark:lrpc-fairness-$$"
docker build --network=none --pull=false --tag "$tag" "$build_dir"
lrpc_fairness() {
  docker run --rm --pull=never --network=none --read-only \
    --cpuset-cpus 0,1 --cpus 2 --memory 1g --memory-swap 1g --pids-limit 128 \
    -e GOMAXPROCS=2 "$tag" "$@"
}
lrpc_fairness
lrpc_fairness -streams 24
lrpc_fairness -streams 24 -stream-period 20ms
docker image rm "$tag"
```

Each timed unary response is verified, and active streams check the sequence
and payload of every message. The runner also validates every subscription’s
terminal result during teardown. The JSON result includes unary latency and request
rate, receive latency for stream messages inside the timed window, and connection
accepts before and during timing. Fully leased cases hold the reserved unary
calls at the server while checking 16 excess-stream rejections. They then cancel
one stream through its context and verify the first message on its replacement
before releasing and validating the held unary replies. This preflight has
separate latency fields. The process CPU difference covers the timed window.
Peak RSS is the process high-water mark at the end of timing. For formal sampling,
run the three scenarios in each cyclic order, with five seconds of warmup and ten
seconds of timing per run. Before each run use `runner -probe` to verify at least
30 continuous seconds with 85% host CPU idle, stable Docker containers, no swap-out,
and the expected thermal and Docker resource readings. Save each JSON result and the
probe observations. The published data records the measured container arguments.

## Kitex and Kratos microservices

Use the pinned Go version, Linux ARM64 Docker daemon, and macOS host resource observer. The Go framework adapters have independent modules. Kitex uses generated Protobuf over TTHeader and its long connection pool. Kratos uses generated Protobuf over gRPC and a fixed endpoint through `pick_first`. Authentication, compression, and TLS are disabled in these cohorts.

```sh
framework_workspace=.tmp/luxo-frameworks
python3 "$suite" prepare "$framework_workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
python3 benchmark/compare/microservices/run.py "$framework_workspace" --observer "$observer"
python3 benchmark/compare/microservices/run.py "$framework_workspace" --observer "$observer" --chain --socket-diagnostics
python3 benchmark/compare/framework_report.py \
  --direct "$framework_workspace/.tmp/framework-direct" \
  --chain "$framework_workspace/.tmp/framework-chain" > framework-results.json
```

Pass `--shared-scratch` to both runs if the Docker VM cannot bind the checkout. The first run pairs each adapter against its direct control at 1, 8 and 32 concurrent 4 KiB calls. The second pairs two-hop paths at 8 concurrent calls, with one fixed core per service and two for the client. Only the downstream server transforms the first response byte. The client reverses that change and verifies the entire reply. In Colima, `--socket-diagnostics` separately captures two warm socket snapshots and verifies both services' call counts. The diagnostic runs before the steady-state cohorts.

Each cohort uses four paired rounds with alternating starting order. Each arm warms for five seconds and measures for ten. It records per-arm quantiles, full response validation and resource readings. The host and Docker observations must pass the stability checks. A clock alignment rejection is kept with the original data before the same arm is repeated. The command removes the images and containers it creates and keeps raw data under the prepared workspace.

## PostgreSQL and browser

The archived PostgreSQL and five-API browser reports used PureGo `v0.10.1`. The current runner stages `v0.11.3` and records its selected versions in `release-source.json`. Check out the [archived query dependency graph](https://github.com/light-speak/luxo/tree/f6ad3034d513a776f1d719d724ddd432ad91f6f2/benchmark/compare) and the [recorded five-API browser runner](https://github.com/light-speak/luxo/tree/283316b9bfc63000bb05d60d9cbb98cb1e8e73aa/benchmark/compare) to use the recorded dependencies.

```sh
git fetch --no-tags origin refs/pull/276/head refs/pull/279/head
git worktree add --detach .tmp/luxo-query-archive f6ad3034d513a776f1d719d724ddd432ad91f6f2
git worktree add --detach .tmp/luxo-browser-archive 283316b9bfc63000bb05d60d9cbb98cb1e8e73aa
```

Run each workload from its matching worktree. The archived reports include the selected module versions and input hashes.

Pull the PostgreSQL 16.14 image pinned in [profile.json](profile.json). The query build verifies the expected responses and SQL in both HTTP/1.1 and H2C before producing the measurement image. The two timed workloads each return 100 records per request, with eight concurrent requests and a two-connection database pool.

Go and SQL measurements use a bind mount from the macOS coordinator. Share the checkout with the Docker VM or pass `--shared-scratch` to each `measure` command with an existing Docker-visible directory. The runner uses a fresh subdirectory there and moves the results back to the workspace before cleanup.

```sh
postgres_image=$(python3 -c 'import json; print(json.load(open("benchmark/compare/profile.json"))["postgres"])')
docker pull "$postgres_image"
python3 "$suite" build "$workspace" postgres
python3 "$suite" measure "$workspace" pg-projected --resource-observer "$observer"
python3 "$suite" measure "$workspace" pg-wide --resource-observer "$observer"
```

The five-framework [field projection report](../../docs/benchmarks.md#postgresql-queries)
uses fresh workspaces at Luxo revision `4891d13`. Connect-Go and gqlgen use the same
PostgreSQL store. Each framework occupies every run position once. Validation
records the projected columns, SQL count, and measured request and response sizes.

Use a fresh prepared workspace and add `--dataset mixed` to the build command for
the synthetic mixed-width corpus. It keeps the same rows and indexes, varies unique
body widths from 96 to 6,144 bytes, and gives 60 of the first 100 rows the same author.
The dataset and its seed digest are recorded with the bundle.

For a paired codec measurement, prepare a fresh workspace and use
`build "$workspace" postgres --connect-codecs`. Both variants use the same Connect-Go
executable, FieldMask, database, and request semantics. The build requires identical
observed SQL per case. The replay binds JSON whitespace differences once before the
warmup and verifies every timed response byte for both variants.

Export after both projections complete. Pass `--mixed-workspace "$mixed_workspace"`
after the two mixed-width cohorts also finish. Add `--codec-workspace "$codec_workspace"`
to include the same-SQL codec control with its own samples and byte counts.
The export verifies the recorded SQL contract, response sizes, run order, and
per-run summaries. To regenerate the figure, pass the entry file from a locally
available ECharts 6.1.0 install.

```sh
suite=benchmark/compare/run.py
revision=4891d1395440098367a31d9ac6ad9584b1dc0b27
workspace=.tmp/luxo-query-original
mixed_workspace=.tmp/luxo-query-mixed
codec_workspace=.tmp/luxo-query-codecs
run_queries() {
  local query_workspace="$1"
  shift
  python3 "$suite" prepare "$query_workspace" --revision "$revision"
  python3 "$suite" build "$query_workspace" postgres "$@"
  for workload in pg-projected pg-wide; do
    python3 "$suite" measure "$query_workspace" "$workload" --resource-observer "$observer"
  done
}
run_queries "$workspace" --connect
run_queries "$mixed_workspace" --connect --dataset mixed
run_queries "$codec_workspace" --connect-codecs
python3 benchmark/compare/query_report.py "$workspace" \
  --mixed-workspace "$mixed_workspace" --codec-workspace "$codec_workspace" > projection-results.json
node benchmark/compare/render-query-report.mjs projection-results.json projections.svg "$echarts_entry"
```

For the five-API browser workload, use Node 26.9.0, pnpm, `protoc` 36.2 with its standard includes, and Edge 158.0.4370.61. Use a fresh workspace for the verified original PostgreSQL fixture. `--protoc` and `--proto-include` select a local compiler and its include path. Pass `--offline --pnpm-store <path>` to use an already-populated pnpm store. The browser build generates its Connect-Web client from the same `posts.proto` as the Go service. The TypeScript dependencies and code generator are pinned in the browser lockfile.

```sh
browser_workspace=.tmp/luxo-browser-connect
python3 "$suite" prepare "$browser_workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
python3 "$suite" build "$browser_workspace" postgres --connect
python3 benchmark/compare/browser/run.py "$browser_workspace" --edge "$edge" --rounds 1
python3 benchmark/compare/browser/run.py "$browser_workspace" --edge "$edge" --rounds 30
python3 "$suite" clean "$browser_workspace"
```

Both production bundles use the same journeys. Each frontend/backend combination loads the first 100 rows, advances to the 28-row page, and opens the same item. Connect-Web sends binary Protobuf and nested `FieldMask` paths over the same HTTP/1.1 proxy as the other clients. The runner verifies the Connect request paths and media types, all returned page contents, and the DOM and frame timings. Thirty rounds balance each of ten combinations across all ten positions. `--rounds 1` runs the same assertions once per combination.

Each phase also records the browser request start to response body completion, body completion to decoded and normalized data, and the full API call to data readiness. The body-to-ready interval includes browser scheduling. The report provides P50, P95, and P99 for these intervals, DOM commit, and the second animation frame. With fewer than 100 journeys per combination, nearest-rank P99 is the largest sample. Raw API timing comes from same-origin Resource Timing. The proxy records upstream HTTP version and request/response bytes for all three calls.

## SDK clients

Build echo first. Use the platform toolchain recorded in the profile. The Kotlin build uses the core Gradle wrapper and Java 26.0.1.

```sh
python3 benchmark/compare/sdk/prepare.py "$workspace" node
python3 benchmark/compare/sdk/prepare.py "$workspace" dart --dart "$dart"
python3 benchmark/compare/sdk/prepare.py "$workspace" kotlin

for platform in node dart kotlin; do
  python3 benchmark/compare/sdk/measure.py "$workspace" "$platform"
done
```

The SDK runner alternates each platform’s two clients over four pairs, using new processes and warm TLS HTTP/2 connections. Each process makes 8,000 warmup calls and verifies all 40,000 measured responses. The JSON records include the exact client arguments, duration, latency samples and artifact fingerprints. For a connection and correctness check, add `--calls 1 --warmup 1 --rounds 3`.

### Swift transports on macOS

Use Swift 6.4.2. With the echo image already built, run the profile used for the
three-transport report.

```sh
python3 benchmark/compare/sdk/prepare.py "$workspace" swift-transports
python3 benchmark/compare/sdk/measure.py "$workspace" swift-transports
```

This profile builds URLSession and the official `LuxoNIO` product from the same
pinned SDK and generated client, plus gRPC Swift. The two Luxo clients share one
Go HTTP/2 server. gRPC uses the run's fixed 8 MiB connection and stream windows.
Six default rounds cover all six client orders with eight concurrent 4 KiB
echo calls. Each process warms up with 8,000 calls and verifies 40,000 measured
responses. Read the per-transport medians and throughput ranges in
`$workspace/.tmp/sdk-swift-transports-5000x6/comparison.json`. Use
`--calls 1 --warmup 1` for a short correctness check with the same six orders.

The earlier four-round URLSession and gRPC cohort is available through the
`swift` profile. Use Swift 6.4.2 for Luxo and pass the Swift 6.3.3 executable
as `--grpc-swift` to its preparation command.

### SDK startup and first response

For the [warm and first-response report](../../docs/benchmarks/sdk-echo.md),
prepare a workspace with the measured core revision. The same SDK executable
is used for warm and startup runs.
Each client starts in a fresh process and verifies a single 4 KiB echo to an
already-running TLS HTTP/2 server. Timing runs from process launch through the
first verified response and includes process startup, transport setup, encoding,
and decoding. The operating system and server stay warm. A separate verified
follow-up completes the phase protocol for each valid launch.

The 24 default rounds balance client order, including all six orders for Swift.
This report provides absolute P50, P95, P99 and the observed range across
launches. With 24 samples, P99 is the largest recorded sample. The regular
warm-connection throughput measurement keeps its own run directory.

```sh
suite=benchmark/compare/run.py
workspace=.tmp/luxo-sdk-echo
python3 "$suite" prepare "$workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
python3 "$suite" build "$workspace" echo
for platform in node dart kotlin swift-transports; do
  python3 benchmark/compare/sdk/prepare.py "$workspace" "$platform"
  python3 benchmark/compare/sdk/measure.py "$workspace" "$platform"
  python3 benchmark/compare/sdk/measure.py "$workspace" "$platform" --startup
done
python3 benchmark/compare/sdk/results.py "$workspace/.tmp/sdk-swift-transports-startup-24/runs.json" --startup
```

## Results and cleanup

Each group writes its evidence to `"$workspace/.tmp"`. Preserve the source receipt, artifact records and all rounds alongside any published summary. The Go and SDK summaries report throughput as a range or as individual per-round values, with latency quantiles calculated within each run. Browser timing ends at a paint opportunity after DOM commit. Use `report.json` for the browser median and P95 in milliseconds.

The run commands clean up their own containers and database volumes. After running all groups, remove the workspace’s benchmark images with the command below. It preserves the workspace and its evidence.

```sh
python3 "$suite" clean "$workspace"
```
