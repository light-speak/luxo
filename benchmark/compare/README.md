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
and payload of every message. The JSON result includes unary latency and request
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
