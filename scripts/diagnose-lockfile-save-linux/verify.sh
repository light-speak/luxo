#!/usr/bin/env bash
set -euo pipefail

base=92d5aa60af9924978a7a917dc8be02c5b7df8679
parent=5b44f4ea8819ad5ed957b59cc513b67a23c508d2
save=13b6928de44082239b82f72a5d0a63cd5b54b03e
focused=75c4db450a709d855ed4d5e80d27cbb8c19c968c
candidate=4219204c5ca48f864a3a4be60daa22321b534c5d
error_cases_pack=a3305bb5a778649a9df9f6d2027fcaff171971360aa8b013dd9ab5aafe29c97a
error_cases_patch=59bd80a6314087dd136ccc041c7f8f0bc589c51c2fb31f182796fb3ec2930e72
focused_pack=7c8d6e82d4d4e4fe70943e53f4872855427d56aa6feee7ae4eaed6874734f3dd
focused_patch=763e596744031edb889d95676a3f9ca6546c5c79fd80ba4b81aa4d5c6f21b712
source_dir="$PWD/.tmp/lockfile-linux-product"
report="$PWD/.tmp/lockfile-linux-report"
inputs="$PWD/scripts/diagnose-lockfile-save-linux"
atomic="$PWD/scripts/diagnose-release-go-atomic"

check() {
    if ! "$@"; then
        printf 'Lockfile verification failed: %s\n' "$*" >&2
        return 1
    fi
}

bind_patch() {
    local file=$1 expected_hash=$2 before=$3 after=$4
    local actual
    actual=$(gzip -cd -- "$file" | sha256sum)
    check test "${actual%% *}" = "$expected_hash"
    check test "$(git -C "$source_dir" write-tree)" = "$before"
    gzip -cd -- "$file" | git -C "$source_dir" apply --index --whitespace=error-all -
    check test "$(git -C "$source_dir" write-tree)" = "$after"
    git -C "$source_dir" diff --cached --check "$before"
}

bind_product() {
    check test "$(git -C "$source_dir" rev-parse HEAD)" = "$base"
    check test -z "$(git -C "$source_dir" status --porcelain)"
    check test "$(sha256sum < "$inputs/focused.patch.gz" | cut -d ' ' -f 1)" = "$focused_pack"
    bind_patch "$atomic/save.patch.gz" \
        82db20f69ca9de829d3a3420545a0cf1f2480d38dfd66a1df8db098b83761a0f \
        "$(git -C "$source_dir" rev-parse "$base^{tree}")" "$save"
    check test "$(sha256sum < "$inputs/error-cases.patch.gz" | cut -d ' ' -f 1)" = "$error_cases_pack"
    bind_patch "$inputs/focused.patch.gz" "$focused_patch" "$save" "$focused"
    bind_patch "$inputs/error-cases.patch.gz" "$error_cases_patch" "$focused" "$candidate"
    printf 'base=%s\nsave=%s\nfocused=%s\ncandidate=%s\ntests_sha256=%s\nerror_cases_sha256=%s\ndiagnostic=%s\n' \
        "$base" "$save" "$focused" "$candidate" "$focused_patch" "$error_cases_patch" \
        "${GITHUB_SHA:-offline}" > "$report/binding.txt"
    git -C "$source_dir" diff --cached --name-status "$save" > "$report/test-paths.txt"
    git -C "$source_dir" diff --quiet
}

native_inputs() {
    check test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    check test "${GITHUB_EVENT_NAME:-}" = push
    check test "${GITHUB_REF:-}" = refs/heads/diagnostics/lockfile-save-linux-main197
    check test "${RUNNER_KIND:-}" = github-hosted
    check test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    check test "$(git show -s --format=%P HEAD)" = "$parent"
    check test "$(go env GOVERSION GOOS GOARCH CGO_ENABLED)" = $'go1.27.1\nlinux\namd64\n1'
    check test "$(id -u)" -ne 0
}

cover_packages() {
    local scratch=$1
    export TMPDIR="$scratch" GOTMPDIR="$scratch"
    cd "$source_dir"
    go env -json GOVERSION GOOS GOARCH CGO_ENABLED GOWORK > "$report/go-env.json"
    if ! go test -mod=readonly -json -race -covermode=atomic -coverprofile="$report/publication.cover" \
        -count=1 -timeout=8m ./internal/filepublish ./pkg/lockfile \
        > "$report/publication.jsonl" 2> "$report/publication.stderr"; then
        tail -45 "$report/publication.jsonl" >&2
        cat "$report/publication.stderr" >&2
        return 1
    fi
    go tool cover -func="$report/publication.cover" > "$report/publication-coverage.txt"
    (
        go vet -mod=readonly ./internal/filepublish ./pkg/lockfile
        test -z "$(gofmt -s -l internal/filepublish pkg/lockfile)"
    ) > "$report/static.log" 2>&1
    check test "$(git write-tree)" = "$candidate"
    git diff --quiet
    git diff --cached --check "$base"
}

verify() {
    mkdir -p "$report"
    native_inputs
    bind_product
    lockfile_build=$(mktemp -d "$PWD/.tmp/lockfile-linux-build.XXXXXXXX")
    trap 'rm -rf -- "$lockfile_build"' EXIT
    cover_packages "$lockfile_build"
    python3 -I -B "$inputs/check.py" "$report"
    rm -rf -- "$lockfile_build"
    check test ! -e "$lockfile_build"
    trap - EXIT
    printf '%s\n' "$candidate" > "$report/passed-tree.txt"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    verify
fi
