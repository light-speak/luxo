package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/scanner"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/benchlayout"
)

func TestCompactFixturesMatchNativeProjectionsInBothArms(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pkg, profile string
		fixtures     map[string]string
	}{
		{"pkg/lux/api", "api-static-value-params", map[string]string{
			"request_value_bench_test.go":      "e18ce1b22bd7037e8d987cd61f82310f52c9fa583e85b04752c5bea3c67486c3",
			"request_value_test.go":            "5e977cca9dd55aff5c1c5a02a6a862c5b6c8ac21d275dd055c23cd893394f769",
			"request_legacy_reference_test.go": "7b9c4f7403501466b38d166e0c52b986c214a0c6e1ee3b26c6efe7a49d6251e5",
		}},
		{"pkg/lux/rpc", "rpc-frame-reuse", map[string]string{
			"frame_prepared_bench_test.go": "c7407c7b91bd9a0f352f7059b64df3a97274f4904563c12f7fde6a3e9a683ad5",
		}},
		{"pkg/lux/pg", "pg-duration-write-reject", map[string]string{
			"duration_bind_bench_test.go": "549c6791300094dbf71c0c220bbd6a1bd86b6d0c1e7c7b7da97b90506ae2b322",
		}},
		{"pkg/lux/api", "api-stream-source-release", map[string]string{
			"stream_prepare_bench_test.go": "cee24dfcfa86a19886246a63abe792d49a781778e0808002f0354d804911eb62",
		}},
		{"pkg/lux/pg", "pg-database-binding", map[string]string{
			"duration_bind_bench_test.go": "8969f64e7d5a80f06b7bb2ab9f7900465de7e3ebcc3f09fd23a3996aad4ba862",
		}},
		{"pkg/lux/pg", "pg-sql-trace", map[string]string{
			"trace_test.go": "d98430ae89a21da392e789cd682dfed19282c8f046b0e6abc8ba6e1b37bdcc3a",
		}},
		{"pkg/lux/pg", "pg-bound-query", map[string]string{
			"duration_bind_bench_test.go": "1a5c6700c1d3cf66b652ba4e747ddfb413bb6b6307f375758de264158799b9c3",
			"query_methods_test.go":       "f52b588587f1b7ac49d8c825fc678d099384fd2025455972c8969963e137d175",
		}},
		{"pkg/lux/pg", "pg-builder-unique-assignments", map[string]string{
			"query_methods_bench_test.go": "529fc6ef0e47dd9c3251840ad286187bf9986d4b65055c9c13440f6534c91fce",
		}},
		{"pkg/semantic", "semantic-identity-field-lookup", map[string]string{
			"analyzer_bench_test.go": "3296dba49d96e77441508efa15c0bf81a40ccfbb00ab956626ff1187f1e2b032",
		}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			for _, baseline := range []bool{true, false} {
				verifyCompactFixtureOverlay(t, root, tc.pkg, tc.profile, tc.fixtures, baseline)
			}
		})
	}
}

