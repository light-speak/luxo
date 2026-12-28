#!/usr/bin/env bash
set -euo pipefail

readonly swift_revision=e0b82f7027df16ff7820bc48ba645ae7125476ee

die() {
    printf '%s\n' "$*" >&2
    exit 1
}

run_interop() {
    local description=$1
    shift
    printf '\n%s\n' "$description"
    go run ./tests/sdk-interop -run "$@" -- bash tests/sdk-interop/swift/run.sh
}

verify_interop() {
    local result=0
    run_interop 'Generated Swift client against Go' || result=$?
    run_interop 'Swift gateway responses, error data and stream terminals' -gateway || result=$?
    run_interop 'Old Swift SDK against new enum services directly' -enum-upgrade || result=$?
    run_interop 'Old Swift SDK against new enum services through the gateway' -enum-upgrade -gateway || result=$?
    return "$result"
}

archive_commit() {
    local repository=$1 revision=$2 destination=$3
    [[ $revision =~ ^[0-9a-f]{40}$ ]] || die "Expected a full commit SHA, got: $revision"
    git --no-replace-objects -C "$repository" archive --format=tar "$revision^{commit}" | tar -xf - -C "$destination"
}

verify_local_toolchain() {
    local output swift_path
    DEVELOPER_DIR="${DEVELOPER_DIR:-$(xcode-select -p)}"
    export DEVELOPER_DIR
    output=$(xcodebuild -version)
    case "${output%%$'\n'*}" in
        "Xcode 26.6"|"Xcode 27.3") ;;
        *) die "Expected Xcode 26.6 or 27.3, got: $output" ;;
    esac
    printf '%s\n' "$output"

    swift_path=$(xcrun --find swift)
    [[ $swift_path == /* && -x $swift_path ]] || die "Swift executable not found: $swift_path"
    export PATH="${swift_path%/*}:$PATH"
    printf 'Swift executable: %s\n' "$swift_path"
    swift --version
}

verify_local_go() {
    local actual expected
    export GOWORK=off GOTOOLCHAIN=local
    expected=$(awk '$1 == "go" { print "go" $2 }' go.mod)
    actual=$(go env GOVERSION)
    [[ -n $expected && $actual == "$expected" ]] || die "Expected $expected on PATH, got: $actual"
    printf '%s\n' "$actual"
    sh scripts/setup-modules.sh .
    export GOWORK="$PWD/go.work"
}

verify_local() (
    [[ $# == 2 ]] || die 'Usage: bash scripts/verify-swift-native.sh local <core-sha> <swift-checkout>'
    core_revision=$1
    core_repo=$(cd "$(dirname "$0")/.." && pwd -P)
    swift_repo=$(cd "$2" && pwd -P)
    [[ ! -L "$core_repo/.tmp" ]] || die "Refusing a symlinked .tmp directory"
    mkdir -p "$core_repo/.tmp"
    scratch=$(mktemp -d "$core_repo/.tmp/swift-native.XXXXXX")
    trap 'rm -rf -- "$scratch"' EXIT
    # SwiftPM identifies the interop consumer as "swift" from its directory.
    # Keep the SDK's package identity distinct, as in the remote checkout.
    export LUXO_SWIFT_PATH="$scratch/luxo-swift"
    mkdir "$scratch/core" "$LUXO_SWIFT_PATH"

    archive_commit "$core_repo" "$core_revision" "$scratch/core"
    cd "$scratch/core"
    sdk_revision=$(bash scripts/verify-swift-native.sh swift-revision)
    archive_commit "$swift_repo" "$sdk_revision" "$LUXO_SWIFT_PATH"
    printf 'Luxo core %s\nSwift SDK %s\n' "$core_revision" "$sdk_revision"

    bash scripts/verify-swift-native.sh version
    verify_local_toolchain
    wire_status=0
    bash scripts/verify-swift-native.sh wire || wire_status=$?
    verify_local_go
    bash scripts/verify-swift-native.sh interop
    return "$wire_status"
)

case "${1:-}" in
    swift-revision) printf '%s\n' "$swift_revision" ;;
    version) cmp VERSION "${LUXO_SWIFT_PATH:?Set LUXO_SWIFT_PATH}/VERSION" ;;
    wire) LUXO_PROTOCOL_FIXTURE="$PWD/pkg/lux/codec/testdata/protocol-v1.json" \
        swift test --package-path "${LUXO_SWIFT_PATH:?Set LUXO_SWIFT_PATH}" --filter ProtocolConformanceTests ;;
    interop) verify_interop ;;
    local) shift; verify_local "$@" ;;
    *) die 'Usage: bash scripts/verify-swift-native.sh {local|swift-revision|version|wire|interop}' ;;
esac
