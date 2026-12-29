package changes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
)

// TestReport describes a proposal, never a waiver to skip a test. The plan has
// no access to the target results until its decisions have been finalized.
type TestReport struct {
	Format     int                  `json:"format"`
	Baseline   Revision             `json:"baseline"`
	Target     Revision             `json:"target"`
	Plan       testplan.Plan        `json:"plan"`
	Locations  []TestLocation       `json:"locations"`
	Comparison *testplan.Comparison `json:"comparison,omitempty"`
}

type TestLocation struct {
	Subject string         `json:"subject"`
	Before  *behavior.Site `json:"before,omitempty"`
	After   *behavior.Site `json:"after,omitempty"`
}

type testRequest struct {
	Format   int            `json:"format"`
	Baseline runnerEvidence `json:"baseline"`
	Target   runnerEvidence `json:"target"`
}

type runnerEvidence struct {
	Revision        string                   `json:"revision"`
	Cases           map[string]testplan.Case `json:"cases"`
	Results         map[string]runnerReceipt `json:"results"`
	ContractSources map[string]string        `json:"contractSources,omitempty"`
	Suite           *testplan.Suite          `json:"suite,omitempty"`
}

type runnerReceipt struct {
	Revision string `json:"revision"`
	TestID   string `json:"testId"`
	RunID    string `json:"runId"`
	Key      string `json:"key"`
	Passed   *bool  `json:"passed"`
}

var errRunnerInput = errors.New("expected format 1 test inventory with exact revisions and test IDs / 请提供格式为 1 且含精确修订和测试标识的清单")

// Missing input digests and previous results require a rerun. An omitted
// outcome, on the other hand, is not evidence of a test failure.
func (e runnerEvidence) receipts() (map[string]testplan.Receipt, error) {
	for id, c := range e.Cases {
		if !runnerID(id) {
			return nil, errRunnerInput
		}
		for _, entry := range c.Entries {
			if !runnerID(entry) {
				return nil, errRunnerInput
			}
		}
	}
	out := make(map[string]testplan.Receipt, len(e.Results))
	for id, r := range e.Results {
		if !runnerID(id) || r.Passed == nil || !runnerID(r.RunID) || r.TestID != id {
			return nil, errRunnerInput
		}
		out[id] = testplan.Receipt{Revision: r.Revision, TestID: id, RunID: r.RunID, Key: r.Key, Passed: *r.Passed}
	}
	return out, nil
}

func runnerID(id string) bool {
	return len(id) <= 1024 && strings.TrimSpace(id) == id && displayable(id)
}

type checkedTestInput struct {
	app       snapshot
	result    *semantic.Result
	inventory testplan.Snapshot
	results   map[string]testplan.Receipt
}

func (e runnerEvidence) checked(ctx context.Context, input Input) (checkedTestInput, error) {
	results, err := e.receipts()
	if err != nil {
		return checkedTestInput{}, err
	}
	app, err := readSnapshot(ctx, input, true)
	if err != nil {
		return checkedTestInput{}, err
	}
	if app.revision.Digest != e.Revision {
		return checkedTestInput{}, errors.New("inventory revision does not match snapshot / 测试清单修订与快照不符")
	}
	var src snapshotSource
	if src.verify(app) == nil {
		return checkedTestInput{}, errors.New("test planning requires checked source and a matching lock / 测试计划要求源码通过检查且与锁一致")
	}
	if !src.matchesTestSchema(app) {
		return checkedTestInput{}, errors.New("public Schema does not match source / 公开 Schema 与源码不一致")
	}
	graph := behavior.Build(src.result, app.lock.Catalog)
	if graph.Bind(app.contracts) != nil {
		return checkedTestInput{}, errors.New("cannot resolve the snapshot contract links / 快照中的契约引用无效")
	}
	if len(e.ContractSources) != 0 {
		matched := 0
		for _, contract := range graph.Contracts() {
			if _, ok := e.ContractSources[contract.ID]; ok {
				matched++
			}
		}
		if matched != len(e.ContractSources) {
			return checkedTestInput{}, errors.New("unknown contract ID in test inventory / 测试清单包含未绑定的契约标识")
		}
	}
	inv := testplan.Snapshot{Revision: e.Revision, Graph: graph, Cases: e.Cases, ContractSources: e.ContractSources}
	return checkedTestInput{app, src.result, inv, results}, nil
}

