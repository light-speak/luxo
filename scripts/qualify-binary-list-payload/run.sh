#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../qualify-sql-trace-go/library.sh" library

base=65ee0850c817c2b50f41c6f955c8b2d63aec7360
base_tree=a9c4cc4793e0167763b7f268a9ffcadcae49a9a6
tool_tree=7a016e8d0da766772dcf239ffde8cd66a4dd77d2
bool_tree=7ad276126944a3f3949af95be61f77b74ce0f5f0
parent=19aaea049363d8e6185d970e29ac86c2fc936387
package=pkg/lux/api
profile=api-non-identity
out="$root/.tmp/binary-list-payload-evidence"
base_dir="$root/.tmp/binary-list-base"
head_dir="$root/.tmp/binary-list-head"

check_payload() {
    python3 - "$bundle" <<'PY'
import base64
from hashlib import sha256
from pathlib import Path
import sys

bundle = Path(sys.argv[1])
for name, digest in (
    ("tool.patch.b64", "7aac341805787f200a727b6894c23d48561406a26725645517a75ad5a25560f0"),
    ("boolean.patch.b64", "2316482a921620121165bb9579e2070e4953be4f3bbc9b04bcc0bcac62aff79b"),
):
    raw = (bundle / name).read_bytes()
    payload = base64.b64decode(raw.removesuffix(b"\n"), validate=True)
    assert base64.b64encode(payload) + b"\n" == raw and sha256(payload).hexdigest() == digest, name
for name, digest in (
    ("qualify-sql-trace-go/library.sh", "0a821120040f418e7ef67868cadf5ab8cc4b6607e30acd70f9f8c65a543b50ac"),
    ("qualify-pg-sql-trace/capture-go.py", "59e77667039acbd8e265e5a8ef11aea721eaf83561043f7cc9461cfa2321196a"),
):
    assert sha256((bundle.parent / name).read_bytes()).hexdigest() == digest, name
PY
}

check_diagnostic() {
    check_payload
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/pr84-binary-list-payload-qualification
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${GITHUB_ACTOR:-}" = light-speak
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    diff -u <(printf '%s\n' \
        $'A\t.github/workflows/qualify-binary-list-payload.yml' \
        $'A\tscripts/qualify-binary-list-payload/boolean.patch.b64' \
        $'A\tscripts/qualify-binary-list-payload/run.sh' \
        $'A\tscripts/qualify-binary-list-payload/tool.patch.b64' \
        $'A\tscripts/qualify-binary-list-payload/verify-inventory.py') \
        <(git diff --no-renames --name-status "$parent" HEAD)
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH GOAMD64 CGO_ENABLED GOFLAGS GOTOOLCHAIN)" = \
        $'go1.27.1\nlinux\namd64\nlinux\namd64\nv1\n1\n\nlocal'
    require test "$(uname -sm)" = 'Linux x86_64'
    require grep -Fx 'VERSION_ID="24.04"' /etc/os-release
}

check_tree() {
    local dir=$1 tree=$2
    require test "$(git -C "$dir" write-tree)" = "$tree"
    require git -C "$dir" diff --quiet
    require git -C "$dir" diff --cached --check "$base"
    require test -z "$(git -C "$dir" ls-files --others --exclude-standard)"
}

bind_tool() {
    local dir=$1 remote
    remote=$(git -C "$dir" remote get-url origin)
    require test "${remote%.git}" = https://github.com/light-speak/luxo
    require test "$(git -C "$dir" rev-parse HEAD)" = "$base"
    require test -z "$(git -C "$dir" status --porcelain)"
    check_tree "$dir" "$base_tree"
    base64 -d < "$bundle/tool.patch.b64" | git -C "$dir" apply --index -
    check_tree "$dir" "$tool_tree"
    diff -u <(printf '%s\n' scripts/benchrun/linked_fixtures.go scripts/benchrun/linked_fixtures_test.go scripts/benchrun/rpc_fixture.go) \
        <(git -C "$dir" diff --cached --no-renames --name-only "$base")
}

bind_boolean() {
    base64 -d < "$bundle/boolean.patch.b64" | git -C "$head_dir" apply --index -
    check_tree "$head_dir" "$bool_tree"
    diff -u <(printf '%s\n' pkg/lux/api/binary.go pkg/lux/api/binary_test.go) \
        <(git -C "$head_dir" diff --cached --no-renames --name-only "$tool_tree")
}

native_inputs() {
    check_diagnostic
    require test "${PRODUCT_PR:-}" = 84-binary-list-payload
    require test -n "${POSTGRES_ID:-}"
}

bind_tree() {
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$tool_tree"
    bind_tool "$source_dir"
    verify_tree
    printf 'base=%s\ntree=%s\ndiagnostic=%s\n' "$base" "$tool_tree" "$GITHUB_SHA" > "$report/revisions.txt"
    git -C "$source_dir" diff --cached --no-renames --name-only "$base" > "$report/paths.txt"
    export GOCACHE="$scratch/go-cache" GOMODCACHE="$scratch/go-mod"
}

scoped_tests() {
    sha256sum "$(command -v go)" > "$report/go-binary-sha256.txt"
    go env -json GOVERSION GOOS GOARCH GOAMD64 CGO_ENABLED > "$report/toolchain.json"
    docker image inspect --format '{{.Id}} {{json .RepoDigests}}' postgres:17-alpine nats:2-alpine > "$report/service-images.txt"
    GOWORK=off run_test tools -race -covermode=atomic -coverprofile="$report/tools.cover" -count=1 -timeout=15m \
        ./internal/benchlayout ./scripts/benchgate ./scripts/benchplan ./scripts/benchrun ./scripts/benchscope
    local test_name
    for test_name in TestCanonicalAndInvalidCommand TestIsolationProfileCommand \
        TestAPIBinaryListPayloadPerformanceBaselineUsesDirectCalls TestAPIBinaryListPayloadOverlayRejectsChangedSource \
        TestLinkedOverlaysPreserveFixtureBoundaries/api-non-identity; do
        require require_pass "$report/tools.jsonl" "$test_name"
    done
    go tool cover -func="$report/tools.cover" > "$report/tools-coverage.txt"
}

