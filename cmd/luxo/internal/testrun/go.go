// Package testrun reads the result stream of a local Go test process.
package testrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Summary records observed top-level results as sorted package/test IDs.
// Package failures include both test failures and failures outside a test.
// A test with any skipped subtest is skipped unless it also failed.
type Summary struct {
	Passed          []string
	Failed          []string
	Skipped         []string
	FailedSubtests  []string // Observed failures for a name with an outstanding parent result.
	PackageFailures []string
	BuildFailures   []string
	Packages        int
	unverified      []string
}

// MergeSummaries combines observations from disjoint Go test package groups.
func MergeSummaries(groups []Summary) Summary {
	var result Summary
	for _, group := range groups {
		result.Passed = append(result.Passed, group.Passed...)
		result.Failed = append(result.Failed, group.Failed...)
		result.Skipped = append(result.Skipped, group.Skipped...)
		result.FailedSubtests = append(result.FailedSubtests, group.FailedSubtests...)
		result.PackageFailures = append(result.PackageFailures, group.PackageFailures...)
		result.BuildFailures = append(result.BuildFailures, group.BuildFailures...)
		result.Packages += group.Packages
		result.unverified = append(result.unverified, group.unverified...)
	}
	slices.Sort(result.Passed)
	slices.Sort(result.Failed)
	slices.Sort(result.Skipped)
	slices.Sort(result.FailedSubtests)
	slices.Sort(result.PackageFailures)
	slices.Sort(result.BuildFailures)
	result.BuildFailures = slices.Compact(result.BuildFailures)
	return result
}

type goEvent struct {
	Action      string
	Package     string
	Test        string
	Output      string
	ImportPath  string
	FailedBuild string
}

type outcome uint8

const (
	unfinished outcome = iota
	passed
	skipped
	failed
	unverified
)

type packageRun struct {
	end         outcome
	completed   []testResult
	children    map[string]childRun
	overlapping map[string][]outcome
	running     map[string]int
	lastCached  bool
}

type childRun struct {
	pending int
	result  outcome
	skipped bool
	failed  []string
}

type testResult struct {
	name   string
	result outcome
}

type goRun struct {
	packages map[string]*packageRun
	builds   map[string]bool
}

// ReadGo consumes stdout from go test -json and streams the tool's output to log.
// It reports missing or incomplete execution as an error while preserving any
// known test outcomes. The caller must also check the process exit status and
// preserve stderr. A completed run can still have failures in the summary.
func ReadGo(input io.Reader, log io.Writer) (Summary, error) {
	if log == nil {
		log = io.Discard
	}
	decoder := json.NewDecoder(input)
	run := goRun{packages: make(map[string]*packageRun)}
	var readErr, logErr error
	for {
		var event goEvent
		if err := decoder.Decode(&event); err != nil {
			if err != io.EOF {
				readErr = fmt.Errorf("read Go test events: %w", err)
				// Drain the pipe so the caller can still wait for the process.
				if logErr == nil {
					_, logErr = io.Copy(log, io.MultiReader(decoder.Buffered(), input))
				}
				if logErr != nil {
					_, _ = io.Copy(io.Discard, input)
				}
			}
			break
		}
		if event.Output != "" && logErr == nil {
			_, logErr = io.WriteString(log, event.Output)
		}
		if err := run.record(event); err != nil && readErr == nil {
			readErr = err
		}
	}
	if logErr != nil {
		logErr = fmt.Errorf("write Go test output: %w", logErr)
	}
	summary, runErr := run.summarize()
	return summary, errors.Join(readErr, runErr, logErr)
}

func (r *goRun) record(event goEvent) error {
	switch event.Action {
	case "build-output":
		return nil
	case "build-fail":
		r.recordBuildFailure(event.ImportPath)
		return nil
	}
	if event.Package == "" {
		return fmt.Errorf("Go test %q event has no package", event.Action)
	}
	pkg := r.packages[event.Package]
	if event.Action == "start" {
		if pkg != nil || event.Test != "" {
			return fmt.Errorf("unexpected Go test start for package %q", event.Package)
		}
		r.packages[event.Package] = &packageRun{}
		return nil
	}
	if pkg == nil || pkg.end != unfinished {
		return fmt.Errorf("Go test %q event outside package run %q", event.Action, event.Package)
	}
	if event.Action == "fail" && event.Test == "" && event.FailedBuild != "" {
		r.recordBuildFailure(event.FailedBuild)
	}
	return pkg.record(event)
}