func verifyCompactFixtureOverlay(t *testing.T, root, pkg, profile string, fixtures map[string]string, baseline bool) {
	t.Helper()
	overlay, cleanup, err := compileOverlay(root, pkg, baseline, profile)
	if err != nil || overlay == "" {
		t.Fatalf("overlay for baseline %v = %q, %v", baseline, overlay, err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	body, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var data struct{ Replace map[string]string }
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, witness := range fixtures {
		names = append(names, name)
		path := filepath.Join(root, pkg, name)
		rendered, err := os.ReadFile(data.Replace[path])
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprintf("%x", sha256.Sum256(rendered))
		if got != witness || !strings.Contains(performanceProfile, name+"="+witness) {
			t.Fatalf("fixture %s differs from its bound native witness: %s", name, got)
		}
		delete(data.Replace, path)
	}
	verifyOnlyListedTestFiles(t, data.Replace, filepath.Join(root, pkg), names...)
}

func TestPGIsolatedProfilesRequireConcreteAdapter(t *testing.T) {
	root := newBenchmarkRunTree(t)
	if _, err := performancePackages(root, benchlayout.PGPackage, "pg-database-binding"); err == nil ||
		!strings.Contains(err.Error(), "missing benchmark package pkg/lux/pg") {
		t.Fatalf("expected a missing package error for an empty benchmark tree, got %v", err)
	}
	writeBenchmarkRunFixture(t, root, "pkg/lux/dialect/pg/read_only_test.go", "package pg")
	for _, profile := range []string{"pg-duration-write-reject", "pg-database-binding", "pg-builder-unique-assignments", "pg-bound-query", "pg-sql-trace"} {
		t.Run(profile, func(t *testing.T) {
			for _, command := range []string{"compile-performance", "compile-performance-baseline", "run-performance"} {
				err := run([]string{command, root, filepath.Join(root, "bin"), "pkg/lux/pg", profile}, nil, io.Discard, io.Discard)
				if err == nil || !strings.Contains(err.Error(), "missing benchmark package pkg/lux/pg") {
					t.Fatalf("%s did not require the adapter package: %v", command, err)
				}
			}
		})
	}
}

func TestPGIsolatedProfilesUseOnlyConcreteAdapter(t *testing.T) {
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, "pkg/lux/dialect/pg/read_only_test.go", "package pg")
	writeBenchmarkRunFixture(t, root, "pkg/lux/pg/adapter_test.go", "package pg")
	for _, profile := range []string{"pg-duration-write-reject", "pg-database-binding", "pg-builder-unique-assignments", "pg-bound-query", "pg-sql-trace"} {
		got, err := performancePackages(root, benchlayout.PGPackage, profile)
		if err != nil || !slices.Equal(got, []string{benchlayout.PGPackage}) {
			t.Fatalf("%s benchmark packages = %v, %v", profile, got, err)
		}
	}
	got, err := performancePackages(root, benchlayout.PGPackage, benchlayout.DefaultProfile)
	if err != nil || !slices.Equal(got, []string{benchlayout.PGPackage, "pkg/lux/dialect/pg"}) {
		t.Fatalf("ordinary PG inventory packages = %v, %v", got, err)
	}
}

func TestProjectCompactBenchmarkRejectsMalformedFixture(t *testing.T) {
	const path = "broken_bench_test.go"
	fixture := pairedBenchmarkFixture{functions: []string{"BenchmarkBroken"}}
	got, err := projectCompactBenchmark(path, []byte("package bench\nfunc BenchmarkBroken("), fixture)
	parseErrors, ok := err.(scanner.ErrorList)
	if got != nil || !ok || len(parseErrors) == 0 || parseErrors[0].Pos.Filename != path {
		t.Fatalf("malformed fixture returned %q, %v", got, err)
	}
}

func TestCompactFixtureRejectsChangedFrozenPrevious(t *testing.T) {
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, "pkg/lux/api/request_legacy_reference_test.go", "package api")
	_, cleanup, err := compileOverlay(root, "pkg/lux/api", false, "api-static-value-params")
	if cleanup != nil || err == nil || !strings.Contains(err.Error(), "verified source") {
		t.Fatalf("changed frozen previous reader accepted: %v", err)
	}
}

func TestPGSQLTraceFixtureRejectsChangedSourceAndProjection(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("../..", benchlayout.PGPackage, pgSQLTraceFixtureName))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"source", "projection"} {
		t.Run(mode, func(t *testing.T) {
			fixture := compactBenchmarkFixtures[benchlayout.PGSQLTraceProfile][0]
			body := slices.Clone(source)
			if mode == "source" {
				body[0] = 'P'
			} else {
				fixture.keepLines = []benchmarkLineSpan{{1, 1}}
			}
			root := newBenchmarkRunTree(t)
			path := filepath.Join(benchlayout.PGPackage, pgSQLTraceFixtureName)
			writeBenchmarkRunFixture(t, root, path, string(body))
			_, err := fixture.writeProjection(filepath.Join(root, path), root, projectCompactBenchmark)
			if err == nil || !strings.Contains(err.Error(), "verified "+mode) {
				t.Fatalf("changed SQL trace %s accepted: %v", mode, err)
			}
		})
	}
}
