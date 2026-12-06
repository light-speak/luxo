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

`prepare` checks out the exact core commit in a separate directory, generates the echo fixtures, checks the pinned Go module graph and writes `release-source.json`. Use `--offline` after populating the Go module cache. A shallow checkout needs to contain the profile commit. Fetch that commit first or pass a local checkout that contains it with `--core-checkout`.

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

## PostgreSQL and browser

Pull the PostgreSQL 16.14 image pinned in [profile.json](profile.json). The query build verifies the expected responses and SQL in both HTTP/1.1 and H2C before producing the measurement image. The two timed workloads each return 100 records per request, with eight concurrent requests and a two-connection database pool.

Go and SQL measurements use a bind mount from the macOS coordinator. Share the checkout with the Docker VM or pass `--shared-scratch` to each `measure` command with an existing Docker-visible directory. The runner uses a fresh subdirectory there and moves the results back to the workspace before cleanup.

```sh
postgres_image=$(python3 -c 'import json; print(json.load(open("benchmark/compare/profile.json"))["postgres"])')
docker pull "$postgres_image"
python3 "$suite" build "$workspace" postgres
python3 "$suite" measure "$workspace" pg-projected --resource-observer "$observer"
python3 "$suite" measure "$workspace" pg-wide --resource-observer "$observer"
```

For the browser workload, use Node 26.9.0, pnpm and the Edge revision in the profile. Pass the full path to the installed Edge executable.

```sh
python3 benchmark/compare/browser/run.py "$workspace" --edge "$edge"
```

Both production bundles use the same journeys. Each frontend/backend combination loads the first 100 rows, advances to the 28-row page, and opens the same item. The runner checks the returned content and records DOM commit and second-frame timing across 24 position-balanced rounds. `--rounds 1` runs a smoke check across all eight combinations.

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
