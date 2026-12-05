package report

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"luxo-benchmark/internal/environment"
	"luxo-benchmark/internal/load"
)

func evidenceDirectory(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("../../../../.tmp", "comparison-report-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	return root
}

func put(t *testing.T, root, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, name), raw, 0644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) string {
	root := evidenceDirectory(t)
	put(t, root, "manifest.json", Manifest{Config: Configuration{Rounds: 4, Size: 4096, Concurrency: 8}, EnvironmentPolicy: environment.DefaultPolicy()})
	for round := 1; round <= 4; round++ {
		for _, kind := range Frameworks {
			path := casePath(round, kind)
			put(t, root, filepath.Join(path, "status.json"), Status{Round: round, Framework: kind, Valid: true})
			put(t, root, filepath.Join(path, "result.json"), Result{Framework: kind, Size: 4096, Concurrency: 8, PayloadSHA256: payloadHash(4096), Valid: true, Warmup: load.Result{Success: 10, ElapsedSeconds: 5, Throughput: 2}, Measurement: load.Result{Success: uint64(1000 * round), ElapsedSeconds: 10, Throughput: float64(100 * round), P50Ns: 100, P95Ns: 200, P99Ns: 300}})
			put(t, root, filepath.Join(path, "after.json"), environment.Sample{ThermalOK: true})
			put(t, root, filepath.Join(path, "environment.jsonl"), Observation{Ready: true, Sample: environment.Sample{HostIdle: 90, DockerCPUs: 4, DockerCPU: 1, DockerMemory: 20, ThermalOK: true, DockerPing: 20 * time.Millisecond}})
		}
	}
	return root
}

func TestCompleteComparison(t *testing.T) {
	summary, err := Read(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if !summary.Complete || len(summary.Rows) != 4 || len(summary.Issues) != 0 {
		t.Fatal(summary)
	}
	for _, row := range summary.Rows {
		if row.RPS.Median != 250 || row.RPS.Min != 100 || row.RPS.Max != 400 || row.Rounds != 4 {
			t.Fatal(row)
		}
	}
}

func TestOldPolicyIsNotReinterpretedAsNewEvidence(t *testing.T) {
	root := fixture(t)
	policy := environment.DefaultPolicy()
	policy.Version = ""
	policy.MinHostIdle = 80
	put(t, root, "manifest.json", Manifest{Config: Configuration{Rounds: 4, Size: 4096, Concurrency: 8}, EnvironmentPolicy: policy})
	summary, err := Read(root)
	if err != nil || summary.Complete || len(summary.Rows) != 0 || len(summary.Issues) == 0 {
		t.Fatal("old policy silently reclassified", summary, err)
	}
}

func TestRejectedCaseDoesNotProduceRanking(t *testing.T) {
	for _, test := range []struct {
		name, file string
		value      any
	}{
		{"failed_status", "status.json", Status{Round: 1, Framework: "luxo", Error: "environment busy"}},
		{"failed_requests", "result.json", Result{Valid: true, Measurement: load.Result{Success: 10, Failures: 1}}},
		{"wrong_payload", "result.json", Result{Framework: "luxo", Size: 4096, Concurrency: 8, Valid: true, PayloadSHA256: "wrong"}},
		{"thermal", "after.json", environment.Sample{ThermalOK: false}},
		{"missing_quiet_window", "environment.jsonl", Observation{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := fixture(t)
			put(t, root, filepath.Join("01-luxo", test.file), test.value)
			summary, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			if summary.Complete || len(summary.Issues) == 0 {
				t.Fatal("invalid evidence accepted", summary)
			}
		})
	}
}

func TestMissingCaseAndIncompleteRounds(t *testing.T) {
	root := fixture(t)
	if err := os.Remove(filepath.Join(root, "01-luxo", "status.json")); err != nil {
		t.Fatal(err)
	}
	summary, err := Read(root)
	if err != nil || summary.Complete {
		t.Fatal(summary, err)
	}
	put(t, root, "manifest.json", Manifest{Config: Configuration{Rounds: 3, Size: 4096, Concurrency: 8}})
	summary, err = Read(root)
	if err != nil || summary.Complete {
		t.Fatal(summary, err)
	}
}

func TestMalformedManifest(t *testing.T) {
	root := evidenceDirectory(t)
	if _, err := Read(root); err == nil {
		t.Fatal("missing manifest accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte("{} {}"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root); err == nil {
		t.Fatal("trailing document accepted")
	}
}

func TestLoadValidation(t *testing.T) {
	valid := load.Result{Success: 100, ElapsedSeconds: 10, Throughput: 10}
	if err := validLoad(valid, 10); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*load.Result){
		func(r *load.Result) { r.ElapsedSeconds = math.NaN() },
		func(r *load.Result) { r.ElapsedSeconds = 9.9 },
		func(r *load.Result) { r.Throughput = math.Inf(1) },
		func(r *load.Result) { r.Throughput = 11 },
		func(r *load.Result) { r.FirstError = "failed" },
		func(r *load.Result) { r.Success = 0 },
	} {
		r := valid
		change(&r)
		if err := validLoad(r, 10); err == nil {
			t.Fatal("invalid load accepted", r)
		}
	}
}

func TestQuietEvidenceDoesNotReusePreviousFields(t *testing.T) {
	root := fixture(t)
	path := filepath.Join(root, "01-luxo", "environment.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("\n{}\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	summary, err := Read(root)
	if err != nil || summary.Complete || len(summary.Rows) != 0 {
		t.Fatal(summary, err)
	}
}
