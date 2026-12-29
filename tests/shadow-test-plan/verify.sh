#!/usr/bin/env bash
set -euo pipefail

demo=$(cd "$(dirname "$0")" && pwd -P)
root=$(cd "$demo/../.." && pwd -P)
cli=$(command -v "${1:?usage: verify.sh path/to/luxo [pass|test-change|helper-change|fail|skip|suite|fail-suite|suite-early-exit|peer-only|peer-and-main]}")
cli=$(cd "$(dirname "$cli")" && printf '%s/%s\n' "$PWD" "$(basename "$cli")")
mode=${2:-pass}
case "$mode" in pass|test-change|helper-change|fail|skip|suite|fail-suite|suite-early-exit|peer-only|peer-and-main) ;; *) exit 2 ;; esac

work_root="$root/.tmp"
mkdir -p "$work_root"
[[ ! -L "$work_root" ]]
work=$(mktemp -d "$work_root/shadow-test-plan.XXXXXXXX")
work=$(cd "$work" && pwd -P)
[[ "$work" == "$work_root"/shadow-test-plan.* ]]
trap 'rm -rf -- "$work"' EXIT

# The reference run must exercise the whole fixture. A caller's -skip,
# -run or -failfast can silently suppress a subtest before it emits any event.
export GOWORK=off GOFLAGS=-mod=readonly LC_ALL=C TZ=UTC APP_ENV=development
unset DATABASE_DRIVER LUXO_EVENT_BACKEND LUXO_QUEUE_BACKEND LUXO_CACHE_BACKEND LUXO_RATE_LIMIT_BACKEND

hash_files=(sha256sum)
if ! command -v sha256sum >/dev/null; then hash_files=(shasum -a 256); fi

digest() {
  local result
  result=$("${hash_files[@]}") || return
  printf 'sha256:%s\n' "${result%% *}"
}

test_digest() {
  # Both cases use the same package and helpers. Hash the whole test tree
  # in relative path order so copies of an unchanged suite compare equal.
  find checks \( -type f -o -type l \) -print0 |
    jq -Rsj 'split("\u0000") | sort[] | select(length > 0) | ., "\u0000"' |
    xargs -0 "${hash_files[@]}" | digest
}

dependency_digest() {
  {
    digest < go.mod || return
    digest < go.sum || return
    # Match the compiled and embedded inputs of the full Go test run.
    go list -deps -test \
      -json=Dir,ImportPath,Name,Module,GoFiles,CgoFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SFiles,SysoFiles,SwigFiles,SwigCXXFiles,EmbedFiles ./... |
      jq -sj --arg root "$PWD" -f "$demo/dependency_files.jq" |
      xargs -0 "${hash_files[@]}"
  } | digest
}

inventory() (
  cd "$1"
  "$cli" gen --check >&2
  revision=$("$cli" changes --base-dir . | jq -er '.sources.application.baseline.digest')
  test_source=$(test_digest)
  dependencies=$(dependency_digest)
  generator=$(digest < "$cli")
  configuration=$(cat "$demo/verify.sh" "$demo/receipts.jq" "$demo/dependency_files.jq" | digest)
  toolchain=$(go env -json GOVERSION GOOS GOARCH CGO_ENABLED GOEXPERIMENT GOFLAGS | digest)
  system=$(uname -srm)
  environment=$(printf '%s\n' "$system" "$LC_ALL" "$TZ" "$APP_ENV" "$LUXO_SHADOW_SKIP" "$LUXO_SHADOW_SUITE_FAILURE" "$LUXO_SHADOW_PEER" | digest)
  jq -n --arg revision "$revision" \
    --arg test "$test_source" \
    --arg empty "$(digest < /dev/null)" \
    --arg dependencies "$dependencies" \
    --arg generator "$generator" \
    --arg configuration "$configuration" \
    --arg toolchain "$toolchain" \
    --arg environment "$environment" \
    '{revision: $revision, cases: {
        "example.com/luxo-shadow/checks/TestGreeting": {entries: ["api:messages/greeting"]},
        "example.com/luxo-shadow/checks/TestStatus": {entries: ["api:messages/status"]}
      }} | .cases[].inputs = {
        test: $test, fixtures: $empty, dependencies: $dependencies, generator: $generator,
        migrations: $empty, configuration: $configuration, toolchain: $toolchain, environment: $environment
      }'
)

plan() {
  local target_inventory=$1
  local target_directory=$2
  shift 2
  jq -n --slurpfile baseline "$work/baseline.json" --slurpfile target "$target_inventory" "$@" \
    '{format: 1, baseline: $baseline[0], target: $target[0]}
     | if $ARGS.named.prior then .baseline += $ARGS.named.prior[0] else . end
     | if $ARGS.named.actual then .target += $ARGS.named.actual[0] else . end' |
    "$cli" changes tests --base-dir "$work/baseline" --target-dir "$target_directory"
}

