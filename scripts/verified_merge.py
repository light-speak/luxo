"""Reuse only a successful PR run of the exact tree now on main."""
import json
import os
import re
import sys
import urllib.request

SHA = re.compile("[0-9a-f]{40}")
DART = {"sdk-dart (3.13.0)", "sdk-dart (3.13.4)"}
VITE = "sdk-ts (vite-plugin)"
TYPESCRIPT = {"sdk-ts (client)", "sdk-ts (react)", VITE}
SDK_SCOPES = {"react-only": {"sdk-ts (react)"}, "typescript-only": TYPESCRIPT,
              "dart-only": DART, "kotlin-only": {"sdk-kotlin"},
              "checks-only": set(), "checks-dart": DART,
              "checks-kotlin": {"sdk-kotlin"}, "checks-mobile": DART | {"sdk-kotlin"}}


def step_results(job):
    steps = job.get("steps", [])
    results = {step["name"]: step["conclusion"] for step in steps}
    return results if len(steps) == len(results) else {}


def successful_steps(job):
    return {name for name, result in step_results(job).items() if result == "success"}


def sdk_steps_passed(job, scope):
    name = job["name"]
    steps = successful_steps(job)
    if name in DART:
        # The full VM suite includes go_interop_test.dart. Only a narrower
        # push can reuse an interop-only run, never the other way around.
        if scope == "go-interop" and "Test Go interoperability" in steps:
            return True
        required = {"Test SDK", "Test JavaScript and Wasm precision and WebSocket adapter"}
        if scope == "dart-only" and name == "sdk-dart (3.13.4)":
            required.add("Check mobile SDK examples")
    elif name == "sdk-kotlin":
        required = {"Test generated Kotlin client against Go",
                    "Test Kotlin gateway responses, errors and stream terminals",
                    "Test old Kotlin SDK against new enum services"}
        if scope != "go-interop":
            required.update({"Test Kotlin SDK and Gradle plugin", "Test external Kotlin consumer"})
        if scope == "kotlin-only":
            required.add("Check mobile SDK examples")
    else:
        required = {"Test and build package", "Type-check SDK package"}
    return required <= steps


def race_checks_passed(jobs, scope, race_scope):
    shards = {f"race ({shard})" for shard in range(4)}
    optional = set()
    if race_scope == "none" and scope == "go-only":
        # A matrix skipped before expansion may be reported as one job.
        if "race" in jobs:
            if shards.intersection(jobs) or jobs["race"].get("conclusion") != "skipped":
                return False
            shards = {"race"}
        optional = shards | {"runtime-race", "fuzz"}
    elif race_scope == "compiler" and scope in {"go-only", "go-interop"}:
        optional = {"runtime-race"}
    elif race_scope != "all":
        return False
    for name in shards | {"runtime-race", "fuzz"}:
        status = jobs.get(name, {}).get("conclusion")
        if status != "success" and (name not in optional or status != "skipped"):
            return False
    return True


def consumer_steps_passed(job, scope):
    results = step_results(job)
    interop = results.get("Check generated Go interoperability fixture")
    if interop != "success" and not (scope == "go-only" and interop == "skipped"):
        return False
    return all(results.get(step) == "success" for step in
               ("Build Luxo CLI", "Generate and compile an external project"))


def required_checks_passed(jobs, scope, race_scope="all"):
    by_name = {job["name"]: job for job in jobs}
    if len(by_name) != len(jobs):
        return False
    expected = {"pr-test-scope"}
    if scope in SDK_SCOPES:
        if race_scope != "all":
            return False
        sdk = SDK_SCOPES[scope]
        if scope.startswith("checks-"):
            expected.update({"project-checks", "lint"})
            if "Test local checkers and project rules" not in successful_steps(by_name.get("project-checks", {})):
                return False
            lint = {"Vet", "Gofmt check", "Gocyclo check", "Check independent Go modules", "Build"}
            if not lint <= successful_steps(by_name.get("lint", {})):
                return False
    else:
        if not consumer_steps_passed(by_name.get("external-go-consumer", {}), scope):
            return False
        if not race_checks_passed(by_name, scope, race_scope):
            return False
        expected.update({"test", "go-coverage", "codegen-coverage", "lint",
                         "external-go-consumer", "performance-scope", "performance"})
        typescript = {VITE} if scope == "go-interop" else TYPESCRIPT
        sdk = set() if scope == "go-only" else typescript | DART | {"sdk-kotlin"}
    if any(by_name.get(name, {}).get("conclusion") != "success" for name in expected | sdk):
        return False
    return all(sdk_steps_passed(by_name[name], scope) for name in sdk)


