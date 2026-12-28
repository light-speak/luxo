def case_id: .Package + "/" + .Test;

def finished: .Action == "pass" or .Action == "fail" or .Action == "skip";

# Process and package failures can occur outside any named test.
def package_status:
  [.[] | select(.Test == null and finished)] as $end
  | if ($end | length) != 1 or ([.[] | select(.Action == "start")] | length) != 1 then
      "incomplete"
    elif $end[0].Action == "fail" then
      if any(.[]; .Test != null and .Action == "fail") and
          any(.[]; .Test == null and .Output == "luxo-shadow: teardown completed\n")
      then "failed" else "incomplete" end
    else
      "passed"
    end;

def suite_status:
  # Build output uses ImportPath and does not describe a test package run.
  [map(select(.Action != "build-output")) | group_by(.Package)[] | package_status] as $packages
  | if ($packages | length) == 0 or any($packages[]; . == "incomplete")
       or any(.[]; .Action == "build-fail") then "incomplete"
    elif $code == 0 and all($packages[]; . == "passed") then "passed"
    elif $code == 1 and any($packages[]; . == "failed") then "failed"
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
        [$events[] | select(.Test != null and case_id == $decision.id)] as $case
        | [$case[] | select(finished)] as $finished
        | if ([$case[] | select(.Action == "run")] | length) == 1
             and ($finished | length) == 1 and $finished[0].Action != "skip" then
            .[$decision.id] = {revision: $plan[0].plan.target, testId: $decision.id,
                              runId: $run, key: $decision.inputKey, passed: ($finished[0].Action == "pass")}
          else
            .
          end)
  end;

{suite: {runId: $run, status: suite_status}, results: receipts($plan[0].plan.decisions)}