clean_owned_module_cache() {
    local owner=$1 cache="$1/go-mod"
    require test ! -L "$owner" &&
        require test ! -L "$cache" || return 1
    if [[ -e "$cache" ]]; then
        require test -d "$cache" &&
            GOMODCACHE="$cache" GOTOOLCHAIN=local GOFLAGS= GOWORK=off go clean -modcache &&
            require test ! -e "$cache" || return 1
        printf 'Removed owned Go module cache %s\n' "$cache"
    fi
}

clean_source() {
    local status=0
    require test ! -L "$root/.tmp"
    clean_owned_module_cache "$scratch" || status=1
    bash "$bundle/../qualify-sql-trace-go/library.sh" cleanup || status=1
    return "$status"
}

clean_profile() {
    local status=$?
    trap - EXIT
    case "$work" in "$root"/.tmp/binary-list-work.*) ;; *) exit 1 ;; esac
    clean_owned_module_cache "$work" || status=1
    rm -rf -- "$work" || status=1
    rm -f -- "$base_dir/go.work" "$base_dir/go.work.sum" "$head_dir/go.work" "$head_dir/go.work.sum" || status=1
    test ! -e "$work" || status=1
    printf 'exit=%s\nowned_work_removed=%s\n' "$status" "$([[ ! -e "$work" ]] && echo true || echo false)" > "$out/cleanup.txt"
    exit "$status"
}

compile_arm() {
    local arm=$1 dir=$2 command=$3 mode stem suffix binary
    (cd "$dir" && mkdir -p .tmp && sh scripts/setup-modules.sh .)
    mkdir -p "$out/inventory/$arm"
    for mode in default "$profile"; do
        suffix=
        if [[ "$mode" != default ]]; then suffix=".$mode"; fi
        stem="$out/inventory/$arm/pkg-lux-api$suffix"
        PATH="$work/wrapper:$PATH" LUXO_WITNESS_PROFILE_LOG="$out/inventory/$arm" \
            "$work/benchrun" "$command" "$dir" "$work/$arm" "$package" "$mode"
        "$work/benchrun" run-performance "$dir" "$work/$arm" "$package" "$mode" \
            -test.run='^$' -test.bench=. -test.benchmem -test.benchtime=1x \
            -test.count=1 -test.cpu=2 -test.timeout=180s > "$stem.raw.log"
        "$work/benchplan" --normalize "$stem.raw.log" "$stem.log"
    done
    "$work/benchplan" --verify-profile-inventory "$package" "$profile" \
        "$out/inventory/$arm/pkg-lux-api.log" "$out/inventory/$arm/pkg-lux-api.$profile.log"
    binary="$work/$arm/pkg-lux-api-$profile.test"
    go version -m "$binary" > "$out/inventory/$arm/buildinfo.txt"
    go tool objdump -s 'BenchmarkBinaryListPayload\.func1|readBinaryListParam|readBinaryStringArray' "$binary" \
        > "$out/inventory/$arm/dispatch.txt"
}

formal_profile() {
    mkdir -p "$out"
    check_diagnostic
    work=$(mktemp -d "$root/.tmp/binary-list-work.XXXXXXXX")
    trap clean_profile EXIT
    mkdir "$work/tmp" "$work/wrapper"
    export TMPDIR="$work/tmp" GOTMPDIR="$work/tmp" GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOWORK=off
    export LUXO_WITNESS_REAL_GO="$(command -v go)"
    cp "$bundle/../qualify-pg-sql-trace/capture-go.py" "$work/wrapper/go"
    chmod +x "$work/wrapper/go"
    bind_tool "$base_dir"
    bind_tool "$head_dir"
    bind_boolean
    printf 'main=%s\nmain_tree=%s\ntooled_base=%s\nboolean_head=%s\ndiagnostic=%s\n' \
        "$base" "$base_tree" "$tool_tree" "$bool_tree" "$GITHUB_SHA" > "$out/binding.txt"
    go env -json GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH GOAMD64 CGO_ENABLED > "$out/go-env.json"
    lscpu > "$out/cpu.txt"
    sha256sum "$LUXO_WITNESS_REAL_GO" > "$out/go-binary-sha256.txt"
    (cd "$base_dir" && go build -p=1 -o "$work/benchrun" ./scripts/benchrun &&
        go build -p=1 -o "$work/benchplan" ./scripts/benchplan)
    "$work/benchrun" isolation-profile "$package" > "$out/discovery.tsv"
    "$work/benchrun" performance-profile > "$out/compile-profile.txt"
    require grep -Fx "$profile"$'\t.' "$out/discovery.tsv"
    compile_arm base "$base_dir" compile-performance-baseline
    compile_arm head "$head_dir" compile-performance
    printf '%s\n' "$package" > "$out/packages.txt"
    "$work/benchplan" "$out/packages.txt" "$out/inventory" "$out/plan" > "$out/plan.json"
    python3 "$bundle/verify-inventory.py" "$out" "$work/benchplan"
    check_tree "$base_dir" "$tool_tree"
    check_tree "$head_dir" "$bool_tree"
    printf '%s\n' "$tool_tree" "$bool_tree" > "$out/passed-trees.txt"
}

case "${1:-}" in
    check-payload) check_payload ;;
    source) verify ;;
    cleanup) clean_source ;;
    profile) formal_profile ;;
    *) exit 2 ;;
esac
