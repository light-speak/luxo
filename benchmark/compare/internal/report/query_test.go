package report

import (
	"crypto/sha256"
	"fmt"
	contract "luxo-benchmark-contract"
	"luxo-benchmark/internal/environment"
	"luxo-benchmark/internal/load"
	"luxo-benchmark/internal/querysuite"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQueryResultValidation(t *testing.T) {
	c := QueryConfiguration{Rounds: 3, Concurrency: 8, QueryProtocol: "h2"}
	r := QueryResult{Valid: true, Case: "stable page", Protocol: "h2", Workers: 8, RequestBytes: 37, ResponseBytes: 28,
		Warmup:      load.Result{Success: 10, ElapsedSeconds: 5, Throughput: 2},
		Measurement: load.Result{Success: 100, ElapsedSeconds: 10, Throughput: 10, P50Ns: 1, P95Ns: 2, P99Ns: 3}}
	if err := validateQueryResult(r, c); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*QueryResult){
		func(r *QueryResult) { r.Protocol = "h1" }, func(r *QueryResult) { r.Workers = 1 }, func(r *QueryResult) { r.Case = "other" },
		func(r *QueryResult) { r.ResponseBytes = 0 }, func(r *QueryResult) { r.Measurement.Failures = 1 }, func(r *QueryResult) { r.Measurement.P99Ns = 1 },
	} {
		bad := r
		mutate(&bad)
		if err := validateQueryResult(bad, c); err == nil {
			t.Fatal("accepted mismatched result", bad)
		}
	}
}

func TestQueryResourcesRequireAllRoles(t *testing.T) {
	root := evidenceDirectory(t)
	good := QueryResources{Samples: 3, Cores: 0.2, CoveredSeconds: 6, SampledPeakWorkingSet: 1024, Invalid: 1}
	put(t, root, "resource-summary.json", map[string]any{"Containers": map[string]QueryResources{
		"luxo-bench-client-x": good, "luxo-bench-server-x": good, "database": good,
	}})
	values, err := readQueryResources(root, "database")
	if err != nil || len(values) != 3 || values["client"].Invalid != 1 {
		t.Fatal(values, err)
	}
	bad := good
	bad.Samples = 1
	put(t, root, "resource-summary.json", map[string]any{"Containers": map[string]QueryResources{
		"luxo-bench-client-x": bad, "luxo-bench-server-x": good, "database": good,
	}})
	if _, err := readQueryResources(root, "database"); err == nil {
		t.Fatal("accepted insufficient live samples")
	}
	put(t, root, "resource-summary.json", map[string]any{"Containers": map[string]QueryResources{"luxo-bench-client-x": good}})
	if _, err := readQueryResources(root, "database"); err == nil {
		t.Fatal("accepted missing resources")
	}
}

func TestIncompleteQueryRunDoesNotRank(t *testing.T) {
	root := evidenceDirectory(t)
	put(t, root, "manifest.json", QueryConfiguration{Rounds: 1, Concurrency: 8, QueryProtocol: "h2"})
	got, err := ReadQueries(root)
	if err != nil || got.Complete || len(got.Rows) != 0 || len(got.Issues) == 0 {
		t.Fatal(got, err)
	}
	put(t, root, "manifest.json", QueryConfiguration{Rounds: 3, Concurrency: 8, QueryProtocol: "h2"})
	got, err = ReadQueries(root)
	if err != nil || got.Complete || len(got.Rows) != 0 || len(got.Issues) != 9 {
		t.Fatal(got, err)
	}
}

