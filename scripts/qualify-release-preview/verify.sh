#!/usr/bin/env bash
set -euo pipefail
base=92d5aa60af9924978a7a917dc8be02c5b7df8679
candidate=1bfa10e800e45726a5ca526a2a7fb2b87ab3ee45
patch_sha=444f272d9f729d92010469fcd93327abc445fc4001743ebb707b2376d07f7f35
root=$(pwd -P)
source="$root/.tmp/release-preview-source"
out="$root/.tmp/release-preview-evidence"
mkdir -p "$out"
test "$(git rev-list --parents -n1 HEAD)" = "$GITHUB_SHA $base"
test "$(git -C "$source" rev-parse HEAD)" = "$base"
test -z "$(git -C "$source" status --porcelain)"
patch="$root/scripts/qualify-release-preview/preview.patch.gz"
test "$(gzip -dc "$patch" | sha256sum | cut -d ' ' -f1)" = "$patch_sha"
gzip -dc "$patch" | git -C "$source" apply --index -
test "$(git -C "$source" write-tree)" = "$candidate"
test "$(git -C "$source" diff --cached --name-only | wc -l)" -eq 107
git -C "$source" diff --cached --check
printf 'base=%s\ntree=%s\npatch_sha256=%s\n' "$base" "$candidate" "$patch_sha" > "$out/binding.txt"
cd "$source"
trap 'rm -f -- "$source/go.work" "$source/go.work.sum"' EXIT
sh scripts/setup-modules.sh .
go env -json GOVERSION GOOS GOARCH GOWORK > "$out/go.json"
modules=(./pkg/... ./cmd/... ./cmd/luxo/... ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/...)
go list "${modules[@]}" | tee "$out/packages.txt"
go build "${modules[@]}" 2>&1 | tee "$out/build.log"
go test -count=1 -json ./scripts -run '^Test(SDKCandidateVersions|GoAdapterCandidateBindings|GoModuleReleaseTagsDocumented|KotlinCandidateVersionBindings|CoreAndSwiftCandidateBindings)$' | tee "$out/versions.jsonl"
for name in SDKCandidateVersions GoAdapterCandidateBindings GoModuleReleaseTagsDocumented KotlinCandidateVersionBindings CoreAndSwiftCandidateBindings; do
    jq -es --arg test "Test$name" 'any(.[]; .Action == "pass" and .Test == $test)' "$out/versions.jsonl" > /dev/null
done
gofmt -s -l cmd/ pkg/ internal/ scripts/ > "$out/format.txt"
test ! -s "$out/format.txt"
git diff --quiet
test "$(git write-tree)" = "$candidate"
