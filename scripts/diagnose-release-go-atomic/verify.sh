#!/usr/bin/env bash
set -euo pipefail

bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../diagnose-release-go-pg/verify.sh" library
parent=9889d268aae227e6c5821e2d604375c26561b74d
save=13b6928de44082239b82f72a5d0a63cd5b54b03e
generation=b1220791a7b3f93ab3f12e9943786863e0e3bf38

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
        c8b12bc9a1938da2d178a0087c5f1ec45e863402f2295fa7e5412d7bc828ff91 \
        82db20f69ca9de829d3a3420545a0cf1f2480d38dfd66a1df8db098b83761a0f \
        5660a5d98cd579c500e294c419ba6552770b6f14c955e869cd2d084db3dba0bd
    if [[ "$PRODUCT_PR" == gen-compose ]]; then
        bind_layer generation "$save" "$generation" \
            fb356bba875773a3c1dc25f40e95d30656161248c2a0a793952272d11f606282 \
            06d9ae8c8ef8cc31ad62cce23540e7da9bd602158022ca3151f3af49511198fc \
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
        TestReplacePreservesLinuxNamedACL TestReplacePreservesLinuxAbsentACLUnderInheritance; do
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
