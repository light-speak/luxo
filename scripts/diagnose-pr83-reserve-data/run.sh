#!/usr/bin/env bash
set -euo pipefail

base=645a7e50ba3f7333352d56925ab44aa6e78d349e
head=d6f320f923c546f8083e7db94b01a80c01cee512
cpu='AMD EPYC 9V74 80-Core Processor'
pkg=pkg/lux/h2transport
benchmark=BenchmarkReserveData
filter="^$benchmark$"
out="$PWD/.tmp/pr83-reserve-data"
export GOTOOLCHAIN=local GOWORK=off GOFLAGS='' LC_ALL=C

environment() {
  test "$GITHUB_REPOSITORY" = light-speak/luxo
  test "$GITHUB_REF" = refs/heads/diagnostics/pr83-h2-reserve-data
  test "$GITHUB_EVENT_NAME" = push
  test "$RUNNER_ENVIRONMENT" = github-hosted
  test "$GITHUB_SHA" = "$(git rev-parse HEAD)"
  test "$head" = "$(git rev-parse HEAD^)"
  test "$base" = "$(git rev-parse "$head^2")"
  test "$(uname -sm)" = "Linux x86_64"
  grep -qx 'VERSION_ID="24.04"' /etc/os-release
  test "$(getconf _NPROCESSORS_ONLN)" = 4
}

route() {
  environment
  mkdir -p "$out"
  local model matched boot
  model="$(awk -F ': *' '/^model name/{sub(/[[:space:]]+$/, "", $2); print $2}' /proc/cpuinfo | sort -u)"
  test -n "$model"
  matched=false
  if test "$model" = "$cpu"; then matched=true; fi
  boot="$(cat /proc/sys/kernel/random/boot_id)"
  jq -n --arg model "$model" --arg boot "$boot" --arg sha "$GITHUB_SHA" \
    --arg slot "$SLOT" --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" \
    --argjson matched "$matched" \
    '{model:$model,boot:$boot,head:$sha,slot:$slot,run:$run,attempt:$attempt,matched:$matched}' > "$out/route.json"
  printf 'matched=%s\n' "$matched" >> "$GITHUB_OUTPUT"
}

extract() {
  mkdir -p "$2/.tmp"
  git archive "$1" | tar -x -C "$2"
  sh "$2/scripts/setup-modules.sh" "$2"
}

build() {
  local source="$1" name
  for name in benchrun benchplan benchgate; do
    (cd "$source" && go build -p 2 -o "$2/$name" "./scripts/$name")
  done
}

prepare() {
  extract "$base" "$work/A"
  extract "$head" "$work/H"
  mkdir "$work/stock" "$work/isolated"
  build "$work/H" "$work/stock"
  build "$PWD" "$work/isolated"
  local relative
  for relative in window.go window_test.go; do
    cmp "$work/A/$pkg/$relative" "$work/H/$pkg/$relative"
    cmp "$work/H/$pkg/$relative" "$pkg/$relative"
  done
  jq -n --arg p "$pkg" --arg n "$benchmark-2" \
    '{Base:[{Package:$p,Name:$n}],Head:[{Package:$p,Name:$n}]}' > "$out/expected.json"
  printf '%s\t%s-2\n' "$pkg" "$benchmark" > "$out/target.tsv"
}

prepare_pair() {
  local profile="$1" bin="$work/$2" dir="$out/$2" role suffix
  mkdir "$dir"
  "$bin/benchrun" performance-profile > "$dir/compile-profile.txt"
  "$bin/benchplan" --confirmation-plan "$out/expected.json" "$out/target.tsv" "$dir/batch.tsv" "$dir/confirmation.json"
  "$bin/benchplan" --verify-profile-batch confirmation "$dir/confirmation.json" "$dir/batch.tsv"
  printf '%s\t%s\t%s\n' "$pkg" "$profile" "$filter" | cmp "$dir/batch.tsv" -
  "$bin/benchrun" compile-performance-baseline "$work/A" "$bin/A" "$pkg" "$profile"
  "$bin/benchrun" compile-performance "$work/H" "$bin/H" "$pkg" "$profile"
  suffix=""
  if test "$profile" != default; then suffix="-$profile"; fi
  for role in A H; do
    bench "$bin" "$profile" "$role" 1x > "$dir/$role.inventory.txt"
    go tool objdump -s "BenchmarkReserveData$" "$bin/$role/pkg-lux-h2transport$suffix.test" |
      sed -E 's|(/[^[:space:]]+/)?window_test[.]go:|window_test.go:|g' > "$dir/$role.objdump.txt"
    test -s "$dir/$role.objdump.txt"
    awk -v target="$benchmark-2" \
      '/^Benchmark/ { if ($1 != target || $2 != 1) exit 1; count++ } END { if (count != 1) exit 1 }' \
      "$dir/$role.inventory.txt"
  done
}

bench() {
  local bin="$1" profile="$2" role="$3" duration="$4"
  "$bin/benchrun" run-performance "$work/$role" "$bin/$role" "$pkg" "$profile" \
    -test.run='^$' -test.bench="$filter" -test.benchmem -test.benchtime="$duration" -test.count=1 -test.cpu=2
}

