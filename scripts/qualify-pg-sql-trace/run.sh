#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
expected="$bundle/expected.json"
parent=a2b5c4a091f7451761f7b99fe405665a107515fb
candidate=d91c6d7ac6705afcde7be3e335706be9da5736ee
base=92d5aa60af9924978a7a917dc8be02c5b7df8679
head=fb706e2235a15da88f6b8a2e8e5472742f4db098
out="$root/.tmp/sql-trace-formal-evidence"

require() {
    if ! "$@"; then printf 'Verification failed: %s\n' "$*" >&2; return 1; fi
}

check_payload() {
    python3 - "$bundle" <<'PY'
from pathlib import Path
from hashlib import sha256
import base64,json,sys
p=Path(sys.argv[1]);e=json.loads((p/'expected.json').read_bytes())
assert e['parent']=='a2b5c4a091f7451761f7b99fe405665a107515fb'
assert e['candidate_tree']=='d91c6d7ac6705afcde7be3e335706be9da5736ee'
for name,key in [('product.patch.b64','product_patch_sha256'),('regression.patch.b64','regression_patch_sha256')]:
 raw=(p/name).read_bytes();decoded=base64.b64decode(raw.removesuffix(b'\n'),validate=True)
 assert base64.b64encode(decoded)+b'\n'==raw and sha256(decoded).hexdigest()==e[key]
assert sha256((p/'capture-go.py').read_bytes()).hexdigest()==e['capture_sha256']
assert sha256((p.parent/'qualify-sql-trace-go/library.sh').read_bytes()).hexdigest()==e['library_sha256']
assert e['names']==['BenchmarkInactiveSQLTrace-2','BenchmarkSampledSQLTrace-2']
print('Bound exact product/regression/library/capture payloads; no local Go execution')
PY
}

check_diagnostic() {
    check_payload
    require test "${GITHUB_REPOSITORY:-}" = light-speak/luxo
    require test "${GITHUB_REF:-}" = refs/heads/diagnostics/pr191-sql-trace-qualification
    require test "${GITHUB_EVENT_NAME:-}" = push
    require test "${GITHUB_ACTOR:-}" = light-speak
    require test "${RUNNER_KIND:-}" = github-hosted
    require test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
    require test "$(git show -s --format=%P HEAD)" = "$parent"
    diff -u <(jq -r '.diagnostic_files[] | "A\t" + .' "$expected" | LC_ALL=C sort) \
        <(git diff --no-renames --name-status "$parent" HEAD)
    require test "$(go env GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH GOAMD64 CGO_ENABLED GOFLAGS GOTOOLCHAIN)" = \
        $'go1.27.1\nlinux\namd64\nlinux\namd64\nv1\n1\n\nlocal'
    require test "$(uname -sm)" = 'Linux x86_64'
    require grep -Fx 'VERSION_ID="24.04"' /etc/os-release
}

native_evidence() {
    python3 - "$expected" "$out" <<'PY'
from pathlib import Path
from hashlib import sha256
from zipfile import ZipFile
import io,json,subprocess,sys,time
expected=json.loads(Path(sys.argv[1]).read_bytes());out=Path(sys.argv[2]);records=[];boots=set()
def api(endpoint):
 for attempt in range(3):
  try:return subprocess.check_output(['gh','api','repos/light-speak/luxo/'+endpoint])
  except subprocess.CalledProcessError:
   if attempt==2:raise
   time.sleep(1)
run=json.loads(api('actions/runs/46211538462/attempts/2'))
assert run['head_sha']==expected['native_head'] and run['actor']['login']=='light-speak'
assert run['run_attempt']==2 and run['status']=='completed' and run['conclusion']=='failure'
for reference in expected['native_artifacts']:
 meta=json.loads(api('actions/artifacts/'+str(reference['id'])))
 assert not meta['expired'] and all(meta[k]==reference[k] for k in ['id','name','digest','size_in_bytes'])
 assert meta['workflow_run']['id']==46211538462 and meta['workflow_run']['head_sha']==expected['native_head']
 raw=api('actions/artifacts/'+str(reference['id'])+'/zip')
 assert len(raw)==meta['size_in_bytes'] and 'sha256:'+sha256(raw).hexdigest()==meta['digest']
 with ZipFile(io.BytesIO(raw)) as archive:
  assert archive.testzip() is None;status=json.loads(archive.read('status.json'));binding=json.loads(archive.read('binding.json'))
  assert status['state']=='complete' and status['diagnostic']==expected['native_head'] and status['attempt']=='2'
  assert status['cpu']=='AMD EPYC 9V74 80-Core Processor' and status['slot']==reference['slot']
  assert status['private_work_and_cache_removed'] and binding['boot_id']==reference['boot_id']
  boots.add(binding['boot_id']);assert status['results']['stock']['BH']['gates']['AH-1.forward']==1
  assert all(code==0 for code in status['results']['isolated']['BH']['gates'].values())
  for arm in ['B','H']:
   elf=json.loads(archive.read('isolated/'+arm+'/elf.json'))
   assert all(elf[k]==expected['expected_both_arms_sections'][k] for k in ['text','rodata'])
 records.append({'artifact':meta,'boot_id':binding['boot_id'],'status':status})
assert len(boots)==3
(out/'native-evidence-authenticated.json').write_text(json.dumps(records,indent=2)+'\n')
PY
}

