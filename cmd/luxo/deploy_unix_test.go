//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDeployEmptyModulesRejectsLinkedOutputs(t *testing.T) {
	for _, tc := range []struct{ target, path, link, errorText string }{
		{"compose", "Dockerfile", "handwritten", "regular file"},
		{"helm", "deploy/helm/templates", "../../handwritten", "real directory"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
			writeCoverageFile(t, "handwritten/notes", "keep these notes")
			if err := os.MkdirAll(filepath.Dir(tc.path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.link, tc.path); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{tc.target}) })
			if err == nil || !strings.Contains(err.Error(), tc.errorText) || output != "" {
				t.Fatalf("linked deployment output was accepted: %v, output=%q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestDeployEmptyModulesReportsDeniedHelmDirectories(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	writeCoverageFile(t, "deploy/helm/templates/notes.yaml", "# customized\n")
	before := addProjectSnapshot(t)
	for _, tc := range []struct {
		name, path string
		mode       os.FileMode
	}{
		{"deploy search", "deploy", 0400},
		{"chart read", "deploy/helm", 0100},
		{"chart search", "deploy/helm", 0400},
		{"templates read", "deploy/helm/templates", 0100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restrictCoveragePath(t, tc.path, tc.mode)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) })
			if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "inspect existing deployment artifacts") || output != "" {
				t.Fatalf("directory observation failure was lost: %v, output=%q", err, output)
			}
		})
		assertAddProjectSnapshot(t, before)
	}
}

func TestDeployEmptyModulesReportsUnreadableProjectRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/common.luxo", "type Payload { value: String }")
	writeCoverageFile(t, "go.mod", "module example.com/deploy-probe\n")
	writeCoverageFile(t, "Dockerfile", "FROM scratch\n")
	writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: handwritten\nversion: 0.1.0\n")
	before := addProjectSnapshot(t)
	for _, target := range []string{"compose", "helm"} {
		t.Run(target, func(t *testing.T) {
			restrictCoveragePath(t, ".", 0100)
			output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{target}) })
			var pathErr *os.PathError
			if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != "." || output != "" {
				t.Fatalf("opening the project root returned %v, output=%q", err, output)
			}
		})
		assertAddProjectSnapshot(t, before)
	}
}

func TestDeploymentInspectionReportsDeniedLookups(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "Dockerfile", "FROM scratch\n")
	writeCoverageFile(t, "deploy/helm/Chart.yaml", "apiVersion: v2\nname: handwritten\nversion: 0.1.0\n")
	before := addProjectSnapshot(t)
	t.Run("root loses search permission", func(t *testing.T) {
		root, err := os.OpenRoot(".")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		restrictCoveragePath(t, ".", 0400)

		if name, err := findGeneratedDeploymentFile(root, "Dockerfile"); name != "" || !errors.Is(err, os.ErrPermission) {
			t.Fatalf("denied file lookup returned %q, %v", name, err)
		}
		if inner, err := openExistingDeploymentRoot(root, "deploy"); inner != nil || !errors.Is(err, os.ErrPermission) {
			if inner != nil {
				_ = inner.Close()
			}
			t.Fatalf("denied directory lookup returned %v, %v", inner, err)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func TestHelmInspectionReportsDeniedTemplateListing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	const templates = "deploy/helm/templates"
	writeCoverageFile(t, templates+"/notes.yaml", "# customized\n")
	before := addProjectSnapshot(t)
	t.Run("templates lose read permission", func(t *testing.T) {
		root, err := os.OpenRoot(templates)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		restrictCoveragePath(t, templates, 0100)
		if name, err := findGeneratedHelmTemplate(root); name != "" || !errors.Is(err, os.ErrPermission) {
			t.Fatalf("denied template listing returned %q, %v", name, err)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func TestHelmInspectionReportsRemovedTemplateListing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux reports a directory read error after unlink")
	}
	enterCacheGenerationScratch(t)
	const templates = "deploy/helm/templates"
	writeCoverageFile(t, "deploy/helm/values.yaml", "replicas: 2\n")
	before := addProjectSnapshot(t)
	if err := os.Mkdir(templates, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(templates)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := os.Remove(templates); err != nil {
		t.Fatal(err)
	}
	name, err := findGeneratedHelmTemplate(root)
	var pathErr *os.PathError
	if name != "" || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Op != "readdirent" {
		t.Fatalf("removed template listing returned %q, %v", name, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmWritePermissionFailurePreservesProject(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := os.MkdirAll("deploy/helm/templates", 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"deploy/helm", "deploy/helm/templates"} {
		absolute, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(absolute, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(absolute, 0700) })
	}
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) })
	if !errors.Is(err, os.ErrPermission) || !strings.HasPrefix(err.Error(), "write ") || strings.Contains(output, "generated") {
		t.Fatalf("write permission error was hidden or reported success: %v %q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmTemplateWriteFailureRestoresPreviousChart(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "deploy/helm/.helmignore", "*.local\n")
	if err := os.Remove("origin/post.luxo"); err != nil {
		t.Fatal(err)
	}
	templates, err := filepath.Abs("deploy/helm/templates")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(templates, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(templates, 0700) })
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) })
	if !errors.Is(err, os.ErrPermission) || output != "" {
		t.Fatalf("regeneration failure: %v %q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployHelmDirectoryPreparationErrorsLeaveProjectUnchanged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	for _, tc := range []struct {
		name, path, problem string
		mode                os.FileMode
	}{
		{"cannot open project root", ".", "open .", 0100},
		{"cannot create deployment directory", ".", "mkdir deploy", 0500},
		{"cannot inspect chart directory", "deploy", "deploy/helm", 0400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepareDeployProject(t, "example.com/deploy-probe")
			if tc.path == "deploy" {
				writeCoverageFile(t, "deploy/custom.yaml", "# existing deployment settings\n")
			}
			before := addProjectSnapshot(t)
			if !t.Run("blocked", func(t *testing.T) {
				restrictCoveragePath(t, tc.path, tc.mode)
				output, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) })
				if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), tc.problem) || output != "" {
					t.Fatalf("directory preparation returned %v, output=%q", err, output)
				}
			}) {
				return
			}
			assertAddProjectSnapshot(t, before)
			if _, err := captureCLIResponse(t, func() error { return runDeploy(nil, []string{"helm"}) }); err != nil {
				t.Fatal(err)
			}
			assertDeployArtifactContains(t, "deploy/helm/templates/module-post-service.yaml", ".Values.modules.post")
			assertHelmPublicationClean(t)
		})
	}
}