func (src *snapshotSource) matchesTestSchema(app snapshot) bool {
	expected, err := src.compiled.Schema()
	if err != nil {
		return false
	}
	return app.matchesPublishedSchema(expected)
}

func (app snapshot) matchesPublishedSchema(expected *schema.Schema) bool {
	want, err := expected.ToJSON()
	if err != nil {
		return false
	}
	if sha256.Sum256(want) == app.files[schemaPath] {
		return true
	}
	// readContracts has already decoded and validated the public Schema.
	// Re-encode it to ignore JSON formatting and object member order.
	got, err := app.schema.ToJSON()
	return err == nil && bytes.Equal(want, got)
}

// PlanTests only consumes inert files and runner metadata. It neither invokes
// the project toolchain nor reads a path supplied by the runner.
func PlanTests(ctx context.Context, base, target Input, in io.Reader) (TestReport, error) {
	if err := ctx.Err(); err != nil {
		return TestReport{}, err
	}
	req, err := decodeTestRequest(in)
	if err != nil {
		return TestReport{}, err
	}
	a, err := req.Baseline.checked(ctx, base)
	if err != nil {
		return TestReport{}, err
	}
	b, err := req.Target.checked(ctx, target)
	if err != nil {
		return TestReport{}, err
	}
	plan, delta := testplan.BuildWithChanges(a.inventory, b.inventory, a.results, req.Baseline.Suite)
	reasons := changedSourceReasons(&a.app, &b.app, a.result, b.result, delta)
	plan.RequireAll(append(reasons, changedEnvironment(&a.app, &b.app)...))
	report := TestReport{Format: 1, Baseline: a.app.revision, Target: b.app.revision, Plan: plan, Locations: locations(delta)}
	if req.Target.Results != nil || req.Target.Suite != nil {
		comparison := testplan.CompareFull(plan, b.inventory, b.results, req.Target.Suite)
		report.Comparison = &comparison
	}
	return report, nil
}

// Retain the read error even when it arrives with bytes the JSON decoder can use.
type testRequestReader struct {
	io.LimitedReader
	err error
}

func (r *testRequestReader) Read(data []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	var n int
	n, r.err = r.LimitedReader.Read(data)
	return n, r.err
}

func decodeTestRequest(in io.Reader) (testRequest, error) {
	reader := &testRequestReader{LimitedReader: io.LimitedReader{R: in, N: MaxReportBytes + 1}}
	var request testRequest
	err := json.UnmarshalRead(reader, &request, json.RejectUnknownMembers(true))
	if err != nil && reader.err == nil {
		// Preserve the read and size checks even when decoding stops early.
		_, _ = io.Copy(io.Discard, reader)
	}
	if reader.err != nil && reader.err != io.EOF {
		return testRequest{}, reader.err
	}
	if reader.N == 0 {
		return testRequest{}, errInputLimit
	}
	if err != nil || request.Format != 1 || len(request.Target.Cases) == 0 {
		return testRequest{}, errRunnerInput
	}
	return request, nil
}

func locations(changes []behavior.Change) []TestLocation {
	sites := make([]TestLocation, 0, len(changes))
	for _, d := range changes {
		loc := TestLocation{Subject: d.ID}
		if len(d.Before) > 0 {
			loc.Before = &d.Before[0].At
		}
		if len(d.After) > 0 {
			loc.After = &d.After[0].At
		}
		sites = append(sites, loc)
	}
	return sites
}

func changedEnvironment(a, b *snapshot) []testplan.Reason {
	var reasons []testplan.Reason
	for _, path := range sortedUnion(a.files, b.files) {
		if path == contractsPath || strings.HasPrefix(path, "origin/") || a.files[path] == b.files[path] {
			continue
		}
		code := "configuration-changed"
		switch {
		case path == lockPath:
			code = "wire-changed"
		case path == schemaPath:
			code = "schema-changed"
		case path == "go.mod" || path == "go.sum":
			code = "dependencies-changed"
		case strings.HasPrefix(path, "migrations/"):
			code = "migrations-changed"
		case strings.HasPrefix(path, "service/"):
			code = "native-changed"
		}
		reasons = append(reasons, testplan.Reason{Code: code, Subject: path})
	}
	return reasons
}

func WriteTestReport(dst io.Writer, report TestReport) error {
	return writeReport(dst, report)
}
