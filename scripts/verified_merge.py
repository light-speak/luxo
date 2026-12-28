"""Reuse only a successful PR run of the exact tree now on main."""
import json
import os
import re
import sys
import urllib.request

SHA = re.compile("[0-9a-f]{40}")


def required_checks_passed(jobs, scope):
    names = {job["name"] for job in jobs if job["conclusion"] == "success"}
    expected = {
        "pr-test-scope", "test", "go-coverage", "codegen-coverage",
        "lint", "fuzz", "runtime-race", "external-go-consumer",
        "performance-scope", "performance", "sdk-kotlin",
        "sdk-ts (client)", "sdk-ts (react)", "sdk-ts (vite-plugin)",
        "race (0)", "race (1)", "race (2)", "race (3)",
    }
    dart = {"sdk-dart (3.13.0)", "sdk-dart (3.13.4)"}
    if not (expected | dart) <= names:
        return False
    # A green job alone cannot distinguish a Go integration run from a full
    # SDK suite. The push recomputes the required scope from its own parents.
    kotlin_steps = {"Test generated Kotlin client against Go",
                    "Test Kotlin gateway responses, errors and stream terminals",
                    "Test old Kotlin SDK against new enum services"}
    dart_steps = {"Test SDK", "Test JavaScript and Wasm precision and WebSocket adapter"}
    if scope != "go-interop":
        kotlin_steps.update({"Test Kotlin SDK and Gradle plugin", "Test external Kotlin consumer"})
    for job in jobs:
        if job["name"] in dart or job["name"] == "sdk-kotlin":
            steps = {s["name"] for s in job.get("steps", []) if s["conclusion"] == "success"}
            # When PR classification fell back to full, Test SDK already ran
            # go_interop_test.dart. Only the narrower scope can use either proof.
            if job["name"] in dart and scope == "go-interop" and "Test Go interoperability" in steps:
                continue
            if not (dart_steps if job["name"] in dart else kotlin_steps) <= steps:
                return False
    return True


def verified_run(get, pushed, base, tree, scope="full"):
    pulls = get(f"commits/{pushed}/pulls")
    if len(pulls) != 1:
        return None
    pr = pulls[0]
    head = pr["head"]["sha"]
    if not (pr["merged_at"] and pr["merge_commit_sha"] == pushed and
            pr["base"]["ref"] == "main" and pr["base"]["sha"] == base and SHA.fullmatch(head)):
        return None

    # The REST run head is the branch tip. The checkout used by pull_request
    # is the synthetic merge, recorded in the coverage artifact name.
    runs = get(f"actions/workflows/test.yml/runs?event=pull_request&head_sha={head}&per_page=1")
    run = runs["workflow_runs"][0]
    if not (run["status"] == "completed" and run["conclusion"] == "success" and
            run["path"] == ".github/workflows/test.yml" and run["event"] == "pull_request" and
            run["head_sha"] == head and type(run["id"]) is int and run["id"] > 0):
        return None
    run_id = run["id"]
    artifacts = get(f"actions/runs/{run_id}/artifacts?per_page=100")["artifacts"]
    pattern = re.compile(rf"coverage-{pr['number']}-({SHA.pattern})")
    proofs = [pattern.fullmatch(a["name"]) for a in artifacts if not a["expired"]]
    matches = [proof for proof in proofs if proof]
    if len(matches) != 1:
        return None
    merge = matches[0][1]
    if not required_checks_passed(get(f"actions/runs/{run_id}/jobs?per_page=100")["jobs"], scope):
        return None
    commit = get(f"git/commits/{merge}")
    if (commit["sha"] == merge and commit["tree"]["sha"] == tree and
            [parent["sha"] for parent in commit["parents"]] == [base, head]):
        return f"{run_id} {matches[0][0]}"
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
        run = verified_run(github, *inputs, scope=os.environ.get("CI_TEST_SCOPE", "full"))
    except (OSError, ValueError, LookupError, TypeError) as exc:
        print(f"Cannot verify previous run ({type(exc).__name__})", file=sys.stderr)
        return 1
    if run is None:
        return 1
    print(run)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
