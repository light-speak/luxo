package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/compilerdiag"
)

const checkAPI = "api listOrders(limit: Int = 20): Int { return limit }"
const checkPath = "origin/shop/api.luxo"

func invokeCheck(t *testing.T, out io.Writer, args ...string) error {
	t.Helper()
	cmd := newCheckCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetOut(out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return cmd.ExecuteContext(t.Context())
}

func checkJSON(t *testing.T, success bool, args ...string) checkReport {
	t.Helper()
	var output bytes.Buffer
	err := invokeCheck(t, &output, append([]string{"--json"}, args...)...)
	var report checkReport
	if (err == nil) != success || json.Unmarshal(output.Bytes(), &report) != nil || report.OK != success || report.FormatVersion != 1 || report.Diagnostics == nil {
		t.Fatalf("invalid check %q (%v): %s", args, err, output.String())
	}
	return report
}
func checkIssue(t *testing.T, report checkReport, code string) compilerdiag.Issue {
	t.Helper()
	for _, issue := range report.Diagnostics {
		if issue.Code == code {
			return issue
		}
	}
	t.Fatalf("missing %s in %+v", code, report)
	return compilerdiag.Issue{}
}

func TestCheckSourceOnlyAndWarnings(t *testing.T) {
	if cmd, _, err := rootCmd.Find([]string{"check"}); err != nil || cmd == rootCmd {
		t.Fatal("check not registered")
	}
	enterCacheGenerationScratch(t)
	checkIssue(t, checkJSON(t, false), "project.source")
	writeCoverageFile(t, checkPath, checkAPI)
	report := checkJSON(t, true)
	if report.Contract != "absent" || len(report.Diagnostics) != 0 {
		t.Fatal(report)
	}
	writeCoverageFile(t, checkPath, "api number(): Int { val unused = 3 return 1 }")
	issue := checkIssue(t, checkJSON(t, true), "semantic.unused_variable")
	if issue.Severity != "warning" || issue.File != checkPath {
		t.Fatal(issue)
	}
	var output bytes.Buffer
	if err := invokeCheck(t, &output); err != nil || !strings.Contains(output.String(), "unused") || !strings.Contains(output.String(), "no baseline") {
		t.Fatal(err, output.String())
	}
	files, err := os.ReadDir(".")
	if err != nil || len(files) != 1 || files[0].Name() != "origin" {
		t.Fatal("check wrote project artifacts", err, files)
	}
}

func TestCheckCollectsLocationsWithoutPartialContracts(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, checkPath, "// example\r\napi listOrders(limit： Int): Int { return limit }")
	writeCoverageFile(t, "origin/shop/helper.luxo", "fn other(")
	writeCoverageFile(t, "luxo.lock", "broken")
	report := checkJSON(t, false)
	d := checkIssue(t, report, "lexer.fullwidth")
	if report.Contract != "skipped" || d.Fix == nil || d.Fix.NewText != ":" || d.Range.Start.Line != 1 || d.Range.Start.Character != 20 {
		t.Fatal(report)
	}
	if !slices.ContainsFunc(report.Diagnostics, func(d compilerdiag.Issue) bool {
		return d.Code == "parser.syntax" && strings.HasSuffix(d.File, "helper.luxo")
	}) {
		t.Fatal(report)
	}
	var out bytes.Buffer
	if invokeCheck(t, &out) == nil || !strings.Contains(out.String(), checkPath+":2:21") || !strings.Contains(out.String(), "Replace") {
		t.Fatal(out.String())
	}
	writeCoverageFile(t, checkPath, "api search(): Int {return missing}")
	writeCoverageFile(t, "origin/shop/helper.luxo", "fn other(): Int {return bad}")
	report = checkJSON(t, false)
	if len(report.Diagnostics) != 2 || report.Diagnostics[0].File != checkPath || report.Diagnostics[0].Code != "semantic.undefined_name" {
		t.Fatal(report)
	}
	writeCoverageFile(t, "luxo.cache.json", "[")
	checkIssue(t, checkJSON(t, false), "project.cache_policy")
}

