package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			writeCoverageFile(t, chart, "apiVersion: v2\nname: original\n")
			writeCoverageFile(t, stale, codegen.HelmGeneratedFileComment+"\nkind: Service\n")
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
			assertDeployArtifactContains(t, "deploy/helm/templates/module-post-service.yaml", ".Values.modules.post")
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
	legacy := templates + "module-retired-service.yaml"
	untouched := templates + "gateway-service.yaml"
	before, err := os.Lstat(untouched)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, custom, "# handwritten\n")
	writeCoverageFile(t, commented, "# handwritten\n# Auto-generated by luxo. DO NOT EDIT.\n")
	writeCoverageFile(t, other, "# Auto-generated by luxo. DO NOT EDIT.\n")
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
