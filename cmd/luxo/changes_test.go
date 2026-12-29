package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
)

func TestChangesExportsVerifiedSourceLocation(t *testing.T) {
	base := changesFixture(t, true)
	target := changesFixture(t, false)
	t.Chdir(target)
	result := executeChanges(t, "--base-dir", base)
	var output struct {
		FormatVersion int    `json:"format_version"`
		Status        string `json:"status"`
		Changes       []struct {
			ID      string
			Details []struct {
				Subject, Before, After, Path, Code string
				Line                               int
				Affected                           []string
				Range                              *struct {
					Start, End struct{ Line, Character int }
				}
			}
		}
		Evidence map[string]struct {
			Path string
			Line int
		}
	}
	if err := json.Unmarshal(result, &output); err != nil {
		t.Fatal(err)
	}
	if output.FormatVersion != 1 || output.Status != "application_source_preview" || len(output.Changes) != 2 {
		t.Fatalf("unexpected report: %s", result)
	}
	first := output.Changes[0]
	if first.ID != "wire-contract" || len(first.Details) != 1 {
		t.Fatalf("unexpected contract change: %+v", first)
	}
	detail := first.Details[0]
	if !strings.Contains(detail.Subject, "limit") || detail.Path != "origin/shop.luxo" || detail.Line != 2 ||
		len(detail.Affected) != 1 || detail.Affected[0] != "listOrders" {
		t.Fatalf("missing precise source or affected method: %+v", detail)
	}
	if detail.Code != "contract.default_changed" || detail.Range == nil ||
		detail.Range.Start.Line != 1 || detail.Range.Start.Character != 15 ||
		detail.Range.End.Line != 1 || detail.Range.End.Character != 20 {
		t.Fatalf("missing contract diagnostic code or UTF-16 range: %+v", detail)
	}
	found := false
	for _, evidence := range output.Evidence {
		found = found || evidence.Path == detail.Path && evidence.Line == detail.Line
	}
	if !found {
		t.Fatal("the source position is missing from the evidence index")
	}
	for _, forbidden := range []string{"do-not-export", "return limit", base, target} {
		if bytes.Contains(result, []byte(forbidden)) {
			t.Fatalf("report contains private input %q", forbidden)
		}
	}
	if again := executeChanges(t, "--base-dir", base, "--target-dir", target); !bytes.Equal(result, again) {
		t.Fatal("equivalent directory arguments changed the report")
	}
}

func TestChangesDoesNotAttributeStaleSource(t *testing.T) {
	base := changesFixture(t, true)
	target := changesFixture(t, false)
	putChangesFile(t, target, "origin/shop.luxo", `api listOrders(limit: Int = 19): Int { return limit }`)
	result := executeChanges(t, "--base-dir", base, "--target-dir", target)
	if !bytes.Contains(result, []byte("source-unverified")) || bytes.Contains(result, []byte(`"line"`)) ||
		bytes.Contains(result, []byte(`"range"`)) || bytes.Contains(result, []byte(`"code"`)) {
		t.Fatalf("stale source yielded a location: %s", result)
	}
	if !bytes.Contains(result, []byte("wire-contract")) {
		t.Fatal("the locked contract change should still be visible")
	}
}

func TestChangesRejectsStaleGeneratedModelSchema(t *testing.T) {
	const origin = "origin/shop.luxo"
	const schemaPath = "luxo.schema.json"
	const old = `model Product @noTime { id: Int @id label: String }
api getProduct(id: Int): Product { return Product.find(id: id) }`
	writeGlobalGenerationProject(t, map[string]string{"shop": old})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	stale := contractFile(t, schemaPath)
	writeCoverageFile(t, origin, strings.Replace(old, "label: String", "label: String price: Int?", 1))
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	current := t.TempDir()
	for _, path := range []string{origin, "luxo.lock", schemaPath} {
		putChangesFile(t, current, path, string(contractFile(t, path)))
	}
	executeChanges(t, "--base-dir", current, "--target-dir", current)
	writeCoverageFile(t, schemaPath, string(stale))
	expectSchemaMismatch(t, "Product.price", "--base-dir", current)
	if !bytes.Equal(contractFile(t, schemaPath), stale) || !bytes.Equal(contractFile(t, "luxo.lock"), contractFile(t, filepath.Join(current, "luxo.lock"))) {
		t.Fatal("changes rewrote the snapshot artifacts")
	}

	// A stale committed Schema must still fail when the working copy has
	// already been repaired. Neither side may fall back to disk.
	t.Chdir(current)
	runChangesGit(t, current, "init", "-q")
	good := changesRevision(t, current, "valid", "refs/heads/valid")
	updated := contractFile(t, schemaPath)
	writeCoverageFile(t, schemaPath, string(stale))
	bad := changesRevision(t, current, "stale", "refs/heads/stale")
	writeCoverageFile(t, schemaPath, string(updated))
	expectSchemaMismatch(t, "Product.price", "--from", good, "--to", bad)
	expectSchemaMismatch(t, "Product.price", "--from", bad, "--to", good)
	if !bytes.Equal(contractFile(t, schemaPath), updated) {
		t.Fatal("changes changed the working copy while reading Git revisions")
	}
}

