package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
	runChangesGit(t, dir, "init", "-q")
	base := changesRevision(t, dir, "baseline", "refs/heads/base")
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
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null"}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, output)
	}
	return strings.TrimSpace(string(output))
}
