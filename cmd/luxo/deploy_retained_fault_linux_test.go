//go:build linux && (amd64 || arm64)

package main

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/codegen"
	"golang.org/x/sys/unix"
)

const composeRetainedFaultMode = "LUXO_TEST_COMPOSE_RETAINED_FAULT"

func TestDeployComposeRequiresRetainedIgnoreSync(t *testing.T) {
	const mode = "LUXO_TEST_COMPOSE_RETAINED_IGNORE_SYNC"
	if scenario := os.Getenv(mode); scenario != "" {
		requireCLIFaultChild(t)
		testRetainedComposeIgnoreSync(t, scenario)
		return
	}
	for _, scenario := range []string{"repeat", "changed"} {
		t.Run(scenario, func(t *testing.T) {
			runGenerationApplyIdentityChild(t, "^TestDeployComposeRequiresRetainedIgnoreSync$", mode+"="+scenario, t.TempDir())
		})
	}
}

func testRetainedComposeIgnoreSync(t *testing.T, scenario string) {
	t.Helper()
	deploy := prepareRetainedComposeOutputs(t)
	before := addProjectSnapshot(t)
	if scenario == "changed" {
		deploy.Dockerfile = append(deploy.Dockerfile, '\n')
		testChangedComposeIgnoreSync(t, deploy, before)
		return
	}
	runtime.LockOSThread()
	checkpoint := &cliTestCheckpoint{
		Context: t.Context(), at: 6, reached: func() { installRetainedTestIOFault(t, unix.SYS_FSYNC) },
	}
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(checkpoint, root, deploy)
		if journal.transaction != nil {
			t.Fatal("publication began before syncing the retained ignore")
		}
		return err
	})
	if !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), "sync retained Docker ignore") {
		t.Fatalf("publication did not preserve the retained ignore sync error: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func testChangedComposeIgnoreSync(t *testing.T, deploy *codegen.DeployFiles, before map[string]string) {
	t.Helper()
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(t.Context(), root, deploy)
		if err != nil {
			return err
		}
		applied := errors.New("publication began before syncing the retained ignore")
		fault := make(chan error, 1)
		go func() {
			defer close(fault)
			// Exiting retires this thread and leaves recovery free of the injected fault.
			runtime.LockOSThread()
			installRetainedTestIOFault(t, unix.SYS_FSYNC)
			fault <- commitGenerationPublication(t.Context(), root, journal, func(*os.Root, *generationTransaction, generationEntry) error {
				return applied
			})
		}()
		commitErr, ran := <-fault
		if !ran || errors.Is(commitErr, applied) || !errors.Is(commitErr, unix.EIO) ||
			!strings.Contains(commitErr.Error(), "sync retained Docker ignore") {
			t.Errorf("publication did not preserve the retained ignore sync error: %v", commitErr)
		}
		return restoreGenerationPublication(root)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployComposeRetainedPropagatesNativeIOFaults(t *testing.T) {
	if mode := os.Getenv(composeRetainedFaultMode); mode != "" {
		requireCLIFaultChild(t)
		testComposeRetainedIOFault(t, mode)
		return
	}
	for _, mode := range []string{"file sync", "directory sync", "ignore read"} {
		t.Run(mode, func(t *testing.T) {
			runGenerationApplyIdentityChild(t, "^TestDeployComposeRetainedPropagatesNativeIOFaults$", composeRetainedFaultMode+"="+mode, t.TempDir())
		})
	}
}

func testComposeRetainedIOFault(t *testing.T, mode string) {
	t.Helper()
	deploy := prepareRetainedComposeOutputs(t)
	before := addProjectSnapshot(t)
	// Keep the filtered thread out of Go's thread pool and other tests.
	runtime.LockOSThread()
	if mode == "ignore read" {
		root := openPublicationTestRoot(t)
		snapshot, update, err := planComposeIgnore(root)
		if err != nil || update != nil {
			t.Fatalf("initial ignore observation: %q, %v", update, err)
		}
		installRetainedTestIOFault(t, unix.SYS_PREAD64)
		if err := snapshot.revalidateRetained(root); !errors.Is(err, unix.EIO) {
			t.Fatalf("reread masked file I/O failure: %v", err)
		}
		return
	}
	var phase int
	var operation string
	switch mode {
	case "file sync":
		phase, operation = 3, "write Dockerfile"
	case "directory sync":
		phase, operation = 5, "sync Compose publication directory"
	default:
		t.Fatalf("unexpected fault mode %q", mode)
	}
	checkpoint := &cliTestCheckpoint{
		Context: t.Context(), at: phase, reached: func() { installRetainedTestIOFault(t, unix.SYS_FSYNC) },
	}
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareComposePublication(checkpoint, root, deploy)
		if journal.transaction != nil {
			t.Fatal("retention after a failed Sync began a transaction")
		}
		return err
	})
	if !errors.Is(err, unix.EIO) || !strings.Contains(err.Error(), operation) || checkpoint.checks != phase {
		t.Fatalf("Sync failure lost its original operation: %v (check %d)", err, checkpoint.checks)
	}
	assertAddProjectSnapshot(t, before)
}