func TestQueryExchangeIdentity(t *testing.T) {
	r := QueryResult{Case: "page", RequestBytes: 1, ResponseBytes: 1}
	valid := []byte(`[{"name":"page","status":200,"request":"YQ==","response":"Yg=="}]`)
	if err := validateQueryExchange(valid, r, false); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`[]`, `[`, `[{"name":"page","status":200,"request":"YWE=","response":"Yg=="}]`, `[{"name":"page","status":404,"request":"YQ==","response":"Yg=="}]`} {
		if err := validateQueryExchange([]byte(raw), r, false); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestQueryJSONBindingUsesVerifiedContent(t *testing.T) {
	manifest := []byte(`[{"name":"page","status":200,"request":"YQ==","response":"eyJpZCI6MX0="}]`)
	body := []byte(`{"id": 1}`)
	result := QueryResult{Case: "page", RequestBytes: 1, ResponseBytes: len(body), PreflightResponse: body}
	if err := validateQueryExchange(manifest, result, true); err != nil {
		t.Fatal(err)
	}
	if err := validateQueryExchange(manifest, result, false); err == nil {
		t.Fatal("accepted unexpected preflight")
	}
	result.PreflightResponse = []byte(`{"id": 2}`)
	if err := validateQueryExchange(manifest, result, true); err == nil {
		t.Fatal("accepted changed response")
	}
}

func TestGraphQLRequiresFourBalancedRounds(t *testing.T) {
	root := evidenceDirectory(t)
	c := QueryConfiguration{Rounds: 3, Concurrency: 8, QueryProtocol: "h2", QueryGraphQL: true}
	put(t, root, "manifest.json", c)
	got, err := ReadQueries(root)
	if err != nil || got.Complete || len(got.Rows) != 0 || len(got.Issues) != 1 {
		t.Fatal(got, err)
	}
	c.Rounds = 4
	put(t, root, "manifest.json", c)
	got, err = ReadQueries(root)
	if err != nil || got.Complete || len(got.Rows) != 0 || len(got.Issues) != 16 {
		t.Fatal(got, err)
	}
}

func TestCompleteQueryComparisons(t *testing.T) {
	for _, suite := range []querysuite.Suite{{GraphQL: true}, {GraphQL: true, Connect: true}, {ConnectCodecs: true}} {
		t.Run(fmt.Sprint(suite), func(t *testing.T) { checkCompleteQueryComparison(t, suite) })
	}
}

func checkCompleteQueryComparison(t *testing.T, suite querysuite.Suite) {
	t.Helper()
	root := evidenceDirectory(t)
	names := suite.Names()
	rounds := len(names)
	c := QueryConfiguration{Rounds: rounds, Concurrency: 8, QueryProtocol: "h2", QueryGraphQL: suite.GraphQL, QueryConnect: suite.Connect, QueryConnectCodecs: suite.ConnectCodecs, QueryAssets: root, DatabaseContainer: "database", QueryCase: "stable page"}
	put(t, root, "manifest.json", c)
	for _, kind := range names {
		name := kind + "-h2-cases.json"
		body := []byte{2}
		var preflight []byte
		if kind == "connect-json-pg" {
			body, preflight = []byte(`{"id":1}`), []byte(`{"id": 1}`)
		}
		put(t, root, name, []contract.Exchange{{Name: "stable page", Request: []byte{1}, Response: body, Status: 200}})
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		for round := 1; round <= rounds; round++ {
			putQueryEvidence(t, root, kind, round, fmt.Sprintf("%x", sha256.Sum256(raw)), preflight)
		}
	}
	got, err := ReadQueries(root)
	if err != nil || !got.Complete || len(got.Rows) != len(names) || len(got.Cases) != len(names)*rounds {
		t.Fatal(got, err)
	}
	if err = os.Remove(filepath.Join(root, casePath(rounds, names[len(names)-1]), "result.json")); err != nil {
		t.Fatal(err)
	}
	got, err = ReadQueries(root)
	if err != nil || got.Complete || len(got.Rows) != 0 || len(got.Issues) != 1 {
		t.Fatal("partial ranking accepted", got, err)
	}
}
func putQueryEvidence(t *testing.T, root, kind string, round int, hash string, preflight []byte) {
	t.Helper()
	path := casePath(round, kind)
	put(t, root, filepath.Join(path, "status.json"), Status{Round: round, Framework: kind, Valid: true})
	put(t, root, filepath.Join(path, "result.json"), QueryResult{Case: "stable page", Protocol: "h2", ManifestSHA256: hash, Workers: 8, RequestBytes: 1, ResponseBytes: max(len(preflight), 1), PreflightResponse: preflight, Valid: true, Warmup: load.Result{Success: 10, ElapsedSeconds: 5, Throughput: 2}, Measurement: load.Result{Success: 100, ElapsedSeconds: 10, Throughput: 10, P50Ns: 1, P95Ns: 2, P99Ns: 3}})
	put(t, root, filepath.Join(path, "after.json"), environment.Sample{ThermalOK: true})
	put(t, root, filepath.Join(path, "environment.jsonl"), Observation{Ready: true, Sample: environment.Sample{HostIdle: 90, DockerCPUs: 4, DockerCPU: 1, DockerMemory: 20, ThermalOK: true, DockerPing: 20 * time.Millisecond}})
	resource := QueryResources{Samples: 3, Cores: 0.2, CoveredSeconds: 6, SampledPeakWorkingSet: 1024}
	put(t, root, filepath.Join(path, "resource-summary.json"), map[string]any{"Containers": map[string]QueryResources{"luxo-bench-client-x": resource, "luxo-bench-server-x": resource, "database": resource}})
}
