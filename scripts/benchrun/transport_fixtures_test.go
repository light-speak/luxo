package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Only the projected test files are available to an isolated benchmark.
// Building the ordinary RPC tests would also bring in the handshake helpers.
func TestPoolReturnRejectionRunsInIsolation(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	overlay, cleanup, err := compileOverlay(root, "pkg/lux/rpc", false, "rpc-pool-return-rejection")
	if err != nil || overlay == "" || cleanup == nil {
		t.Fatalf("missing pool benchmark overlay: %q, %v", overlay, err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	cmd := exec.CommandContext(t.Context(), "go", "test", "-trimpath", "-overlay="+overlay,
		"-run=^$", "-bench=^BenchmarkRPCPoolReturnRejection$", "-benchtime=1x", "-cpu=2", "./pkg/lux/rpc")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated RPC pool benchmark: %v\n%s", err, out)
	}
	results := string(out)
	for _, operation := range []string{"full/before", "full/after", "closed/before", "closed/after"} {
		if !strings.Contains(results, "BenchmarkRPCPoolReturnRejection/"+operation+"-2") {
			t.Errorf("missing %s in isolated results:\n%s", operation, out)
		}
	}
}

func TestSignedNativeBenchmarkProjections(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pkg, profile string
		digests      map[string]string
	}{
		{"pkg/lux/rpc", "rpc-pool-return-rejection", map[string]string{
			"pool_close_bench_test.go":     "53276ef3d60f8877b547366a08cc40c01d544aefabcb8324b4d08d8d21aa74d4",
			"pool_close_reference_test.go": "fcc0420ced334c576a4351af094b356c4f3db2950f49fc4f90dcbce34f0deb98",
			"pool_lifecycle_test.go":       "1493983cd599a3494d6ddcd985c0ae811126a47b22d993ec0231b17c4019f522",
		}},
		{"pkg/lux/h2transport", "h2-task-deadline-replacement", map[string]string{
			"scheduling_test.go": "ca6cb3a6f7508e703de80f936f274a143ccf9d516b9167f1b8e5c16a2c0b47b1",
		}},
		{"pkg/lux/h2transport", "h2-reserve-data", map[string]string{
			"window_test.go": "31f00d34a2889896ba2f311c6056d388a804102c998a5e4790a479406cead7f9",
		}},
		{"pkg/semantic", "semantic-scope-lookup", map[string]string{"scope_bench_test.go": ""}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			if !strings.Contains(performanceProfile, "\n"+tc.profile+"-overlay-v1 ") {
				t.Error("missing native projection fingerprint")
			}
			for _, baseline := range []bool{true, false} {
				verifySignedNativeOverlay(t, root, tc.pkg, tc.profile, tc.digests, baseline)
			}
			for name := range tc.digests {
				verifySignedFixtureRejectsDrift(t, root, tc.pkg, tc.profile, name, tc.digests)
			}
		})
	}
}

func verifySignedNativeOverlay(t *testing.T, root, pkg, profile string, digests map[string]string, baseline bool) {
	t.Helper()
	path, cleanup, err := compileOverlay(root, pkg, baseline, profile)
	if err != nil || path == "" {
		t.Fatalf("missing overlay for baseline=%v: %q, %v", baseline, path, err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &overlay); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, pkg)
	retained := make([]string, 0, len(digests))
	for name, wanted := range digests {
		retained = append(retained, name)
		// An empty projected digest requires the original source path.
		if wanted == "" {
			continue
		}
		source := filepath.Join(dir, name)
		body, err := os.ReadFile(overlay.Replace[source])
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(body)); got != wanted {
			t.Fatalf("%s SHA = %s, want %s", name, got, wanted)
		}
		delete(overlay.Replace, source)
	}
	verifyOnlyListedTestFiles(t, overlay.Replace, dir, retained...)
}

func verifySignedFixtureRejectsDrift(t *testing.T, root, pkg, profile, missing string, fixtures map[string]string) {
	t.Helper()
	target := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, target, filepath.Join(pkg, "ordinary_test.go"), "package "+filepath.Base(pkg)+"\n")
	for name := range fixtures {
		if name == missing {
			continue
		}
		path := filepath.Join(pkg, name)
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		writeBenchmarkRunFixture(t, target, path, string(data))
	}
	if _, cleanup, err := compileOverlay(target, pkg, false, profile); cleanup != nil || err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("expected missing fixture %s, got %v", missing, err)
	}
	writeBenchmarkRunFixture(t, target, filepath.Join(pkg, missing), "package "+filepath.Base(pkg)+"\n// changed fixture\n")
	if _, cleanup, err := compileOverlay(target, pkg, true, profile); cleanup != nil || err == nil ||
		!strings.Contains(err.Error(), "verified source") {
		t.Fatalf("changed fixture %s was not rejected: %v", missing, err)
	}
}

func TestTransportFixtureRequiresSignedOrderedProjection(t *testing.T) {
	path, err := filepath.Abs("../../pkg/lux/h2transport/scheduling_test.go")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(source))
	for _, tc := range []struct {
		name, want string
		fixture    signedBenchmarkTestFile
	}{
		{"missing source record", "verified source digest", signedBenchmarkTestFile{}},
		{"missing projection digest", "verified projection digest", signedBenchmarkTestFile{sourceSHA: digest, lines: [][2]int{{195, 226}}}},
		{"missing projection spans", "verified source spans", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest}},
		{"overlapping in-range spans", "invalid source span", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest, lines: [][2]int{{195, 226}, {224, 225}}}},
		{"out of range", "invalid source span", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest, lines: [][2]int{{195, 1 << 20}}}},
		{"reversed bounds", "invalid source span", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest, lines: [][2]int{{226, 195}}}},
		{"zero bounds", "invalid source span", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest, lines: [][2]int{{0, 226}}}},
		{"wrong projection digest", "does not match the verified projection", signedBenchmarkTestFile{sourceSHA: digest, projectionSHA: digest, lines: [][2]int{{195, 226}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			got, err := projectSignedBenchmarkTestFile(path, workspace, tc.fixture, true)
			if got != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("malformed projection = %q, %v, want %q", got, err, tc.want)
			}
			if _, err := os.Lstat(filepath.Join(workspace, filepath.Base(path))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid projection wrote a file: %v", err)
			}
		})
	}
}

func TestTransportFixtureReadFailureAndUnknownProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing_test.go")
	if got, err := projectSignedBenchmarkTestFile(path, dir, signedBenchmarkTestFile{}, true); got != "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing input read = %q, %v", got, err)
	}
	if got, cleanup, err := transportBenchmarkOverlay(dir, "pkg/lux/rpc", "unregistered"); got != "" || cleanup != nil ||
		err == nil || !strings.Contains(err.Error(), "missing signed fixtures") {
		t.Fatalf("unregistered fixture profile = %q, %v", got, err)
	}
}

func TestTransportFixtureRejectsPackageSetupInExcludedFile(t *testing.T) {
	const pkg = "pkg/lux/h2transport"
	const profile = "h2-task-deadline-replacement"
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, filepath.Join(pkg, "unrelated_test.go"), "package h2transport\nfunc TestMain() {}\n")
	if path, cleanup, err := compileOverlay(root, pkg, false, profile); path != "" || cleanup != nil ||
		err == nil || !strings.Contains(err.Error(), "cannot isolate test package setup") {
		t.Fatalf("unexpected test setup was accepted: %q, %v", path, err)
	}
}
