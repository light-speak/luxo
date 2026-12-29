def case_id: .Package + "/" + .Test;

def finished: .Action == "pass" or .Action == "fail" or .Action == "skip";

def test_status:
  map(select(.Action == "run" or finished))
  | if length == 2 and .[0].Action == "run" and (.[1] | finished)
    then .[1].Action
    else "incomplete"
    end;

def teardown_completed:
  [to_entries[] | select(.value |
    .Action == "output" and .Test == null and .Output == "luxo-shadow: teardown completed\n")
    | .key] as $markers
  | ($markers | length) == 1
    and all(to_entries[] | select(.value.Test != null); .key < $markers[0]);

# Process and package failures can occur outside any named test.
def package_status:
  (.[0].Package == $teardown_package) as $requires_teardown
  | if .[0].Package == null or (.[0] | .Action != "start" or .Test != null)
      or (.[-1] | .Test != null or (finished | not))
      or any(.[1:-1][]; .Test == null and (.Action == "start" or finished))
      or ($requires_teardown and (teardown_completed | not)) then
      "incomplete"
    else
      [map(select(.Test != null)) | group_by(.Test)[] | test_status] as $tests
      | .[-1].Action as $end
      | if any($tests[]; . == "skip" or . == "incomplete") then "incomplete"
        elif $end == "pass" and all($tests[]; . == "pass")
            and (($requires_teardown | not) or ($tests | length) != 0) then "passed"
        elif $end == "skip" and ($requires_teardown | not) and ($tests | length) == 0 then "passed"
        elif $end == "fail" and $requires_teardown and any($tests[]; . == "fail") then "failed"
        else "incomplete"
        end
    end;

def suite_status:
  # Build output uses ImportPath and does not describe a test package run.
  [map(select(.Action != "build-output")) | group_by(.Package)[]
    | {name: .[0].Package, status: package_status}] as $packages
  | if all($packages[]; .name != $teardown_package) or any($packages[]; .status == "incomplete")
       or any(.[]; .Action == "build-fail") then "incomplete"
    elif $code == 0 and all($packages[]; .status == "passed") then "passed"
    elif $code == 1 and any($packages[]; .status == "failed") then "failed"
    else "incomplete"
    end;

def cached_summary:
  ("ok  \t" + .Package + "\t(cached)") as $prefix
  | (.Output // "") as $output
  | $output == ($prefix + "\n")
    or ($output | startswith($prefix + "\tcoverage: "))
    or ($output | startswith($prefix + " ["));

def cached_packages:
  # Go replays each package's events and marks its final output line.
  map(select(.Action == "output" and .Test == null and .Package != null))
  | group_by(.Package)
  | INDEX(.[] | last | select(cached_summary); .Package);

def receipts($decisions):
  if any(.[]; .Action == "run" and (case_id as $id | all($decisions[]; .id != $id))) then
    error("Go ran a test absent from the inventory")
  else
    cached_packages as $cached
    | map(select(.Package == null or $cached[.Package] == null)) as $events
    | reduce $decisions[] as $decision ({};
        ([$events[] | select(.Test != null and case_id == $decision.id)] | test_status) as $status
        | if $status == "pass" or $status == "fail" then
            .[$decision.id] = {revision: $plan[0].plan.target, testId: $decision.id,
                              runId: $run, key: $decision.inputKey, passed: ($status == "pass")}
          else
            .
          end)
  end;

{suite: {runId: $run, status: suite_status}, results: receipts($plan[0].plan.decisions)}
