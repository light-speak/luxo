# Luxo framework benchmarks

This suite reruns the workloads in the [beta.1 benchmark report](https://github.com/light-speak/luxo/pull/263). The [profile](profile.json) identifies the core and Swift source revisions, PostgreSQL image, toolchains and measurement settings. Each run writes results to an isolated checkout under `.tmp/`.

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

For the five-API browser workload, use Node 26.9.0, pnpm, `protoc` with its standard includes, and Edge 158.0.4370.61 as pinned in the browser profile. Use a fresh workspace for the verified original PostgreSQL fixture. `--protoc` and `--proto-include` select a local compiler and its include path. Pass `--offline --pnpm-store <path>` to use an already-populated pnpm store. The browser build generates its Connect-Web client from the same `posts.proto` as the Go service. The TypeScript dependencies and code generator are pinned in the browser lockfile.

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

Build echo first. Use the platform toolchain recorded in the profile. The Kotlin build uses the core Gradle wrapper and Java 26.0.1. For the Swift snapshot, choose Swift 6.4.2 for the Luxo build and pass the Swift 6.3.3 executable for the comparison build. Record any toolchain changes as a new measurement.

```sh
python3 benchmark/compare/sdk/prepare.py "$workspace" node
python3 benchmark/compare/sdk/prepare.py "$workspace" dart --dart "$dart"
python3 benchmark/compare/sdk/prepare.py "$workspace" kotlin
python3 benchmark/compare/sdk/prepare.py "$workspace" swift --grpc-swift "$swift_63"

for platform in node dart kotlin swift; do
  python3 benchmark/compare/sdk/measure.py "$workspace" "$platform"
done
```

The SDK runner alternates each platform’s two clients over four pairs, using new processes and warm TLS HTTP/2 connections. Each process makes 8,000 warmup calls and verifies all 40,000 measured responses. The JSON records include the exact client arguments, duration, latency samples and artifact fingerprints. For a connection and correctness check, add `--calls 1 --warmup 1 --rounds 3`.

## Results and cleanup

Each group writes its evidence to `"$workspace/.tmp"`. Preserve the source receipt, artifact records and all rounds alongside any published summary. The Go and SDK summaries report throughput as a range or as individual per-round values, with latency quantiles calculated within each run. Browser timing ends at a paint opportunity after DOM commit. Use `report.json` for the browser median and P95 in milliseconds.

The run commands clean up their own containers and database volumes. After running all groups, remove the workspace’s benchmark images with the command below. It preserves the workspace and its evidence.

```sh
python3 "$suite" clean "$workspace"
```
