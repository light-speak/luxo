package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/spf13/cobra"
)

func TestDeployEmptyModulesRejectExistingGeneratedArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name, target, artifact string
		customizeChart         bool
	}{
		{"compose", "compose", "Dockerfile", false},
		{"helm", "helm", "deploy/helm/Chart.yaml", false},
		{"customized Helm metadata", "helm", "deploy/helm/templates/module-", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			if _, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) }); err != nil {
				t.Fatal(err)
			}
			for _, module := range []string{"user", "post"} {
				if err := os.Remove(filepath.Join("origin", module+".luxo")); err != nil {
					t.Fatal(err)
				}
			}
			writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
			if tc.customizeChart {
				writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: customized\nversion: 0.1.0\n")
				writeCoverageFile(t, "deploy/helm/values.yaml", "# deployment-specific values\n")
				writeCoverageFile(t, "deploy/helm/values.schema.json", "{}\n")
			}
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) })
			if err == nil || !strings.Contains(err.Error(), "stale") || !strings.Contains(err.Error(), tc.artifact) || output != "" {
				t.Fatalf("existing deployment was reported as current: %v, output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployEmptyModulesKeepsHandwrittenArtifacts(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	writeCoverageFile(t, "Dockerfile", "FROM scratch\n")
	writeCoverageFile(t, "docker-compose.yml", "services: {}\n")
	writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: handwritten\nversion: 0.1.0\n")
	writeCoverageFile(t, "deploy/helm/values.yaml", "retries: 3\n")
	writeCoverageFile(t, "deploy/helm/values.schema.json", "{}\n")
	const marker = codegen.HelmGeneratedFileComment + "\n"
	writeCoverageFile(t, "deploy/helm/templates/other.yaml", marker)
	writeCoverageFile(t, "deploy/helm/templates/module-custom-job.yaml", marker)
	writeCoverageFile(t, "deploy/helm/templates/module-custom-service.yaml", "# handwritten\n"+marker)
	before := addProjectSnapshot(t)
	for _, target := range []string{"compose", "helm"} {
		output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
		if err != nil || !strings.Contains(output, "No modules found") {
			t.Fatalf("%s rejected handwritten deployment inputs: %v, output=%q", target, err, output)
		}
		assertAddProjectSnapshot(t, before)
	}
}

func TestDeployComposeEmptyPlanHonorsCancellation(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	before := addProjectSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checkpoint := &cliTestCheckpoint{Context: ctx, at: 3, reached: cancel}
	output, err := captureCLIResponse(t, func() error { return runDeployComposeContext(checkpoint) })
	if !errors.Is(err, context.Canceled) || output != "" {
		t.Fatalf("canceled empty plan: checks=%d error=%v output=%q", checkpoint.checks, err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployEmptyModulesReportsUninspectableArtifacts(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	for _, tc := range []struct{ target, path string }{
		{"compose", "docker-compose.yml"},
		{"helm", "deploy/helm/templates/module-retired-service.yaml"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
			writeCoverageFile(t, tc.path, codegen.HelmGeneratedFileComment+"\r\n")
			before := addProjectSnapshot(t)
			t.Run("denied", func(t *testing.T) {
				restrictCoveragePath(t, filepath.FromSlash(tc.path), 0000)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) })
				if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), filepath.Base(tc.path)) || output != "" {
					t.Fatalf("artifact observation failure was lost: %v, output=%q", err, output)
				}
			})
			assertAddProjectSnapshot(t, before)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) })
			if err == nil || !strings.Contains(err.Error(), "stale") || output != "" {
				t.Fatalf("CRLF generation header was not recognized: %v, output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployEmptyModulesRejectsNonRegularOutputs(t *testing.T) {
	for _, tc := range []struct{ target, path, note, errorText string }{
		{"compose", "Dockerfile", "Dockerfile/notes", "regular file"},
		{"helm", "deploy/helm/Chart.yaml", "deploy/helm/Chart.yaml/notes", "regular file"},
		{"helm", "deploy/helm/templates", "deploy/helm/templates", "real directory"},
	} {
		t.Run(tc.target+"/"+filepath.Base(tc.path), func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
			writeCoverageFile(t, tc.note, "keep these notes")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) })
			if err == nil || !strings.Contains(err.Error(), tc.errorText) || !strings.Contains(err.Error(), filepath.Base(tc.path)) || output != "" {
				t.Fatalf("nonregular deployment path was accepted: %v, output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployEmptyModulesHelmDetectsGeneratedGateway(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	const artifact = "deploy/helm/templates/gateway-service.yaml"
	writeCoverageFile(t, artifact, codegen.HelmGeneratedFileComment+"\n")
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeployHelm(context.Background()) })
	if err == nil || !strings.Contains(err.Error(), "stale") || !strings.Contains(err.Error(), artifact) || output != "" {
		t.Fatalf("existing gateway artifact was reported as current: %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output, err = captureCLIResponse(t, func() error { return runDeployHelm(ctx) })
	if !errors.Is(err, context.Canceled) || output != "" {
		t.Fatalf("canceled deployment was reported as current: %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeRejectsDifferentPlanningDirectory(t *testing.T) {
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(original); err != nil {
			t.Error(err)
		}
	})
	prepareDeployProject(t, "example.com/original-project")
	project, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	beforeProject := addProjectSnapshot(t)
	prepareDeployProject(t, "example.com/planning-project")
	other, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	beforeOther := addProjectSnapshot(t)
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	checkpoint := &cliTestCheckpoint{Context: t.Context(), at: 2, reached: func() {
		if err := os.Chdir(other); err != nil {
			t.Fatal(err)
		}
	}}
	_, err = captureCLIResponse(t, func() error { return runDeployComposeContext(checkpoint) })
	if err == nil || !strings.Contains(err.Error(), "generation project changed") || checkpoint.checks != 2 {
		t.Fatalf("Compose admitted a different planning directory: checks=%d, error=%v", checkpoint.checks, err)
	}
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, beforeProject)
	if err := os.Chdir(other); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, beforeOther)
}

func TestDeployComposeProtectsLocalEnvironmentFiles(t *testing.T) {
	const rootIgnore = ".dockerignore"
	const specificIgnore = "Dockerfile.dockerignore"
	const exclusions = ".env\n.env.local\n"
	const priorRules = "# Existing project rules\n.cache/\n"
	for _, test := range []struct {
		name, existing, effective string
	}{
		{"default", "", rootIgnore},
		{"root rules", rootIgnore, rootIgnore},
		{"Dockerfile-specific rules", specificIgnore, specificIgnore},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			if test.existing != "" {
				writeCoverageFile(t, test.existing, priorRules+exclusions)
			}
			if test.effective == specificIgnore {
				writeCoverageFile(t, rootIgnore, "# Used by other Dockerfiles\n")
			}
			var first []byte
			for range 2 {
				if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(test.effective)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasSuffix(string(data), exclusions) {
					t.Errorf("%s lacks final environment exclusions: %q", test.effective, data)
				}
				if test.existing != "" && string(data) != priorRules+exclusions {
					t.Errorf("%s changed existing rules: %q", test.effective, data)
				}
				if first != nil && string(data) != string(first) {
					t.Errorf("repeat deployment changed ignore rules: %q", data)
				}
				first = data
			}
			if test.effective == specificIgnore {
				assertDeployArtifactContains(t, rootIgnore, "# Used by other Dockerfiles\n")
			}
		})
	}
}

func TestDeployComposeReportsRequiredRulesWithoutEditingExistingIgnore(t *testing.T) {
	for _, path := range []string{composeDockerIgnore, composeDockerfileIgnore} {
		t.Run(path, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
			writeCoverageFile(t, path, "# The project owns these rules\ncache/\n")
			writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
			writeCoverageFile(t, composeYAML, "services: {}\n")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, runDeployCompose)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), ".env.local") || output != "" {
				t.Fatalf("missing rules diagnostic: error=%v output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposePreservesAnEditedNewIgnoreOnRollback(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
	const userRules = "# Project rules\n" + composeEnvironmentRules
	before := addProjectSnapshot(t)
	before[composeDockerIgnore] = "file:" + userRules
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{
			Dockerfile: []byte("FROM alpine\n"), DockerCompose: []byte("services: {}\n"),
		})
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil || entry.Path != composeYAML {
				return err
			}
			return root.WriteFile(composeDockerIgnore, []byte(userRules), 0644)
		})
	})
	if !errors.Is(err, errComposeIgnoreChanged) {
		t.Fatalf("edited ignore publication returned %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeNewIgnoreDoesNotReplaceAnEditorSave(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
	const userRules = "# Saved by the project owner\n" + composeEnvironmentRules
	before := addProjectSnapshot(t)
	before[composeDockerIgnore] = "file:" + userRules
	applied := 0
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{})
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			applied++
			if entry.Path == composeDockerIgnore {
				writeCoverageFile(t, composeDockerIgnore, userRules)
			}
			return applyGenerationEntry(root, transaction, entry)
		})
	})
	if !errors.Is(err, os.ErrExist) || applied != 1 {
		t.Fatalf("colliding ignore: applied=%d error=%v", applied, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeKeepsAlreadyCurrentOutputs(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	paths := [...]string{composeDockerfile, composeYAML}
	var previous [len(paths)]os.FileInfo
	for index, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		previous[index] = info
	}
	before := addProjectSnapshot(t)
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	for index, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !os.SameFile(previous[index], info) || !info.ModTime().Equal(previous[index].ModTime()) {
			t.Fatalf("identical output was replaced: %s, %v", path, err)
		}
	}
}

