#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$bundle/../qualify-sql-trace-go/library.sh" library

base=202058432ac56a93309d00ea00870ac820ab90d4
base_tree=d91c6d7ac6705afcde7be3e335706be9da5736ee
head=746ff595c0573d1e9dda906070afb79b22ade957
ancestor=e2fe99be50280007036f9048198e2bd60872d586
merged=0f8a7cdfc2298cfbb848b9810f646a1922c2ceb9
integrated=555a4655fd684b6984b19efbf2406ed97087e67f
candidate=3aaa55cf7b71b6184f30b1984704f82b0f85914d
parent=bf036456014feed58c47e39184a2e5261c3c94b7
package=pkg/semantic
profile=semantic-identity-field-lookup
benchmark=BenchmarkIdentityInheritedFieldLookup
out="$root/.tmp/semantic-profile-evidence"
repo="$root/.tmp/semantic-profile-git"

check_payload() {
    python3 - "$bundle" <<'PY'
from pathlib import Path
from hashlib import sha256
import base64
import sys

bundle = Path(sys.argv[1])
raw = (bundle / "tool.patch.b64").read_bytes()
decoded = base64.b64decode(raw.removesuffix(b"\n"), validate=True)
assert base64.b64encode(decoded) + b"\n" == raw
assert sha256(decoded).hexdigest() == "133966154f21d0d83f15ea0680bd703855700a3c1c8a498cc00bb5e602006c3f"
assert sha256((bundle.parent / "qualify-sql-trace-go/library.sh").read_bytes()).hexdigest() == "0a821120040f418e7ef67868cadf5ab8cc4b6607e30acd70f9f8c65a543b50ac"
assert sha256((bundle.parent / "qualify-pg-sql-trace/capture-go.py").read_bytes()).hexdigest() == "59e77667039acbd8e265e5a8ef11aea721eaf83561043f7cc9461cfa2321196a"
print("Exact tool patch and inherited Go helpers verified")
PY
}

check_diagnostic() {
    check_payload
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/pr185-semantic-profile-qualification
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${GITHUB_ACTOR:-}" = light-speak
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    diff -u <(printf '%s\n' $'M\tscripts/qualify-semantic-identity/run.sh') \
        <(git diff --no-renames --name-status "$parent" HEAD)
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH GOAMD64 CGO_ENABLED GOFLAGS GOTOOLCHAIN)" = \
        $'go1.27.1\nlinux\namd64\nlinux\namd64\nv1\n1\n\nlocal'
    require test "$(uname -sm)" = 'Linux x86_64'
    require grep -Fx 'VERSION_ID="24.04"' /etc/os-release
}

check_base() {
    local dir=$1 remote
    remote=$(git -C "$dir" remote get-url origin)
    require test "${remote%.git}" = https://github.com/light-speak/luxo
    require test "$(git -C "$dir" rev-parse HEAD)" = "$base"
    require test "$(git -C "$dir" write-tree)" = "$base_tree"
    require test -z "$(git -C "$dir" status --porcelain)"
}

check_tool_diff() {
    local dir=$1 tree=$2 reference=$3
    require test "$(git -C "$dir" write-tree)" = "$tree"
    require git -C "$dir" diff --quiet
    require git -C "$dir" diff --cached --check "$reference"
    require test -z "$(git -C "$dir" ls-files --others --exclude-standard)"
    diff -u <(printf '%s\n' \
        internal/benchlayout/layout_test.go internal/benchlayout/profile.go \
        scripts/benchplan/inventory.go scripts/benchplan/profiles_test.go \
        scripts/benchrun/compact_fixtures.go scripts/benchrun/compact_fixtures_test.go \
        scripts/benchrun/linked_fixtures_test.go) \
        <(git -C "$dir" diff --cached --no-renames --name-only "$reference")
}

apply_tools() {
    base64 -d "$bundle/tool.patch.b64" | git -C "$1" apply --index -
    check_tool_diff "$1" "$2" "$3"
}

native_inputs() {
    check_diagnostic
    require test "${PRODUCT_PR:-}" = 185-semantic-profile
    require test -n "${POSTGRES_ID:-}"
}

