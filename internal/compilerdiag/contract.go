package compilerdiag

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

const contractSource = "luxo/contract"

// Contract reports the wire changes rejected by the protected baseline. The
// analyzed result remains read-only, including when it contains generic types.
func Contract(result *semantic.Result, sources map[string]string, baseline *lockfile.LockFile) ([]Issue, error) {
	if baseline == nil {
		return nil, nil
	}
	view, current, err := compileContract(result, baseline)
	if err != nil {
		return nil, err
	}
	return compareContract(result, view, sources, baseline, current), nil
}

func compareContract(result, view *semantic.Result, sources map[string]string, baseline *lockfile.LockFile, current wire.Catalog) []Issue {
	changes := baseline.BreakingChanges(current)
	if len(changes) == 0 {
		return nil
	}
	impact := contractImpact{before: baseline.Catalog, after: current, files: result.Files}
	issues, _ := contractIssues(result.Files, view.ConcreteTypeOrigins(), sources, changes, &impact, nil)
	return issues
}

func compileContract(result *semantic.Result, baseline *lockfile.LockFile) (*semantic.Result, wire.Catalog, error) {
	if baseline != nil {
		if err := baseline.Validate(); err != nil {
			return nil, wire.Catalog{}, fmt.Errorf("invalid contract baseline: %w", err)
		}
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		return nil, wire.Catalog{}, err
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		return nil, wire.Catalog{}, err
	}
	return view, plan.Catalog, nil
}

type contractSubject struct {
	kind, name, member string
}

type contractFacet uint8

const (
	contractDeclaration contractFacet = iota
	contractMember
	contractDefault
	contractReturn
	contractMode
	contractOwnership
	contractQuery
	contractShape
	contractEnum
)

type contractTarget struct {
	subject contractSubject
	facet   contractFacet
}

// Preserve each structural candidate for an existing lock path. A sealed
// declaration can use the same path for a variant and its member in the sum.
type contractTargets map[string][]contractTarget

func contractIssues(files []*ast.File, origins, sources map[string]string, changes []lockfile.BreakingChange, impact *contractImpact, selected map[contractSubject]bool) ([]Issue, bool) {
	if len(changes) == 0 {
		return nil, false
	}
	targets := make(contractTargets, len(changes))
	for _, change := range changes {
		targets[change.Path] = nil
	}
	targets.addCatalog(impact.before)
	targets.addCatalog(impact.after)

	var locations contractLocations
	var issues []Issue
	ambiguous := false
	for _, change := range changes {
		options := targets[change.Path]
		if selected != nil {
			if !slices.ContainsFunc(options, func(target contractTarget) bool { return selected[target.subject] }) {
				continue
			}
			if len(options) != 1 {
				ambiguous = true
				continue
			}
		}
		if issues == nil {
			locations = newContractLocations(files, origins, sources, impact.after)
			issues = make([]Issue, 0, len(changes))
		}
		issues = append(issues, contractIssueFor(change, options, &locations, impact))
	}
	slices.SortFunc(issues, compareContractIssues)
	return issues, ambiguous
}

func contractIssueFor(change lockfile.BreakingChange, targets []contractTarget, locations *contractLocations, impact *contractImpact) Issue {
	affected, incomplete := impact.affected(targets)
	issue := Issue{
		Code:       "contract.changed",
		Severity:   "error",
		Source:     contractSource,
		Message:    change.String(),
		Suggestion: "Preserve the baseline contract or coordinate a rebuild of the affected consumers.",
		Change:     &ContractChange{Path: change.Path, Before: change.Before, After: change.After, Affected: affected, Incomplete: incomplete},
	}
	if len(targets) == 1 {
		target := targets[0]
		issue.Code = contractCode(change, target, impact.before, impact.after)
		if change.After != "" && target.facet != contractQuery {
			issue.File, issue.Range = locations.find(target.subject)
		}
	}
	issue.Change.Incomplete = issue.Change.Incomplete || issue.File == ""
	return issue
}

func contractCode(change lockfile.BreakingChange, target contractTarget, before, after wire.Catalog) string {
	facet := target.facet
	if change.After == "" && facet != contractQuery {
		return "contract.removed"
	}
	switch facet {
	case contractDefault:
		return "contract.default_changed"
	case contractReturn:
		return "contract.return_changed"
	case contractMode:
		return "contract.method_changed"
	case contractOwnership:
		return "contract.service_changed"
	case contractQuery:
		return "contract.query_changed"
	case contractShape:
		return "contract.kind_changed"
	}
	switch {
	case change.Before == "":
		return "contract.required_added"
	case facet == contractEnum:
		return "contract.enum_changed"
	}
	if facet == contractMember {
		subject := target.subject
		if contractField(before, subject).Type != contractField(after, subject).Type {
			return "contract.type_changed"
		}
		return "contract.field_scope_changed"
	}
	return "contract.changed"
}

func compareContractIssues(a, b Issue) int {
	if order := cmp.Compare(a.Change.Path, b.Change.Path); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Change.Before, b.Change.Before); order != 0 {
		return order
	}
	return cmp.Compare(a.Change.After, b.Change.After)
}

func (targets contractTargets) add(path string, subject contractSubject, facet contractFacet) {
	target := contractTarget{subject, facet}
	if previous, changed := targets[path]; changed && !slices.Contains(previous, target) {
		targets[path] = append(previous, target)
	}
}

func (targets contractTargets) addCatalog(catalog wire.Catalog) {
	for name, method := range catalog.APIs {
		subject := contractSubject{kind: "api", name: name}
		path := "api " + name
		targets.add(path, subject, contractMode)
		targets.add(path+" return", subject, contractReturn)
		targets.add(path+" sorters", subject, contractQuery)
		for field := range method.Filters {
			targets.add(path+" filter "+field, subject, contractQuery)
		}
		targets.addFields(path, subject, method.Params)
	}
	for name := range catalog.Enums {
		targets.add("enum "+name, contractSubject{kind: "enum", name: name}, contractEnum)
	}
	targets.addObjects("model", catalog.Models)
	targets.addObjects("type", catalog.Types)
	targets.addObjects("event", catalog.Events)
}

func (targets contractTargets) addObjects(kind string, objects map[string]*wire.Object) {
	for name, object := range objects {
		subject := contractSubject{kind: kind, name: name}
		path := kind + " " + name
		targets.add(path, subject, contractDeclaration)
		targets.add(path+" service", subject, contractOwnership)
		targets.add(path+" kind", subject, contractShape)
		targets.addFields(path, subject, object.Fields)
	}
}

func (targets contractTargets) addFields(path string, owner contractSubject, fields map[string]wire.Field) {
	for name := range fields {
		owner.member = name
		targets.add(path+"."+name, owner, contractMember)
		targets.add(path+"."+name+" default", owner, contractDefault)
	}
}