func TestDeployHelmDirectoryPermissionChangesKeepChart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	prepareDeployProject(t, "example.com/deploy-probe")
	if _, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	t.Run("chart cannot be reopened after locking", func(t *testing.T) {
		// The lock is acquired before the chart loses read permission.
		checkpoint := &cliTestCheckpoint{Context: t.Context(), at: 4, reached: func() {
			restrictCoveragePath(t, helmChartDirectory, 0300)
		}}
		output, err := captureCLIResponse(t, func() error { return runDeployHelm(checkpoint) })
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != helmChartDirectory ||
			!strings.Contains(err.Error(), "write "+helmChartDirectory) || output != "" {
			t.Fatalf("reopening Helm chart returned %v, output=%q", err, output)
		}
	})
	// Rooted lock cleanup can also fail while the chart is unreadable.
	// With permissions restored, the next invocation recovers the lock.
	if _, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	assertHelmPublicationClean(t)
	t.Run("current templates cannot be listed", func(t *testing.T) {
		chart, err := os.OpenRoot(helmChartDirectory)
		if err != nil {
			t.Fatal(err)
		}
		defer chart.Close()
		restrictCoveragePath(t, helmChartDirectory+"/templates", 0100)
		files := map[string][]byte{"Chart.yaml": []byte("name: updated\n")}
		paths, retired, err := applyHelmChart(chart, files)
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != "templates" ||
			len(paths) != 0 || len(retired) != 0 {
			t.Fatalf("retired template listing returned paths=%v, retired=%v, error=%v", paths, retired, err)
		}
	})
	assertAddProjectSnapshot(t, before)
	assertHelmPublicationClean(t)
}

func TestHelmPreparationPropagatesDeniedStagePermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "Chart.yaml", "name: previous\n")
	writeCoverageFile(t, "private/backup.yaml", "name: recovery\n")
	root := openPublicationTestRoot(t)
	files := map[string][]byte{"Chart.yaml": []byte("name: replacement\n")}
	before := addProjectSnapshot(t)
	t.Run("cannot create stage", func(t *testing.T) {
		restrictCoveragePath(t, ".", 0500)
		paths, retired, err := applyHelmChart(root, files)
		if !errors.Is(err, os.ErrPermission) || len(paths) != 0 || len(retired) != 0 {
			t.Fatalf("creating stage returned paths=%v, retired=%v, error=%v", paths, retired, err)
		}
	})
	t.Run("stage loses write permission", func(t *testing.T) {
		restrictCoveragePath(t, "private", 0500)
		updates, retired, err := prepareHelmChanges(root, "private", []string{"Chart.yaml"}, files)
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "write Chart.yaml") ||
			len(updates) != 0 || len(retired) != 0 {
			t.Fatalf("staging returned updates=%v, retired=%v, error=%v", updates, retired, err)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func TestHelmApplyReportsTargetLookupPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged directory permissions")
	}
	enterCacheGenerationScratch(t)
	const path = "templates/module-post-service.yaml"
	writeCoverageFile(t, path, "# current service\n")
	root := openPublicationTestRoot(t)
	previous, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	change := helmChartChange{path: path, previous: previous, backup: "backup.yaml"}
	before := addProjectSnapshot(t)
	t.Run("cannot recheck current target", func(t *testing.T) {
		restrictCoveragePath(t, "templates", 0400)
		if err := applyHelmChange(root, &change); !errors.Is(err, os.ErrPermission) || change.saved {
			t.Fatalf("target lookup returned %v, backup saved=%t", err, change.saved)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func assertHelmPublicationClean(t *testing.T) {
	t.Helper()
	assertPublicationMissing(t, helmChartDirectory+"/.luxo-helm.lock.tmp")
	entries, err := os.ReadDir(helmChartDirectory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".luxo-helm-") {
			t.Errorf("private Helm staging directory remains: %s", entry.Name())
		}
	}
}

func TestDeployHelmRetainsSymlinkForRetiredModule(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := "deploy/helm/templates/module-post-service.yaml"
	if err := os.Rename(path, "saved-service.yaml"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../saved-service.yaml", path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("origin/post.luxo"); err != nil {
		t.Fatal(err)
	}
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(path); err != nil || target != "../../../saved-service.yaml" {
		t.Fatalf("user symlink changed: %q, %v", target, err)
	}
	assertDeployArtifactContains(t, "saved-service.yaml", ".Values.modules.post")
}

func TestDeployHelmUsesWritableChartUnderReadonlyProject(t *testing.T) {
	prepareDeployProject(t, "example.com/deploy-probe")
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("origin/post.luxo"); err != nil {
		t.Fatal(err)
	}
	project, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(project, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(project, 0700) })
	if err := runDeployHelm(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat("deploy/helm/templates/module-post-service.yaml"); !os.IsNotExist(err) {
		t.Fatalf("retired template was not removed: %v", err)
	}
}
