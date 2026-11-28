#!/usr/bin/env bash
set -euo pipefail

base=92d5aa60af9924978a7a917dc8be02c5b7df8679
source_dir="$PWD/.tmp/release-go-product"
report="$PWD/.tmp/release-go-report"
scratch="$PWD/.tmp/release-go-scratch"
nats_name="luxo-release-go-${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-1}-${PRODUCT_PR:-unknown}"

require() {
    if ! "$@"; then
        printf 'Verification failed: %s\n' "$*" >&2
        return 1
    fi
}

bind_tree() {
    require test "$PRODUCT_BASE" = "$base"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    require test "$(git -C "$source_dir" rev-parse "$PRODUCT_HEAD^{commit}")" = "$PRODUCT_HEAD"
    require test "$(git -C "$source_dir" merge-base "$PRODUCT_HEAD" "$base")" = "$PRODUCT_ANCESTOR"
    local tree
    tree=$(git -C "$source_dir" merge-tree --write-tree "$PRODUCT_HEAD" "$base")
    if [[ "$PRODUCT_PR" == 158 ]]; then
        bind_bounded_json_bytes "$tree"
    else
        require test "$tree" = "$PRODUCT_TREE"
        git -C "$source_dir" read-tree --reset -u "$tree"
    fi
    verify_tree
    printf 'pr=%s\nbase=%s\nhead=%s\nmerge_base=%s\ntree=%s\n' \
        "$PRODUCT_PR" "$base" "$PRODUCT_HEAD" "$PRODUCT_ANCESTOR" "$PRODUCT_TREE" > "$report/revisions.txt"
    git -C "$source_dir" diff --cached --name-status "$base" > "$report/paths.txt"
}

bind_bounded_json_bytes() {
    local projected=$1 patch packed_digest digest
    patch="$(dirname -- "${BASH_SOURCE[0]}")/bounded-json-bytes.patch.gz"
    require test "$projected" = 986b6fca84d98e54c84782d085b00709c212378f
    require test "$PRODUCT_TREE" = bc76522322199d26b66b85362c61055db0be1319
    packed_digest=$(sha256sum < "$patch")
    require test "${packed_digest%% *}" = a0f65ed7d09caaebed2324c6724b6a7f7748320d048530c93c68eb65e6ae0611
    digest=$(gzip -cd -- "$patch" | sha256sum)
    require test "${digest%% *}" = 46b90ed70efc0e7e89cc4eb05d85987e9795f5b16ed8b08a4c272c2bc3caa077
    git -C "$source_dir" read-tree --reset -u "$projected"
    gzip -cd -- "$patch" | git -C "$source_dir" apply --index --whitespace=error-all -
    local paths
    paths=$(git -C "$source_dir" diff --cached --name-only "$projected")
    require test "$paths" = $'pkg/lux/jsonutil/scalar.go\npkg/lux/jsonutil/scalar_test.go'
    printf 'projection=%s\ncandidate=%s\npatch_sha256=%s\n' \
        "$projected" "$PRODUCT_TREE" "${digest%% *}" > "$report/bounded-json-bytes-binding.txt"
}

verify_tree() {
    require test "$(git -C "$source_dir" write-tree)" = "$PRODUCT_TREE"
    require git -C "$source_dir" diff --quiet
    require git -C "$source_dir" diff --cached --check "$base"
    require test -z "$(git -C "$source_dir" ls-files --others --exclude-standard)"
}

native_inputs() {
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    local ref=refs/heads/diagnostics/release-go-protocol-main197
    local parent=9889d268aae227e6c5821e2d604375c26561b74d
    local version=1.27.1
    case "$PRODUCT_PR" in
        84|143) ;;
        158) version=1.27.4 ;;
        185|191)
            ref=refs/heads/diagnostics/release-go-pg-main197
            parent="$base"
            ;;
        *) return 1 ;;
    esac
    require test "${GO_VERSION:-1.27.1}" = "$version"
    require test "${GITHUB_REF:-}" = "$ref"
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    local remote
    remote=$(git -C "$source_dir" remote get-url origin)
    require test "${remote%.git}" = https://github.com/light-speak/luxo
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH)" = "go$version"$'\nlinux\namd64'
    require test -n "$POSTGRES_ID"
}

resources() {
    {
        docker container ls -aq --no-trunc | sed 's/^/container /'
        docker volume ls -q | sed 's/^/volume /'
        docker network ls -q --no-trunc | sed 's/^/network /'
    } | LC_ALL=C sort
}

postgres() {
    docker exec "$POSTGRES_ID" psql -X -U postgres -d luxo_test -v ON_ERROR_STOP=1 -Atc "$1"
}

pg_resources() {
    postgres "SELECT 'db ' || datname FROM pg_database UNION ALL SELECT 'role ' || rolname FROM pg_roles" | LC_ALL=C sort
}

