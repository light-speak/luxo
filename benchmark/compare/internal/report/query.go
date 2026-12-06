package report

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	contract "luxo-benchmark-contract"
	"luxo-benchmark/internal/querysuite"
	"os"
	"path/filepath"
	"strings"

	"luxo-benchmark/internal/environment"
	"luxo-benchmark/internal/load"
	"luxo-benchmark/internal/queryload"
)

type QueryConfiguration struct {
	Image, QueryAssets, QueryProtocol, DatabaseContainer string
	QueryCase                                            string
	QueryGraphQL                                         bool
	QueryConnect                                         bool
	QueryConnectCodecs                                   bool
	Rounds, Concurrency                                  int
}

type QueryResult struct {
	Case, Protocol, ManifestSHA256, Error string
	Workers, RequestBytes, ResponseBytes  int
	Valid                                 bool
	Warmup, Measurement                   load.Result
	PreflightResponse                     []byte
}

type QueryResources struct {
	Samples, Excluded, Invalid int
	Cores, CoveredSeconds      float64
	SampledPeakWorkingSet      uint64
	Error                      string
}

type QueryCase struct {
	Round     int
	Framework string
	Result    QueryResult
	Resources map[string]QueryResources
}

type QuerySummary struct {
	Complete bool
	Config   QueryConfiguration
	Rows     []Row
	Cases    []QueryCase
	Issues   []string
}

func ReadQueries(root string) (QuerySummary, error) {
	return ReadQueriesWithAssets(root, "")
}

// ReadQueriesWithAssets validates a captured run against a relocated, byte-identical fixture bundle.
func ReadQueriesWithAssets(root, assets string) (QuerySummary, error) {
	var out QuerySummary
	if err := readJSON(filepath.Join(root, "manifest.json"), &out.Config); err != nil {
		return out, err
	}
	if assets != "" {
		out.Config.QueryAssets = assets
	}
	if out.Config.QueryCase == "" {
		out.Config.QueryCase = "stable page"
	}
	c := out.Config
	suite := querysuite.Suite{GraphQL: c.QueryGraphQL, Connect: c.QueryConnect, ConnectCodecs: c.QueryConnectCodecs}
	if !suite.Balanced(c.Rounds) || c.Concurrency < 1 || c.Concurrency > 64 || (c.QueryProtocol != "h1" && c.QueryProtocol != "h2") {
		out.Issues = append(out.Issues, "query configuration is not position-balanced or supported")
		return out, nil
	}
	names := suite.Names()
	for _, kind := range names {
		var values []load.Result
		for round := 1; round <= c.Rounds; round++ {
			path := filepath.Join(root, casePath(round, kind))
			observed, err := readQueryCase(path, c, kind, round)
			if err != nil {
				out.Issues = append(out.Issues, casePath(round, kind)+": "+err.Error())
				continue
			}
			out.Cases = append(out.Cases, observed)
			values = append(values, observed.Result.Measurement)
		}
		if len(values) == c.Rounds {
			out.Rows = append(out.Rows, summarize(kind, values))
		}
	}
	out.Complete = len(out.Issues) == 0 && len(out.Rows) == len(names)
	if !out.Complete {
		out.Rows = nil
	}
	return out, nil
}

func readQueryCase(path string, c QueryConfiguration, kind string, round int) (QueryCase, error) {
	out := QueryCase{Round: round, Framework: kind}
	var status Status
	if err := readJSON(filepath.Join(path, "status.json"), &status); err != nil {
		return out, err
	}
	if !status.Valid || status.Error != "" || status.Round != round || status.Framework != kind {
		return out, fmt.Errorf("invalid status or identity")
	}
	if err := readJSON(filepath.Join(path, "result.json"), &out.Result); err != nil {
		return out, err
	}
	if err := validateQueryResult(out.Result, c); err != nil {
		return out, err
	}
	raw, err := os.ReadFile(filepath.Join(c.QueryAssets, kind+"-"+c.QueryProtocol+"-cases.json"))
	if err != nil {
		return out, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != out.Result.ManifestSHA256 {
		return out, fmt.Errorf("fixture manifest mismatch")
	}
	if err := validateQueryExchange(raw, out.Result, kind == "connect-json-pg"); err != nil {
		return out, err
	}
	if err := quietEvidence(filepath.Join(path, "environment.jsonl"), environment.DefaultPolicy()); err != nil {
		return out, err
	}
	var after environment.Sample
	if err := readJSON(filepath.Join(path, "after.json"), &after); err != nil {
		return out, err
	}
	if after.Error != "" || !after.ThermalOK || after.SwapOut != 0 {
		return out, fmt.Errorf("post-measurement environment failed")
	}
	out.Resources, err = readQueryResources(path, c.DatabaseContainer)
	return out, err
}

func validateQueryResult(r QueryResult, c QueryConfiguration) error {
	expected := c.QueryCase
	if expected == "" {
		expected = "stable page"
	}
	if !r.Valid || r.Error != "" || r.Case != expected || r.Protocol != c.QueryProtocol || r.Workers != c.Concurrency || r.RequestBytes <= 0 || r.ResponseBytes <= 0 {
		return fmt.Errorf("invalid query report or workload mismatch")
	}
	if err := validLoad(r.Warmup, 5); err != nil {
		return err
	}
	if err := validLoad(r.Measurement, 10); err != nil {
		return err
	}
	m := r.Measurement
	if m.P50Ns <= 0 || m.P95Ns < m.P50Ns || m.P99Ns < m.P95Ns {
		return fmt.Errorf("invalid query quantiles")
	}
	return nil
}

func readQueryResources(path, database string) (map[string]QueryResources, error) {
	var raw struct{ Containers map[string]QueryResources }
	if err := readJSON(filepath.Join(path, "resource-summary.json"), &raw); err != nil {
		return nil, err
	}
	out := map[string]QueryResources{}
	for name, value := range raw.Containers {
		role := ""
		switch {
		case name == database:
			role = "database"
		case strings.HasPrefix(name, "luxo-bench-server-"):
			role = "server"
		case strings.HasPrefix(name, "luxo-bench-client-"):
			role = "client"
		default:
			return nil, fmt.Errorf("unexpected resource container %q", name)
		}
		if _, exists := out[role]; exists || value.Error != "" || value.Samples < 2 || !finitePositive(value.CoveredSeconds) || !finitePositive(value.Cores) || value.SampledPeakWorkingSet == 0 {
			return nil, fmt.Errorf("invalid resource evidence for %s", role)
		}
		out[role] = value
	}
	if len(out) != 3 {
		return nil, fmt.Errorf("missing client/server/database resources")
	}
	return out, nil
}

func validateQueryExchange(raw []byte, result QueryResult, bindJSON bool) error {
	var exchanges []contract.Exchange
	if err := json.Unmarshal(raw, &exchanges); err != nil {
		return err
	}
	matches := 0
	for _, exchange := range exchanges {
		if exchange.Name != result.Case {
			continue
		}
		matches++
		expected := exchange.Response
		if bindJSON {
			if !queryload.EqualJSON(result.PreflightResponse, exchange.Response) {
				return fmt.Errorf("JSON preflight payload differs from verified exchange")
			}
			expected = result.PreflightResponse
		} else if len(result.PreflightResponse) != 0 {
			return fmt.Errorf("unexpected JSON preflight payload")
		}
		if exchange.Status != 200 || len(exchange.Request) != result.RequestBytes || len(expected) != result.ResponseBytes {
			return fmt.Errorf("query payload sizes or status differ from verified exchange")
		}
	}
	if matches != 1 {
		return fmt.Errorf("require exactly one verified exchange")
	}
	return nil
}