func expectSchemaMismatch(t *testing.T, member string, args ...string) {
	t.Helper()
	cmd := newChangesCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "luxo.schema.json") ||
		!strings.Contains(err.Error(), member) || out.Len() != 0 {
		t.Fatalf("stale model Schema yielded %q / %v", out.String(), err)
	}
}

func TestChangesRejectsPartialOrConflictingInvocation(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--base-dir", filepath.Join(t.TempDir(), "missing")}, {"--to", "HEAD"}, {"--target-dir", "."}, {"--from="}, {"--from", "HEAD", "--to="},
		{"--base-dir="}, {"--base-dir", ".", "--target-dir="}, {"--from", "HEAD", "--base-dir", "."},
		{"--from", "HEAD", "--target-dir", "."}, {"--base-dir", ".", "--to", "HEAD"}, {"extra"},
	} {
		cmd := newChangesCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || out.Len() != 0 {
			t.Fatalf("invalid invocation %v yielded %q / %v", args, out.String(), err)
		}
	}
}

func TestChangesReadsGitObjectsWithoutSwitchingOrWriting(t *testing.T) {
	dir := changesFixture(t, true)
	foreignIndex := filepath.Join(t.TempDir(), "outer-index")
	t.Setenv("GIT_INDEX_FILE", foreignIndex)
	runChangesGit(t, dir, "init", "-q")
	base := changesRevision(t, dir, "baseline", "refs/heads/base")
	if _, err := os.Stat(foreignIndex); !os.IsNotExist(err) {
		t.Fatalf("fixture touched the inherited index: %v", err)
	}
	target := changesFixture(t, false)
	for _, file := range []string{"origin/shop.luxo", "luxo.lock", "luxo.schema.json"} {
		data, err := os.ReadFile(filepath.Join(target, file))
		if err != nil {
			t.Fatal(err)
		}
		putChangesFile(t, dir, file, string(data))
	}
	candidate := changesRevision(t, dir, "candidate", "refs/heads/candidate")
	gitInfo := runChangesGit(t, dir, "status", "--porcelain")
	t.Chdir(dir)
	gitReport := executeChanges(t, "--from", "base", "--to", "candidate")
	worktreeReport := executeChanges(t, "--from", "base")
	if !bytes.Contains(gitReport, []byte(base)) || !bytes.Contains(gitReport, []byte(candidate)) ||
		!bytes.Contains(worktreeReport, []byte(base)) || bytes.Contains(worktreeReport, []byte(candidate)) {
		t.Fatalf("incorrect Git and worktree snapshot identity")
	}
	if !bytes.Contains(gitReport, []byte("wire-contract")) || runChangesGit(t, dir, "status", "--porcelain") != gitInfo {
		t.Fatal("comparison changed the worktree or missed the contract")
	}
}

func changesFixture(t *testing.T, withDefault bool) string {
	t.Helper()
	dir := t.TempDir()
	decl := "limit: Int"
	missing, flag := "", ""
	if withDefault {
		decl += " = 20"
		missing = `,"missing":{"default":"20"}`
		flag = `,"hasDefault":true`
	}
	putChangesFile(t, dir, "luxo.lock", `{"version":3,"next_api_id":2,"models":{},"apis":{"listOrders":{"id":1,"service":"shop","access":"public","mode":"unary","next":2,"params":{"limit":{"id":1,"type":"Int"`+missing+`}},"result":"Int"}}}`)
	putChangesFile(t, dir, "luxo.schema.json", `{"models":{},"apis":{"listOrders":{"id":1,"name":"listOrders","module":"shop","internal":false,"returnType":"Int","params":[{"id":1,"name":"limit","type":"Int","typeName":"Int"`+flag+`}]}}}`)
	putChangesFile(t, dir, "origin/shop.luxo", "// do-not-export\napi listOrders("+decl+"): Int { return limit }")
	putChangesFile(t, dir, ".env", "SECRET=do-not-export")
	return dir
}