func TestDeployPlanningPropagatesNativeIOFaults(t *testing.T) {
	const variable = "LUXO_TEST_DEPLOYMENT_PLANNING_FAULT"
	if mode := os.Getenv(variable); mode != "" {
		requireCLIFaultChild(t)
		runtime.LockOSThread()
		if mode == "Helm stage mode" {
			checkHelmStagingModeIOFault(t)
		} else {
			checkComposeIgnorePlanningIOFault(t, mode)
		}
		return
	}
	for _, mode := range []string{"ignore tail read", "ignore full read", "ignore post-read stat", "Helm stage mode"} {
		t.Run(mode, func(t *testing.T) {
			prepareDeploymentIOFaultFixture(t, mode)
			dir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			runGenerationApplyIdentityChild(t, "^TestDeployPlanningPropagatesNativeIOFaults$", variable+"="+mode, dir)
			assertAddProjectSnapshot(t, before)
		})
	}
}

func prepareDeploymentIOFaultFixture(t *testing.T, mode string) {
	t.Helper()
	if mode == "Helm stage mode" {
		prepareDeployProject(t, "example.com/deploy-probe")
		writeCoverageFile(t, helmChartDirectory+"/Chart.yaml", "apiVersion: v2\nname: previous\nversion: 0.1.0\n")
		return
	}
	_ = prepareRetainedComposeOutputs(t)
	if mode == "ignore full read" {
		writeCoverageFile(t, composeDockerIgnore, "cache/\n")
	}
}

func checkComposeIgnorePlanningIOFault(t *testing.T, mode string) {
	t.Helper()
	root := openPublicationTestRoot(t)
	switch mode {
	case "ignore tail read", "ignore full read":
		trap := uint32(unix.SYS_PREAD64)
		if mode == "ignore full read" {
			trap = unix.SYS_READ
		}
		installRetainedTestIOFault(t, trap)
		journal, err := prepareComposePublication(t.Context(), root, &codegen.DeployFiles{})
		var pathErr *os.PathError
		if journal.transaction != nil || !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) ||
			pathErr.Op != "read" || !strings.Contains(err.Error(), "protect Docker build context in "+composeDockerIgnore) {
			t.Fatalf("ignore planning lost its read failure or began a publication: %v", err)
		}
	case "ignore post-read stat":
		expected, err := root.Lstat(composeDockerIgnore)
		if err != nil {
			t.Fatal(err)
		}
		installRetainedTestIOFault(t, unix.SYS_NEWFSTATAT)
		info, data, err := readComposeIgnoreUpdate(root, composeDockerIgnore, expected)
		var pathErr *os.PathError
		if info != nil || data != nil || !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "statat" {
			t.Fatalf("ignore planning masked the final lookup failure: info=%v, data=%q, error=%v", info, data, err)
		}
	default:
		t.Fatalf("unexpected fault mode %q", mode)
	}
}

