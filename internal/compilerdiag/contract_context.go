package compilerdiag

import (
	"fmt"
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

// FieldImpact describes current wire exposure and optional baseline changes.
// A historical issue can list an affected method absent from Affected.
type FieldImpact struct {
	// Shape describes a single concrete field. For generic templates we only
	// report one type when a single instantiation is in the catalog.
	Service       string
	Type          string
	HasDefault    bool
	Found         bool
	BaselineFound bool
	Affected      []string
	Incomplete    bool
	Changes       []Issue
}

// FieldContext resolves an exact model field, value type field, or API parameter.
// An empty module allows an unambiguous owner anywhere in the project.
func FieldContext(result *semantic.Result, sources map[string]string, baseline *lockfile.LockFile, module, owner, field string) (FieldImpact, error) {
	view, catalog, err := compileContract(result, baseline)
	if err != nil {
		return FieldImpact{}, err
	}
	origins := view.ConcreteTypeOrigins()
	current, err := fieldSubjects(catalog, origins, module, owner, field)
	if err != nil {
		return FieldImpact{}, err
	}
	impact := contractImpact{after: catalog, files: result.Files}
	report := FieldImpact{Found: len(current) > 0}
	if len(current) == 1 {
		subject := current[0]
		field := contractField(catalog, subject)
		report.Type = field.Type
		report.HasDefault = field.Missing().Optional()
		if subject.kind == "api" {
			report.Service = catalog.APIs[subject.name].Service
		} else {
			report.Service = contractObject(catalog, subject).Service
		}
	}
	affected := make(map[string]struct{})
	for _, subject := range current {
		report.Incomplete = impact.current(subject, affected) || report.Incomplete
	}
	report.Affected = slices.Sorted(maps.Keys(affected))
	if baseline == nil {
		return report, nil
	}
	// A v3 lock stores concrete type names without their template origins.
	report.Incomplete = report.Incomplete || hasGenericOwner(result.Files, module, owner)
	historical, err := fieldSubjects(baseline.Catalog, origins, module, owner, field)
	if err != nil {
		return FieldImpact{}, err
	}
	report.BaselineFound = len(historical) > 0
	if report.Found || report.BaselineFound {
		impact.before = baseline.Catalog
		selected := make(map[contractSubject]bool, len(current)+len(historical))
		for _, group := range [][]contractSubject{current, historical} {
			for _, subject := range group {
				selected[subject] = true
			}
		}
		var ambiguous bool
		report.Changes, ambiguous = contractIssues(result.Files, origins, sources, baseline.BreakingChanges(catalog), &impact, selected)
		report.Incomplete = report.Incomplete || ambiguous
	}
	return report, nil
}

func hasGenericOwner(files []*ast.File, module, owner string) bool {
	for _, file := range files {
		for _, declaration := range file.Types {
			if declaration.Name == owner && len(declaration.TypeParams) > 0 &&
				(module == "" || semantic.FileToModule(file.Name).Name == module) {
				return true
			}
		}
	}
	return false
}

type fieldMatch struct {
	subject contractSubject
	module  string
}

func fieldSubjects(catalog wire.Catalog, origins map[string]string, module, owner, field string) ([]contractSubject, error) {
	var matches []fieldMatch
	name := contractSubject{kind: "api", name: owner, member: field}
	if method := catalog.APIs[owner]; method != nil {
		if _, present := method.Params[field]; present {
			matches = append(matches, fieldMatch{name, method.Service})
		}
	}
	matches = matchObjectField(matches, catalog.Models[owner], "model", owner, field)
	matches = matchObjectField(matches, catalog.Types[owner], "type", owner, field)
	for concrete, template := range origins {
		if template == owner && concrete != owner {
			matches = matchObjectField(matches, catalog.Types[concrete], "type", concrete, field)
		}
	}

	var subjects []contractSubject
	var previous fieldMatch
	for _, match := range matches {
		if module != "" && match.module != module {
			continue
		}
		if len(subjects) > 0 && (match.subject.kind != previous.subject.kind || match.module != previous.module) {
			return nil, fmt.Errorf("ambiguous wire field %s.%s", owner, field)
		}
		previous = match
		subjects = append(subjects, match.subject)
	}
	return subjects, nil
}

func matchObjectField(matches []fieldMatch, object *wire.Object, kind, name, field string) []fieldMatch {
	if object != nil && object.Service != "" {
		if _, present := object.Fields[field]; present {
			return append(matches, fieldMatch{contractSubject{kind: kind, name: name, member: field}, object.Service})
		}
	}
	return matches
}