func TestDeployComposePublishesCompleteSetWhenOneOutputChanges(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	// Root.Lstat captures the file identity immediately on Windows.
	root := openPublicationTestRoot(t)
	dockerfile, err := root.Lstat(composeDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	yaml, err := os.ReadFile(composeYAML)
	if err != nil {
		t.Fatal(err)
	}
	yaml[0] ^= 1
	writeCoverageFile(t, composeYAML, string(yaml))
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	current, err := root.Lstat(composeDockerfile)
	if err != nil || os.SameFile(dockerfile, current) {
		t.Fatalf("changed publication did not replace the complete set: %v", err)
	}
}

func TestDeployComposeRetainedOutputRechecksObservedFile(t *testing.T) {
	for _, variant := range []string{"new inode", "new contents"} {
		t.Run(variant, func(t *testing.T) {
			t.Chdir(t.TempDir())
			const generated = "FROM scratch\n"
			writeCoverageFile(t, composeDockerfile, generated)
			root, err := os.OpenRoot(".")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := root.Close(); err != nil {
					t.Error(err)
				}
			})
			output := composeOutputObservation{path: composeDockerfile, data: []byte(generated)}
			if same, err := output.observe(root); err != nil || !same {
				t.Fatalf("initial observation: %v %v", same, err)
			}
			switch variant {
			case "new inode":
				writeCoverageFile(t, "other", generated)
				if err := os.Rename("other", composeDockerfile); err != nil {
					t.Fatal(err)
				}
			case "new contents":
				writeCoverageFile(t, composeDockerfile, "FROM example\n")
				stamp := output.info.ModTime()
				if err := os.Chtimes(composeDockerfile, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			if err := output.revalidate(root); !errors.Is(err, errComposeOutputChanged) {
				t.Fatalf("changed output accepted: %v", err)
			}
		})
	}
}

func TestDeployComposeRetainedIgnoreRechecksEnvironmentRules(t *testing.T) {
	t.Chdir(t.TempDir())
	writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	snapshot, update, err := planComposeIgnore(root)
	if err != nil || update != nil {
		t.Fatalf("expected current ignore rules: update=%q error=%v", update, err)
	}
	writeCoverageFile(t, composeDockerIgnore, strings.ReplaceAll(composeEnvironmentRules, ".env", ".ENV"))
	stamp := snapshot.info.ModTime()
	if err := os.Chtimes(composeDockerIgnore, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.revalidate(root); err != nil {
		t.Fatalf("fixture changed metadata: %v", err)
	}
	if err := snapshot.revalidateRetained(root); err == nil {
		t.Fatal("changed ignore rules were accepted")
	}
}

func TestDeployComposeRetainedOutputsHonorCancellation(t *testing.T) {
	for _, phase := range []struct {
		name  string
		check int
	}{
		{name: "before observations", check: 1},
		{name: "before writable confirmation", check: 3},
		{name: "before directory confirmation", check: 5},
		{name: "before ignore confirmation", check: 6},
		{name: "before reporting success", check: 7},
	} {
		t.Run(phase.name, func(t *testing.T) {
			deploy := prepareRetainedComposeOutputs(t)
			before := addProjectSnapshot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkpoint := &cliTestCheckpoint{Context: ctx, at: phase.check, reached: cancel}
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				journal, err := prepareComposePublication(checkpoint, root, deploy)
				if journal.transaction != nil {
					t.Fatal("canceled retention began a transaction")
				}
				return err
			})
			if !errors.Is(err, context.Canceled) || checkpoint.checks != phase.check {
				t.Fatalf("cancellation at check %d: got %d checks, %v", phase.check, checkpoint.checks, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeRetainedOutputsRejectAliasedDestinations(t *testing.T) {
	deploy := prepareRetainedComposeOutputs(t)
	if err := os.Remove(composeYAML); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(composeDockerfile, composeYAML); err != nil {
		t.Fatal(err)
	}
	deploy.DockerCompose = deploy.Dockerfile
	before := addProjectSnapshot(t)
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		_, err := prepareComposePublication(t.Context(), root, deploy)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "aliases an existing destination") {
		t.Fatalf("aliased destinations accepted: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeCurrentIgnoreAllowsFirstPublication(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{composeDockerfile, composeYAML} {
		if data, err := os.ReadFile(path); err != nil || len(data) == 0 {
			t.Fatalf("first publication left %s empty: %v", path, err)
		}
	}
}

func TestDeployComposeRechecksRetainedIgnoreBeforePublishingChanges(t *testing.T) {
	for _, reason := range []string{"removed", "canceled"} {
		t.Run(reason, func(t *testing.T) {
			deploy := prepareRetainedComposeOutputs(t)
			deploy.Dockerfile = append(deploy.Dockerfile, '\n')
			before := addProjectSnapshot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				journal, err := prepareComposePublication(ctx, root, deploy)
				if err != nil {
					t.Fatal(err)
				}
				if reason == "removed" {
					if err := os.Remove(composeDockerIgnore); err != nil {
						t.Fatal(err)
					}
					delete(before, composeDockerIgnore)
				} else {
					cancel()
				}
				return commitGenerationPublication(ctx, root, journal, applyGenerationEntry)
			})
			if reason == "removed" {
				if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), composeDockerIgnore) {
					t.Fatalf("missing retained ignore returned %v", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled publication returned %v", err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeRejectsChangedIgnoreAtCommit(t *testing.T) {
	for _, test := range []struct {
		name, editPath, editText string
		haveIgnore               bool
	}{
		{"retained rules", composeDockerIgnore, "local-cache/\n", true},
		{"retained precedence", composeDockerfileIgnore, composeEnvironmentRules, true},
		{"newly installed ignore replaced", composeDockerIgnore, composeEnvironmentRules, false},
		{"newly installed precedence", composeDockerfileIgnore, composeEnvironmentRules, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if test.haveIgnore {
				writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
			}
			writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
			writeCoverageFile(t, composeYAML, "services: {}\n")
			before := addProjectSnapshot(t)
			before[test.editPath] = "file:" + test.editText
			if !test.haveIgnore && test.editPath == composeDockerfileIgnore {
				before[composeDockerIgnore] = "file:" + composeEnvironmentRules
			}
			deploy := &codegen.DeployFiles{
				Dockerfile:    []byte("FROM alpine\n"),
				DockerCompose: []byte("services: {app: {}}\n"),
			}
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				journal, err := prepareComposePublication(t.Context(), root, deploy)
				if err != nil {
					return err
				}
				return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
					if err := applyGenerationEntry(root, transaction, entry); err != nil || entry.Path != composeYAML {
						return err
					}
					writeCoverageFile(t, "editor-save", test.editText)
					return root.Rename("editor-save", test.editPath)
				})
			})
			if err == nil || !strings.Contains(err.Error(), "Docker ignore") {
				t.Fatalf("changed ignore reached commit: %v", err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeRequiresAppliedIgnoreWitness(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	snapshot := composeIgnoreSnapshot{path: composeDockerIgnore}
	rules := []byte(composeEnvironmentRules)
	journal := generationJournal{
		transaction: &generationTransaction{path: "private"},
		Entries:     []generationEntry{{Path: composeDockerfile, Stage: ".luxo-stage-dockerfile"}},
	}
	if err := snapshot.revalidateApplied(root, rules, journal); err == nil ||
		!strings.Contains(err.Error(), "missing from publication journal") {
		t.Fatalf("missing ignore record: %v", err)
	}
	journal.Entries = append(journal.Entries, generationEntry{Path: composeDockerIgnore, Stage: ".luxo-stage-ignore"})
	if err := snapshot.revalidateApplied(root, rules, journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing private ignore anchor: %v", err)
	}
}

func TestDeployComposeRetainedOutputsRejectFinalChanges(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		checkpoint int
		edit       func(t *testing.T)
		want       string
	}{
		{"output", 5, func(t *testing.T) {
			writeCoverageFile(t, composeYAML, "services: {new: {}}\n")
		}, errComposeOutputChanged.Error()},
		{"output during ignore check", 6, func(t *testing.T) {
			writeCoverageFile(t, composeYAML, "services: {new: {}}\n")
		}, errComposeOutputChanged.Error()},
		{"ignore precedence", 5, func(t *testing.T) {
			writeCoverageFile(t, composeDockerfileIgnore, "not a protected build context\n")
		}, "effective Docker ignore file changed"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			deploy := prepareRetainedComposeOutputs(t)
			previous, err := os.Lstat(composeDockerfile)
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := &cliTestCheckpoint{
				Context: t.Context(), at: scenario.checkpoint, reached: func() { scenario.edit(t) },
			}
			err = withGenerationProject(t.Context(), func(root *os.Root) error {
				journal, err := prepareComposePublication(checkpoint, root, deploy)
				if journal.transaction != nil {
					t.Fatal("concurrent change began a transaction")
				}
				return err
			})
			if err == nil || !strings.Contains(err.Error(), scenario.want) {
				t.Fatalf("concurrent change accepted: %v", err)
			}
			current, err := os.Lstat(composeDockerfile)
			if err != nil || !os.SameFile(previous, current) {
				t.Fatalf("failure replaced another output: %v", err)
			}
			assertPublicationMissing(t, generationTransactionPath)
		})
	}
}

func TestDeployComposeRetainedOutputChecksWritableIdentity(t *testing.T) {
	deploy := prepareRetainedComposeOutputs(t)
	root := openPublicationTestRoot(t)
	output := composeOutputObservation{path: composeDockerfile, data: deploy.Dockerfile}
	if same, err := output.observe(root); err != nil || !same {
		t.Fatalf("initial output observation: %t, %v", same, err)
	}
	writeCoverageFile(t, composeDockerfile, "FROM changed-with-longer-content\n")
	if err := output.sync(root); !errors.Is(err, errComposeOutputChanged) {
		t.Fatalf("changed writable target accepted: %v", err)
	}
	assertPublicationContent(t, composeDockerfile, "FROM changed-with-longer-content\n")
}

func TestDeployComposeRetainedObservationsPropagateClosedRoot(t *testing.T) {
	deploy := prepareRetainedComposeOutputs(t)
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	output := composeOutputObservation{path: composeDockerfile, data: deploy.Dockerfile}
	same, outputErr := output.observe(root)
	ignore, update, ignoreErr := planComposeIgnore(root)
	closeErr := root.Close()
	if !same || update != nil || outputErr != nil || ignoreErr != nil || closeErr != nil {
		t.Fatalf("retained fixture setup: %t, %q, %v", same, update, errors.Join(outputErr, ignoreErr, closeErr))
	}
	if err := output.revalidate(root); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("output revalidation masked closed root: %v", err)
	}
	if err := ignore.revalidateRetained(root); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("ignore revalidation masked closed root: %v", err)
	}
}

func prepareRetainedComposeOutputs(t *testing.T) *codegen.DeployFiles {
	t.Helper()
	t.Chdir(t.TempDir())
	deploy := &codegen.DeployFiles{
		Dockerfile: []byte("FROM scratch\n"), DockerCompose: []byte("services: {}\n"),
	}
	writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
	writeCoverageFile(t, composeDockerfile, string(deploy.Dockerfile))
	writeCoverageFile(t, composeYAML, string(deploy.DockerCompose))
	return deploy
}

func TestDeployComposeKeepsNonRegularIgnorePath(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, "Dockerfile.dockerignore/notes", "external project data")
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, runDeployCompose)
	if err == nil || !strings.Contains(err.Error(), "Dockerfile.dockerignore") || output != "" {
		t.Fatalf("invalid ignore path: error=%v output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
	if _, err := os.Stat("Dockerfile"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Dockerfile exists before exclusion setup: %v", err)
	}
}

func TestDeployComposeChecksCurrentIgnoreTail(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	observed, err := root.Lstat(composeDockerIgnore)
	if err != nil {
		t.Fatal(err)
	}
	file, err := root.OpenFile(composeDockerIgnore, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	const tail = "local-cache/\n"
	_, writeErr := file.WriteString(tail)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	snapshot := composeIgnoreSnapshot{path: composeDockerIgnore, info: observed}
	if err := snapshot.revalidateRetained(root); !errors.Is(err, errComposeIgnoreChanged) {
		t.Fatalf("accepted stale ignore metadata: %v", err)
	}
	assertDeployArtifactContains(t, composeDockerIgnore, composeEnvironmentRules+tail)
}

func TestComposeIgnoreCheckReportsShortReadAfterTruncation(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
	file, err := os.Open(composeDockerIgnore)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(composeDockerIgnore, 0); err != nil {
		t.Fatal(err)
	}
	if present, err := composeEnvironmentRulesPresent(file, info.Size()); present || !errors.Is(err, io.EOF) {
		t.Fatalf("truncated ignore verification returned %t, %v", present, err)
	}
}

func TestDeployComposeRevalidatesIgnoreBeforePublishing(t *testing.T) {
	for _, test := range []struct{ name, initial, changed string }{
		{"late root file", "", composeDockerIgnore},
		{"Dockerfile-specific file gains precedence", "initial/\n" + composeEnvironmentRules, composeDockerfileIgnore},
		{"unchanged ignore was edited", composeEnvironmentRules, composeDockerIgnore},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			if test.initial != "" {
				writeCoverageFile(t, composeDockerIgnore, test.initial)
			}
			before := addProjectSnapshot(t)
			const userRules = "local-cache/\n"
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				ignore, data, err := planComposeIgnore(root)
				if err != nil {
					return err
				}
				operations := composePublicationOperations(&codegen.DeployFiles{}, ignore.path, data)
				_, err = prepareScopedGenerationPublication(t.Context(), root, operations, composePublicationScope, func(context.Context, generationPublicationPhase, generationJournal) error {
					writeCoverageFile(t, test.changed, userRules)
					return ignore.revalidate(root)
				})
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "effective Docker ignore file changed") {
				t.Fatalf("changed ignore file was accepted: %v", err)
			}
			before[test.changed] = "file:" + userRules
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeRevalidatesPreparedIgnore(t *testing.T) {
	for _, change := range []string{"edit", "replace", "remove"} {
		t.Run(change, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
			writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
			writeCoverageFile(t, composeYAML, "services: {}\n")
			before := addProjectSnapshot(t)
			applied := false
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{})
				if err != nil {
					return err
				}
				prepared, err := generationPhaseReached(root, journal.transaction, generationPreparedName)
				if err != nil || !prepared {
					t.Fatalf("publication was not prepared: %v, %v", prepared, err)
				}
				if change != "edit" {
					if err := os.Remove(composeDockerIgnore); err != nil {
						t.Fatal(err)
					}
				}
				if change == "remove" {
					delete(before, composeDockerIgnore)
				} else {
					const userRules = "new-user-rules/\n"
					writeCoverageFile(t, composeDockerIgnore, userRules)
					before[composeDockerIgnore] = "file:" + userRules
				}
				return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
					applied = true
					return applyGenerationEntry(root, transaction, entry)
				})
			})
			if applied || err == nil || !strings.Contains(err.Error(), composeDockerIgnore) {
				t.Fatalf("changed prepared ignore reached publication=%t, err=%v", applied, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeRejectsSameMetadataIgnoreEdit(t *testing.T) {
	for _, scenario := range []struct {
		name, path, oldRules, newRules string
		beforePrepared                 int
	}{
		{"protective rules", composeDockerIgnore, composeEnvironmentRules, ".ENV\n.ENV.local\n", 7},
		{"Dockerfile-specific protection", composeDockerfileIgnore, "cached/\n" + composeEnvironmentRules, "cached/\n.ENV\n.ENV.local\n", 7},
	} {
		for _, phase := range []string{"before preparation", "before apply"} {
			t.Run(scenario.name+"/"+phase, func(t *testing.T) {
				prepareDeployProject(t, "example.com/deploy-probe")
				if scenario.path == composeDockerfileIgnore {
					writeCoverageFile(t, composeDockerIgnore, composeEnvironmentRules)
				}
				writeCoverageFile(t, scenario.path, scenario.oldRules)
				before := addProjectSnapshot(t)
				before[scenario.path] = "file:" + scenario.newRules
				changed := false
				edit := func() {
					rewriteComposeIgnoreWithoutMetadataChange(t, scenario.path, scenario.newRules)
					changed = true
				}
				applied := false
				err := withGenerationProject(t.Context(), func(root *os.Root) error {
					ctx := t.Context()
					if phase == "before preparation" {
						// The private journal exists, but PREPARED and apply have not run.
						ctx = &cliTestCheckpoint{Context: ctx, at: scenario.beforePrepared, reached: edit}
					}
					deploy := &codegen.DeployFiles{Dockerfile: []byte("FROM scratch\n"), DockerCompose: []byte("services: {}\n")}
					journal, err := prepareComposePublication(ctx, root, deploy)
					if err != nil {
						return err
					}
					if phase == "before apply" {
						edit()
					}
					return commitGenerationPublication(ctx, root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
						applied = true
						return applyGenerationEntry(root, transaction, entry)
					})
				})
				if !changed || applied || err == nil || !strings.Contains(err.Error(), "Docker ignore") {
					t.Fatalf("same-metadata ignore edit changed=%t, reached publication=%t, error=%v", changed, applied, err)
				}
				assertAddProjectSnapshot(t, before)
			})
		}
	}
}

func TestDeployComposePreparedIgnoreKeepsReadError(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	prepareDeployProject(t, "example.com/deploy-probe")
	root := openPublicationTestRoot(t)
	const original = "cached/\n" + composeEnvironmentRules
	if err := root.WriteFile(composeDockerIgnore, []byte(original), 0200); err != nil {
		t.Fatal(err)
	}
	snapshot, err := effectiveComposeIgnore(root)
	if err != nil {
		t.Fatal(err)
	}
	err = snapshot.revalidatePublication(t.Context(), root, nil, false)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read error from the observed ignore was lost: %v", err)
	}
}

func TestDeployComposeRecoversAfterPreparedIgnoreLookupFailure(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
	writeCoverageFile(t, composeDockerfile, "FROM previous\n")
	writeCoverageFile(t, composeYAML, "services: {}\n")
	deploy, err := planComposeDeployment(openPublicationTestRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	err = withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, deploy)
		if err != nil {
			return err
		}
		before := addProjectSnapshot(t)
		t.Run("project search denied", func(t *testing.T) {
			restrictCoveragePath(t, ".", 0400)
			if _, err := root.Lstat(composeDockerIgnore); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("fixture did not block the ignore lookup: %v", err)
			}
			commitErr := commitGenerationPublication(t.Context(), root, journal, func(*os.Root, *generationTransaction, generationEntry) error {
				t.Error("publication started before the effective ignore could be checked")
				return errors.New("unexpected apply")
			})
			if !errors.Is(commitErr, os.ErrPermission) {
				t.Fatalf("ignore lookup error was lost: %v", commitErr)
			}
		})
		assertAddProjectSnapshot(t, before)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, composeDockerfile, string(deploy.Dockerfile))
	assertPublicationContent(t, composeYAML, string(deploy.DockerCompose))
	assertPublicationContent(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestDeployComposePreservesExistingOutputsWhenIgnoreLookupFails(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	deploy := prepareRetainedComposeOutputs(t)
	root := openPublicationTestRoot(t)
	before := addProjectSnapshot(t)
	t.Run("project search denied", func(t *testing.T) {
		restrictCoveragePath(t, ".", 0400)
		if _, err := root.Lstat(composeDockerIgnore); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("fixture did not block the ignore lookup: %v", err)
		}
		journal, err := prepareComposePublication(t.Context(), root, deploy)
		if !errors.Is(err, os.ErrPermission) || journal.transaction != nil {
			t.Fatalf("failed ignore lookup reached preparation: %v", err)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func rewriteComposeIgnoreWithoutMetadataChange(t *testing.T, path, rules string) {
	t.Helper()
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, path, rules)
	stamp := before.ModTime()
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !sameComposeFileObservation(before, after) {
		t.Fatalf("fixture changed the ignore file metadata: %q", path)
	}
}

func TestDeployComposeRestoresPartiallyPublishedFiles(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
	writeCoverageFile(t, "luxo.lock", "project lock")
	before := addProjectSnapshot(t)
	before[composeDockerIgnore] = "file:" + composeEnvironmentRules
	failure := errors.New("cannot publish Compose service file")
	var published []string
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{Dockerfile: []byte("FROM example\n")})
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if entry.Path == composeYAML {
				return failure
			}
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			published = append(published, entry.Path)
			return nil
		})
	})
	if !errors.Is(err, failure) || !slices.Equal(published, []string{composeDockerIgnore, composeDockerfile}) {
		t.Fatalf("expected publication before injected failure: %v, %v", published, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeAndGenPreserveInterruptedJournalWithOversizedMarker(t *testing.T) {
	for _, command := range []struct {
		name string
		run  func() error
	}{
		{"gen", func() error { return runGen(nil, nil) }},
		{"deploy", runDeployCompose},
	} {
		t.Run(command.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/recover-compose")
			t.Setenv("DATABASE_DRIVER", "pg")
			const originalDockerfile = "FROM scratch\n"
			writeCoverageFile(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
			writeCoverageFile(t, composeDockerfile, originalDockerfile)
			writeCoverageFile(t, "project-notes.txt", "keep these notes")
			root := openPublicationTestRoot(t)
			prepared := interruptComposePublicationForRecovery(t)
			bad := strings.Repeat("1", generationMaxMarkerSize+1)
			if err := root.WriteFile(prepared, []byte(bad), 0600); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, command.run)
			if err == nil || !strings.Contains(err.Error(), "invalid generation transaction marker file") || output != "" {
				t.Fatalf("recovery with an oversized marker = %v, output %q", err, output)
			}
			assertAddProjectSnapshot(t, before)
			if err := root.WriteFile(prepared, []byte(generationPhaseMarker), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := captureCLIResponse(t, command.run); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, generationTransactionPath, generationGuardPath, filepath.Dir(prepared))
			assertPublicationContent(t, "project-notes.txt", "keep these notes")
			if command.name == "gen" {
				assertPublicationContent(t, composeDockerfile, originalDockerfile)
				assertPublicationContent(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
				assertPublicationMissing(t, composeYAML)
			} else {
				assertDeployArtifactContains(t, composeDockerIgnore, "cached/\n", composeEnvironmentRules)
				assertDeployArtifactContains(t, composeYAML, "services:")
			}
		})
	}
}

func TestDeployComposeRecoversBeforePlanningNewOutputs(t *testing.T) {
	for _, test := range []struct {
		name      string
		origin    string
		wantError bool
	}{
		{"no modules", "type Payload { value: String }", false},
		{"invalid origin", "model Broken {", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/recover-compose")
			writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
			writeCoverageFile(t, composeDockerIgnore, "cache/\n"+composeEnvironmentRules)
			prepared := interruptComposePublicationForRecovery(t)
			if err := os.Remove("origin/user.luxo"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove("origin/post.luxo"); err != nil {
				t.Fatal(err)
			}
			writeCoverageFile(t, "origin/current.luxo", test.origin)

			output, err := captureCLIResponse(t, runDeployCompose)
			if (err != nil) != test.wantError {
				t.Fatalf("deploy result: %v, output %q", err, output)
			}
			if test.wantError && output != "" || !test.wantError && !strings.Contains(output, "No modules found") {
				t.Fatalf("unexpected deploy output %q", output)
			}
			assertPublicationContent(t, composeDockerfile, "FROM scratch\n")
			assertPublicationContent(t, composeDockerIgnore, "cache/\n"+composeEnvironmentRules)
			assertPublicationMissing(t, composeYAML, generationTransactionPath, generationGuardPath, filepath.Dir(prepared))
		})
	}
}

func interruptComposePublicationForRecovery(t *testing.T) string {
	t.Helper()
	var prepared string
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{Dockerfile: []byte("FROM partial\n")})
		if err != nil {
			return err
		}
		for _, entry := range journal.Entries {
			if entry.Path == composeYAML {
				break
			}
			if err := applyGenerationEntry(root, journal.transaction, entry); err != nil {
				return err
			}
		}
		prepared = journal.transaction.record(generationPreparedName)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, composeDockerfile, "FROM partial\n")
	assertPublicationMissing(t, composeYAML)
	return prepared
}

func TestDeployComposeJournalScope(t *testing.T) {
	dockerfile := generationEntry{Path: composeDockerfile, Destination: composeDockerfile, Stage: ".luxo-stage-dockerfile"}
	compose := generationEntry{Path: composeYAML, Destination: composeYAML, Stage: ".luxo-stage-compose"}
	ignore := generationEntry{Path: composeDockerIgnore, Destination: composeDockerIgnore, Stage: ".luxo-stage-ignore"}
	specific := generationEntry{Path: composeDockerfileIgnore, Destination: composeDockerfileIgnore, Stage: ".luxo-stage-specific"}
	redirected := generationEntry{Path: composeDockerfile, Destination: "user.go", Stage: ".luxo-stage-dockerfile"}
	remove := generationEntry{Path: composeDockerIgnore, Destination: composeDockerIgnore, Backup: "old-0", Action: removeGeneratedFile}
	for _, test := range []struct {
		name    string
		entries []generationEntry
		valid   bool
	}{
		{"artifacts", []generationEntry{dockerfile, compose}, true},
		{"one ignore", []generationEntry{ignore, dockerfile, compose}, true},
		{"both ignore names", []generationEntry{ignore, specific, dockerfile, compose}, false},
		{"missing Compose", []generationEntry{ignore, dockerfile}, false},
		{"redirected artifact", []generationEntry{redirected, compose}, false},
		{"remove user ignore", []generationEntry{remove, dockerfile, compose}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			journal := generationJournal{Format: generationFormat, Scope: composePublicationScope, Entries: test.entries}
			payload, err := json.Marshal(journal)
			if err != nil {
				t.Fatal(err)
			}
			var restored generationJournal
			if err := json.Unmarshal(payload, &restored); err != nil {
				t.Fatal(err)
			}
			if err := validateGenerationJournal(restored); restored.Scope != composePublicationScope || (err == nil) != test.valid {
				t.Fatalf("scope=%q, validity=%t, want %t: %v", restored.Scope, err == nil, test.valid, err)
			}
		})
	}
}

func TestDeployComposeKeepsDefaultSchemaJournal(t *testing.T) {
	const previous = `{"Format":2,"Entries":[{"Path":"luxo.lock","Destination":"luxo.lock","Action":0,"Stage":".luxo-stage-lock","Backup":""}],"Directories":null}`
	var journal generationJournal
	if err := json.Unmarshal([]byte(previous), &journal); err != nil {
		t.Fatal(err)
	}
	if err := validateGenerationJournal(journal); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(journal)
	if err != nil || string(data) != previous {
		t.Fatalf("default schema journal changed: %s, %v", data, err)
	}
	journal.Entries[0].Path = composeDockerfile
	journal.Entries[0].Destination = composeDockerfile
	if err := validateGenerationJournal(journal); err == nil {
		t.Fatal("default schema journal accepted a Compose path")
	}
}

func TestDeployComposeRejectsUnrelatedPathInInterruptedJournal(t *testing.T) {
	prepareDeployProject(t, "example.com/recover-compose")
	writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
	writeCoverageFile(t, composeDockerIgnore, "cached/\n"+composeEnvironmentRules)
	const unrelated = "project-notes.txt"
	writeCoverageFile(t, unrelated, "keep these notes\n")
	prepared := interruptComposePublicationForRecovery(t)
	path := filepath.Join(filepath.Dir(prepared), generationJournalName)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var journal generationJournal
	if err := json.Unmarshal(original, &journal); err != nil {
		t.Fatal(err)
	}
	entry := journal.Entries[0]
	entry.Path, entry.Destination = unrelated, unrelated
	journal.Entries = append(journal.Entries, entry)
	invalid, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, path, string(invalid))
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, runDeployCompose)
	if err == nil || !strings.Contains(err.Error(), "invalid generation journal entry for \""+unrelated+"\"") || output != "" {
		t.Fatalf("recovery accepted unrelated output: error=%v output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
	writeCoverageFile(t, path, string(original))
	if _, err := captureCLIResponse(t, runDeployCompose); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, unrelated, "keep these notes\n")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath, filepath.Dir(prepared))
}