func (r *goRun) recordBuildFailure(id string) {
	if id == "" {
		id = "<unknown>"
	}
	if r.builds == nil {
		r.builds = make(map[string]bool)
	}
	r.builds[id] = true
}

func (p *packageRun) record(event goEvent) error {
	var result outcome
	switch event.Action {
	case "output":
		if event.Test == "" {
			line, ok := strings.CutPrefix(event.Output, "ok  \t")
			name, tail, _ := strings.Cut(line, "\t")
			suffix, cached := strings.CutPrefix(tail, "(cached)")
			p.lastCached = ok && name == event.Package && cached &&
				(strings.TrimSpace(suffix) == "" || strings.HasPrefix(suffix, "\tcoverage: ") || strings.HasPrefix(suffix, " ["))
		}
		return nil
	case "attr", "artifacts", "bench":
		return nil
	case "run":
		return p.startTest(event)
	case "pause", "cont":
		if p.running[event.Test] == 0 {
			return fmt.Errorf("Go test %q without running test %q", event.Action, event.Package+"/"+event.Test)
		}
		return nil
	case "pass":
		result = passed
	case "skip":
		result = skipped
	case "fail":
		result = failed
	default:
		return fmt.Errorf("unknown Go test event %q in package %q", event.Action, event.Package)
	}
	if event.Test == "" {
		p.end = result
		return nil
	}
	return p.finishTest(event, result)
}

func (p *packageRun) finishTest(event goEvent, result outcome) error {
	root, _, nested := strings.Cut(event.Test, "/")
	if p.running[event.Test] == 0 || nested && p.running[root] == 0 {
		return fmt.Errorf("Go test %q without running test %q", event.Action, event.Package+"/"+event.Test)
	}
	p.running[event.Test]--
	if p.running[event.Test] == 0 {
		delete(p.running, event.Test)
	}
	children := p.children[root]
	if nested {
		children.pending--
		children.result = max(children.result, result)
		children.skipped = children.skipped || result == skipped
		if result == failed {
			children.failed = append(children.failed, event.Test)
		}
		p.children[root] = children
		return nil
	}
	if results, ok := p.overlapping[root]; ok {
		// A completed sibling cannot identify the owner of an earlier
		// child failure. Keep all failures until the entire group ends.
		return p.finishOverlappingTests(event.Package, root, append(results, result), children)
	}
	if children.pending != 0 {
		p.completed = append(p.completed, testResult{root, result.confirmPass(false)})
		return fmt.Errorf("Go test %q has unfinished subtests", event.Package+"/"+root)
	}
	delete(p.children, root)
	result = max(children.result, result)
	p.completed = append(p.completed, testResult{root, result})
	if children.skipped && result == failed {
		return fmt.Errorf("Go test %q failed and also skipped subtests", event.Package+"/"+root)
	}
	return nil
}

func (p *packageRun) finishOverlappingTests(pkg, root string, results []outcome, children childRun) error {
	if p.running[root] > 0 {
		p.overlapping[root] = results
		return nil
	}
	delete(p.overlapping, root)
	if children.pending == 0 {
		delete(p.children, root)
	}
	// Go's JSON events identify tests by name, so two active instances
	// with the same name cannot reliably be linked to individual subtests.
	var err error
	switch {
	case children.pending != 0:
		err = fmt.Errorf("Go test %q has unfinished subtests", pkg+"/"+root)
	case children.skipped:
		err = fmt.Errorf("Go test %q has ambiguous skipped subtests of overlapping tests", pkg+"/"+root)
	case children.result == failed && !slices.Contains(results, failed):
		err = fmt.Errorf("Go test %q has failed subtests without a parent failure", pkg+"/"+root)
	}
	for _, result := range results {
		p.completed = append(p.completed, testResult{root, result.confirmPass(err == nil)})
	}
	return err
}

func (r outcome) confirmPass(confirmed bool) outcome {
	if r == passed && !confirmed {
		return unverified
	}
	return r
}