start_services() {
    resources > "$report/docker-before.txt"
    pg_resources > "$report/postgres-before.txt"
    local version
    version=$(postgres "SELECT current_setting('server_version_num')")
    require test "$version" -ge 170000
    require test "$version" -lt 180000
    printf '%s\n' "$version" > "$report/postgres-version.txt"
    docker run --detach --rm --name "$nats_name" \
        --publish 127.0.0.1:4222:4222 --publish 127.0.0.1:8222:8222 \
        nats:2-alpine -js -m 8222 > "$report/nats-id.txt"
    curl --fail --silent --show-error --retry 20 --retry-all-errors --retry-delay 1 \
        --connect-timeout 2 --max-time 5 http://127.0.0.1:8222/healthz > "$report/nats-health.json"
    curl --fail --silent --show-error --connect-timeout 2 --max-time 5 http://127.0.0.1:8222/jsz \
        | jq -e '.disabled != true and .config.max_memory > 0 and .config.max_storage > 0' > "$report/nats-jetstream.txt"
}

run_test() {
    local label=$1
    shift
    if ! go test -json "$@" > "$report/$label.jsonl" 2> "$report/$label.stderr"; then
        tail -40 "$report/$label.jsonl" >&2
        cat "$report/$label.stderr" >&2
        return 1
    fi
}

require_pass() {
    jq -es --arg test "$2" 'any(.[]; .Action == "pass" and .Test == $test)' "$1" > /dev/null
}

scoped_tests() {
    local entry
    case "$PRODUCT_PR" in
        84)
            run_test trace -race -count=1 -timeout=10m \
                -run '^Test(DebugTrace.*|TraceLocalClientResponseAndReuse|MissingTraceIDPreservesRPC)$' \
                ./pkg/lux/api ./pkg/lux/rpc
            for entry in TestDebugTraceVersionUsesMatchingByteBudget TestDebugTraceSpanListRejectsTruncatedValues \
                TestDebugTraceHeaderKeepsCurrentBoundaryAndHistoricalValues TestTraceLocalClientResponseAndReuse \
                TestMissingTraceIDPreservesRPC; do
                require require_pass "$report/trace.jsonl" "$entry"
            done
            ;;
        143)
            run_test readiness -race -count=1 -timeout=15m \
                -run '^Test((Gateway|LRPC|Pool)Readiness.*|ProbesKeepLivenessIndependentOfDependencies|NATSBusReadiness|NATSQueue(DirectJetStream)?Readiness|RuntimeDependenciesReportsLivePool)$' \
                ./pkg/lux/luvia ./pkg/lux/rpc ./pkg/lux/pg ./pkg/lux/nats/event ./pkg/lux/nats/queue
            for entry in TestGatewayReadinessBoundsChecksAndKeepsErrorsPrivate TestLRPCReadinessAtConnectionLimit \
                TestRuntimeDependenciesReportsLivePool TestNATSBusReadiness TestNATSQueueReadiness \
                TestNATSQueueDirectJetStreamReadiness; do
                require require_pass "$report/readiness.jsonl" "$entry"
            done
            ;;
        158)
            run_test json-scalars -race -covermode=atomic -coverprofile="$report/json-scalars.cover" \
                -count=1 -timeout=12m ./pkg/lux/jsonutil
            require require_pass "$report/json-scalars.jsonl" TestParseBase64PaddedQuantumBoundary
            go tool cover -func="$report/json-scalars.cover" > "$report/json-scalars-coverage.txt"
            run_test json-bytes -race -count=1 -timeout=12m -run '^TestJSONBytes.*$' ./pkg/lux/api
            for entry in TestJSONBytesParametersRequireBase64Strings TestJSONBytesParametersPreserveOwnedValues \
                TestJSONBytesParametersRejectIncompleteValues TestJSONBytesParametersPreserveNullableAndMissing \
                TestJSONBytesListValuesAreIndependent TestJSONBytesParametersPreserveCanonicalWire \
                TestJSONBytesListCountBoundary; do
                require require_pass "$report/json-bytes.jsonl" "$entry"
            done
            run_test http -race -count=1 -timeout=12m \
                -run '^Test(PriorKnowledge(HandoffRetainsBufferedFrames|RejectsTLSBeforeHandoff|RejectsUnavailableHandoff)|PrefacedConnPreservesReadResults)$' \
                ./pkg/lux/h2transport
            for entry in TestPrefacedConnPreservesReadResults TestPriorKnowledgeHandoffRetainsBufferedFrames; do
                require require_pass "$report/http.jsonl" "$entry"
            done
            require require_pass "$report/root.jsonl" TestPriorKnowledgeHandoffAllocation
            require require_pass "$report/root.jsonl" TestInitProjectGoMod
            # The CLI readonly metadata test disables downloads after preparing its consumer.
            (cd cmd/luxo && go list -mod=readonly -deps .) > "$report/cli-deps.txt"
            run_test cli-metadata -count=1 -timeout=10m \
                -run '^TestCLIModuleBuildsWithReadOnlyMetadata$' ./scripts/modulecheck
            require require_pass "$report/cli-metadata.jsonl" TestCLIModuleBuildsWithReadOnlyMetadata
            ;;
        185)
            for entry in TestDecimalMigrationPreservesPrecisionAndScale TestDecimalMigrationRepairsAnExistingPrecisionOnlyColumn \
                TestDecimalMigrationRejectsInvalidColumnArguments TestDirectiveDecimalRejectsInvalidParameters; do
                require require_pass "$report/root.jsonl" "$entry"
            done
            run_test cli -race -cover -count=1 -timeout=12m \
                -run '^TestMigration(CLIWithPostgreSQL|ReconcileCLIWithPostgreSQL)$' ./cmd/luxo
            require require_pass "$report/cli.jsonl" TestMigrationCLIWithPostgreSQL
            require require_pass "$report/cli.jsonl" TestMigrationReconcileCLIWithPostgreSQL
            ;;
        191)
            run_test postgres -race -coverprofile="$report/postgres.cover" -count=1 -timeout=15m ./pkg/lux/pg/...
            for entry in TestDurationFromValue FuzzDurationFromValueExactArithmetic TestDurationDatabaseWriteBindings; do
                require require_pass "$report/postgres.jsonl" "$entry"
            done
            go tool cover -func="$report/postgres.cover" > "$report/postgres-coverage.txt"
            ;;
        *) return 1 ;;
    esac
}