clean_work() {
    local status=$?
    trap - EXIT
    if [[ -n "${work:-}" ]]; then
        case "$work" in "$root/.tmp/sql-trace-formal."*) ;; *) exit 1 ;; esac
        rm -rf -- "$work"
        test ! -e "$work" || status=1
    fi
    for dir in "$tools_source" "$base_source" "$head_source"; do
        rm -f -- "$dir/go.work" "$dir/go.work.sum"
    done
    printf 'exit=%s\nowned_work_removed=%s\n' "$status" "$([[ ! -e "$work" ]] && echo true || echo false)" > "$out/cleanup.txt"
    exit "$status"
}

bind_sources() {
    local dir remote
    for dir in "$tools_source" "$base_source" "$head_source"; do
        remote=$(git -C "$dir" remote get-url origin)
        require test "${remote%.git}" = https://github.com/light-speak/luxo
        require test -z "$(git -C "$dir" status --porcelain)"
    done
    require test "$(git -C "$tools_source" rev-parse HEAD)" = "$parent"
    require test "$(git -C "$base_source" rev-parse HEAD)" = "$base"
    require test "$(git -C "$head_source" rev-parse HEAD)" = "$head"
    require test "$(git -C "$base_source" rev-parse HEAD^{tree})" = "$(jq -r '.source_trees.B' "$expected")"
    require test "$(git -C "$head_source" rev-parse HEAD^{tree})" = "$(jq -r '.source_trees.H' "$expected")"
    printf 'B=%s\nH=%s\ntooling_parent=%s\nproduct_tree=%s\ndiagnostic=%s\n' "$base" "$head" "$parent" "$candidate" "$GITHUB_SHA" > "$out/binding.txt"
    go env -json GOVERSION GOOS GOARCH GOAMD64 CGO_ENABLED GOFLAGS GOTOOLCHAIN GOCACHE GOMODCACHE > "$out/go-env.json"
    lscpu > "$out/cpu.txt"
    sha256sum "$(command -v go)" > "$out/go-binary-sha256.txt"
    cc --version > "$out/cc-version.txt"
    ld --version > "$out/ld-version.txt"
}

regression_and_tools() {
    cd "$tools_source"
    base64 -d "$bundle/regression.patch.b64" | git apply --index -
    set +e
    go test -json -count=1 -timeout=10m -run '^TestPGSQLTraceProfileRequiresBothOriginalLeaves$' ./scripts/benchplan > "$out/regression-before.jsonl" 2> "$out/regression-before.stderr"
    local before=$?
    set -e
    require test "$before" -eq 1
    require grep -Eq 'unknown isolated benchmark profile.*pg-sql-trace' "$out/regression-before.jsonl"
    require jq -es 'any(.[]; .Action == "fail" and .Test == "TestPGSQLTraceProfileRequiresBothOriginalLeaves/complete")' "$out/regression-before.jsonl"
    base64 -d "$bundle/regression.patch.b64" | git apply --reverse --index -
    require test "$(git write-tree)" = "$(jq -r '.parent_tree' "$expected")"
    base64 -d "$bundle/product.patch.b64" | git apply --index -
    require test "$(git write-tree)" = "$candidate"
    git diff --cached --check "$parent"
    go test -json -race -covermode=atomic -coverprofile="$out/tools.cover" -count=1 -timeout=15m ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun > "$out/tools.jsonl" 2> "$out/tools.stderr"
    go vet ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun > "$out/tools-vet.log" 2>&1
    sh scripts/check-go.sh format internal/benchlayout/ scripts/benchplan/ scripts/benchrun/
    go install github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0
    sh scripts/check-go.sh complexity internal/benchlayout/ scripts/benchplan/ scripts/benchrun/
    go tool cover -func="$out/tools.cover" > "$out/tools-coverage.txt"
    go build -p=1 -o "$work/benchrun" ./scripts/benchrun
    go build -p=1 -o "$work/benchplan" ./scripts/benchplan
    "$work/benchrun" performance-profile > "$out/compile-profile.txt"
    "$work/benchrun" isolation-profile pkg/lux/pg > "$out/discovery.tsv"
    require grep -Fx $'pg-sql-trace\t^BenchmarkInactiveSQLTrace$|^BenchmarkSampledSQLTrace$' "$out/discovery.tsv"
}

