#!/usr/bin/env bash
set -euo pipefail

bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../diagnose-release-go-pg/verify.sh" library
parent=5713274d597fbb5fa6752f4cd0542e8a37659627
head=4a625d87453654fe0d06ea263709e3d0be342987
head_tree=1cc51d76e26963073e5e4d7656ab29590ab0d548
candidate=cec056dbd9be1aece1b47a9197ba76d75114a6a4
base_patch=3d3e4aa042fd0795ca5c696f48aa839d7b0c8b71023403a2894ecbe2830d8fb8
head_patch=c84db5b8fab079e11d65978ad20834f56e0a361f45f0e38318cd5c1394faa3ed
bundle_sha=03eefa11485c9e4f606e06157bd569c49ff249b15bc2e4721f68d06f92961f06

native_inputs() {
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/release-go-duration-main197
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

record_diff() {
    local from=$1 label=$2 expected=$3 digest
    git -C "$source_dir" diff --cached --no-renames --binary --full-index "$from" -- > "$report/$label.patch"
    digest=$(sha256sum < "$report/$label.patch")
    require test "${digest%% *}" = "$expected"
    git -C "$source_dir" diff --cached --no-renames --name-status "$from" -- > "$report/$label-paths.txt"
    require test "$(cat "$report/$label-paths.txt")" = $'M\tpkg/lux/pg/scan_value.go\nM\tpkg/lux/pg/scan_value_test.go'
}

bind_tree() {
    require test "$PRODUCT_PR" = 191
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$candidate"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    if ! git -C "$source_dir" cat-file -e "$head^{commit}" 2>/dev/null; then
        git -C "$source_dir" fetch --no-tags --depth=2 origin "$head"
    fi
    require test "$(git -C "$source_dir" show -s --format=%P "$head")" = "0ed798a601e85c7e65eb391653313750e247d98e $base"
    require test "$(git -C "$source_dir" merge-tree --write-tree "$base" "$head")" = "$head_tree"
    local digest
    digest=$(sha256sum < "$bundle/product.patch.gz")
    require test "${digest%% *}" = "$bundle_sha"
    digest=$(gzip -cd -- "$bundle/product.patch.gz" | sha256sum)
    require test "${digest%% *}" = "$head_patch"
    git -C "$source_dir" read-tree --reset -u "$head_tree"
    gzip -cd -- "$bundle/product.patch.gz" | git -C "$source_dir" apply --index --whitespace=error-all -
    verify_tree
    record_diff "$base" AC "$base_patch"
    record_diff "$head" HC "$head_patch"
    printf 'pr=%s\nbase=%s\nhead=%s\nhead_tree=%s\ntree=%s\nAC_patch_sha256=%s\nHC_patch_sha256=%s\n' \
        "$PRODUCT_PR" "$base" "$head" "$head_tree" "$candidate" "$base_patch" "$head_patch" > "$report/revisions.txt"
    printf 'run=46203651824\nattempt=1\njob=141161256199\nartifact=15287058992\narchive_sha256=57fd4c2e2c5fa7f690aa818bca60a37318e5bab51ead21af184f4d4de3c2afc0\n' > "$report/native-performance-binding.txt"
}

scoped_tests() {
    local entry function
    run_test postgres -race -covermode=atomic -coverprofile="$report/postgres.cover" -count=1 -timeout=20m ./pkg/lux/pg/...
    for entry in TestDurationFromValue TestDurationScanTargets TestDurationListScanTarget TestDurationPointerTargetDoesNotAllocate \
        FuzzDurationFromValueExactArithmetic FuzzDurationFromValueExactArithmetic/seed#24 TestDurationDatabaseWriteBindings; do
        require require_pass "$report/postgres.jsonl" "$entry"
    done
    go tool cover -func="$report/postgres.cover" > "$report/postgres-coverage.txt"
    for function in DurationFromValue durationFromMicroseconds durationFromLargeInterval; do
        require awk -v name="$function" \
            '$1 ~ /\/scan_value\.go:/ && $2 == name && $3 == "100.0%" { hits++ } END { exit (hits != 1) }' \
            "$report/postgres-coverage.txt"
    done
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    bind) mkdir -p "$report"; bind_tree ;;
    *) exit 2 ;;
esac
