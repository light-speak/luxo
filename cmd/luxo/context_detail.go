package main

import "github.com/light-speak/luxo/pkg/ast"

// Keep type structure without including expressions, literals or source comments.
type sourceType struct {
	Type     string       `json:"type,omitempty"`
	List     bool         `json:"list,omitempty"`
	Nullable bool         `json:"nullable,omitempty"`
	Args     []sourceType `json:"args,omitempty"`
	Tuple    []sourceType `json:"tuple,omitempty"`
}

type sourceMember struct {
	Name string `json:"name"`
	sourceType
	Default    bool     `json:"hasDefault,omitempty"`
	Variadic   bool     `json:"variadic,omitempty"`
	Computed   bool     `json:"computed,omitempty"`
	Directives []string `json:"directives,omitempty"`
	At         string   `json:"at,omitempty"`
}

type sourceScope struct {
	Name   string         `json:"name"`
	At     string         `json:"at"`
	Params []sourceMember `json:"params,omitempty"`
}

func describeType(t *ast.TypeRef) sourceType {
	shape := sourceType{Type: t.Name, List: t.IsList, Nullable: t.Nullable}
	for _, item := range t.TypeArgs {
		shape.Args = append(shape.Args, describeType(item))
	}
	for _, item := range t.Tuple {
		shape.Tuple = append(shape.Tuple, describeType(item))
	}
	return shape
}

func sourceDirectives(ds []*ast.Directive) []string {
	names := make([]string, len(ds))
	for i, d := range ds {
		names[i] = d.Name
	}
	return names
}

func sourceParams(params []*ast.ParamDecl) []sourceMember {
	out := make([]sourceMember, len(params))
	for i, p := range params {
		out[i] = sourceMember{Name: p.Name, sourceType: describeType(p.Type), Default: p.Default != nil, Variadic: p.Spread}
	}
	return out
}

func sourceFields(fields []*ast.FieldDecl) []sourceMember {
	out := make([]sourceMember, len(fields))
	for i, f := range fields {
		out[i] = sourceMember{
			Name: f.Name, sourceType: describeType(f.Type), At: f.Pos.String(),
			Default: f.Default != nil, Directives: sourceDirectives(f.Directives),
		}
		if f.Computed != nil {
			out[i].Computed = true
			out[i].Directives = append(out[i].Directives, sourceDirectives(f.Computed.Directives)...)
		}
	}
	return out
}

func (d *sourceDeclaration) callable(params []*ast.ParamDecl, result *ast.TypeRef, directives []*ast.Directive, body *ast.Block) {
	d.HasBody = body != nil
	d.Params = sourceParams(params)
	if result != nil {
		ret := describeType(result)
		d.Returns = &ret
	}
	d.Directives = sourceDirectives(directives)
	d.Sites = sourceSites(body)
}

// Sites are direct syntax observations. In particular a call named "update"
// does not establish a write, and an emit does not establish delivery.
type sourceSite struct {
	Kind         string   `json:"kind"`
	Name         string   `json:"name,omitempty"`
	At           string   `json:"at"`
	ReceiverType string   `json:"receiverType,omitempty"`
	NamedArgs    []string `json:"namedArgs,omitempty"`
}

func sourceSites(body *ast.Block) []sourceSite {
	var sites []sourceSite
	ast.Walk(body, ast.Visitor{
		Stmt: func(stmt ast.Stmt) {
			if emit, ok := stmt.(*ast.EmitStmt); ok {
				sites = append(sites, sourceSite{Kind: "emit", Name: emit.EventName, At: emit.Pos.String()})
			}
		},
		Expr: func(expr ast.Expr) {
			switch e := expr.(type) {
			case *ast.MemberExpr:
				if e.DeclaredField && e.Object.IsModelType() {
					sites = append(sites, sourceSite{Kind: "field", Name: e.Field, At: e.Pos.String(), ReceiverType: e.Object.GetTypeTag()})
				}
			case *ast.CallExpr:
				site := sourceSite{Kind: "call", At: e.Pos.String()}
				switch target := e.Func.(type) {
				case *ast.Ident:
					site.Name = target.Name
				case *ast.MemberExpr:
					site.Kind, site.Name = "memberCall", target.Field
					site.ReceiverType = target.Object.GetTypeTag()
				}
				for _, arg := range e.Args {
					if arg.Name != "" {
						site.NamedArgs = append(site.NamedArgs, arg.Name)
					}
				}
				sites = append(sites, site)
			}
		},
	})
	return sites
}
