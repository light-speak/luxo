#!/usr/bin/env bash
# Check the runner's event classification without compiling the example service.
set -euo pipefail

demo=$(cd "$(dirname "$0")" && pwd -P)
classifier=${1:-"$demo/receipts.jq"}
plan='{"plan":{"target":"target-revision","decisions":[
  {"id":"checks/TestGreeting","inputKey":"greeting-key"},
  {"id":"checks/TestStatus","inputKey":"status-key"}
]}}'
cached_plan=$(jq -c '.plan.decisions += [{id:"cached/TestCached",inputKey:"cached-key"}]' <<< "$plan")

classify() {
  jq -s --arg run target-run --argjson code "$1" --arg teardown_package checks \
    --slurpfile plan <(printf '%s\n' "${2:-$plan}") -f "$classifier"
}

check() {
  local mode=$1 code=$2 package_result=$3 greeting=$4 status=$5 expected_suite=$6 expected_receipts=$7
  local extra_events=${8:-'[]'}
  local inventory=${9:-$plan}
  local actual
  actual=$(
    jq -nc --arg mode "$mode" --arg package "$package_result" --arg greeting "$greeting" --arg status "$status" \
      --argjson extra "$extra_events" '
      def event($action): {Action: $action, Package: "checks"};
      def action($name; $action): event($action) + {Test: $name};
      def test($name; $result): action($name; "run"), action($name; $result);
      def teardown: event("output") + {Output: "luxo-shadow: teardown completed\n"};
      def greeting:
        if $mode == "test-end-before-start" then
          [test("TestGreeting"; $greeting)] | reverse[]
        elif $mode == "empty-checks" or $mode == "not-run" then empty
        elif $mode == "orphan-child" then test("TestGreeting/language"; "pass")
        elif $mode == "child-after-parent" then
          test("TestGreeting"; $greeting), test("TestGreeting/language"; "pass")
        elif $mode == "child-before-parent" then
          test("TestGreeting/language"; "pass"), test("TestGreeting"; $greeting)
        elif $mode == "duplicate-parent-pass" or $mode == "duplicate-parent-fail" then
          action("TestGreeting"; "run"), action("TestGreeting"; "pause"),
          action("TestGreeting"; "run"), action("TestGreeting"; "pause"),
          action("TestGreeting"; "cont"), action("TestGreeting"; $greeting),
          action("TestGreeting"; "cont"), action("TestGreeting"; "pass")
        elif $mode == "parallel-child-abort" or $mode == "parent-failure-unfinished-child" then
          action("TestGreeting"; "run"),
          test("TestGreeting/language"; "fail"),
          action("TestGreeting/region"; "run"), action("TestGreeting/region"; "pause"),
          action("TestGreeting/region"; "cont"),
          (if $mode == "parent-failure-unfinished-child" then action("TestGreeting"; "fail") else empty end)
        elif $mode == "parallel-children-pass" or $mode == "parallel-children-skip" then
          action("TestGreeting"; "run"),
          action("TestGreeting/language"; "run"), action("TestGreeting/language"; "pause"),
          action("TestGreeting/language#01"; "run"), action("TestGreeting/language#01"; "pause"),
          action("TestGreeting/language"; "cont"), action("TestGreeting/language#01"; "cont"),
          action("TestGreeting/language"; "pass"),
          action("TestGreeting/language#01"; if $mode == "parallel-children-skip" then "skip" else "pass" end),
          action("TestGreeting"; $greeting)
        elif $mode == "child-pass" or $mode == "child-fail" or $mode == "child-skip"
             or $mode == "child-mixed" or $mode == "grandchild-skip" or $mode == "slash-child" then
          action("TestGreeting"; "run"),
          (if $mode == "grandchild-skip" then
             action("TestGreeting/language"; "run"), test("TestGreeting/language/french"; "skip"),
             action("TestGreeting/language"; "pass")
           elif $mode == "slash-child" then test("TestGreeting/language/french"; "pass")
           elif $mode == "child-mixed" then
             test("TestGreeting/language"; "fail"), test("TestGreeting/region"; "skip")
           else test("TestGreeting/language"; ($mode | split("-")[1]))
           end),
          action("TestGreeting"; $greeting)
        else test("TestGreeting"; $greeting)
        end;
      $extra[],
      event("start"),
      (if $mode == "early-marker" then teardown else empty end),
      (if $mode == "signal-log" then event("output") + {Output: "signal: not a test termination\n"} else empty end),
      greeting,
      (if $mode != "empty-checks" then test("TestStatus"; $status) else empty end),
      (if $mode == "end-before-marker" then event($package) else empty end),
      (if $mode == "suite" or $mode == "fail-suite" or $mode == "missing-marker"
          or $mode == "empty-checks" or $mode == "early-marker" then empty
       else teardown
       end),
      (if $mode == "duplicate-marker" then teardown else empty end),
      (if $mode == "cached" then
        event("output") + {Output: "ok  \tchecks\t(cached)\n"}
      elif $mode == "cached-fragments" then
        event("output") + {Output: "ok  \tchec"},
        event("output") + {Output: "ks\t(cach"},
        event("output") + {Output: "ed)\tcoverage: 95.0% of statements\n"}
      elif $mode == "fresh-fragments" then
        event("output") + {Output: "ok  \tchecks\t(cached)\n"},
        event("output") + {Output: "ok  \tchec"},
        event("output") + {Output: "ks\t0.003s\n"}
      elif $mode == "terminated" then
        event("output") + {Output: "signal: killed\n"}
      elif $mode == "joined" then
        event("output") + {Output: "diagnostic still flushing...signal: killed\n"}
      elif $mode == "timeout" then
        event("output") + {Output: "*** Test killed with quit: ran too long (2s).\n"}
      elif $mode == "signal-after" then
        event("output") + {Output: "signal: cleanup observed\n"}
      elif $mode == "late" then
        event("output") + {Output: "unexpected termination\n"}
      elif $mode == "cached-coverage" then
        event("output") + {Output: "ok  \tchecks\t(cached)\tcoverage: 100.0% of statements\n"}
      elif $mode == "fresh-coverage" then
        event("output") + {Output: "ok  \tchecks\t0.001s\tcoverage: 100.0% of statements\n"}
      elif $mode == "fresh-cached-log" then
        event("output") + {Output: "ok  \tchecks\t(cached)\n"},
        event("output") + {Output: "application response\t(cached)\n"},
        event("output") + {Output: "ok  \tchecks\t0.001s\n"}
      else empty end),
      (if $mode == "fragmented-failure" then
        event("output") + {Output: "FAIL\tche"},
        event("output") + {Output: "cks\t0.008s\n"}
      elif $package == "fail" and $mode != "no-summary" then
        event("output") + {Output: "FAIL\tchecks\t0.008s\n"}
      else empty end),
      (if $mode == "duplicate-end" then event($package) else empty end),
      (if $mode != "end-before-marker" then event($package) else empty end)
    ' | classify "$code" "$inventory"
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
check cached-fragments 0 pass pass pass passed '{}'
check fresh-fragments  0 pass pass pass passed "$passed"
check terminated 1 fail fail pass incomplete "$failed"
check joined 1 fail fail pass incomplete "$failed"
check timeout 1 fail fail pass incomplete "$failed"
check no-summary 1 fail fail pass incomplete "$failed"
check late 1 fail fail pass incomplete "$failed"
check fragmented-failure 1 fail fail pass failed "$failed"
check signal-after 0 pass pass pass passed "$passed"
check signal-log 0 pass pass pass passed "$passed"
check fresh-coverage   0 pass pass pass passed "$passed"
check fresh-cached-log 0 pass pass pass passed "$passed"
only_status='{"checks/TestStatus":true}'
check child-pass 0 pass pass pass passed "$passed"
check child-fail 1 fail fail pass failed "$failed"
check child-skip 0 pass pass pass incomplete "$only_status"
check child-mixed 1 fail fail pass incomplete "$failed"
check grandchild-skip 0 pass pass pass incomplete "$only_status"
check slash-child 0 pass pass pass passed "$passed"
check parallel-children-pass 0 pass pass pass passed "$passed"
check parallel-children-skip 0 pass pass pass incomplete "$only_status"
check parallel-child-abort 1 fail pass pass incomplete "$only_status"
check parent-failure-unfinished-child 1 fail fail pass incomplete "$failed"
check orphan-child 0 pass pass pass incomplete "$only_status"
check child-after-parent 0 pass pass pass incomplete "$only_status"
check child-before-parent 0 pass pass pass incomplete "$only_status"
check duplicate-parent-pass 0 pass pass pass incomplete "$only_status"
check duplicate-parent-fail 1 fail fail pass incomplete "$failed"
check not-run 0 pass pass pass incomplete "$only_status"
removed_plan=$(jq -c '.plan.decisions[0].action = "review"' <<< "$plan")
check not-run 0 pass pass pass passed "$only_status" '[]' "$removed_plan"
cached_events='[
  {"Package":"cached","Action":"start"},
  {"Package":"cached","Action":"run","Test":"TestCached"},
  {"Package":"cached","Action":"pass","Test":"TestCached"},
  {"Package":"cached","Action":"output","Output":"ok  \tcached\t(cached)\n"},
  {"Package":"cached","Action":"pass"}
]'
check mixed-cache 1 fail fail pass failed "$failed" "$cached_events" "$cached_plan"
# A long package path pushes the summary past test2json's output buffer.
long_name=$(jq -nr '[range(8) | "a" * 126] | join("/")')
long_plan=$(jq -c --arg pkg "$long_name" '.plan.decisions += [{id: ($pkg + "/TestX"), inputKey:"long-key"}]' <<< "$plan")
long_events=$(jq -nc --arg pkg "$long_name" '
  ("ok  \t" + $pkg + "\t(cached)\n") as $line
  | [{Action:"start"}, {Action:"run", Test:"TestX"}, {Action:"pass", Test:"TestX"},
     {Action:"output", Output:$line[:1024]}, {Action:"output", Output:$line[1024:]}, {Action:"pass"}]
  | map(.Package = $pkg)')
check long-cache 0 pass pass pass passed "$passed" "$long_events" "$long_plan"


unknown_events=$(jq -c 'map(if .Test then .Test = "TestUnregistered" else . end)' <<< "$cached_events")
if rejected=$(jq -c '.[]' <<< "$unknown_events" | classify 0 "$cached_plan" 2>&1); then
  printf 'Accepted an unregistered test in replayed events: %s\n' "$rejected" >&2
  exit 1
fi
[[ "$rejected" == *"Go ran a test absent from the inventory"* ]]

child_plan=$(jq -c '.plan.decisions[0].id += "/language"' <<< "$plan")
if rejected=$(printf '%s\n' '{"Package":"checks","Action":"run","Test":"TestGreeting/language"}' |
    classify 0 "$child_plan" 2>&1); then
  printf 'Accepted a child without an inventoried top-level test: %s\n' "$rejected" >&2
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