func TestDeployComposeCanceledCommandPreservesProject(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	before := addProjectSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	output, err := captureCLIResponse(t, func() error { return runDeploy(cmd, []string{"compose"}) })
	if !errors.Is(err, context.Canceled) || output != "" {
		t.Fatalf("canceled deployment returned %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployPlanningFailurePreservesExistingArtifacts(t *testing.T) {
	for _, scenario := range []struct {
		name, target, environment, events, message string
	}{
		{"compose environment", "compose", "missing equals\n", "none", ".env:1: missing '='"},
		{"helm environment", "helm", "missing equals\n", "none", ".env:1: missing '='"},
		{"helm backend", "helm", "", "unknown", "unsupported events backend"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, composeDockerfile, "FROM scratch\n")
			writeCoverageFile(t, composeYAML, "services: {}\n")
			writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: original\n")
			writeCoverageFile(t, ".env", scenario.environment)
			t.Setenv("LUXO_EVENT_BACKEND", scenario.events)
			t.Setenv("LUXO_QUEUE_BACKEND", "none")
			t.Setenv("LUXO_CACHE_BACKEND", "none")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{scenario.target}) })
			if err == nil || !strings.Contains(err.Error(), scenario.message) || output != "" {
				t.Fatalf("invalid deployment succeeded: error=%v output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployGeneratesProjectArtifacts(t *testing.T) {
	for _, target := range []string{"compose", "helm"} {
		for _, module := range []string{"example.com/deploy-probe", "deploy-probe", "", "\"example.com/deploy-probe\""} {
			t.Run(target+"/"+module, func(t *testing.T) {
				prepareDeployProject(t, module)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
				if err != nil {
					t.Fatal(err)
				}
				name := "deploy-probe"
				if module == "" {
					name = "luxo"
				}
				if target == "compose" {
					assertDeployArtifactContains(t, "Dockerfile", "FROM golang:1.27.4-alpine", "./lucis/user/", "./lucis/post/", "./lucis/gateway/")
					assertDeployArtifactContains(t, "docker-compose.yml", "container_name: "+name+"-pg", `DATABASE_PREFIX: "`+name+`"`, "target: user-run", "target: post-run", "target: gateway-run")
					if !strings.Contains(output, "Deploy files generated") {
						t.Fatalf("missing compose completion: %s", output)
					}
				} else {
					assertDeployArtifactContains(t, "deploy/helm/Chart.yaml", "apiVersion: v2", `name: "`+name+`"`)
					for _, module := range []string{"user", "post"} {
						for _, kind := range []string{"deployment", "service"} {
							assertDeployArtifactContains(t, "deploy/helm/templates/module-"+module+"-"+kind+".yaml", "apiVersion:")
						}
					}
					if !strings.Contains(output, "Helm chart generated") {
						t.Fatalf("missing helm completion: %s", output)
					}
				}
			})
		}
	}
}

func TestDeployComposeUsesGenerationBackendSelection(t *testing.T) {
	for _, selection := range []string{"dotenv", "memory", "invalid"} {
		t.Run(selection, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, "origin/watch.luxo", "api watchValue(): Int @stream @native\n")
			writeCoverageFile(t, ".env", "LUXO_EVENT_BACKEND=nats\n")
			t.Setenv("LUXO_QUEUE_BACKEND", "none")
			t.Setenv("LUXO_CACHE_BACKEND", "none")
			t.Setenv("LUXO_EVENT_BACKEND", selection)
			if selection == "dotenv" {
				if err := os.Unsetenv("LUXO_EVENT_BACKEND"); err != nil {
					t.Fatal(err)
				}
			}
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"compose"}) })
			if selection == "invalid" {
				if err == nil || !strings.Contains(err.Error(), "unsupported events backend") || output != "" {
					t.Fatalf("invalid selection: error=%v output=%q", err, output)
				}
				for _, file := range []string{"Dockerfile", "docker-compose.yml"} {
					if _, err := os.Stat(file); !os.IsNotExist(err) {
						t.Fatalf("invalid selection wrote %s: %v", file, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile("docker-compose.yml")
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if selection == "dotenv" {
				want = 2 // The stream module and gateway both construct the event bus.
			}
			if got := strings.Count(string(data), "NATS_URL: nats://nats:4222"); got != want {
				t.Fatalf("NATS consumers = %d, want %d:\n%s", got, want, data)
			}
		})
	}
}