def sdk_merge(jobs, number):
    # SDK and checker jobs have no Go coverage archive. The classification step
    # records the PR and synthetic merge without uploading a dummy artifact.
    pattern = re.compile(rf"Classify {number} at ({SHA.pattern})")
    matches = [match[1] for job in jobs if job["name"] == "pr-test-scope"
               for step in successful_steps(job) if (match := pattern.fullmatch(step))]
    return matches[0] if len(matches) == 1 else None


def verified_run(get, pushed, base, tree, scope="full", race_scope="all"):
    pulls = get(f"commits/{pushed}/pulls")
    if len(pulls) != 1:
        return None
    pr = pulls[0]
    head = pr["head"]["sha"]
    if not (pr["merged_at"] and pr["merge_commit_sha"] == pushed and
            pr["base"]["ref"] == "main" and pr["base"]["sha"] == base and SHA.fullmatch(head)):
        return None

    # The REST run head is the branch tip, not the synthetic merge that ran.
    runs = get(f"actions/workflows/test.yml/runs?event=pull_request&head_sha={head}&per_page=1")
    run = runs["workflow_runs"][0]
    if not (run["status"] == "completed" and run["conclusion"] == "success" and
            run["path"] == ".github/workflows/test.yml" and run["event"] == "pull_request" and
            run["head_sha"] == head and type(run["id"]) is int and run["id"] > 0):
        return None
    run_id = run["id"]
    jobs = get(f"actions/runs/{run_id}/jobs?per_page=100")["jobs"]
    if not required_checks_passed(jobs, scope, race_scope):
        return None
    if scope in SDK_SCOPES:
        merge = sdk_merge(jobs, pr["number"])
        if merge is None:
            return None
        proof = f"sdk-{pr['number']}-{merge}"
    else:
        artifacts = get(f"actions/runs/{run_id}/artifacts?per_page=100")["artifacts"]
        pattern = re.compile(rf"coverage-{pr['number']}-({SHA.pattern})")
        matches = [m for a in artifacts if not a["expired"] if (m := pattern.fullmatch(a["name"]))]
        if len(matches) != 1:
            return None
        proof, merge = matches[0][0], matches[0][1]
    commit = get(f"git/commits/{merge}")
    if (commit["sha"] == merge and commit["tree"]["sha"] == tree and
            [parent["sha"] for parent in commit["parents"]] == [base, head]):
        return f"{run_id} {proof}"
    return None


def github(path):
    url = f"https://api.github.com/repos/{os.environ['GITHUB_REPOSITORY']}/{path}"
    request = urllib.request.Request(url, headers={
        "Authorization": f"Bearer {os.environ['CI_READ_TOKEN']}",
        "Accept": "application/vnd.github+json",
    })
    with urllib.request.urlopen(request, timeout=5) as response:
        return json.load(response)


def main(tree):
    inputs = os.environ["TESTED_SHA"], os.environ["EVENT_BASE_SHA"], tree
    if os.environ["EVENT_NAME"] != "push" or not all(map(SHA.fullmatch, inputs)):
        return 1
    try:
        run = verified_run(github, *inputs, scope=os.environ.get("CI_TEST_SCOPE", "full"),
                           race_scope=os.environ.get("CI_RACE_SCOPE", "all"))
    except (OSError, ValueError, LookupError, TypeError) as exc:
        print(f"Cannot verify previous run ({type(exc).__name__})", file=sys.stderr)
        return 1
    if run is None:
        return 1
    print(run)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
