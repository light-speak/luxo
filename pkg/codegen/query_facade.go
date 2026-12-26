package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// A defined query type preserves the adapter layout without promoting raw writes.
// The embedded PostgreSQL reader supplies the shared read terminals.
// Multiline wrappers let the Go printer skip sizing each body for a single line.
func (g *GeneratorContext) generateQueryFacade(b *strings.Builder, name string, fields []*ast.FieldDecl, writable bool, directives ...[]*ast.Directive) {
	writeQueryFacadeParts(b, "type ", name, "Query pg.Query[", name, "]\n\n")
	for _, method := range []struct{ name, params, args string }{
		{"Where", "values ...lux.Condition", "values..."},
		{"Select", "values ...string", "values..."},
		{"OrderBy", "values ...string", "values..."},
		{"Limit", "value int", "value"}, {"Offset", "value int", "value"},
	} {
		writeQueryFacadeParts(b,
			"func (q *", name, "Query) ", method.name, "(", method.params, ") *", name, "Query {\n",
			"\t(*pg.Query[", name, "])(q).", method.name, "(", method.args, ")\n\treturn q\n}\n",
		)
	}
	generateDecimalQueryMethods(b, name, fields)
	if writable {
		var terminalSuffix, keyArgument string
		if key := declaredKeyName(fields); key != "" && key != "id" {
			terminalSuffix = "Window"
			keyArgument = "," + strconv.Quote(str.ToSnakeCase(key))
		}
		for _, method := range []string{"Delete", "SoftDelete"} {
			writeQueryFacadeParts(b,
				"func (q *", name, "Query) ", method, "(ctx context.Context) (int64,error) {\n",
				"\treturn (*pg.Query[", name, "])(q).", method, terminalSuffix, "(ctx", keyArgument, ")\n}\n",
			)
		}
		g.generatePreparedQueryUpdate(b, name, terminalSuffix, keyArgument, fields, directives...)
	}
}

func declaredKeyName(fields []*ast.FieldDecl) string {
	if key := inferred.DeclaredPrimaryKeyField(fields); key != nil {
		return key.Name
	}
	return ""
}

// Short declarations use stack storage and reach the destination in one write.
func writeQueryFacadeParts(b *strings.Builder, parts ...string) {
	var scratch [256]byte
	declaration := scratch[:0]
	for i, part := range parts {
		if len(part) > len(scratch)-len(declaration) {
			writeLongQueryFacadeParts(b, declaration, parts[i:])
			return
		}
		declaration = append(declaration, part...)
	}
	b.Write(declaration)
}

// Reserve the full declaration in the destination before writing its parts.
func writeLongQueryFacadeParts(b *strings.Builder, prefix []byte, parts []string) {
	size := len(prefix)
	for _, part := range parts {
		size += len(part)
	}
	b.Grow(size)
	b.Write(prefix)
	for _, part := range parts {
		b.WriteString(part)
	}
}

func generateDecimalQueryMethods(b *strings.Builder, name string, fields []*ast.FieldDecl) {
	for _, field := range fields {
		if field.Type != nil && field.Type.Name == "Decimal" {
			for _, method := range []string{"SumDecimal", "AvgDecimal", "MinDecimal", "MaxDecimal"} {
				writeQueryFacadeParts(b,
					"func (q *", name, "Query) ", method, "(ctx context.Context, column string) (decimal.Decimal,error) {\n",
					"\treturn (*pg.Query[", name, "])(q).", method, "(ctx,column)\n}\n",
				)
			}
			return
		}
	}
}

// Bulk updates reuse the existing typed setter state and preparation rules.
func (g *GeneratorContext) generateQueryUpdateBuilder(b *strings.Builder, name string, fields, setters []*ast.FieldDecl, keyed bool) {
	fallible := hasFallibleSave(setters)
	if !keyed {
		// A predicate update only needs assignments. A row update requires a real key.
		fmt.Fprintf(b, "type %sQueryUpdateBuilder struct { query *%sQuery; sets []lux.SetField\n", name, name)
		generateMutationSlots(b, setters, fallible)
		b.WriteString("}\n")
	} else {
		fmt.Fprintf(b, "type %sQueryUpdateBuilder struct { state %sUpdateBuilder; query *%sQuery }\n", name, name, name)
	}
	fmt.Fprintf(b, "func (q *%sQuery) Update() *%sQueryUpdateBuilder { return &%sQueryUpdateBuilder{query:q} }\n", name, name, name)
	for _, field := range setters {
		if !keyed {
			g.generateMutationSetter(b, name, "QueryUpdate", field, fallible, true)
			continue
		}
		method := str.Capitalize(field.Name)
		fmt.Fprintf(b, "func (b *%sQueryUpdateBuilder) Set%s(value %s) *%sQueryUpdateBuilder {\n\tb.state.Set%s(value)\n\treturn b\n}\n", name, method, resolveGoType(field.Type), name, method)
	}
	fmt.Fprintf(b, "func (b *%sQueryUpdateBuilder) Exec(ctx context.Context) (int64,error) {\n", name)
	if !keyed {
		if fallible {
			b.WriteString("if b._prepareErr != nil { return 0,b._prepareErr }\n")
		}
		b.WriteString("return b.query.updatePrepared(ctx,b.sets...)\n}\n\n")
		return
	}
	if fallible {
		b.WriteString("if b.state._prepareErr != nil { return 0,b.state._prepareErr }\n")
	}
	writeStringParts(b, "update := b.state.", mutationBase("Update", privateMutationStorage(fields)), "\n")
	b.WriteString("return b.query.updatePrepared(ctx,update.Sets...)\n}\n\n")
}