func TestDeployPublishesOnlyFieldEncryptionSecretReferences(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	const variable = "LUXO_FIELD_ENCRYPTION_KEY"
	const placeholder = "deployment-test-placeholder"
	t.Setenv(variable, placeholder)
	writeCoverageFile(t, "origin/user.luxo", "model User @noTime { id: Int @id\n privateNote: String @encrypt\n}\n")

	for _, target := range []string{"compose", "helm"} {
		output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output, placeholder) {
			t.Fatalf("%s printed the configured key", target)
		}
	}
	assertDeployArtifactContains(t, "docker-compose.yml", "environment: "+variable,
		variable+"_FILE: /run/secrets/luxo_field_encryption_key")
	assertDeployArtifactContains(t, "deploy/helm/values.yaml", "fieldEncryption:")
	const templates = "deploy/helm/templates/"
	assertDeployArtifactContains(t, templates+"module-user-deployment.yaml", "name: "+variable, "key: "+variable)
	for _, path := range []string{"docker-compose.yml", "Dockerfile", "deploy/helm/values.yaml",
		templates + "module-user-deployment.yaml", templates + "module-post-deployment.yaml", templates + "secret.yaml",
		templates + "configmap.yaml", templates + "gateway-deployment.yaml"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), placeholder) {
			t.Errorf("%s embedded the configured key", path)
		}
	}
}

