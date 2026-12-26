package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Validate only at generation time; request handlers never infer missing types.
func validateRequestContracts(result *semantic.Result) error {
	if err := validateAuthStores(result); err != nil {
		return err
	}
	for _, file := range result.Files {
		for _, declaration := range file.APIs {
			if err := validateRouteContracts(declaration, result); err != nil {
				return err
			}
			if err := validateCallableParamTypes("API", declaration.Name, declaration.Params); err != nil {
				return err
			}
		}
		for _, declaration := range file.Functions {
			if err := validateCallableParamTypes("function", declaration.Name, declaration.Params); err != nil {
				return err
			}
		}
		for _, model := range file.Models {
			if hasCrud(model) {
				if err := validateCRUDParameterTypes(model); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateRouteContracts(declaration *ast.ApiDecl, result *semantic.Result) error {
	count := 0
	limited := false
	for _, directive := range declaration.Directives {
		if directive.Name == "rateLimit" {
			if _, ok := rateLimitArgs(directive); limited || !ok {
				return fmt.Errorf("API %s requires a single valid @rateLimit policy", declaration.Name)
			}
			limited = true
			continue
		}
		if directive.Name != "cache" {
			continue
		}
		count++
		if count > 1 {
			return fmt.Errorf("API %s requires exactly one @cache policy reference", declaration.Name)
		}
		if err := validateCacheDirective(declaration.Name, directive, result); err != nil {
			return err
		}
	}
	if count != 0 {
		sources, checked := result.ExecutionCacheDependencies[declaration]
		if !checked {
			return fmt.Errorf("API %s requires cache dependency analysis before code generation", declaration.Name)
		}
		for _, source := range sources {
			if source.Kind != semantic.CacheModelDependency && source.Kind != semantic.CacheExternalDependency {
				return fmt.Errorf("API %s has an unknown cache dependency kind", declaration.Name)
			}
		}
	}
	return nil
}

// Entry-only generation requires valid analysis and the same route contracts as handlers.
func validateEntryContracts(result *semantic.Result) error {
	if err := validateSemanticResult(result); err != nil {
		return err
	}
	for _, file := range result.Files {
		for _, declaration := range file.APIs {
			if err := validateRouteContracts(declaration, result); err != nil {
				return err
			}
		}
	}
	return nil
}

func prepareEntryCompilation(result *semantic.Result) (*semantic.Result, error) {
	if err := validateEntryContracts(result); err != nil {
		return nil, err
	}
	return semantic.CompilationView(result)
}

func validateCacheDirective(name string, directive *ast.Directive, result *semantic.Result) error {
	if len(directive.Args) == 1 && directive.Args[0].Name == "policy" {
		literal, ok := directive.Args[0].Value.(*ast.Literal)
		if !ok || literal.Kind != token.String || literal.Value == "" {
			return fmt.Errorf("API %s requires a static @cache policy reference", name)
		}
		policy, checked := result.CachePolicies[directive]
		if !checked {
			return fmt.Errorf("API %s requires @cache policy analysis before code generation", name)
		}
		if err := policy.Validate(); err != nil {
			return fmt.Errorf("API %s has an invalid cache policy: %w", name, err)
		}
		return nil
	}
	return fmt.Errorf("API %s requires @cache(policy: \"name\") resolved from luxo.cache.json; inline TTL is not a cache contract", name)
}

func validateCallableParamTypes(kind, name string, params []*ast.ParamDecl) error {
	for _, param := range params {
		if param.Type == nil {
			return fmt.Errorf("%s %s parameter %s requires an explicit type", kind, name, param.Name)
		}
	}
	return nil
}

func validateCRUDParameterTypes(model *ast.ModelDecl) error {
	for _, field := range model.Fields {
		if field.Type == nil {
			return fmt.Errorf("CRUD model %s field %s requires an explicit type", model.Name, field.Name)
		}
		if primary, _, _ := inferred.ColumnKeyDirectives(field.Directives); !primary {
			continue
		}
		typ := field.Type
		if typ.Nullable || typ.IsList || (typ.Name != "Int" && typ.Name != "String" && typ.Name != "UUID") {
			return fmt.Errorf("CRUD model %s primary key %s must be a non-null Int, String or UUID", model.Name, field.Name)
		}
	}
	return nil
}

func writeRequiredParam(b *strings.Builder, variable, name, method, indent string) {
	fmt.Fprintf(b, "%s%s, err := req.Param%s(%q)\n", indent, variable, method, name)
	fmt.Fprintf(b, "%sif err != nil { return err }\n", indent)
}

// Built-in arguments use concrete getters. Presence and nullability are
// generated branches, not inferred from a reflected destination pointer.
func writeBuiltinParamExtraction(b *strings.Builder, param *ast.ParamDecl, enums map[string]bool, indent string, keys ...string) bool {
	if param.Type == nil {
		return false
	}
	base := *param.Type
	base.Nullable = false
	method := paramMethod(resolveGoType(&base))
	if method == "" {
		return false
	}
	if !param.Type.Nullable {
		if param.Default != nil {
			writeOptionalParamExtraction(b, param, enums, method, indent, keys...)
		} else {
			writeRequiredParam(b, param.Name, paramWireKey(param, keys), method, indent)
		}
		return true
	}
	writeNullableBuiltinParam(b, param, enums, method, indent, keys...)
	return true
}

func writeNullableBuiltinParam(b *strings.Builder, param *ast.ParamDecl, enums map[string]bool, method, indent string, keys ...string) {
	key := paramWireKey(param, keys)
	writeStructuredParamDeclaration(b, param, enums, indent)
	outer := indent
	if param.Default != nil {
		fmt.Fprintf(b, "%sif req.HasParam(%q) {\n", indent, key)
		indent += "\t"
	}
	fmt.Fprintf(b, "%sif req.ParamIsNull(%q) {\n", indent, key)
	fmt.Fprintf(b, "%s\t%s = nil\n", indent, param.Name)
	fmt.Fprintf(b, "%s} else {\n", indent)
	value := "_value" + str.Capitalize(param.Name)
	fmt.Fprintf(b, "%s\t%s, err := req.Param%s(%q)\n", indent, value, method, key)
	fmt.Fprintf(b, "%s\tif err != nil { return err }\n", indent)
	if !param.Type.IsList {
		value = "&" + value
	}
	fmt.Fprintf(b, "%s\t%s = %s\n%s}\n", indent, param.Name, value, indent)
	if param.Default != nil {
		fmt.Fprintf(b, "%s}\n", outer)
	}
}

// Compare declared shapes; absent type metadata never matches.
func sameTypeRef(left, right *ast.TypeRef) bool {
	if left == nil || right == nil || left.Name != right.Name || left.IsList != right.IsList || left.Nullable != right.Nullable || len(left.TypeArgs) != len(right.TypeArgs) || len(left.Tuple) != len(right.Tuple) {
		return false
	}
	for i := range left.TypeArgs {
		if !sameTypeRef(left.TypeArgs[i], right.TypeArgs[i]) {
			return false
		}
	}
	for i := range left.Tuple {
		if !sameTypeRef(left.Tuple[i], right.Tuple[i]) {
			return false
		}
	}
	return true
}
