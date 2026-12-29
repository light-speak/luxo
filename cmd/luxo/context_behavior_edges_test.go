package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
	"github.com/spf13/cobra"
)

func TestContextBehaviorIsOptional(t *testing.T) {
	cmd := &cobra.Command{}
	if n := testing.AllocsPerRun(100, func() {
		if _, enabled, err := contextBehaviorInput(cmd); enabled || err != nil {
			t.Fatalf("ordinary lookup started behavior analysis: %v", err)
		}
	}); n != 0 {
		t.Fatalf("optional flag lookup allocated %g times", n)
	}
	cmd = newContextCommand()
	if err := cmd.ParseFlags([]string{"--behavior=false", "--from", "HEAD"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := contextBehaviorInput(cmd); err == nil {
		t.Fatal("snapshot input accepted with behavior explicitly disabled")
	}
}

func TestContextBehaviorSourceProvenance(t *testing.T) {
	traceProject(t)
	writeCoverageFile(t, "luxo.lock", "older lock is irrelevant to source analysis")
	writeCoverageFile(t, "luxo.schema.json", "older schema")
	text := queryBehavior(t, "Task.status")
	var report changes.BehaviorInspection
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if report.Format != 1 || report.Scope != "static-source" || !report.LockPresent ||
		report.Source.Ref == "" || !strings.HasPrefix(report.Source.Digest, "sha256:") || report.Source.Commit != "" ||
		len(report.Limitations) == 0 || report.Behavior == nil {
		t.Fatalf("missing source provenance or scope: %+v", report)
	}
}

func TestContextBehaviorHistoricalInputs(t *testing.T) {
	traceProject(t)
	writeCoverageFile(t, "luxo.lock", "{}")
	writeCoverageFile(t, "luxo.schema.json", "{}")
	runChangesGit(t, ".", "init", "-q")
	runChangesGit(t, ".", "add", "migrations")
	commit := changesRevision(t, ".", "source-baseline", "refs/heads/base")
	writeCoverageFile(t, "baseline/origin/task.luxo", traceTasks)
	writeCoverageFile(t, "baseline/migrations/002.sql", "-- ====== UP ======\nALTER TABLE tasks ALTER COLUMN status SET NOT NULL;")
	writeCoverageFile(t, "origin/task.luxo", "api currentOnly(): Int { return true }")
	writeCoverageFile(t, "migrations/001.sql", "-- ====== UP ======\nCREATE TABLE unrelated (status text);")
	before := addProjectSnapshot(t)
	for _, fixture := range []struct {
		flag, value, ref, commit, migration string
	}{
		{"--from", "base", "base", commit, "migrations/001.sql"},
		{"--base-dir", "baseline", "baseline", "", "migrations/002.sql"},
	} {
		text := queryBehavior(t, "Task.status", fixture.flag, fixture.value)
		var report changes.BehaviorInspection
		if err := json.Unmarshal([]byte(text), &report); err != nil {
			t.Fatal(err)
		}
		if report.Source.Ref != fixture.ref || report.Source.Commit != fixture.commit || !strings.Contains(text, fixture.migration) ||
			strings.Contains(text, "currentOnly") {
			t.Fatalf("wrong source for %s: %s", fixture.flag, text)
		}
	}
	assertAddProjectSnapshot(t, before)
}

func TestContextBehaviorFlagAndSelectionErrors(t *testing.T) {
	traceProject(t)
	writeCoverageFile(t, "origin/audit.luxo", "on TaskCompleted { e -> val actor = e.userId }")
	for _, sample := range []struct {
		args []string
		want string
	}{
		{[]string{"--from", "HEAD"}, "requires --behavior"},
		{[]string{"--base-dir", "."}, "requires --behavior"},
		{[]string{"--behavior", "--base-dir", ".", "--from", "HEAD"}, "choose --from or --base-dir"},
		{[]string{"--behavior", "--base-dir", " "}, "non-empty"},
		{[]string{"--behavior", "--from="}, "non-empty"},
		{[]string{"--behavior", "--base-lock", "old.lock"}, "--base-lock"},
		{[]string{"--behavior", "Unknown.field"}, "unknown behavior subject"},
		{[]string{"--behavior", "on:TaskCompleted"}, "ambiguous"},
	} {
		assertBehaviorError(t, sample.want, sample.args...)
	}
	writeCoverageFile(t, "origin/task.luxo", "api broken(): Int { return true }")
	assertBehaviorError(t, "source analysis failed", "--behavior")
}

func assertBehaviorError(t *testing.T, want string, args ...string) {
	t.Helper()
	cmd := newContextCommand()
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), want) || out.Len() != 0 {
		t.Fatalf("context %v error = %v, out = %q, want %q and no JSON", args, err, out.String(), want)
	}
}