func TestDeployHelmUsesGenerationBackendSelection(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, "origin/watch.luxo", "api watchValue(): Int @stream @native\n")
	writeCoverageFile(t, "origin/read.luxo", `api readValue(): Int @cache(policy: "preview") { return 1 }`)
	writeCoverageFile(t, "luxo.cache.json", `{"version":1,"policies":{"preview":{"mode":"ttl","ttl":"1m"}}}`)
	t.Setenv("LUXO_EVENT_BACKEND", "nats")
	t.Setenv("LUXO_QUEUE_BACKEND", "nats")
	t.Setenv("LUXO_CACHE_BACKEND", "redis")
	if _, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) }); err != nil {
		t.Fatal(err)
	}
	root := "deploy/helm/templates/"
	assertDeployArtifactContains(t, root+"gateway-deployment.yaml", "name: NATS_URL")
	assertDeployArtifactContains(t, root+"module-watch-deployment.yaml", "name: NATS_URL")
	assertDeployArtifactContains(t, root+"module-user-deployment.yaml", "name: NATS_URL")
	assertDeployArtifactContains(t, root+"module-read-deployment.yaml", "name: NATS_URL", "name: REDIS_URL",
		"name: LUXO_CACHE_PROJECT", "name: LUXO_CACHE_ENVIRONMENT", "name: LUXO_CACHE_REVISION",
		"name: LUXO_CACHE_ORIGIN_CONCURRENCY", "name: LUXO_CACHE_ORIGIN_MAX_WAITERS", "name: LUXO_CACHE_ORIGIN_WAIT_TIMEOUT")
}