verify() {
    mkdir -p "$report"
    export GOTOOLCHAIN=local GOFLAGS= GOWORK=off
    native_inputs
    if ! git -C "$source_dir" cat-file -e "$PRODUCT_HEAD^{commit}" 2> /dev/null; then
        git -C "$source_dir" fetch --no-tags origin "$PRODUCT_HEAD"
    fi
    bind_tree
    start_services
    mkdir "$scratch" "$scratch/tmp" "$scratch/bin"
    export TMPDIR="$scratch/tmp" GOTMPDIR="$scratch/tmp" GOBIN="$scratch/bin"
    export PATH="$GOBIN:$PATH"
    cd "$source_dir"
    sh scripts/setup-modules.sh .
    export GOWORK="$source_dir/go.work"
    go env -json GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH CGO_ENABLED GOWORK GOMODCACHE GOCACHE > "$report/go-env.json"
    run_test root -p=1 -cover -coverprofile="$report/root.cover" -count=1 -timeout=75m ./pkg/...
    go tool cover -func="$report/root.cover" > "$report/root-coverage.txt"
    tail -1 "$report/root-coverage.txt"
    scoped_tests
    if ! {
        go vet ./pkg/... ./cmd/... ./cmd/luxo/... ./scripts/... ./internal/... \
            ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/... &&
        sh scripts/check-go.sh format pkg/ cmd/ scripts/ internal/ &&
        go install github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0 &&
        go version -m "$(command -v gocyclo)" &&
        sh scripts/check-go.sh complexity pkg/ cmd/ scripts/ internal/
    } > "$report/static.log" 2>&1; then
        cat "$report/static.log" >&2
        return 1
    fi
    verify_tree
    printf '%s\n' "$PRODUCT_TREE" > "$report/passed-tree.txt"
}

cleanup() {
    mkdir -p "$report"
    if [[ -s "$report/nats-id.txt" ]]; then
        local owned
        owned=$(cat "$report/nats-id.txt")
        if docker container inspect "$owned" > /dev/null 2>&1; then
            require test "$(docker container inspect --format '{{.Name}}' "$owned")" = "/$nats_name"
            docker logs "$owned" > "$report/nats.log" 2>&1 || true
            docker container rm --force --volumes "$owned" > /dev/null
        fi
    fi
    if [[ -f "$report/revisions.txt" ]]; then
        rm -f -- "$source_dir/go.work" "$source_dir/go.work.sum"
    fi
    rm -rf -- "$scratch"
    require test ! -e "$scratch"
    if [[ -s "$report/docker-before.txt" ]]; then
        for interval in {1..12}; do
            resources > "$report/docker-after.txt"
            if cmp -s "$report/docker-before.txt" "$report/docker-after.txt"; then
                break
            fi
            sleep 2
        done
        diff -u "$report/docker-before.txt" "$report/docker-after.txt" > "$report/docker-residue.diff"
    fi
    if [[ -s "$report/postgres-before.txt" ]]; then
        pg_resources > "$report/postgres-after.txt"
        diff -u "$report/postgres-before.txt" "$report/postgres-after.txt" > "$report/postgres-residue.diff"
    fi
    printf 'Owned scratch and fixture cleanup checked\n' > "$report/cleanup.txt"
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    library) [[ "${BASH_SOURCE[0]}" != "$0" ]] ;;
    *) exit 2 ;;
esac
