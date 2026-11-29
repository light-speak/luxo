#!/usr/bin/env bash
set -euo pipefail
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../diagnose-release-go-pg/verify.sh" library
parent=203057ad64dd1f3366954f7875d67346b85738bb
candidate=b72508424d0fad36bf4501fdb756d9ba1b8e89a8

native_inputs() {
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/release-bound-query-go
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    local remote
    remote=$(git -C "$source_dir" remote get-url origin)
    require test "${remote%.git}" = https://github.com/light-speak/luxo
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH CGO_ENABLED)" = $'go1.27.1\nlinux\namd64\n1'
    require test -n "$POSTGRES_ID"
}

bind_tree() {
    require test "$PRODUCT_PR" = 185-profile
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$candidate"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    base64 -d "$bundle/product.patch.b64" | git -C "$source_dir" apply --index -
    verify_tree
    git -C "$source_dir" diff --cached --no-renames --name-status "$base" > "$report/paths.txt"
    require test "$(wc -l < "$report/paths.txt")" -eq 9
    require git -C "$source_dir" diff --cached --quiet "$base" -- pkg cmd
    printf 'base=%s\ntree=%s\nprofile_run=46210289143\nprofile_artifact=15288988859\n' "$base" "$candidate" > "$report/revisions.txt"
}

scoped_tests() {
    run_test tools -race -covermode=atomic -coverprofile="$report/tools.cover" -count=1 -timeout=15m \
        ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun
    require require_pass "$report/tools.jsonl" TestIsolationProfileCommand
    require require_pass "$report/tools.jsonl" TestCompactFixturesMatchNativeProjectionsInBothArms/pg-bound-query
    require require_pass "$report/tools.jsonl" TestPGAdapterProfilesRequireExactInventories/pg-bound-query
    go tool cover -func="$report/tools.cover" > "$report/tools-coverage.txt"
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    *) exit 2 ;;
esac