bind_tree() {
    require test "$PRODUCT_BASE" = "$base"
    require test "$PRODUCT_TREE" = "$candidate"
    check_base "$source_dir"
    apply_tools "$source_dir" "$candidate" "$base"
    verify_tree
    printf 'base=%s\ntree=%s\ndiagnostic=%s\n' "$base" "$candidate" "$GITHUB_SHA" > "$report/revisions.txt"
    git -C "$source_dir" diff --cached --no-renames --name-only "$base" > "$report/paths.txt"
    export GOCACHE="$scratch/go-cache" GOMODCACHE="$scratch/go-mod"
}

scoped_tests() {
    sha256sum "$(command -v go)" > "$report/go-binary-sha256.txt"
    docker image inspect --format '{{.Id}} {{json .RepoDigests}}' postgres:17-alpine nats:2-alpine > "$report/service-images.txt"
    GOWORK=off run_test tools -race -covermode=atomic -coverprofile="$report/tools.cover" -count=1 -timeout=15m \
        ./internal/benchlayout ./scripts/benchgate ./scripts/benchplan ./scripts/benchrun ./scripts/benchscope
    local test_name
    for test_name in TestIsolationProfileCommand TestRelationAndEventBenchmarkProfilesRequireExactRoots \
        TestIdentityFieldLookupProfileRequiresBothCompleteInventories \
        "TestCompactFixturesMatchNativeProjectionsInBothArms/$profile"; do
        require require_pass "$report/tools.jsonl" "$test_name"
    done
    go tool cover -func="$report/tools.cover" > "$report/tools-coverage.txt"
}

source_binding() {
    local dir
    check_base "$repo"
    if ! git -C "$repo" cat-file -e "$head^{commit}" 2>/dev/null; then
        git -C "$repo" fetch --no-tags origin "$head"
    fi
    require test "$(git -C "$repo" merge-base "$base" "$head")" = "$ancestor"
    require test "$(git -C "$repo" merge-tree --write-tree "$base" "$head")" = "$merged"
    git -C "$repo" archive "$base" | tar -x -C "$work/base"
    git -C "$repo" read-tree --reset -u "$merged"
    apply_tools "$repo" "$integrated" "$merged"
    require test "$(git -C "$repo" rev-parse "$integrated:$package")" = "$(git -C "$repo" rev-parse "$merged:$package")"
    printf 'base=%s\nbase_tree=%s\nhead=%s\nancestor=%s\nunmodified_product_merge=%s\nintegrated_tree=%s\nstandalone_tool_tree=%s\ndiagnostic=%s\n' \
        "$base" "$base_tree" "$head" "$ancestor" "$merged" "$integrated" "$candidate" "$GITHUB_SHA" > "$out/binding.txt"
    for dir in "$work/base" "$repo"; do
        (cd "$dir" && sha256sum --strict --check <<'SUM'
ee8320cdca18a8700a37b504b8ee2f3ff05624c8e25a6ef35fe9ea8d4bad2a51  pkg/semantic/analyzer_bench_test.go
55c3be3e942d9144e15ffa5e2861bb1f88f3d44bf581f21257c0b00a384787f6  pkg/semantic/types.go
SUM
        sh scripts/setup-modules.sh .)
    done > "$out/fixture-source.txt"
}

record_inventory() {
    local arm=$1 dir=$2 mode=$3 filter=$4 stem=$5
    "$work/benchrun" run-performance "$dir" "$work/$arm" "$package" "$mode" \
        -test.run='^$' -test.bench="$filter" -test.benchmem -test.benchtime=1x \
        -test.count=1 -test.cpu=2 -test.timeout=180s > "$stem.raw.log"
    "$work/benchplan" --normalize "$stem.raw.log" "$stem.log"
}