run_suite() {
  local snapshot=$1
  local frozen_plan=$2
  local run=$3
  # Enable Go's test2json framing before the package can print any output.
  # The empty NAME emits no test event. The shell forwards the original arguments.
  local framed_exec="bash -c 'printf \"\\026=== NAME  \\n\" && exec \"\$@\"' luxo-shadow-test"
  suite_status=0
  (cd "$snapshot" && go test -json -count=1 -exec="$framed_exec" ./...) > "$work/events.jsonl" || suite_status=$?
  if [[ "$LUXO_SHADOW_PEER" != 0 ]]; then
    jq -se 'any(.[]; .Action == "output" and ((.Output // "") | contains("shadow peer ran")))' \
      "$work/events.jsonl" >/dev/null
  fi
  jq -s --arg run "${work##*/}-$run" --argjson code "$suite_status" \
    --arg teardown_package example.com/luxo-shadow/checks \
    --slurpfile plan "$frozen_plan" -f "$demo/receipts.jq" \
    "$work/events.jsonl" > "$work/$run.results.json"
  inventory "$snapshot" > "$work/$run.after.json"
  cmp "$work/$run.json" "$work/$run.after.json"
}

cp -R "$demo/testdata" "$work/baseline"
(
  cd "$work/baseline"
  go mod init example.com/luxo-shadow
  go mod edit -require=github.com/light-speak/luxo@v0.0.0 \
    "-replace=github.com/light-speak/luxo=$root" \
    "-replace=github.com/light-speak/luxo/pkg/lux/pg=$root/pkg/lux/pg"
  "$cli" gen >&2
  go mod tidy
)
cp -R "$work/baseline" "$work/target"
if [[ "$mode" == test-change ]]; then
  sed 's/Ada/Grace/g' "$work/baseline/checks/greeting_test.go" > "$work/target/checks/greeting_test.go"
fi
if [[ "$mode" == helper-change ]]; then
  sed 's/Hello, /Welcome, /' "$work/baseline/internal/expectations/greeting.go" > "$work/target/internal/expectations/greeting.go"
fi
if [[ "$mode" == fail || "$mode" == fail-suite ]]; then
  sed 's/Hello, /Hi, /' "$work/baseline/origin/messages.luxo" > "$work/target/origin/messages.luxo"
  (cd "$work/target" && "$cli" gen >&2)
fi

export LUXO_SHADOW_SKIP=0
export LUXO_SHADOW_SUITE_FAILURE=0
export LUXO_SHADOW_PEER=0
inventory "$work/baseline" > "$work/baseline.json"
plan "$work/baseline.json" "$work/baseline" > "$work/baseline.plan.json"
run_suite "$work/baseline" "$work/baseline.plan.json" baseline
[[ "$suite_status" == 0 ]]
jq -e '.suite.status == "passed" and (.results | length == 2 and all(.[]; .passed == true))' \
  "$work/baseline.results.json" >/dev/null

if [[ "$mode" == skip ]]; then export LUXO_SHADOW_SKIP=1; fi
if [[ "$mode" == suite || "$mode" == fail-suite ]]; then export LUXO_SHADOW_SUITE_FAILURE=1; fi
if [[ "$mode" == suite-early-exit ]]; then export LUXO_SHADOW_SUITE_FAILURE=early-exit; fi
if [[ "$mode" == peer-only || "$mode" == peer-and-main ]]; then export LUXO_SHADOW_PEER=$mode; fi
inventory "$work/target" > "$work/target.json"
plan "$work/target.json" "$work/target" --slurpfile prior "$work/baseline.results.json" > "$work/target.plan.json"
run_suite "$work/target" "$work/target.plan.json" target
plan "$work/target.json" "$work/target" --slurpfile prior "$work/baseline.results.json" \
  --slurpfile actual "$work/target.results.json" > "$work/comparison.json"
cat "$work/comparison.json"
if [[ "$mode" == pass ]]; then
  jq -e '.comparison.wouldReuse == 2' "$work/comparison.json" >/dev/null
fi
if [[ "$mode" == test-change ]]; then
  jq -e '.plan.decisions | length == 2 and all(.[];
    .action == "run" and any(.reasons[]; .code == "test-changed"))' "$work/comparison.json" >/dev/null
fi
if [[ "$mode" == helper-change ]]; then
  jq -e '(.plan.decisions | length == 2 and all(.[];
    .action == "run" and any(.reasons[]; .code == "dependencies-changed")))
    and (.comparison | .complete and (.passed | not) and (.missed | length == 0))' "$work/comparison.json" >/dev/null || exit 2
fi
if [[ "$mode" == peer-only ]]; then
  [[ "$suite_status" == 0 ]] &&
    jq -e '(.results | length == 0) and .suite.status == "incomplete"' "$work/target.results.json" >/dev/null &&
    jq -e '.comparison | (.complete | not) and (.passed | not) and .blockReuse and (.invalid | length == 2)' \
      "$work/comparison.json" >/dev/null || exit 2
fi
jq -e '.plan.shadow and .comparison.complete and .comparison.passed and (.comparison.blockReuse | not)' \
  "$work/comparison.json" >/dev/null
[[ "$suite_status" == 0 ]]
