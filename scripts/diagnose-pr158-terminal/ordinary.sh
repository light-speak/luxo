#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
out="$root/.tmp/pr158-ordinary-evidence"
mkdir -p "$out"
test "$(git rev-list --parents -n1 HEAD)" = "$GITHUB_SHA 2378686f6dffdf14949d9c8c8744b5c2dfc0eec4"
test "$(git -C .tmp/pr158-ordinary-base rev-parse HEAD)" = 92d5aa60af9924978a7a917dc8be02c5b7df8679
test "$(git -C .tmp/pr158-ordinary-head rev-parse HEAD)" = db23dac4014af0675c19aa4a5e90e273e020161b
test "$(go env GOVERSION GOOS GOARCH CGO_ENABLED GOAMD64 | paste -sd ' ')" = 'go1.27.4 linux amd64 1 v1'
work=$(mktemp -d "$root/.tmp/pr158-ordinary.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
input=scripts/diagnose-pr158-terminal/production.go.txt
cp "$input" "$work/main.go"
sha256sum "$input" > "$out/fixture.sha256"
command -v objcopy
status=0
for arm in base head; do
  src="$root/.tmp/pr158-ordinary-$arm"
  (cd "$src" && sh scripts/setup-modules.sh .)
  (
    cd "$src" || exit 1
    go list -deps -f '{{.ImportPath}} {{join .GoFiles ","}}' "$work/main.go" > "$out/$arm.dependencies" || exit 1
    grep -Eq '^github.com/light-speak/luxo/pkg/lux/api ' "$out/$arm.dependencies" || exit 1
    if grep -Eq '(^testing |[^ /]*_test\.go)' "$out/$arm.dependencies"; then exit 1; fi
    go build -trimpath -buildvcs=false -o "$work/$arm" "$work/main.go" > "$out/$arm.build.log" 2>&1 || exit 1
    go version -m "$work/$arm" > "$out/$arm.version" || exit 1
    if ! timeout 30s "$work/$arm" > "$out/$arm.json" 2> "$out/$arm.stderr"; then
      cat "$out/$arm.stderr" >&2
      exit 1
    fi
    objcopy --dump-section .text="$work/$arm.text" --dump-section .rodata="$work/$arm.rodata" "$work/$arm" || exit 1
    (cd "$work" && sha256sum "$arm.text" "$arm.rodata") > "$out/$arm.elf-sha256"
  ) || status=1
done
test "$status" -eq 0
cmp "$out/base.json" "$out/head.json"
