package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/sourcecontext"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

// A static source use, possible reachability through calls and a reference in
// the wire catalog are distinct facts. None establishes a runtime call.
type fieldReport struct {
	Owner string `json:"owner"`
	Kind  string `json:"kind"`
	sourceMember
	Sites      []fieldSite     `json:"sites,omitempty"`
	Entries    []string        `json:"entries,omitempty"`
	Incomplete bool            `json:"incomplete"`
	Relation   *relationReport `json:"relation,omitempty"`
	Storage    *fieldStorage   `json:"storage,omitempty"`
	Wire       wireReport      `json:"wire"`
}

type fieldStorage struct {
	Encrypted bool   `json:"encrypted"`
	Action    string `json:"action"`
}

type fieldSite struct {
	Kind       string             `json:"kind"`
	Subject    string             `json:"subject"`
	File       string             `json:"file"`
	Range      compilerdiag.Range `json:"range"`
	Expression bool               `json:"expression,omitempty"`
}

type wireReport struct {
	Found         bool                 `json:"found"`
	Baseline      string               `json:"baseline,omitempty"`
	BaselineFound bool                 `json:"baselineFound,omitempty"`
	Affected      []string             `json:"affected,omitempty"`
	Incomplete    bool                 `json:"incomplete"`
	Changes       []compilerdiag.Issue `json:"changes,omitempty"`
}

func (p *sourceProject) fieldReport(selector, base string, explicit bool) (*sourceReport, error) {
	module, qualified, slash := strings.Cut(selector, "/")
	if !slash {
		module, qualified = "", selector
	}
	owner, field, _ := strings.Cut(qualified, ".")
	if slash && module == "" || owner == "" || field == "" || strings.ContainsAny(field, "./") || strings.ContainsAny(module+owner, "./") {
		return nil, fmt.Errorf("expected [module/]Owner.field / 请输入 [模块/]声明名.字段名")
	}
	baseline, err := readBaseline(base, explicit)
	if err != nil {
		return nil, err
	}
	impact, err := compilerdiag.FieldContext(p.result, p.sources, baseline, module, owner, field)
	if err != nil {
		return nil, err
	}
	if baseline != nil && !explicit {
		base = "luxo.lock"
	}
	entry := &fieldReport{Owner: owner, sourceMember: sourceMember{Name: field}}
	entry.Wire = wireReport{Found: impact.Found, Baseline: base, BaselineFound: impact.BaselineFound, Affected: impact.Affected, Incomplete: impact.Incomplete, Changes: impact.Changes}
	report := &sourceReport{Format: 1, CLIVersion: Version, Scope: "source", Module: module, Field: entry}
	if p.describeField(report) {
		return report, nil
	}
	switch {
	case impact.Found:
		report.Module = impact.Service
		entry.Kind = "generated"
		entry.Type, entry.Nullable = strings.CutSuffix(impact.Type, "?")
		if inner, ok := strings.CutPrefix(entry.Type, "["); ok {
			entry.Type, entry.List = strings.CutSuffix(inner, "]")
		}
		entry.Default = impact.HasDefault
		entry.Incomplete = true
	case impact.BaselineFound:
		entry.Kind = "removed"
	default:
		return nil, fmt.Errorf("unknown field or parameter %q / 未知字段或参数", selector)
	}
	return report, nil
}

func (p *sourceProject) describeField(report *sourceReport) bool {
	entry := report.Field
	if t := p.result.Types[entry.Owner]; t != nil && (t.Kind == semantic.TypeModel || t.Kind == semantic.TypeCustom) {
		module := semantic.FileToModule(t.Pos.File).Name
		if f := t.LookupField(entry.Name); f != nil && !f.IsMethod && (report.Module == "" || report.Module == module) {
			report.Module = module
			entry.Kind = "model"
			if t.Kind == semantic.TypeCustom {
				entry.Kind = "type"
			}
			entry.At = f.Pos.String()
			entry.Default, entry.Computed, entry.Directives = f.HasDefault, f.Computed, f.Directives
			entry.sourceType = describeType(f.Type.TypeRef())
			entry.Nullable = f.Nullable
			if slices.Contains(f.Directives, "encrypt") {
				entry.Storage = &fieldStorage{true, "切换此声明时须停写并离线转换旧格式的值 / When changing this declaration, stop writes and convert values in the previous format offline."}
			}
			if t.Kind == semantic.TypeModel && f.Type.Kind == semantic.TypeModel && !f.Computed {
				entry.describeRelation(inferred.Models(p.result.Files))
			}
			usage := sourcecontext.Lookup(p.result, module, entry.Owner, entry.Name)
			entry.Entries = usage.Entries
			entry.Incomplete = entry.Incomplete || usage.Incomplete
			for _, site := range usage.Sites {
				entry.Sites = append(entry.Sites, p.fieldSite(site, entry.Name))
			}
			return true
		}
	}
	return p.describeParameter(report)
}

