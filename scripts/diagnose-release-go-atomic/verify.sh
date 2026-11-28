#!/usr/bin/env bash
set -euo pipefail

bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../diagnose-release-go-pg/verify.sh" library
parent=cedf3ef1349b7d5468db3df3bd44a4ecb2e294da
save=4219204c5ca48f864a3a4be60daa22321b534c5d
generation=478658e44317bf800430363720c3c0debf651ec1

require_candidate() {
    case "${PRODUCT_PR:-}:${PRODUCT_TREE:-}" in
        "lockfile-save:$save"|"gen-compose:$generation") ;;
        *) printf 'Unknown atomic publication candidate\n' >&2; return 1 ;;
    esac
}

native_inputs() {
    require_candidate
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/release-go-atomic-main197
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    require test "$(id -u)" -ne 0
    local remote
    remote=$(git -C "$source_dir" remote get-url origin)
    require test "${remote%.git}" = https://github.com/light-speak/luxo
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH CGO_ENABLED)" = $'go1.27.1\nlinux\namd64\n1'
    require test -n "$POSTGRES_ID"
}

bind_layer() {
    local layer=$1 from=$2 to=$3 packed_sha=$4 patch_sha=$5 paths_sha=$6
    local compressed="$bundle/$layer.patch.gz" expected_paths="$bundle/$layer.paths"
    local actual
    actual=$(sha256sum < "$compressed")
    require test "${actual%% *}" = "$packed_sha"
    actual=$(gzip -cd -- "$compressed" | sha256sum)
    require test "${actual%% *}" = "$patch_sha"
    actual=$(sha256sum < "$expected_paths")
    require test "${actual%% *}" = "$paths_sha"
    require git -C "$source_dir" diff --quiet
    require test "$(git -C "$source_dir" write-tree)" = "$(git -C "$source_dir" rev-parse "$from^{tree}")"
    gzip -cd -- "$compressed" | git -C "$source_dir" apply --index --whitespace=error-all -
    require test "$(git -C "$source_dir" write-tree)" = "$to"
    require git -C "$source_dir" diff --quiet
    require git -C "$source_dir" diff --cached --check "$from" --
    git -C "$source_dir" diff --no-renames --name-status "$from" "$to" -- > "$report/$layer-paths.txt"
    require cmp "$expected_paths" "$report/$layer-paths.txt"
    printf 'from=%s\ntree=%s\npatch_sha256=%s\nbundle_sha256=%s\npaths_sha256=%s\n' \
        "$from" "$to" "$patch_sha" "$packed_sha" "$paths_sha" > "$report/$layer-binding.txt"
}

bind_tree() {
    require_candidate
    require test "$PRODUCT_BASE" = "$base"
    require test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$source_dir" status --porcelain)"
    bind_layer save "$base" "$save" \
        2108c086ec563bdcd128f4fe6bff28e0c9b118f55c8f5dd4a0fb555c15cb9464 \
        d56e8a197f463a66644ac26e74deaa41300a9e01ab6a65a905ee91c39567e751 \
        a6b5b32380f82d48ca8b9ed55dac15dacbe6c6de04ee67ba37bcff076c0af6af
    if [[ "$PRODUCT_PR" == gen-compose ]]; then
        bind_layer generation "$save" "$generation" \
            5f3f8f6a770f7792c59ed9ee2b3574d6f88fd2a06955493a76390f014700b72b \
            63dc11fd9901112c449992a9937ce0c740979979e97c4847d8a6408ba06c77b3 \
            ec09ddee369b7fa5fc4f0a9f022842a7d5cb02a1403216b8b65d433076ad9897
    fi
    verify_tree
    printf 'candidate=%s\nbase=%s\ntree=%s\ndiagnostic=%s\nparent=%s\n' \
        "$PRODUCT_PR" "$base" "$PRODUCT_TREE" "${GITHUB_SHA:-offline}" "$parent" > "$report/revisions.txt"
    git -C "$source_dir" diff --cached --no-renames --name-status "$base" -- > "$report/paths.txt"
}

scoped_tests() {
    local entry
    run_test publication -race -covermode=atomic -coverprofile="$report/publication.cover" -count=1 -timeout=15m \
        ./internal/filepublish ./pkg/lockfile
    for entry in TestSavePublishesNewAndReplacementLocks TestSaveShortWritePreservesPreviousLock \
        TestSaveShortWriteCleansStaging TestSavePublishesReplacementWithoutTruncatingOpenLock \
        TestReplacePreservesLinuxNamedACL TestReplacePreservesLinuxAbsentACLUnderInheritance \
        TestInspectOpenedTargetRejectsClosedHandle TestResolveTargetReportsLinkRemovedAfterLstat \
        TestResolveTargetRejectsLimitEvenIfOriginalBecomesResolvable; do
        require require_pass "$report/publication.jsonl" "$entry"
    done
    go tool cover -func="$report/publication.cover" > "$report/publication-coverage.txt"
    if [[ "$PRODUCT_PR" == gen-compose ]]; then
        run_test generation -race -covermode=atomic -coverprofile="$report/generation.cover" -count=1 -timeout=25m \
            -run '^Test(Gen.*|Deploy.*|Helm.*)$' ./cmd/luxo
        for entry in TestGenKeepsPreviousArtifactsOnSchemaOutputFailure \
            TestDeployComposeKeepsPreviousArtifactsOnSecondOutputFailure TestDeployComposeRestoresPartiallyPublishedFiles \
            TestDeployComposeRecoversBeforePlanningNewOutputs/no_modules \
            TestDeployComposeRecoversBeforePlanningNewOutputs/invalid_origin \
            TestDeployComposeWritePermissionFailurePreservesProject \
            TestGenerationPublicationRecoversAfterProcessExit/prepared \
            TestGenerationPublicationRecoversAfterProcessExit/partially_applied \
            TestGenerationPublicationRecoversAfterProcessExit/committed TestHelmRollbackPreservesConcurrentEdits; do
            require require_pass "$report/generation.jsonl" "$entry"
        done
        go tool cover -func="$report/generation.cover" > "$report/generation-coverage.txt"
    fi
}

case "${1:-}" in
    verify) verify ;;
    cleanup) cleanup ;;
    library) [[ "${BASH_SOURCE[0]}" != "$0" ]] ;;
    *) exit 2 ;;
esac
