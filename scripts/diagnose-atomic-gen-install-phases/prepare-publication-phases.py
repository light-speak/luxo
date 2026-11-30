"""Instrument isolated exact Gen sources for a diagnostic-only CLI replay."""

from hashlib import sha256
import json
from pathlib import Path
import re
import subprocess
import sys

TREES = {"168d23933872e16809e08fa510b3a1d1f2c6b24d", "5d1687dcd22bd9584163e861a83d396b810d97a1"}
IMPORT = '\t"github.com/light-speak/luxo/internal/publicationphaseprobe"\n'
FIXTURES = {
    "gen-bench.go.txt": ("gen", "85e86695a427433ceea454613fd099568df6e5616389d18208a80e85da09e3ba", "runGen(nil, nil)"),
    "compose-bench.go.txt": ("compose", "14bb80e04fe08e3405b1c26b1409faa87f62ad065ca74379414664d06d2f9c29", "run()"),
}
PHASES = {
    "cmd/luxo/gen.go": ("planGeneration",),
    "cmd/luxo/deploy.go": ("planComposeDeployment", "planComposeIgnore", "revalidate"),
    "cmd/luxo/gen_publish.go": ("acquireGenerationGuard", "restoreGenerationPublication",
        "inspectGenerationOperations", "stageGenerationPlan", "stageGenerationEntry",
        "stageGenerationData", "stageNewGenerationFiles", "stageNewGenerationBatch",
        "createGenerationDirectory", "applyGenerationPublication", "replaceGenerationEntry",
        "finishCommittedGeneration", "finishCommittedGenerationNames", "installGenerationRecord"),
    "cmd/luxo/gen_transaction.go": ("beginGenerationTransaction", "writeGenerationOwner",
        "activateGenerationTransaction", "pruneGenerationTransaction", "detachGenerationTransaction"),
    "internal/filepublish/filepublish.go": ("stageWithAccess", "StageReplacement"),
}
SYNC = {
    "cmd/luxo/gen_publish.go": (("return file.Sync()", 'return publicationphaseprobe.Sync("fsync/new-output", file)'),
        ("directory.Sync()", 'publicationphaseprobe.Sync("fsync/publication-directory", directory)'),
        ("if err := filepublish.LinkNew(root, destination, transaction.record(entry.Backup)); err != nil {",
         'if err := publicationphaseprobe.Call("stage/backup-hard-link", func() error {\n'
         '\t\treturn filepublish.LinkNew(root, destination, transaction.record(entry.Backup))\n\t}); err != nil {'),
        ("if err := removeGenerationPath(root, install); err != nil {",
         'if err := publicationphaseprobe.Call("replace/install-remove", func() error {\n'
         '\t\t\treturn removeGenerationPath(root, install)\n\t\t}); err != nil {')),
    "cmd/luxo/gen_transaction.go": (("(*os.File).Sync", 'func(file *os.File) error {\n'
        '\t\treturn publicationphaseprobe.Sync("fsync/detach-public-marker", file)\n\t}'),),
    "internal/filepublish/filepublish.go": (("err = file.Sync()",
        'err = publicationphaseprobe.Sync("fsync/staged-file-or-record", file)'),),
}


def one(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f"nonunique exact source marker: {old}")
    return text.replace(old, new)


def gofmt(content):
    return subprocess.check_output(["gofmt", "-s"], input=content.encode())


def prepare(root, canonical):
    if ".tmp" not in root.parts or not (root / ".git").exists():
        raise ValueError("the target must be an isolated project scratch checkout")
    tree = subprocess.check_output(["git", "-C", str(root), "write-tree"], text=True).strip()
    if tree not in TREES:
        raise ValueError("unexpected exact candidate tree")
    subprocess.run(["git", "-C", str(root), "diff", "--exit-code", "--", "."], check=True)
    outputs = {}
    for relative, names in PHASES.items():
        target = root / relative
        text = one(target.read_text(), "import (\n", "import (\n" + IMPORT)
        for name in names:
            selector = r"(?m)^func (?:\([^\n]+?\) )?" + re.escape(name) + r"\([^\n]+\{\n"
            text, count = re.subn(selector, lambda match:
                match[0] + f'\tdefer publicationphaseprobe.Begin("{name}")()\n', text)
            if count != 1:
                raise ValueError(f"unexpected start of {name}")
        for old, new in SYNC.get(relative, ()):
            text = one(text, old, new)
        outputs[target] = gofmt(text)
    for file, (suite, digest, call) in FIXTURES.items():
        raw = (canonical / file).read_bytes()
        if sha256(raw).hexdigest() != digest:
            raise ValueError(f"wrong frozen CLI fixture: {file}")
        text = one(raw.decode(), "import (\n", "import (\n" + IMPORT)
        text = one(text, f"\t\terr := {call}\n\t\tb.StopTimer()",
                   f'\t\tpublicationphaseprobe.Reset()\n\t\terr := {call}\n\t\tb.StopTimer()\n'
                   '\t\tfmt.Fprintf(os.Stderr, "LUXO_PUBLICATION_PHASE %s %s\\n", b.Name(), publicationphaseprobe.JSON())')
        path = root / "cmd/luxo" / f"publication_phase_{suite}_test.go"
        if path.exists():
            raise ValueError(f"unexpected diagnostic file: {path}")
        outputs[path] = gofmt(text)
    helper = root / "internal/publicationphaseprobe/phase.go"
    if helper.exists():
        raise ValueError("phase helper was already present")
    outputs[helper] = gofmt(Path(__file__).with_name("publication-phase.go.txt").read_text())
    helper.parent.mkdir()
    for path, payload in outputs.items():
        path.write_bytes(payload)
    return {"source": tree, "instrumented": {str(path.relative_to(root)): sha256(payload).hexdigest()
            for path, payload in outputs.items()}, "acceptance": False}


if __name__ == "__main__":
    print(json.dumps(prepare(*(Path(path).resolve() for path in sys.argv[1:])), indent=2))
