package codegen

import (
	"fmt"
	goast "go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"strings"
	"testing"
)

func TestGeneratedNullableWhereComparisons(t *testing.T) {
	result := analyzePermissionFixture(t, `
enum Stage { READY DONE }
model Probe @noTime { id: Int @id optional: Int? stage: Stage? }
fn compareEqual(input: Int?): Int { return Probe.where { it.optional == input }.count() }
fn compareUnequal(input: Int?): Int { return Probe.where { row -> row.optional != input }.count() }
fn namedEqual(input: Int?): Int { return Probe.where(optional: input).count() }
fn namedNull(): Int { return Probe.where(optional: null).count() }
fn literalNull(): Int { return Probe.where { it.optional == null }.count() }
fn literalNonNull(): Int { return Probe.where { it.optional != null }.count() }
fn ordinary(input: Int): Int { return Probe.where { it.optional == input }.count() }
fn enumAlias(value: Stage?): Int {
 val alias = value
 return Probe.where { it.stage != alias }.count()
}
fn enumNamed(input: Stage?): Int { return Probe.where(stage: input).count() }
fn compareBoth(input: Int?, stage: Stage?): Int {
 return Probe.where { it.optional == input && it.stage != stage }.count()
}
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	config := GeneratorConfig{Driver: DriverPG, IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Probe": {"id": 1, "optional": 2, "stage": 3},
	}}}
	generated, err := Generate(result, "generated", config)
	if err != nil {
		t.Fatal(err)
	}
	arguments := nullableWhereArguments(t, generated.Files["handler.gen.go"])
	var assertions strings.Builder
	assertions.WriteString(nullableWhereAssertions)
	for _, sample := range []struct {
		name, parameters string
	}{
		{"compareEqual", "input *int64"}, {"compareUnequal", "input *int64"}, {"namedEqual", "input *int64"},
		{"namedNull", ""}, {"literalNull", ""}, {"literalNonNull", ""}, {"ordinary", "input int64"},
		{"enumAlias", "alias *Stage"}, {"enumNamed", "input *Stage"}, {"compareBoth", "input *int64, stage *Stage"},
	} {
		argument, ok := arguments[sample.name]
		if !ok {
			t.Fatalf("generated %s did not pass a condition to Where", sample.name)
		}
		fmt.Fprintf(&assertions, "\nfunc %sCondition(%s) lux.Condition { return %s }\n",
			sample.name, sample.parameters, argument)
	}
	runGeneratedCompilation(t, generated, assertions.String())
}

// Exercise the actual generated predicates through SQL construction without opening a database.
func nullableWhereArguments(t *testing.T, source []byte) map[string]string {
	t.Helper()
	files := gotoken.NewFileSet()
	file, err := goparser.ParseFile(files, "handler.gen.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	arguments := make(map[string]string)
	for _, declaration := range file.Decls {
		function, ok := declaration.(*goast.FuncDecl)
		if !ok {
			continue
		}
		goast.Inspect(function.Body, func(node goast.Node) bool {
			call, ok := node.(*goast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			method, ok := call.Fun.(*goast.SelectorExpr)
			if ok && method.Sel.Name == "Where" {
				arg := call.Args[0]
				arguments[function.Name.Name] = string(source[files.Position(arg.Pos()).Offset:files.Position(arg.End()).Offset])
			}
			return true
		})
	}
	return arguments
}

const nullableWhereAssertions = `package generated
import (
 "reflect"
 "testing"
 "github.com/light-speak/luxo/pkg/lux"
)
func TestNullableQuerySQL(t *testing.T) {
 // A pointer to a zero value is still a bound SQL value.
 zero, stage := int64(0), StageREADY
 for _, sample := range []struct {
  name string
  condition lux.Condition
  predicate string
  args []any
 }{
  {"equal nil", compareEqualCondition(nil), "\"optional\" IS NULL", nil},
  {"equal zero", compareEqualCondition(&zero), "\"optional\" = $1", []any{zero}},
  {"unequal nil", compareUnequalCondition(nil), "\"optional\" IS NOT NULL", nil},
  {"unequal zero", compareUnequalCondition(&zero), "\"optional\" != $1", []any{zero}},
  {"named nil", namedEqualCondition(nil), "\"optional\" IS NULL", nil},
  {"named zero", namedEqualCondition(&zero), "\"optional\" = $1", []any{zero}},
  {"named literal null", namedNullCondition(), "\"optional\" IS NULL", nil},
  {"literal null", literalNullCondition(), "\"optional\" IS NULL", nil},
  {"literal not null", literalNonNullCondition(), "\"optional\" IS NOT NULL", nil},
  {"ordinary", ordinaryCondition(0), "\"optional\" = $1", []any{zero}},
  {"enum alias nil", enumAliasCondition(nil), "\"stage\" IS NOT NULL", nil},
  {"enum alias value", enumAliasCondition(&stage), "\"stage\" != $1", []any{"READY"}},
  {"named enum nil", enumNamedCondition(nil), "\"stage\" IS NULL", nil},
  {"named enum value", enumNamedCondition(&stage), "\"stage\" = $1", []any{"READY"}},
  {"mixed null and value", compareBothCondition(nil, &stage), "(\"optional\" IS NULL AND \"stage\" != $1)", []any{"READY"}},
  {"mixed bound values", compareBothCondition(&zero, &stage), "(\"optional\" = $1 AND \"stage\" != $2)", []any{zero, "READY"}},
 } {
  t.Run(sample.name, func(t *testing.T) {
   sql, args := lux.BuildCountSQL("\"probes\"", []lux.Condition{sample.condition})
   want := "SELECT COUNT(*) FROM \"probes\" WHERE " + sample.predicate
   if sql != want || !reflect.DeepEqual(args, sample.args) {
    t.Fatalf("SQL %q, args %v; want %q, %v", sql, args, want, sample.args)
   }
  })
 }
}
`
