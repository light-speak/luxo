"""Run the frozen StaticParamSlot comparison on the exact WebSocket candidate."""
from pathlib import Path
from hashlib import sha256
import runpy


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "pr84-static-slot-native"
PARENT = "63c8bba5d5ca07716f268582c875584cf9c79067"
PARENT_TREE = "f3c4b33967b380a7eeb0d023da7ff847597c933c"
ORIGINAL_PARENT = "6e82cb2c67b5e3c98c2dd64261d3edc55235ffa3"
COMMON = "scripts/diagnose-pr84-upgrade-native/run.py"
WORKFLOW = ".github/workflows/diagnose-pr84-static-slot-native.yml"
SCRIPT = "scripts/diagnose-pr84-static-slot-native/run.py"
CPU = "INTEL(R) XEON(R) PLATINUM 8573C"
TESTS = (
    "TestSetBinaryParamsAndSlot", "TestSetBinaryParamsReconfigurationClearsPreviousValues",
    "TestSetParamSlotOutOfRange", "TestSetParamSlotOutOfBounds", "TestSetParamSlotSingleInt",
    "TestSetParamSlotAccumulateInt", "TestSetParamSlotAccumulateString", "TestSetParamSlotTypeMismatch",
    "TestSetParamSlotFloatOverwrite", "TestSetParamSlotNullTransitions",
    "TestParseBinaryRequestExtendedParams", "TestNullableBinaryParamsDistinguishNullPresentAndAbsent",
)
EARLIER = {
    "run": 46349526189, "attempt": 1, "head": "2953586a6d804693df32de36fdf1217421fca9d2",
    "scope08": {"15345998109": "36bde4386fc9cee80f73f39c09f6cc95b17e91e6a3e02f935b99f1cdf6738407"},
}


def configure():
    shared = ROOT / COMMON
    engine = runpy.run_path(str(shared))["main"].__globals__
    git, need = engine["git"], engine["need"]

    def bind(revision, parent):
        need(parent == PARENT and engine["CANDIDATE"]["tree"] == "1fa509d8da93bd3503b5b6d882a91b74f91787ed",
             "wrong scope 08 diagnostic parent or product tree")
        need(git("rev-parse", PARENT + "^{tree}").decode().strip() == PARENT_TREE
             and git("show", "-s", "--format=%P", PARENT).decode().strip() == ORIGINAL_PARENT,
             "wrong scope 08 original diagnostic revision")
        need(git("rev-parse", engine["HEAD"] + "^{tree}").decode().strip() == engine["HEAD_TREE"],
             "scope 08 checkout must include the pinned product tree")
        diff = git("diff", "--no-renames", "--name-status", PARENT, revision).decode().splitlines()
        need(set(diff) == {f"M\t{WORKFLOW}", f"M\t{SCRIPT}"}, "unexpected scope 08 repair paths")
        need(all((ROOT / path).read_bytes() == git("show", f"{revision}:{path}") for path in (COMMON, WORKFLOW, SCRIPT)),
             "working scope 08 diagnostic differs from the event revision")
        for payload in ("manifest.json", "candidate.patch.gz"):
            path = f'{engine["SCRIPTS"]}/{payload}'
            need((ROOT / path).read_bytes() == git("show", f"{PARENT}:{path}"), "scope 08 product inputs changed")
        old = git("show", f"{ORIGINAL_PARENT}:{COMMON}")
        need(sha256(old).hexdigest()
             == "74a3fdc97bdfe08bda7ba0f7c1ae5d2a8f06d63fbd2aa05c70f7f3c7ebdc32cf", "prior reviewed harness drift")
        expected = old.replace(b"'scope07Passed':", b"f'scope{SCOPE}Passed':").replace(
            b"'scope07 unavailable", b"f'scope{SCOPE} unavailable")
        need(shared.read_bytes() == expected, "shared harness changed beyond the scope labels")

    output = ROOT / ".tmp" / NAME
    manifest = {**engine["MANIFEST"], "scope": "08", "stockWitnesses": EARLIER,
                "outsideScopeStillOpen": {"02": engine["MANIFEST"]["outsideScopeStillOpen"]["02"]}}
    engine.update(NAME=NAME, OUT=output, CORRECTNESS=output.with_name(NAME + "-correctness"),
                  CPU=CPU, SCOPE="08", MANIFEST=manifest, TESTS=TESTS, VARIANTS=(), verify_diagnostic_inputs=bind)
    return engine


if __name__ == "__main__":
    configure()["main"]()
