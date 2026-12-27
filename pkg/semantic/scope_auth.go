package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

type scopeAuthKey struct {
	scope   *ast.ScopeDecl
	subject string
}

type scopeClaimKind uint8

const (
	noScopeClaims scopeClaimKind = iota
	sharedScopeClaims
	subjectScopeClaims
)

type scopeAuthTarget struct{ model, scope string }

type scopeAuthSource struct {
	scope *ast.ScopeDecl
	file  *ast.File
	model *ast.ModelDecl
	kind  scopeClaimKind
}

// APIs can precede their models. Inline small sets and index the overflow
// once instead of scanning all model declarations on every application.
type scopeAuthIndex struct {
	local [2]scopeAuthSource
	count int
	more  map[scopeAuthTarget][]scopeAuthSource
}

func (index *scopeAuthIndex) recordScopeClaims(source scopeAuthSource) {
	if index.count < len(index.local) {
		index.local[index.count] = source
		index.count++
		return
	}
	if index.more == nil {
		index.more = make(map[scopeAuthTarget][]scopeAuthSource)
	}
	key := scopeAuthTarget{source.model.Name, source.scope.Name}
	index.more[key] = append(index.more[key], source)
}

type scopeAuthPass struct {
	*Analyzer
	index    scopeAuthIndex
	resolved map[scopeAuthKey]*ast.ScopeDecl
}

func (r *Result) scopeBindings() map[scopeAuthKey]*ast.ScopeDecl {
	if r == nil || r.bindings == nil {
		return nil
	}
	return r.bindings.scopes
}

// ScopeForAPI returns the declaration checked with the calling API's subject.
// Scopes whose identity types are shared by all subjects reuse the source.
func (r *Result) ScopeForAPI(scope *ast.ScopeDecl, api *ast.ApiDecl) *ast.ScopeDecl {
	bindings := r.scopeBindings()
	if len(bindings) == 0 || api == nil {
		return scope
	}
	for _, directive := range api.Directives {
		if directive.Name != "auth" && (directive.Name != "scope" || directive.AuthSubject == "") {
			continue
		}
		if resolved := bindings[scopeAuthKey{scope, directive.AuthSubject}]; resolved != nil {
			return resolved
		}
		break
	}
	return scope
}

func (a *scopeAuthPass) checkAppliedScopeClaims(files []*ast.File) map[scopeAuthKey]*ast.ScopeDecl {
	if a.index.count == 0 {
		return nil
	}
	for _, file := range files {
		for _, api := range file.APIs {
			a.checkAPIScopeClaims(api)
		}
	}
	a.currentFile = nil
	return a.resolved
}

func (a *scopeAuthPass) checkAPIScopeClaims(api *ast.ApiDecl) {
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		auth, _ := findAPIDirective(api.Directives, "auth")
		directive.AuthSubject = ""
		for _, arg := range directive.Args {
			name := inferred.ScopeApplicationName(arg)
			if name == "" {
				continue
			}
			model := arg.Value.GetTypeTag()
			index := &a.index
			for _, source := range index.local[:index.count] {
				if source.model.Name == model && source.scope.Name == name {
					a.applyScopeClaims(api, directive, auth, arg, source)
				}
			}
			for _, source := range index.more[scopeAuthTarget{model, name}] {
				a.applyScopeClaims(api, directive, auth, arg, source)
			}
		}
	}
}

// Only generated query handlers inherit model authorization. A hand-written
// API body has to supply its own identity, even when it queries the same model.
func (a *scopeAuthPass) applyScopeClaims(api *ast.ApiDecl, directive, auth *ast.Directive, arg *ast.NamedArg, source scopeAuthSource) {
	if auth == nil && inferred.IsNameDerivedDeclaration(api) {
		auth, _ = findAPIDirective(source.model.Directives, "auth")
		if auth == nil {
			auth, _ = findAPIDirective(source.model.Directives, "withAuth")
		}
		if auth != nil {
			directive.AuthSubject = auth.AuthSubject
		}
	}
	a.checkScopeClaimsForSubject(arg, source, a.types[source.model.Name], auth)
}

func (a *scopeAuthPass) checkScopeClaimsForSubject(arg *ast.NamedArg, source scopeAuthSource, model *ResolvedType, auth *ast.Directive) {
	if auth == nil {
		a.addError(arg.Value.GetPos(), "my requires an authenticated API scope / my 只能在已鉴权的 API 作用域中使用")
		return
	}
	if source.kind == sharedScopeClaims {
		return // The declaration has already been checked against every subject.
	}
	if auth.AuthSubject == "" && len(a.authIdentities) != 0 {
		return // Auth validation already reports an unresolved subject.
	}
	scope := source.scope
	key := scopeAuthKey{scope, auth.AuthSubject}
	if a.resolved[key] != nil {
		return
	}
	resolved, err := scope.Clone()
	if err != nil {
		a.addError(scope.Pos, "cannot check scope %q for its auth subject: %v / 无法按认证主体检查作用域", scope.Name, err)
		return
	}
	if a.resolved == nil {
		a.resolved = make(map[scopeAuthKey]*ast.ScopeDecl)
	}
	a.resolved[key] = resolved
	identity := a.authIdentities[auth.AuthSubject]
	if identity == nil {
		identity = a.types["Identity"]
	}
	values := a.scope.Child()
	values.Define(&Symbol{Name: "my", Kind: SymVariable, Type: identity})
	a.currentFile = source.file
	a.checkScopeQueryExpression(resolved, model, values)
}
