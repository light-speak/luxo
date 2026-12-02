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
