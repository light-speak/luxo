#!/usr/bin/env bash
set -euo pipefail
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../diagnose-release-go-pg/verify.sh" library
parent=cb029872bded07318d4a6a4fc38ea169432acb45
head=db23dac4014af0675c19aa4a5e90e273e020161b
head_tree=bc76522322199d26b66b85362c61055db0be1319
candidate=fc77e9d93c4a335d87af8dd887095d4b6b6f19dd
patch_sha=7e6c51fa98e3866c8af156d376073db7dcd125284f916f3215520ca6041fac3f

native_inputs() {
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/qualify-network-float-go
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH CGO_ENABLED)" = $'go1.27.4\nlinux\namd64\n1'
    require test -n "$POSTGRES_ID"
}

bind_tree() {
    require test "$PRODUCT_PR" = 158
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$candidate"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$head"
    require test "$(git -C "$source_dir" rev-parse HEAD^{tree})" = "$head_tree"
    require test "$(git -C "$source_dir" rev-parse HEAD^2)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    local patch="$bundle/product.patch.b64"
    require test "$(base64 -d "$patch" | sha256sum | cut -d ' ' -f1)" = "$patch_sha"
    base64 -d "$patch" | git -C "$source_dir" apply --index --whitespace=error-all -
    verify_tree
    require test "$(git -C "$source_dir" diff --cached --name-status HEAD)" = $'M\tpkg/lux/jsonutil/jsonutil.go\nM\tpkg/lux/jsonutil/jsonutil_test.go'
    printf 'base=%s\nhead=%s\nhead_tree=%s\ntree=%s\nmeasurement_run=46211699912\nmeasurement_artifact=15290681012\n' "$base" "$head" "$head_tree" "$candidate" > "$report/revisions.txt"
}

scoped_tests() {
    run_test float -race -coverprofile="$report/float.cover" -count=1 -timeout=12m ./pkg/lux/jsonutil ./pkg/lux/api
    require require_pass "$report/float.jsonl" TestParseFloat64
    require require_pass "$report/float.jsonl" TestParseFloat64TextMatchesBytes
    require require_pass "$report/float.jsonl" FuzzParseFloat64/seed#7
    go tool cover -func="$report/float.cover" > "$report/float-coverage.txt"
    run_test h2 -race -count=1 -timeout=10m ./pkg/lux/h2transport
    require require_pass "$report/h2.jsonl" TestPriorKnowledgeHandoffRetainsBufferedFrames
    require require_pass "$report/h2.jsonl" TestPriorKnowledgeHandoffAllocation
    (cd cmd/luxo && go list -mod=readonly -deps .) > "$report/cli-deps.txt"
    run_test cli-metadata -count=1 -timeout=10m -run '^TestCLIModuleBuildsWithReadOnlyMetadata$' ./scripts/modulecheck
    require require_pass "$report/cli-metadata.jsonl" TestCLIModuleBuildsWithReadOnlyMetadata
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    *) exit 2 ;;
esac