func (p *packageRun) startTest(event goEvent) error {
	root, _, nested := strings.Cut(event.Test, "/")
	if root == "" || nested && p.running[root] == 0 {
		return fmt.Errorf("unexpected Go test run for test %q", event.Package+"/"+event.Test)
	}
	if p.running == nil {
		p.running = make(map[string]int)
	}
	if nested {
		if p.children == nil {
			p.children = make(map[string]childRun)
		}
		children := p.children[root]
		children.pending++
		p.children[root] = children
	} else if p.running[root] > 0 {
		if p.overlapping == nil {
			p.overlapping = make(map[string][]outcome)
		}
		if _, exists := p.overlapping[root]; !exists {
			p.overlapping[root] = nil
		}
	}
	// Internal and external tests may share an ID, even when both pause
	// for t.Parallel. Selection.Verify checks the exact declaration count.
	p.running[event.Test]++
	return nil
}

func (r *goRun) summarize() (Summary, error) {
	var summary Summary
	var issues []error
	summary.Packages = len(r.packages)
	for name := range r.builds {
		summary.BuildFailures = append(summary.BuildFailures, name)
	}
	slices.Sort(summary.BuildFailures)
	if len(summary.BuildFailures) > 0 {
		issues = append(issues, fmt.Errorf("Go test build failed: %s", strings.Join(summary.BuildFailures, ", ")))
	}
	var names []string
	for name := range r.packages {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		pkg := r.packages[name]
		if err := summary.appendPackage(name, pkg); err != nil {
			issues = append(issues, err)
		}
	}
	slices.Sort(summary.Passed)
	slices.Sort(summary.Failed)
	slices.Sort(summary.Skipped)
	slices.Sort(summary.FailedSubtests)
	summary.FailedSubtests = slices.Compact(summary.FailedSubtests)
	if len(summary.Skipped) > 0 {
		issues = append(issues, fmt.Errorf("Go test skipped %d top-level test(s) or their subtests", len(summary.Skipped)))
	} else if len(summary.Passed)+len(summary.Failed)+len(summary.unverified) == 0 && len(issues) == 0 {
		issues = append(issues, errors.New("Go test did not run any tests"))
	}
	return summary, errors.Join(issues...)
}

func (s *Summary) appendPackage(name string, pkg *packageRun) error {
	if pkg.end == failed {
		s.PackageFailures = append(s.PackageFailures, name)
	}
	if pkg.lastCached {
		return fmt.Errorf("Go test package %q replayed cached events", name)
	}
	priorFailures := len(s.Failed)
	for _, test := range pkg.completed {
		s.appendTest(name, test.name, test.result)
	}
	for root, results := range pkg.overlapping {
		children := pkg.children[root]
		for _, result := range results {
			s.appendTest(name, root, result.confirmPass(children.pending == 0 && !children.skipped))
		}
	}
	failure := len(s.Failed) != priorFailures
	switch {
	case pkg.end == unfinished || len(pkg.running) > 0 || len(pkg.children) > 0:
		s.appendFailedSubtests(name, pkg)
		return fmt.Errorf("Go test package %q has incomplete events", name)
	case pkg.end == failed && !failure:
		return fmt.Errorf("Go test package %q failed outside a completed test", name)
	case pkg.end != failed && failure || pkg.end == skipped && len(pkg.completed) > 0:
		return fmt.Errorf("Go test package %q has an inconsistent outcome", name)
	}
	return nil
}

func (s *Summary) appendFailedSubtests(pkgName string, pkg *packageRun) {
	for root, children := range pkg.children {
		if pkg.running[root] == 0 {
			continue
		}
		for _, name := range children.failed {
			s.FailedSubtests = append(s.FailedSubtests, pkgName+"/"+name)
		}
	}
}

func (s *Summary) appendTest(pkg, name string, result outcome) {
	id := pkg + "/" + name
	switch result {
	case passed:
		s.Passed = append(s.Passed, id)
	case skipped:
		s.Skipped = append(s.Skipped, id)
	case failed:
		s.Failed = append(s.Failed, id)
	case unverified:
		s.unverified = append(s.unverified, id)
	}
}