func putChangesFile(t *testing.T, dir, file, content string) {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func executeChanges(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := newChangesCommand()
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("changes %v: %v (%s)", args, err, stderr.String())
	}
	return out.Bytes()
}

func changesRevision(t *testing.T, dir, message, ref string) string {
	t.Helper()
	runChangesGit(t, dir, "add", "origin", "luxo.lock", "luxo.schema.json")
	tree := runChangesGit(t, dir, "write-tree")
	hash := runChangesGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
		"commit-tree", "--no-gpg-sign", tree, "-m", message)
	runChangesGit(t, dir, "update-ref", ref, hash)
	return hash
}

func runChangesGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := changes.LocalGitCommand(t.Context(), dir, append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func TestChangesReportsDotPrefixedSourceUsedByGeneration(t *testing.T) {
	const sourcePath = "origin/shop/.count.luxo"
	base, target := t.TempDir(), t.TempDir()
	for _, sample := range []struct{ dir, value string }{{base, "1"}, {target, "2"}} {
		putChangesFile(t, sample.dir, "go.mod", "module example\n\ngo 1.27.4\n")
		putChangesFile(t, sample.dir, sourcePath, "api readCount(): Int { return "+sample.value+" }\n")
		t.Chdir(sample.dir)
		if err := runGen(nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	putChangesFile(t, target, "origin/.scratch/nested/private.luxo", "ignored nested module")
	putChangesFile(t, target, "origin/shop/.fixture.txt", "ignored non-source file")
	putChangesFile(t, target, "service/shop/.scratch/private.go", "ignored hidden service directory")
	result := executeChanges(t, "--base-dir", base, "--target-dir", target)
	var report changes.Report
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	versions := report.Sources["application"]
	if versions.Baseline.Digest == versions.Target.Digest {
		t.Fatal("compiler input change did not affect the snapshot")
	}
	detail := checkSourceAndBehavior(t, report, sourcePath, "api:shop/readCount")
	if detail.Before != "return 1" || detail.After != "return 2" || !slices.Equal(detail.Affected, []string{"api:shop/readCount"}) {
		t.Fatalf("unexpected API behavior: %+v", detail)
	}
}

func checkSourceAndBehavior(t *testing.T, report changes.Report, path, subject string) changes.Detail {
	t.Helper()
	if len(report.Changes) != 2 {
		t.Fatalf("expected one source and one behavior change: %+v", report.Changes)
	}
	source, behavior := report.Changes[0], report.Changes[1]
	if source.ID != "implementation" || len(source.Details) != 1 || source.Details[0].Subject != path ||
		behavior.ID != "behavior" || len(behavior.Details) != 1 {
		t.Fatalf("wrong scope for %s: %+v", path, report.Changes)
	}
	detail := behavior.Details[0]
	if detail.Subject != subject || detail.Code != "behavior.changed" || detail.Path != path || detail.Line != 1 {
		t.Fatalf("wrong behavior for %s: %+v", subject, detail)
	}
	return detail
}

func TestChangesReportsDotPrefixedModuleInDirectoriesAndGit(t *testing.T) {
	const path = "origin/.draft/preview.luxo"
	dir := changesFixture(t, true)
	t.Chdir(dir)
	runChangesGit(t, dir, "init", "-q")
	changesRevision(t, dir, "baseline", "refs/heads/base")
	putChangesFile(t, dir, path, "fn preview(): Int { return 1 }\n")
	files, err := findSchemaFiles()
	if err != nil || !slices.Contains(files, path) {
		t.Fatalf("expected compiler input %s in %v, got %v", path, files, err)
	}
	changesRevision(t, dir, "candidate", "refs/heads/candidate")
	for _, args := range [][]string{{"--from", "base"}, {"--from", "base", "--to", "candidate"}} {
		var report changes.Report
		if err := json.Unmarshal(executeChanges(t, args...), &report); err != nil {
			t.Fatal(err)
		}
		detail := checkSourceAndBehavior(t, report, path, "fn:.draft/preview")
		if detail.Before != "无" || detail.After != "return 1" || len(detail.Affected) != 0 {
			t.Errorf("changes %v reported unexpected behavior: %+v", args, detail)
		}
	}
}
