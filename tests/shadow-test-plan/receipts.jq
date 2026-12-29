def root_name: .Test | split("/")[0];

def case_id: .Package + "/" + root_name;

def finished: .Action == "pass" or .Action == "fail" or .Action == "skip";

def test_span:
  map(select(.value | .Action == "run" or finished)) as $bounds
  | if ($bounds | length) == 2 and $bounds[0].value.Action == "run" and ($bounds[1].value | finished)
       and all(.[] | select(.value.Action == "pause" or .value.Action == "cont");
               .key > $bounds[0].key and .key < $bounds[1].key)
    then {start: $bounds[0].key, end: $bounds[1].key, status: $bounds[1].value.Action}
    else null
    end;

def confirmed_failure:
  reduce .[] as $event ({active: 0, failed: false};
    if $event.value.Action == "run" then .active += 1
    elif .active > 0 and ($event.value | finished) then
      .active -= 1 | .failed = (.failed or $event.value.Action == "fail")
    else . end)
  | .failed;

def top_level_result:
  (.[0] | root_name) as $name
  | (.[0] | case_id) as $id
  | to_entries as $events
  | ($events | map(select(.value.Test == $name))) as $root
  | ($root | test_span) as $span
  # A subtest name can contain "/" without an intermediate t.Run.
  | [$events | map(select(.value.Test != $name)) | group_by(.value.Test)[]
     | test_span
     | if . == null or $span == null or .start <= $span.start or .end >= $span.end
       then "incomplete" else .status end] as $children
  | (if $span == null or any($children[]; . == "skip" or . == "incomplete")
        or ($span.status == "pass" and any($children[]; . != "pass"))
     then "incomplete" else $span.status end) as $status
  | {id: $id, status: $status,
     receipt: (if $status == "pass" then true
               elif ($root | confirmed_failure) then false else null end)};

# This TestMain exits immediately after its marker. In the failure path
# only Go's final package summary may follow, even if test2json split it.
def ordinary_failure($marker):
  ("FAIL\t" + .[0].Package + "\t") as $prefix
  | [.[$marker+1:][] | select(.Action == "output") | .Output // ""] | join("")
  | startswith($prefix) and (ltrimstr($prefix) | test("^[0-9]+[.][0-9]+s\n\\z"));

def teardown_completed:
  [to_entries[] | select(.value |
    .Action == "output" and .Test == null and .Output == "luxo-shadow: teardown completed\n")
    | .key] as $markers
  | ($markers | length) == 1
    and all(to_entries[] | select(.value.Test != null); .key < $markers[0])
    and (.[-1].Action != "fail" or ordinary_failure($markers[0]));

# Process and package failures can occur outside any named test.
def package_status($tests):
  (.[0].Package == $teardown_package) as $requires_teardown
  | if .[0].Package == null or (.[0] | .Action != "start" or .Test != null)
      or (.[-1] | .Test != null or (finished | not))
      or any(.[1:-1][]; .Test == null and (.Action == "start" or finished))
      or ($requires_teardown and (teardown_completed | not)) then
      "incomplete"
    else
      .[-1].Action as $end
      | if any($tests[]; .status == "skip" or .status == "incomplete") then "incomplete"
        elif $end == "pass" and all($tests[]; .status == "pass")
            and (($requires_teardown | not) or ($tests | length) != 0) then "passed"
        elif $end == "skip" and ($requires_teardown | not) and ($tests | length) == 0 then "passed"
        elif $end == "fail" and $requires_teardown and any($tests[]; .status == "fail") then "failed"
        else "incomplete"
        end
    end;

def suite_status($packages; $tests; $decisions):
  if all($packages[]; .name != $teardown_package) or any($packages[]; .status == "incomplete")
     or any($decisions[]; $tests[.id] == null) or any(.[]; .Action == "build-fail") then "incomplete"
    elif $code == 0 and all($packages[]; .status == "passed") then "passed"
    elif $code == 1 and any($packages[]; .status == "failed") then "failed"
    else "incomplete"
    end;

# A long test2json output line can span multiple events. Match only the
# final logical line, even when an application printed a cache-like message.
def cached_summary:
  ("ok  \t" + .[0].Package + "\t(cached)") as $prefix
  | [.[] | select(.Action == "output" and .Test == null) | .Output // ""] as $parts
  | (first(range(($parts | length) - 2; -1; -1)
           | select($parts[.] | endswith("\n"))) // -1) as $previous
  | ($parts[$previous + 1:] | join("")) as $output
  | $output == ($prefix + "\n")
    or ($output | startswith($prefix + "\tcoverage: "))
    or ($output | startswith($prefix + " ["));

def package_run:
  # Go replays each package's events and marks its final output line.
  cached_summary as $cached
  | [map(select(.Test != null)) | group_by(root_name)[] | top_level_result] as $tests
  | {name: .[0].Package, status: package_status($tests), cached: $cached, tests: $tests};

def receipts($tests; $decisions):
  reduce $decisions[] as $decision ({};
    $tests[$decision.id].receipt as $passed
    | if $passed == null then .
      else .[$decision.id] = {revision: $plan[0].plan.target, testId: $decision.id,
                             runId: $run, key: $decision.inputKey, passed: $passed}
      end);

[$plan[0].plan.decisions[] | select(.action != "review")] as $decisions
| (INDEX($decisions[]; .id)) as $inventory
| if any(.[]; .Action == "run" and .Test != null and $inventory[case_id] == null) then
    error("Go ran a test absent from the inventory")
  else
    # Build output uses ImportPath and does not describe a test package run.
    [map(select(.Action != "build-output")) | group_by(.Package)[] | package_run] as $packages
    | INDEX($packages[].tests[]; .id) as $tests
    | INDEX($packages[] | select(.cached | not) | .tests[]; .id) as $fresh
    | {suite: {runId: $run, status: suite_status($packages; $tests; $decisions)},
       results: receipts($fresh; $decisions)}
  end