func TestDeployHelmUsesAPITransportPolicy(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	t.Setenv("LUXO_API_TRANSPORT", "")
	if err := os.Unsetenv("LUXO_API_TRANSPORT"); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, ".env", "APP_ENV=development\nLUXO_API_TRANSPORT=auto\n")
	if _, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) }); err != nil {
		t.Fatal(err)
	}
	assertDeployArtifactContains(t, "deploy/helm/values.yaml", `LUXO_API_TRANSPORT: "auto"`)
	assertDeployArtifactContains(t, "deploy/helm/templates/gateway-deployment.yaml", "- name: APP_ENV\n              value: \"production\"")
}

func TestDeployHelmCanceledCommandKeepsExistingChart(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: original\n")
	before := addProjectSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	output, err := captureCLIResponse(t, func() error { return runDeploy(cmd, []string{"helm"}) })
	if !errors.Is(err, context.Canceled) || output != "" {
		t.Fatalf("canceled Helm deployment returned %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmPreservesChartWhenTargetIsNotRegular(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, "deploy/helm/Chart.yaml/notes", "manual notes\n")
	writeCoverageFile(t, "deploy/helm/values.yaml", "existing: true\n")
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) })
	if err == nil || !strings.Contains(err.Error(), "Chart.yaml: Helm output must be a regular file") || output != "" {
		t.Fatalf("invalid Helm target returned %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmFilesystemPermissionFailuresKeepPreviousChart(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	const chart = "deploy/helm/Chart.yaml"
	const templates = "deploy/helm/templates"
	const stale = templates + "/module-retired-service.yaml"
	for _, tc := range []struct {
		name, path string
		mode       os.FileMode
	}{
		{"read-only chart", chart, 0400},
		{"unreadable templates directory", templates, 0100},
		{"unreadable retired template", stale, 0000},
		{"unreadable module settings schema", "deploy/helm/values.schema.json", 0000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, chart, "apiVersion: v2\nname: original\n")
			writeCoverageFile(t, stale, codegen.HelmGeneratedFileComment+"\nkind: Service\n")
			writeCoverageFile(t, "deploy/helm/values.schema.json", codegen.HelmValuesSchemaHeader+"\n\"type\":\"object\"}\n")
			before := addProjectSnapshot(t)
			if !t.Run("blocked", func(t *testing.T) {
				restrictCoveragePath(t, filepath.FromSlash(tc.path), tc.mode)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) })
				if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), filepath.Base(tc.path)) || output != "" {
					t.Fatalf("Helm did not preserve the filesystem failure: %v, output=%q", err, output)
				}
			}) {
				return
			}
			assertAddProjectSnapshot(t, before)
			if _, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) }); err != nil {
				t.Fatal(err)
			}
			assertDeployArtifactContains(t, chart, `name: "deploy-probe"`)
			assertPublicationMissing(t, stale)
		})
	}
}

func TestDeployHelmRemovesOnlyStaleGeneratedModuleTemplates(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	const templates = "deploy/helm/templates/"
	for _, kind := range []string{"service", "deployment"} {
		assertDeployArtifactContains(t, templates+"module-post-"+kind+".yaml", ".Values.modules.post")
	}
	custom := templates + "module-custom-service.yaml"
	commented := templates + "module-commented-deployment.yaml"
	other := templates + "unrelated.yaml"
	job := templates + "module-post-job.yaml"
	legacy := templates + "module-retired-service.yaml"
	untouched := templates + "gateway-service.yaml"
	before, err := os.Lstat(untouched)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, custom, "# handwritten\n")
	writeCoverageFile(t, commented, "# handwritten\n# Auto-generated by luxo. DO NOT EDIT.\n")
	writeCoverageFile(t, other, "# Auto-generated by luxo. DO NOT EDIT.\n")
	writeCoverageFile(t, job, "# Auto-generated by luxo. DO NOT EDIT.\nkind: Job\n")
	writeCoverageFile(t, legacy, "# Auto-generated by luxo. DO NOT EDIT.\r\nkind: Service\r\n")
	if err := os.Remove("origin/post.luxo"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := runDeployHelm(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"service", "deployment"} {
			if _, err := os.Lstat(templates + "module-post-" + kind + ".yaml"); !os.IsNotExist(err) {
				t.Errorf("retired %s template was not removed: %v", kind, err)
			}
			assertDeployArtifactContains(t, templates+"module-user-"+kind+".yaml", ".Values.modules.user")
		}
		assertDeployArtifactContains(t, custom, "# handwritten")
		assertDeployArtifactContains(t, commented, "# handwritten", "# Auto-generated by luxo.")
		assertDeployArtifactContains(t, other, "# Auto-generated by luxo.")
		assertDeployArtifactContains(t, job, "kind: Job")
		if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
			t.Errorf("retired template with CRLF was not removed: %v", err)
		}
		after, err := os.Lstat(untouched)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("unchanged template was replaced: %s, %v", untouched, err)
		}
	}
}

func TestDeployHelmKeepsCaseRenamedModuleTemplates(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename("origin/post.luxo", "origin/Post.luxo"); err != nil {
		t.Fatal(err)
	}
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"service", "deployment"} {
		assertDeployArtifactContains(t, "deploy/helm/templates/module-Post-"+kind+".yaml", ".Values.modules.Post")
	}
	entries, err := os.ReadDir("deploy/helm/templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "module-post-service.yaml" || entry.Name() == "module-post-deployment.yaml" {
			t.Errorf("old spelling still present: %s", entry.Name())
		}
	}
}

func TestHelmPublicationDoesNotReplaceChangedPath(t *testing.T) {
	enterCacheGenerationScratch(t)
	const path = "module-post-service.yaml"
	writeCoverageFile(t, path, "# Auto-generated by luxo. DO NOT EDIT.\n")
	previous, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, "original.yaml"); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, path, "# handwritten\n")
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	change := helmChartChange{path: path, previous: previous, backup: "backup.yaml"}
	if err := applyHelmChange(root, &change); err == nil || !strings.Contains(err.Error(), "changed during generation") {
		t.Fatalf("replaced path accepted: %v", err)
	}
	assertDeployArtifactContains(t, path, "# handwritten")
}