func checkHelmStagingModeIOFault(t *testing.T) {
	t.Helper()
	installRetainedTestIOFault(t, unix.SYS_FCHMODAT2)
	output, err := captureCLIResponse(t, func() error { return runDeployHelm(t.Context()) })
	var pathErr *os.PathError
	if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "chmodat" ||
		!strings.Contains(err.Error(), "write Chart.yaml:") || output != "" {
		t.Fatalf("Helm staging lost the mode error or reported success: %v, output=%q", err, output)
	}
	assertHelmPublicationClean(t)
}

func TestHelmRecoveryKeepsFilesAfterNativeStatFaults(t *testing.T) {
	const variable = "LUXO_TEST_HELM_RECOVERY_STAT_FAULT"
	if mode := os.Getenv(variable); mode != "" {
		requireCLIFaultChild(t)
		checkHelmRecoveryStatFault(t, mode)
		return
	}
	for _, mode := range []string{"backup", "withdrawn"} {
		t.Run(mode, func(t *testing.T) {
			t.Chdir(t.TempDir())
			writeCoverageFile(t, "Chart.yaml", "name: previous\n")
			writeCoverageFile(t, "private/new", "name: replacement\n")
			dir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			runGenerationApplyIdentityChild(t, "^TestHelmRecoveryKeepsFilesAfterNativeStatFaults$", variable+"="+mode, dir)
			assertPublicationContent(t, "private/old", "name: previous\n")
			assertPublicationContent(t, "private/new", "name: replacement\n")
			if mode == "backup" {
				assertPublicationContent(t, "Chart.yaml", "name: previous\n")
				assertPublicationMissing(t, "private/new.withdrawn")
				return
			}
			assertPublicationContent(t, "private/new.withdrawn", "name: replacement\n")
			assertPublicationMissing(t, "Chart.yaml")
		})
	}
}

func checkHelmRecoveryStatFault(t *testing.T, mode string) {
	t.Helper()
	const output = "Chart.yaml"
	root := openPublicationTestRoot(t)
	original, err := root.Lstat(output)
	if err != nil {
		t.Fatal(err)
	}
	change := helmChartChange{path: output, previous: original, staged: "private/new", backup: "private/old"}
	if mode == "withdrawn" {
		if err := applyHelmChange(root, &change); err != nil {
			t.Fatal(err)
		}
	}
	// Root keeps the chart descriptor open. Traversing the one-component
	// private directory uses a temporary descriptor, distinct from the chart's.
	runtime.LockOSThread()
	private, err := root.Open("private")
	if err != nil {
		t.Fatal(err)
	}
	target := int(private.Fd())
	if err := private.Close(); err != nil {
		t.Fatal(err)
	}
	installRetainedTestIOFault(t, unix.SYS_NEWFSTATAT, target)
	var pathErr *os.PathError
	switch mode {
	case "backup":
		err := applyHelmChange(root, &change)
		if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Path != change.backup ||
			!strings.Contains(err.Error(), "read Helm backup") || !change.saved || change.installed != nil {
			t.Fatalf("failed backup lookup lost its recovery information: %v", err)
		}
		if err := rollbackHelmChanges(root, []helmChartChange{change}); err != nil {
			t.Fatalf("failed backup lookup could not be rolled back: %v", err)
		}
	case "withdrawn":
		err := rollbackHelmChanges(root, []helmChartChange{change})
		if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Path != change.staged+".withdrawn" ||
			!strings.Contains(err.Error(), "backup retained at "+change.backup) {
			t.Fatalf("failed withdrawn lookup lost its recovery information: %v", err)
		}
	default:
		t.Fatalf("unexpected fault mode %q", mode)
	}
}