verify_batches() {
    python3 - "$out" <<'PY'
from pathlib import Path
import json,sys
out=Path(sys.argv[1]);names=['BenchmarkDurationScanTarget/'+n+'-2' for n in ['days','microseconds','nullable_null','nullable_value']]+['BenchmarkInactiveSQLTrace-2','BenchmarkSampledSQLTrace-2']
keys=[{'Package':'pkg/lux/pg','Name':name} for name in names]
(out/'selection.json').write_text(json.dumps({'Base':keys,'Head':keys})+'\n')
(out/'targets.tsv').write_text(''.join('pkg/lux/pg\t'+n+'\n' for n in names))
(out/'primary.tsv').write_text('pkg/lux/pg\tdefault\t^(BenchmarkDurationScanTarget)$\npkg/lux/pg\tpg-sql-trace\t^(BenchmarkInactiveSQLTrace|BenchmarkSampledSQLTrace)$\n')
PY
    "$work/benchplan" --verify-profile-batch primary "$out/selection.json" "$out/primary.tsv"
    "$work/benchplan" --confirmation-plan "$out/selection.json" "$out/targets.tsv" "$out/confirmation.tsv" "$out/confirmation.json"
    "$work/benchplan" --verify-profile-batch confirmation "$out/confirmation.json" "$out/confirmation.tsv"
    require grep -F $'pkg/lux/pg\tpg-sql-trace\t^BenchmarkInactiveSQLTrace$|^BenchmarkSampledSQLTrace$' "$out/confirmation.tsv"
    require grep -F $'pkg/lux/pg\tdefault\t^BenchmarkDurationScanTarget$/^days$' "$out/confirmation.tsv"
}

capture_sections() {
    local binary=$1 arm=$2 mode=$3
    objcopy --dump-section .text="$work/$arm-$mode.text" --dump-section .rodata="$work/$arm-$mode.rodata" "$binary" "$work/discard.elf"
    sha256sum "$work/$arm-$mode.text" "$work/$arm-$mode.rodata" > "$out/$arm/$mode/elf-sha256.txt"
    python3 - "$expected" "$work" "$arm" "$mode" <<'PY'
from pathlib import Path
from hashlib import sha256
import json,sys
expected=json.loads(Path(sys.argv[1]).read_bytes());work=Path(sys.argv[2]);arm,mode=sys.argv[3:]
values=expected['expected_both_arms_sections'] if mode=='pg-sql-trace' else expected['expected_default_arm_sections'][arm]
for section in ['text','rodata']:assert sha256((work/(arm+'-'+mode+'.'+section)).read_bytes()).hexdigest()==values[section]
PY
    go version -m "$binary" > "$out/$arm/$mode/buildinfo.txt"
    go tool buildid "$binary" > "$out/$arm/$mode/buildid.txt"
    go tool objdump -s 'Benchmark(Inactive|Sampled)SQLTrace|pgxTracer.*TraceQuery' "$binary" > "$out/$arm/$mode/hot.txt"
    go tool nm -size "$binary" | grep -E 'Benchmark(Inactive|Sampled)SQLTrace|pgxTracer.*TraceQuery' > "$out/$arm/$mode/symbols.txt"
}