func TestHelmInstallationPreservesDestinationCreatedAfterValidation(t *testing.T) {
	for _, name := range []string{"create", "replace"} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root, err := os.OpenRoot(".")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			change := helmChartChange{path: "current.yaml", staged: "stage.yaml", backup: "backup.yaml"}
			writeCoverageFile(t, change.staged, "# generated output")
			if name == "replace" {
				writeCoverageFile(t, change.backup, "# previous output")
				change.saved = true
			}
			// The destination is absent at validation and after a backup move.
			writeCoverageFile(t, change.path, "# editor output")
			if err := installHelmOutput(root, &change); !errors.Is(err, os.ErrExist) {
				t.Fatalf("installation did not preserve the occupied destination: %v", err)
			}
			assertDeployArtifactContains(t, change.path, "# editor output")
			assertDeployArtifactContains(t, change.staged, "# generated output")
			if change.saved {
				if err := rollbackHelmChanges(root, []helmChartChange{change}); !errors.Is(err, os.ErrExist) {
					t.Fatalf("rollback did not preserve the occupied destination: %v", err)
				}
				assertDeployArtifactContains(t, change.path, "# editor output")
				assertDeployArtifactContains(t, change.backup, "# previous output")
			}
		})
	}
}

func TestHelmMissingStagedFileCanRestorePreviousChart(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const path = "Chart.yaml"
	writeCoverageFile(t, path, "name: previous\n")
	previous, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	change := helmChartChange{path: path, previous: previous, backup: "backup.yaml", staged: "staged.yaml"}
	writeCoverageFile(t, change.staged, "name: replacement\n")
	if err := root.Remove(change.staged); err != nil {
		t.Fatal(err)
	}
	err = applyHelmChange(root, &change)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "write "+path) ||
		!change.saved || change.installed != nil {
		t.Fatalf("lost staged file returned %v, backup saved=%t, installed=%v", err, change.saved, change.installed)
	}
	if err := rollbackHelmChanges(root, []helmChartChange{change}); err != nil {
		t.Fatal(err)
	}
	after, err := root.Lstat(path)
	if err != nil || !os.SameFile(previous, after) {
		t.Fatalf("rollback did not restore the original chart inode: %v", err)
	}
	assertPublicationContent(t, path, "name: previous\n")
}

func TestHelmRollbackKeepsBackupWhenWithdrawalIsBlocked(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const path = "Chart.yaml"
	writeCoverageFile(t, path, "name: previous\n")
	previous, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	change := helmChartChange{path: path, previous: previous, backup: "private/old", staged: "private/new"}
	writeCoverageFile(t, change.staged, "name: replacement\n")
	if err := applyHelmChange(root, &change); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, change.staged+".withdrawn/editor-note", "keep this directory\n")
	before := addProjectSnapshot(t)
	err = rollbackHelmChanges(root, []helmChartChange{change})
	var linkErr *os.LinkError
	if err == nil || !errors.As(err, &linkErr) || !strings.Contains(err.Error(), "backup retained at "+change.backup) {
		t.Fatalf("blocked withdrawal masked the recovery backup: %v", err)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, change.backup, "name: previous\n")
	assertPublicationContent(t, path, "name: replacement\n")
}

