"""Reuse only a successful PR run of the exact tree now on main."""
import json
import os
import re
import sys
import urllib.request

SHA = re.compile("[0-9a-f]{40}")


def full_checks_passed(jobs):
    names = {job["name"] for job in jobs if job["conclusion"] == "success"}
    expected = {
        "pr-test-scope", "test", "go-coverage", "codegen-coverage",
        "lint", "fuzz", "runtime-race", "external-go-consumer",
        "performance-scope", "performance", "sdk-kotlin",
        "sdk-ts (client)", "sdk-ts (react)", "sdk-ts (vite-plugin)",
        "race (0)", "race (1)", "race (2)", "race (3)",
    }
    return expected <= names and sum(name.startswith("sdk-dart (") for name in names) == 2


def verified_run(get, pushed, base, tree):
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
    if not full_checks_passed(get(f"actions/runs/{run_id}/jobs?per_page=100")["jobs"]):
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
        run = verified_run(github, *inputs)
    except (OSError, ValueError, LookupError, TypeError) as exc:
        print(f"Cannot verify previous run ({type(exc).__name__})", file=sys.stderr)
        return 1
    if run is None:
        return 1
    print(run)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