compile_arm() {
    local arm=$1 dir=$2 command=$3 mode stem binary
    (cd "$dir" && mkdir -p .tmp && sh scripts/setup-modules.sh .)
    for mode in default pg-sql-trace; do
        mkdir -p "$out/$arm/$mode"
        GOWORK="$dir/go.work" PATH="$work/wrapper:$PATH" LUXO_WITNESS_REAL_GO="$real_go" LUXO_WITNESS_PROFILE_LOG="$out/$arm/$mode" \
            "$work/benchrun" "$command" "$dir" "$work/$arm" pkg/lux/pg "$mode"
        GOWORK="$dir/go.work" "$work/benchrun" run-performance "$dir" "$work/$arm" pkg/lux/pg "$mode" \
            -test.run '^$' -test.bench '^(BenchmarkInactiveSQLTrace|BenchmarkSampledSQLTrace|BenchmarkDurationScanTarget)$' \
            -test.benchtime=1x -test.cpu=2 > "$out/$arm/$mode/inventory.raw"
        stem=pkg-lux-pg
        if [[ "$mode" != default ]]; then stem="$stem-$mode"; fi
        binary="$work/$arm/$stem.test"
        capture_sections "$binary" "$arm" "$mode"
        if [[ "$mode" == pg-sql-trace ]]; then
            GOWORK="$dir/go.work" "$work/benchrun" run-performance "$dir" "$work/$arm" pkg/lux/pg "$mode" \
                -test.run '^(TestInactiveSQLTracePathAllocatesNothing|TestSampledSQLTraceDoesNotBuildStatement|TestSampledSQLTraceKeepsAllocationsBounded)$' \
                -test.count=1 -test.v > "$out/$arm/semantic-guards.log"
        fi
    done
    python3 - "$out/$arm" "$expected" <<'PY'
from pathlib import Path
import json,sys
arm=Path(sys.argv[1]);e=json.loads(Path(sys.argv[2]).read_bytes())
assert json.loads((arm/'default/pkg-lux-pg.overlay.json').read_bytes())=={}
rows=json.loads((arm/'pg-sql-trace/pkg-lux-pg-pg-sql-trace.overlay.json').read_bytes())
assert all(name.startswith('pkg/lux/pg/') and name.endswith('_test.go') for name in rows)
assert {name:value for name,value in rows.items() if value}=={'pkg/lux/pg/trace_test.go':e['projected_fixture_sha256']}
PY
    "$work/benchplan" --verify-profile-inventory pkg/lux/pg pg-sql-trace "$out/$arm/default/inventory.raw" "$out/$arm/pg-sql-trace/inventory.raw"
    require test "$(grep -Ec '^Benchmark(Inactive|Sampled)SQLTrace-2[[:space:]]' "$out/$arm/pg-sql-trace/inventory.raw")" -eq 2
    require test "$(grep -Ec '^BenchmarkDurationScanTarget/' "$out/$arm/default/inventory.raw")" -eq 4
    require test "$(sha256sum "$out/$arm/pg-sql-trace/pkg-lux-pg-pg-sql-trace.trace-fixture.txt" | cut -d' ' -f1)" = "$(jq -r '.projected_fixture_sha256' "$expected")"
    for test_name in TestInactiveSQLTracePathAllocatesNothing TestSampledSQLTraceDoesNotBuildStatement TestSampledSQLTraceKeepsAllocationsBounded; do
        require grep -F -- "--- PASS: $test_name" "$out/$arm/semantic-guards.log"
    done
}

verify() {
    mkdir -p "$out"
    cp "$expected" "$out/expected.json"
    check_diagnostic
    native_evidence
    tools_source="$root/.tmp/sql-trace-tools-source"
    base_source="$root/.tmp/sql-trace-base"
    head_source="$root/.tmp/sql-trace-head"
    work=$(mktemp -d "$root/.tmp/sql-trace-formal.XXXXXXXX")
    trap clean_work EXIT
    export GOTOOLCHAIN=local GOFLAGS='' GOWORK=off GOCACHE="$work/cache" GOBIN="$work/tools" TMPDIR="$work/tmp" GOTMPDIR="$work/tmp"
    mkdir -p "$GOBIN" "$TMPDIR" "$work/wrapper"
    export PATH="$GOBIN:$PATH"
    real_go=$(command -v go)
    cp "$bundle/capture-go.py" "$work/wrapper/go"
    chmod 700 "$work/wrapper/go"
    bind_sources
    regression_and_tools
    verify_batches
    compile_arm B "$base_source" compile-performance-baseline
    compile_arm H "$head_source" compile-performance
    cmp "$work/B-pg-sql-trace.text" "$work/H-pg-sql-trace.text"
    cmp "$work/B-pg-sql-trace.rodata" "$work/H-pg-sql-trace.rodata"
    require test "$(git -C "$tools_source" write-tree)" = "$candidate"
    require git -C "$tools_source" diff --quiet
    require git -C "$base_source" diff --quiet HEAD
    require git -C "$head_source" diff --quiet HEAD
    printf '%s\n' "$candidate" > "$out/passed-tree.txt"
}

case "${1:-verify}" in
    verify) verify ;;
    check-diagnostic) check_diagnostic ;;
    --check) check_payload ;;
    *) exit 2 ;;
esac
