#!/usr/bin/env bash
# Check the runner's event classification without compiling the example service.
set -euo pipefail

demo=$(cd "$(dirname "$0")" && pwd -P)
classifier=${1:-"$demo/receipts.jq"}
plan='{"plan":{"target":"target-revision","decisions":[
  {"id":"checks/TestGreeting","inputKey":"greeting-key"},
  {"id":"checks/TestStatus","inputKey":"status-key"},
  {"id":"cached/TestCached","inputKey":"cached-key"}
]}}'

classify() {
  jq -s --arg run target-run --argjson code "$1" --arg teardown_package checks \
    --slurpfile plan <(printf '%s\n' "$plan") -f "$classifier"
}

check() {
  local mode=$1 code=$2 package_result=$3 greeting=$4 status=$5 expected_suite=$6 expected_receipts=$7
  local extra_events=${8:-'[]'}
  local actual
  actual=$(
    jq -nc --arg mode "$mode" --arg package "$package_result" --arg greeting "$greeting" --arg status "$status" \
      --argjson extra "$extra_events" '
      def event($action): {Action: $action, Package: "checks"};
      def test($name; $result): (event("run"), event($result)) + {Test: $name};
      def teardown: event("output") + {Output: "luxo-shadow: teardown completed\n"};
      $extra[],
      event("start"),
      (if $mode == "early-marker" then teardown else empty end),
      (if $mode == "test-end-before-start" then
        [test("TestGreeting"; $greeting)] | reverse[]
      elif $mode != "empty-checks" then test("TestGreeting"; $greeting) else empty end),
      (if $mode != "empty-checks" then test("TestStatus"; $status) else empty end),
      (if $mode == "end-before-marker" then event($package) else empty end),
      (if $mode == "suite" or $mode == "fail-suite" or $mode == "missing-marker"
          or $mode == "empty-checks" or $mode == "early-marker" then empty
       else teardown
       end),
      (if $mode == "duplicate-marker" then teardown else empty end),
      (if $mode == "cached" then
        event("output") + {Output: "ok  \tchecks\t(cached)\n"}
      elif $mode == "cached-coverage" then
        event("output") + {Output: "ok  \tchecks\t(cached)\tcoverage: 100.0% of statements\n"}
      elif $mode == "fresh-coverage" then
        event("output") + {Output: "ok  \tchecks\t0.001s\tcoverage: 100.0% of statements\n"}
      elif $mode == "fresh-cached-log" then
        event("output") + {Output: "ok  \tchecks\t(cached)\n"},
        event("output") + {Output: "application response\t(cached)\n"},
        event("output") + {Output: "ok  \tchecks\t0.001s\n"}
      else empty end),
      (if $mode == "duplicate-end" then event($package) else empty end),
      (if $mode != "end-before-marker" then event($package) else empty end)
    ' | classify "$code"
  )
  if ! jq -e --arg suite "$expected_suite" --argjson receipts "$expected_receipts" '
    .suite == {runId: "target-run", status: $suite} and (.results | map_values(.passed)) == $receipts
    and all(.results | to_entries[]; .key == .value.testId and .value.runId == "target-run"
            and .value.revision == "target-revision")
  ' <<< "$actual" >/dev/null; then
    printf '%s: expected suite %s and receipts %s, got %s\n' "$mode" "$expected_suite" "$expected_receipts" "$actual" >&2
    return 1
  fi
}

passed='{"checks/TestGreeting":true,"checks/TestStatus":true}'
failed='{"checks/TestGreeting":false,"checks/TestStatus":true}'
check pass       0 pass pass pass passed     "$passed"
check fail       1 fail fail pass failed     "$failed"
check fail-suite 1 fail fail pass incomplete "$failed"
check suite      1 fail pass pass incomplete "$passed"
check missing-marker 0 pass pass pass incomplete "$passed"
check skip       0 pass pass skip incomplete '{"checks/TestGreeting":true}'
check cached     0 pass pass pass passed     '{}'
check cached-coverage  0 pass pass pass passed '{}'
check fresh-coverage   0 pass pass pass passed "$passed"
check fresh-cached-log 0 pass pass pass passed "$passed"
cached_events='[
  {"Package":"cached","Action":"start"},
  {"Package":"cached","Action":"run","Test":"TestCached"},
  {"Package":"cached","Action":"pass","Test":"TestCached"},
  {"Package":"cached","Action":"output","Output":"ok  \tcached\t(cached)\n"},
  {"Package":"cached","Action":"pass"}
]'
check mixed-cache 1 fail fail pass failed "$failed" "$cached_events"

unknown_events=$(jq -c 'map(if .Test then .Test = "TestUnregistered" else . end)' <<< "$cached_events")
if rejected=$(jq -c '.[]' <<< "$unknown_events" | classify 0 2>&1); then
  printf 'Accepted an unregistered test in replayed events: %s\n' "$rejected" >&2
  exit 1
fi
[[ "$rejected" == *"Go ran a test absent from the inventory"* ]]

check build-output 0 pass pass pass passed "$passed" \
  '[{"ImportPath":"checks.test","Action":"build-output","Output":"linker warning\n"}]'
check build-fail 1 fail fail pass incomplete "$failed" \
  '[{"ImportPath":"other.test","Action":"build-fail"}]'
check unfinished 0 pass pass pass incomplete "$passed" \
  '[{"Package":"other","Action":"start"}]'
check unknown-event 0 pass pass pass incomplete "$passed" \
  '[{"ImportPath":"other.test","Action":"unknown"}]'
check no-test-package 0 pass pass pass passed "$passed" \
  '[{"Package":"other","Action":"start"},{"Package":"other","Action":"skip"}]'
check empty-checks 0 pass pass pass incomplete '{}'
check empty-checks 0 skip pass pass incomplete '{}'
check protocol-package-skip 0 skip pass pass incomplete "$passed"
check early-marker 0 pass pass pass incomplete "$passed"
check duplicate-marker 0 pass pass pass incomplete "$passed"
check end-before-marker 0 pass pass pass incomplete "$passed"
check duplicate-end 0 pass pass pass incomplete "$passed"
check test-end-before-start 0 pass pass pass incomplete '{"checks/TestStatus":true}'

without_checks=$(printf '%s\n' '{"Package":"other","Action":"start"}' '{"Package":"other","Action":"skip"}' | classify 0)
jq -e '.suite.status == "incomplete" and .results == {}' <<< "$without_checks" >/dev/null
printf 'Receipt checks passed\n'
