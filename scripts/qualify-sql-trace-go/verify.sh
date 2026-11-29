#!/usr/bin/env bash
set -euo pipefail
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/library.sh" library
base=a2b5c4a091f7451761f7b99fe405665a107515fb
candidate=d91c6d7ac6705afcde7be3e335706be9da5736ee
expected="$bundle/../qualify-pg-sql-trace/expected.json"

native_inputs() {
    bash "$bundle/../qualify-pg-sql-trace/run.sh" check-diagnostic
    require test "${PRODUCT_PR:-}" = 191-sql-trace-profile
    require test "$(git -C "$source_dir" remote get-url origin | sed 's/\.git$//')" = https://github.com/light-speak/luxo
    require test -n "${POSTGRES_ID:-}"
}

bind_tree() {
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$candidate"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    base64 -d "$bundle/../qualify-pg-sql-trace/product.patch.b64" | git -C "$source_dir" apply --index -
    verify_tree
    git -C "$source_dir" diff --cached --no-renames --name-only "$base" > "$report/paths.txt"
    diff -u <(jq -r '.product_files[]' "$expected") "$report/paths.txt"
    require git -C "$source_dir" diff --cached --quiet "$base" -- pkg cmd
    printf 'base=%s\ntree=%s\nnative_run=46211538462\nnative_attempt=2\n' "$base" "$candidate" > "$report/revisions.txt"
    # No Go command runs before the shared verifier creates this owned scratch.
    export GOCACHE="$scratch/go-cache"
}

scoped_tests() {
    docker image inspect --format '{{.Id}} {{json .RepoDigests}}' postgres:17-alpine nats:2-alpine > "$report/service-images.txt"
    sha256sum "$(command -v go)" > "$report/go-binary-sha256.txt"
    run_test tools -race -covermode=atomic -coverprofile="$report/tools.cover" -count=1 -timeout=15m \
        ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun
    local test_name
    for test_name in TestIsolationProfileCommand TestPGSQLTraceProfileRequiresExactRootsAndPackage \
        TestPGSQLTraceProfileRequiresBothOriginalLeaves TestCompactFixturesMatchNativeProjectionsInBothArms/pg-sql-trace \
        TestPGSQLTraceFixtureRejectsChangedSourceAndProjection TestPGIsolatedProfilesRequireConcreteAdapter \
        TestPGIsolatedProfilesUseOnlyConcreteAdapter; do
        require require_pass "$report/tools.jsonl" "$test_name"
    done
    go tool cover -func="$report/tools.cover" > "$report/tools-coverage.txt"
    run_test trace-guards -race -count=1 -timeout=10m \
        -run '^(TestInactiveSQLTracePathAllocatesNothing|TestSampledSQLTraceDoesNotBuildStatement|TestSampledSQLTraceKeepsAllocationsBounded)$' ./pkg/lux/pg
    for test_name in TestInactiveSQLTracePathAllocatesNothing TestSampledSQLTraceDoesNotBuildStatement TestSampledSQLTraceKeepsAllocationsBounded; do
        require require_pass "$report/trace-guards.jsonl" "$test_name"
    done
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    *) exit 2 ;;
esac