func TestCheckProtectsBothBaselines(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": checkAPI})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	old := contractFile(t, "luxo.lock")
	writeCoverageFile(t, "protected.lock", string(old))
	report := checkJSON(t, true, "--base-lock", "protected.lock")
	if report.Contract != "checked" || len(report.Diagnostics) != 0 {
		t.Fatal(report)
	}
	var good bytes.Buffer
	if err := invokeCheck(t, &good); err != nil || !strings.Contains(good.String(), "checked") {
		t.Fatal(err, good.String())
	}
	writeCoverageFile(t, checkPath, strings.Replace(checkAPI, " = 20", "", 1))
	report = checkJSON(t, false)
	d := checkIssue(t, report, "contract.default_changed")
	if report.Contract != "checked" || d.File != checkPath || d.Range.Start.Character != 15 || d.Fix != nil || d.Change == nil || d.Change.After != "required" || !slices.Equal(d.Change.Affected, []string{"listOrders"}) {
		t.Fatalf("unusable change %+v", d)
	}
	if !bytes.Equal(contractFile(t, "luxo.lock"), old) {
		t.Fatal("check replaced the lock")
	}
	var out bytes.Buffer
	if invokeCheck(t, &out) == nil || !strings.Contains(out.String(), "listOrders.limit") || !strings.Contains(out.String(), "required") {
		t.Fatal(out.String())
	}
	setGenerationFlag(t, "allow-breaking", "true")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	checkJSON(t, true)
	d = checkIssue(t, checkJSON(t, false, "--base-lock", "protected.lock"), "contract.default_changed")
	if d.Change.Baseline != "protected" {
		t.Fatal(d)
	}
	writeCoverageFile(t, "luxo.lock", `{"version":2}`)
	checkIssue(t, checkJSON(t, false, "--base-lock", "protected.lock"), "contract.lock")
	if string(contractFile(t, "luxo.lock")) != `{"version":2}` {
		t.Fatal("old lock overwritten")
	}
}

func TestCheckRejectsBrokenInputs(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, checkPath, checkAPI)
	for _, p := range []string{"", "missing.lock", "   "} {
		checkIssue(t, checkJSON(t, false, "--base-lock", p), "contract.baseline")
	}
	if err := invokeCheck(t, io.Discard, "unused"); err == nil {
		t.Fatal("extra argument")
	}
	if err := invokeCheck(t, checkFailWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := invokeCheck(t, checkFailWriter{}, "--json"); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", filepath.FromSlash("origin/shop/unreadable.luxo")); err != nil {
		t.Skip(err)
	}
	checkIssue(t, checkJSON(t, false), "project.read")
}

type checkFailWriter struct{}

func (checkFailWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestLintUsesReadOnlyCheck(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"lint"})
	if err != nil || cmd.Name() != "check" {
		t.Fatalf("lint must use the same checker: %s %v", cmd.Name(), err)
	}
	writeGlobalGenerationProject(t, map[string]string{"shop/api": "api verify(allowed: Boolean): Boolean { return allowed ?: throw error.Conflict }"})
	before := addProjectSnapshot(t)
	issue := checkIssue(t, checkJSON(t, false), "semantic.removed_boolean_elvis_guard")
	if issue.Fix != nil || !strings.Contains(issue.Message, "if !allowed") {
		t.Fatalf("ambiguous guard was auto-fixed: %+v", issue)
	}
	assertAddProjectSnapshot(t, before)
}

func TestCheckLocalBaselineOnce(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": checkAPI})
	for _, name := range []string{"luxo.lock", "./luxo.lock"} {
		checkIssue(t, checkJSON(t, false, "--base-lock", name), "contract.baseline")
	}
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, checkPath, strings.Replace(checkAPI, " = 20", "", 1))
	for _, name := range []string{"luxo.lock", "./luxo.lock"} {
		report := checkJSON(t, false, "--base-lock", name)
		if len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "contract.default_changed" || report.Protected != name {
			t.Errorf("%s: %+v", name, report)
		}
	}
}

func TestCheckProtectsNumberingWithoutLocalLock(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": checkAPI})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const protected = "protected.lock"
	if err := os.Rename("luxo.lock", protected); err != nil {
		t.Fatal(err)
	}
	before := contractFile(t, protected)
	report := checkJSON(t, false, "--base-lock", protected)
	d := checkIssue(t, report, "contract.numbering")
	if !strings.Contains(d.Message, "counter went backwards") {
		t.Fatal(d)
	}
	setGenerationFlag(t, "base-lock", protected)
	if err := runGen(nil, nil); err == nil || !strings.Contains(err.Error(), "counter went backwards") {
		t.Fatalf("protected generation disagreed: %v", err)
	}
	if _, err := os.Stat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed check or generation published a local lock: %v", err)
	}
	if !bytes.Equal(contractFile(t, protected), before) {
		t.Fatal("the protected lock changed")
	}
}