measure() {
  local arm="$1" profile="$2" group="$3" right="$4" start="$5"
  local bin="$work/$1" dir="$out/$1" sample raw
  local a="$dir/$group-base" h="$dir/$group-head"
  : > "$a.raw"
  : > "$h.raw"
  for sample in {1..10}; do
    if (( (sample + start) % 2 )); then
      bench "$bin" "$profile" A 200ms >> "$a.raw"
      bench "$bin" "$profile" "$right" 200ms >> "$h.raw"
    else
      bench "$bin" "$profile" "$right" 200ms >> "$h.raw"
      bench "$bin" "$profile" A 200ms >> "$a.raw"
    fi
  done
  for raw in "$a.raw" "$h.raw"; do
    awk -v target="$benchmark-2" -v cpu="$cpu" \
      '/^cpu: / {model=substr($0,6); sub(/[[:space:]]+$/, "", model); if (model != cpu) exit 1; hosts++} /^Benchmark/ {if ($1 != target) exit 1; rows++}
       END {if (hosts != 10 || rows != 10) exit 1}' "$raw"
  done
  "$bin/benchplan" --normalize "$a.raw" "$a.txt"
  "$bin/benchplan" --normalize "$h.raw" "$h.txt"
  "$bin/benchplan" --verify "$out/expected.json" "$a.txt" "$h.txt"
  stats "$dir/$group" "$a.txt" "$h.txt"
}

stats() {
  "$work/benchstat" -alpha 0.01 -filter '.unit:(sec/op OR B/op OR allocs/op)' -format csv \
    "base=$2" "head=$3" > "$1.csv" 2> "$1.warnings"
}

gate() {
  local arm="$1" profile="$2" bin="$work/$1" dir="$out/$1" status=0
  measure "$arm" "$profile" primary H 0
  measure "$arm" "$profile" confirmation H 1
  measure "$arm" "$profile" control A 0
  stats "$dir/control-reversed" "$dir/control-head.txt" "$dir/control-base.txt"
  "$bin/benchgate" "$dir/control.csv" > "$dir/control.gate.txt"
  "$bin/benchgate" "$dir/control-reversed.csv" > "$dir/control-reversed.gate.txt"
  "$bin/benchgate" --confirmation-targets "$dir/primary.csv" > "$dir/targets.tsv"
  local gate_options=(--approved-costs "$work/H/scripts/benchgate/approved-costs.json" --base-sha "$base")
  if test -s "$dir/targets.tsv"; then
    cmp "$out/target.tsv" "$dir/targets.tsv"
    gate_options+=(--targeted-confirmation "$dir/primary.csv" "$dir/confirmation.csv")
  else
    gate_options+=("$dir/primary.csv")
  fi
  "$bin/benchgate" "${gate_options[@]}" > "$dir/gate.txt" 2> "$dir/gate.err" || status=$?
  if test "$status" -ne 0; then
    test "$status" -eq 1
    grep -q '^confirmed performance regression: .*ReserveData-2 ' "$dir/gate.txt"
  fi
  printf '%s\n' "$status" > "$dir/status.txt"
}

main() {
  if test "$#" -eq 1 && test "$1" = --probe; then
    route
    return
  fi
  if test "$#" -eq 0; then
    environment
    export CGO_ENABLED=1 GOAMD64=v1 GOMAXPROCS=2
    test "$(go env GOVERSION GOOS GOARCH CGO_ENABLED GOAMD64)" = $'go1.27.1\nlinux\namd64\n1\nv1'
    jq -e --arg sha "$GITHUB_SHA" --arg cpu "$cpu" --arg slot "$SLOT" --arg boot "$(cat /proc/sys/kernel/random/boot_id)" \
      '.matched and .head==$sha and .model==$cpu and .slot==$slot and .boot==$boot' "$out/route.json" > /dev/null
  else
    test "$#" -eq 1 && test "$1" = --prepare-only
  fi
  mkdir -p "$out"
  work="$(mktemp -d "$PWD/.tmp/pr83-h2-compile.XXXXXXXX")"
  trap 'rm -rf -- "$work"' EXIT
  export TMPDIR="$work" GOTMPDIR="$work"
  prepare
  prepare_pair default stock
  prepare_pair h2-reserve-data isolated
  if test "$#" -eq 1; then return; fi
  GOBIN="$work" go install golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70
  gate stock default
  gate isolated h2-reserve-data
  test "$(cat /proc/sys/kernel/random/boot_id)" = "$(jq -r .boot "$out/route.json")"
  jq -n --arg base "$base" --arg head "$head" --arg tested "$(git rev-parse HEAD)" \
     --argjson stock "$(cat "$out/stock/status.txt")" --argjson isolated "$(cat "$out/isolated/status.txt")" \
    '{base:$base,head:$head,diagnostic:$tested,stockExit:$stock,isolatedExit:$isolated,sameBinaryBothDirections:"pass"}' > "$out/verdict.json"
}

main "$@"