func (p *sourceProject) describeParameter(report *sourceReport) bool {
	entry := report.Field
	for _, file := range p.files {
		module := semantic.FileToModule(file.Name).Name
		if report.Module != "" && module != report.Module {
			continue
		}
		for _, api := range file.APIs {
			if api.Name != entry.Owner {
				continue
			}
			if inferred.IsNameDerivedDeclaration(api) {
				api = inferred.Contract(api, inferred.ModelsForAPIs(groupByModule(p.files)[module]))
			}
			for _, param := range api.EffectiveParams() {
				if param.Name != entry.Name {
					continue
				}
				report.Module = module
				entry.Kind = "api"
				entry.sourceType = describeType(param.Type)
				entry.Default = param.Default != nil
				if param.Pos.Line > 0 {
					entry.At = param.Pos.String()
				} else {
					entry.Incomplete = true
				}
				return true
			}
		}
	}
	return false
}

func (p *sourceProject) fieldSite(site sourcecontext.Site, name string) fieldSite {
	text := p.sources[site.File]
	use := fieldSite{Kind: site.Kind, Subject: site.Subject, File: site.File}
	if tok, ok := sourcecontext.FieldToken(p.tokens[site.File], site, name); ok {
		use.Range = compilerdiag.Span(text, tok.Pos, len(name))
		return use
	}
	// Complex setters retain only the position of the value expression.
	use.Expression = true
	use.Range = compilerdiag.Span(text, site.Position, 0)
	return use
}

type relationReport struct {
	Via  string        `json:"via,omitempty"`
	Hops []relationHop `json:"hops"`
}

type relationHop struct {
	Field    string `json:"field"`
	Local    string `json:"local"`
	Target   string `json:"target"`
	Inferred bool   `json:"inferred"`
}

func (entry *fieldReport) describeRelation(models map[string]*ast.ModelDecl) {
	model := models[entry.Owner]
	field := declaredRelation(model, entry.Name)
	if field == nil || models[field.Type.Name] == nil {
		entry.Incomplete = true
		return
	}
	for _, directive := range field.Directives {
		collection, member := directive.ViaFields()
		if collection == "" {
			continue
		}
		root := declaredRelation(model, collection)
		if root == nil {
			entry.Incomplete = true
			return
		}
		edge := models[root.Type.Name]
		leaf := declaredRelation(edge, member)
		if leaf == nil || leaf.Type.Name != field.Type.Name {
			entry.Incomplete = true
			return
		}
		entry.Relation = &relationReport{Via: collection + "." + member, Hops: []relationHop{
			describeHop(model, root, models), describeHop(edge, leaf, models),
		}}
		return
	}
	entry.Relation = &relationReport{Hops: []relationHop{describeHop(model, field, models)}}
}

func declaredRelation(owner *ast.ModelDecl, name string) *ast.FieldDecl {
	if owner == nil {
		return nil
	}
	for _, f := range owner.Fields {
		if f.Name == name && f.Type != nil {
			return f
		}
	}
	return nil
}

func describeHop(owner *ast.ModelDecl, field *ast.FieldDecl, models map[string]*ast.ModelDecl) relationHop {
	hop := relationHop{Field: owner.Name + "." + field.Name}
	for _, directive := range field.Directives {
		if local, target := directive.ByFields(); local != nil {
			hop.Local = owner.Name + "." + local.Name
			hop.Target = field.Type.Name + "." + target.Name
			return hop
		}
	}
	local, remote, _ := inferred.ImplicitRelationKeys(owner, field, inferred.PrimaryKeyName(models[field.Type.Name]))
	hop.Local = owner.Name + "." + local
	hop.Target = field.Type.Name + "." + remote
	hop.Inferred = true
	return hop
}