func TestHelmRollbackPreservesConcurrentEdits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous bool
		update   bool
		edit     string
	}{
		{name: "retire", previous: true},
		{name: "create", update: true},
		{name: "replace", previous: true, update: true},
		{name: "retirement recreated", previous: true, edit: "create"},
		{name: "creation replaced", update: true, edit: "replace"},
		{name: "replacement replaced", previous: true, update: true, edit: "replace"},
		{name: "replacement edited in place", previous: true, update: true, edit: "write"},
		{name: "replacement removed", previous: true, update: true, edit: "remove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root, err := os.OpenRoot(".")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			change := helmChartChange{path: "chart.yaml", backup: "previous.yaml"}
			if tc.previous {
				writeCoverageFile(t, change.path, "original")
				change.previous, err = root.Lstat(change.path)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.update {
				change.staged = "staged.yaml"
				writeCoverageFile(t, change.staged, "generated")
			}
			if err := applyHelmChange(root, &change); err != nil {
				t.Fatal(err)
			}
			if tc.edit == "replace" || tc.edit == "remove" {
				if err := root.Rename(change.path, "displaced.yaml"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.edit != "" && tc.edit != "remove" {
				writeCoverageFile(t, change.path, "written independently")
			}
			err = rollbackHelmChanges(root, []helmChartChange{change})
			if tc.edit == "" {
				if err != nil {
					t.Fatal(err)
				}
				if change.previous != nil {
					assertDeployArtifactContains(t, change.path, "original")
				} else if _, err := root.Lstat(change.path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("created path not rolled back: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), change.path) ||
				(change.previous != nil && !strings.Contains(err.Error(), change.backup)) {
				t.Fatalf("rollback did not report the conflict: %v", err)
			}
			if tc.edit == "remove" {
				if _, err := root.Lstat(change.path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("removed path was recreated: %v", err)
				}
			} else {
				assertDeployArtifactContains(t, change.path, "written independently")
			}
			if change.previous != nil {
				assertDeployArtifactContains(t, change.backup, "original")
			}
		})
	}
}

func prepareDeployProject(t *testing.T, module string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("origin", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"user", "post"} {
		source := "model " + strings.ToUpper(name[:1]) + name[1:] + " @noTime { id: Int @id\nname: String\n}\n"
		if err := os.WriteFile(filepath.Join("origin", name+".luxo"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if module != "" {
		if err := os.WriteFile("go.mod", []byte("module "+module+"\n\ngo 1.27.4\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func assertDeployArtifactContains(t *testing.T, path string, expected ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range expected {
		if !strings.Contains(string(data), value) {
			t.Errorf("%s missing %q", path, value)
		}
	}
}

func TestDeployInputErrorsPreserveProject(t *testing.T) {
	for _, target := range []string{"compose", "helm", "unknown"} {
		for _, kind := range []string{"missing_origin", "syntax", "semantic"} {
			t.Run(target+"/"+kind, func(t *testing.T) {
				enterCacheGenerationScratch(t)
				if kind != "missing_origin" {
					if err := os.Mkdir("origin", 0700); err != nil {
						t.Fatal(err)
					}
					source := "model Broken {"
					if kind == "semantic" {
						source = "model Broken { value: MissingType }"
					}
					if err := os.WriteFile("origin/main.luxo", []byte(source), 0600); err != nil {
						t.Fatal(err)
					}
				}
				before := addProjectSnapshot(t)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
				if err == nil || output != "" {
					t.Fatalf("invalid deployment accepted: %v %q", err, output)
				}
				assertAddProjectSnapshot(t, before)
			})
		}
	}
}

func TestDeployEmptyModulesDoNotWriteFiles(t *testing.T) {
	for _, target := range []string{"compose", "helm"} {
		t.Run(target, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if err := os.Mkdir("origin", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("origin/common.luxo", []byte("type Payload { value: String }"), 0600); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
			if err != nil || !strings.Contains(output, "No modules found") {
				t.Fatalf("empty deployment result: %v %q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployWriteErrorsDoNotPrintCompletion(t *testing.T) {
	for _, target := range []string{"compose", "helm"} {
		t.Run(target, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			if target == "compose" {
				for _, path := range []string{"Dockerfile", "docker-compose.yml"} {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				}
			} else if err := os.WriteFile("deploy", []byte("keep existing deployment\n"), 0600); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
			if err == nil || strings.Contains(output, "generated") {
				t.Fatalf("write failure printed completion: %v %q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployComposeKeepsPreviousArtifactsOnSecondOutputFailure(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	writeCoverageFile(t, "Dockerfile", "previous deployment")
	writeCoverageFile(t, "docker-compose.yml/notes", "existing directory contents")

	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"compose"}) })
	if err == nil || !strings.Contains(err.Error(), "docker-compose.yml") || output != "" {
		t.Errorf("compose failure: %v %q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployInvalidModulePathPreservesProject(t *testing.T) {
	for _, target := range []string{"compose", "helm"} {
		for _, kind := range []string{"bad-quote", "extra-token", "read-error"} {
			t.Run(target+"/"+kind, func(t *testing.T) {
				prepareDeployProject(t, "example.com/deploy-probe")
				writeInvalidModulePathFixture(t, kind)
				for _, path := range []string{"Dockerfile", "docker-compose.yml", "deploy/helm/Chart.yaml"} {
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("keep existing "+path), 0600); err != nil {
						t.Fatal(err)
					}
				}
				before := addProjectSnapshot(t)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
				if err == nil || !strings.Contains(err.Error(), "go.mod") || output != "" {
					t.Errorf("invalid go.mod reported deploy success: %v %q", err, output)
				}
				assertAddProjectSnapshot(t, before)
			})
		}
	}
}

func TestComposeUsesRetainedDirectoryNamesOnlyForTheSamePath(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	for _, dir := range []string{"Lucis/MODULES/app", "Lucis/Gateway", "Lucis/POST"} {
		if err := root.MkdirAll(filepath.FromSlash(dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := root.Stat("lucis")
	caseSensitive := errors.Is(err, os.ErrNotExist)
	if err != nil && !caseSensitive {
		t.Fatal(err)
	}
	if caseSensitive {
		// Keep the old spelling and the new one as distinct directories.
		for _, dir := range []string{"lucis/modules/app", "lucis/Gateway", "lucis/POST", "lucis/Post"} {
			if err := root.MkdirAll(filepath.FromSlash(dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	index := composeEntryIndex{root: root}
	for _, tc := range []struct{ requested, retained string }{
		{"lucis/modules/App", "Lucis/MODULES/app"},
		{"lucis/gateway", "Lucis/Gateway"},
		{"lucis/Post", "Lucis/POST"},
		{"lucis/missing", "Lucis/missing"},
	} {
		want := tc.retained
		if caseSensitive {
			want = tc.requested
		}
		for range 2 {
			got, err := index.directory(tc.requested)
			if err != nil || got != want {
				t.Errorf("requested %q: got %q, %v; want %q", tc.requested, got, err, want)
			}
		}
	}
}

func TestComposeEntryLookupIsIndependentOfSiblingCount(t *testing.T) {
	for _, count := range []int{16, 17} {
		entries := []string{"ItEm", "İtem"}
		for i := len(entries); i < count; i++ {
			entries = append(entries, fmt.Sprintf("worker%d", i))
		}
		for range 2 {
			names := indexComposeEntries(slices.Clone(entries))
			if got := names.lookup("ITEM"); got != "ItEm" {
				t.Errorf("%d entries: got %q, want ItEm", count, got)
			}
			aliases := indexComposeEntries(append(slices.Clone(entries), "item"))
			if got := aliases.lookup("ItEm"); got != "ItEm" {
				t.Errorf("%d entries: lost exact spelling %q", count, got)
			}
			slices.Reverse(entries)
		}
	}
}

func TestComposeEntryExactSpellingReusesDirectoryListing(t *testing.T) {
	for _, siblings := range []int{1, 64} {
		t.Run(fmt.Sprintf("%d", siblings), func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			for i := range siblings {
				if err := root.MkdirAll(filepath.Join("lucis", fmt.Sprintf("Store%d", i)), 0700); err != nil {
					t.Fatal(err)
				}
			}
			index := composeEntryIndex{root: root}
			const want = "lucis/Store0"
			var got string
			var err error
			allocs := testing.AllocsPerRun(20, func() { got, err = index.directory(want) })
			if got != want || err != nil || allocs != 0 {
				t.Fatalf("exact spelling = %q, err = %v, allocations = %v", got, err, allocs)
			}
			candidate := "lucis/STORE0"
			if _, err := root.Stat(filepath.FromSlash(candidate)); err == nil {
				candidate = want
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			for range 2 {
				if got, err := index.directory("lucis/STORE0"); err != nil || got != candidate {
					t.Fatalf("retained spelling = %q, %v, want %q", got, err, candidate)
				}
				if got, err := index.directory("lucis/missing"); err != nil || got != "lucis/missing" {
					t.Fatalf("missing entry = %q, %v", got, err)
				}
			}
		})
	}
}

func TestComposeEntryLookupFailureDoesNotPublish(t *testing.T) {
	prepareDeployProject(t, "example.com/project")
	writeCoverageFile(t, "lucis", "not a directory\n")
	writeCoverageFile(t, composeDockerfile, "existing\n")
	if _, err := captureCLIResponse(t, runDeployCompose); err == nil || !strings.Contains(err.Error(), "lucis") {
		t.Fatalf("invalid source layout was accepted: %v", err)
	}
	assertPublicationContent(t, composeDockerfile, "existing\n")
	if _, err := os.Stat(composeYAML); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Compose output published after lookup failure: %v", err)
	}
}

func TestComposeEntryObservationErrors(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("Lucis", 0700); err != nil {
		t.Fatal(err)
	}
	t.Run("lookup", func(t *testing.T) {
		root, err := os.OpenRoot(".")
		if err != nil {
			t.Fatal(err)
		}
		index := composeEntryIndex{root: root}
		if _, err := index.names("."); err != nil {
			t.Fatal(err)
		}
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := index.directory("lucis/app"); err == nil {
			t.Fatal("ignored failure while checking the requested directory")
		}
		if _, err := index.names("Lucis"); err == nil {
			t.Fatal("ignored failure while opening the parent")
		}
	})
	t.Run("listed directory removed", func(t *testing.T) {
		index := composeEntryIndex{root: openPublicationTestRoot(t)}
		if _, err := index.sameDirectory("Lucis", "removed"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ignored vanished directory: %v", err)
		}
		if same, err := index.sameDirectory("missing", "Lucis"); err != nil || same {
			t.Fatalf("redirected absent directory: same=%v, err=%v", same, err)
		}
	})
}

func BenchmarkCLIComposePlan(b *testing.B) {
	for _, count := range []int{1, 16} {
		for _, prefix := range []string{"shop", "Shop"} {
			b.Run(fmt.Sprintf("%s_%d", prefix, count), func(b *testing.B) {
				enterCacheGenerationScratch(b)
				if err := os.Mkdir("origin", 0700); err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile("go.mod", []byte("module example.com/shop\n\ngo 1.27.4\n"), 0600); err != nil {
					b.Fatal(err)
				}
				for i := range count {
					name := fmt.Sprintf("%s%d", prefix, i)
					source := fmt.Sprintf("api read%d(): Int { return %d }", i, i)
					if err := os.WriteFile(filepath.Join("origin", name+".luxo"), []byte(source), 0600); err != nil {
						b.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Join("lucis", strings.ToLower(name)), 0700); err != nil {
						b.Fatal(err)
					}
				}
				root, err := openGenerationRoot()
				if err != nil {
					b.Fatal(err)
				}
				defer root.Close()
				b.ReportAllocs()
				for b.Loop() {
					files, err := planComposeDeployment(root)
					if err != nil || files == nil {
						b.Fatalf("plan Compose: %v", err)
					}
				}
			})
		}
	}
}

func TestDeployCaseCollisionPreservesProject(t *testing.T) {
	for _, target := range []string{"compose", "helm"} {
		t.Run(target, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, "origin/foo.luxo", "api first(): Int { return 1 }")
			writeCoverageFile(t, "origin/Foo/main.luxo", "api second(): Int { return 2 }")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
			if err == nil || output != "" || !strings.Contains(err.Error(), "semantic") && !strings.Contains(err.Error(), "1 error") {
				t.Fatalf("expected conflict before publishing %s: %q, %v", target, output, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployHelmDoesNotOverwriteCustomValuesSchema(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	const file = "deploy/helm/values.schema.json"
	writeCoverageFile(t, file, "{\"type\":\"object\",\"title\":\"my project's extra settings\"}\n")
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) })
	if err == nil || !strings.Contains(err.Error(), "values.schema.json") || output != "" {
		t.Fatalf("custom schema must block regeneration before publishing: %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmSynchronizesValuesSchema(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	const path = "deploy/helm/values.schema.json"
	verify := func(names ...string) {
		t.Helper()
		if err := runDeployHelm(t.Context()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Properties map[string]struct{ Required []string }
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		if got := doc.Properties["modules"].Required; !slices.Equal(got, names) {
			t.Fatalf("schema has %q, want current modules %q", got, names)
		}
	}
	verify("post", "user")
	verify("post", "user")
	if err := os.Rename("origin/post.luxo", "origin/Post.luxo"); err != nil {
		t.Fatal(err)
	}
	verify("Post", "user")
	if err := os.Remove("origin/Post.luxo"); err != nil {
		t.Fatal(err)
	}
	verify("user")
	if err := os.Remove("origin/user.luxo"); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	if err := os.Remove("deploy/helm/Chart.yaml"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("deploy/helm/values.yaml"); err != nil {
		t.Fatal(err)
	}
	// Move the test templates aside to isolate a leftover generated schema.
	if err := os.Rename("deploy/helm/templates", "deploy/prior-templates"); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) })
	if err == nil || !strings.Contains(err.Error(), path) || output != "" {
		t.Fatalf("leftover schema must be reported as stale: %v, output=%q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}