compile_arm() {
    local arm=$1 dir=$2 command=$3 mode filter extra stem binary symbol
    stem="$out/inventory/$arm/pkg-semantic"
    mkdir -p "$out/inventory/$arm" "$dir/.tmp"
    PATH="$work/wrapper:$PATH" LUXO_WITNESS_PROFILE_LOG="$out/inventory/$arm" \
        "$work/benchrun" "$command" "$dir" "$work/$arm" "$package"
    record_inventory "$arm" "$dir" default . "$stem"
    while IFS=$'\t' read -r mode filter extra; do
        require test -n "$mode"
        require test -n "$filter"
        require test -z "$extra"
        PATH="$work/wrapper:$PATH" LUXO_WITNESS_PROFILE_LOG="$out/inventory/$arm" \
            "$work/benchrun" "$command" "$dir" "$work/$arm" "$package" "$mode"
        record_inventory "$arm" "$dir" "$mode" "$filter" "$stem.$mode"
        "$work/benchplan" --verify-profile-inventory "$package" "$mode" "$stem.log" "$stem.$mode.log"
    done < "$out/discovery.tsv"

    "$work/benchrun" run-performance "$dir" "$work/$arm" "$package" "$profile" \
        -test.list='.*' > "$stem.$profile.roots"
    require test "$(cat "$stem.$profile.roots")" = "$benchmark"
    binary="$work/$arm/pkg-semantic-$profile.test"
    go version -m "$binary" > "$out/inventory/$arm/identity-build.txt"
    go tool nm -size "$binary" | grep -E 'BenchmarkIdentityInheritedFieldLookup|previousIdentityFieldLookup' \
        > "$out/inventory/$arm/identity-symbols.txt"
    for symbol in "$benchmark" previousIdentityFieldLookup; do
        require grep -qE "[.]$symbol( |$)" "$out/inventory/$arm/identity-symbols.txt"
    done
    objcopy --dump-section .text="$work/identity.text" --dump-section .rodata="$work/identity.rodata" \
        "$binary" "$work/objcopy-discard.elf"
    (cd "$work" && sha256sum identity.text identity.rodata) > "$out/inventory/$arm/identity-sections-sha256.txt"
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
    case "$work" in "$root"/.tmp/semantic-profile-work.*) ;; *) exit 1 ;; esac
    clean_owned_module_cache "$work" || status=1
    rm -rf -- "$work" || status=1
    rm -f -- "$repo/go.work" "$repo/go.work.sum" || status=1
    test ! -e "$work" || status=1
    printf 'exit=%s\nowned_work_removed=%s\n' "$status" "$([[ ! -e "$work" ]] && echo true || echo false)" > "$out/cleanup.txt"
    exit "$status"
}

formal_profile() {
    mkdir -p "$out"
    check_diagnostic
    work=$(mktemp -d "$root/.tmp/semantic-profile-work.XXXXXXXX")
    trap clean_profile EXIT
    mkdir "$work/base" "$work/tmp" "$work/wrapper"
    export TMPDIR="$work/tmp" GOTMPDIR="$work/tmp" GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOWORK=off
    export LUXO_WITNESS_REAL_GO="$(command -v go)"
    cp "$bundle/../qualify-pg-sql-trace/capture-go.py" "$work/wrapper/go"
    chmod +x "$work/wrapper/go"
    source_binding
    go env -json GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH GOAMD64 CGO_ENABLED > "$out/go-env.json"
    lscpu > "$out/cpu.txt"
    sha256sum "$LUXO_WITNESS_REAL_GO" > "$out/go-binary-sha256.txt"
    (cd "$repo" && go build -p=1 -o "$work/benchrun" ./scripts/benchrun &&
        go build -p=1 -o "$work/benchplan" ./scripts/benchplan)

    "$work/benchrun" performance-profile > "$out/compile-profile.txt"
    "$work/benchrun" isolation-profile "$package" > "$out/discovery.tsv"
    require grep -Fx "$profile"$'\t'"^$benchmark$" "$out/discovery.tsv"
    compile_arm base "$work/base" compile-performance-baseline
    compile_arm head "$repo" compile-performance
    printf '%s\n' "$package" > "$out/packages.txt"
    "$work/benchplan" "$out/packages.txt" "$out/inventory" "$out/plan" > "$out/plan.json"
    python3 "$bundle/verify-inventory.py" "$out" "$work/benchplan"
    check_tool_diff "$repo" "$integrated" "$merged"
    printf '%s\n' "$integrated" > "$out/passed-tree.txt"
}

case "${1:-}" in
    check-payload) check_payload ;;
    source) verify ;;
    cleanup) clean_source ;;
    profile) formal_profile ;;
    *) exit 2 ;;
esac
