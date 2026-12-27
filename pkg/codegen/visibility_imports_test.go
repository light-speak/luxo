package codegen

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestVisibleExpressionPlansNamesWithoutASyntheticBlock(t *testing.T) {
	c := &compiler{}
	condition := &ast.LambdaExpr{Params: []string{"active"}, Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Ident{Name: "active"}},
	}}}
	if n := testing.AllocsPerRun(100, func() {
		if c.scopeBindings(condition) != nil {
			t.Fatal("ordinary local was renamed")
		}
	}); n != 0 {
		t.Fatalf("planning an ordinary local allocated %v times", n)
	}
	condition.Params[0] = "convert"
	if c.scopeBindings(condition)["convert"] == "" {
		t.Fatal("generated import would be shadowed")
	}
}

func TestGeneratedVisibleUtilityImports(t *testing.T) {
	for _, sample := range []struct {
		name, condition string
		visible, fail   bool
	}{
		{"math constant", `math.pi > 0.0`, true, false},
		{"math call", `math.isNaN(1.0)`, false, false},
		{"runtime math", `math.clampInt(9, 0, 4) == 4`, true, false},
		{"checked conversion", `convert.toInt("2") == 2`, true, false},
		{"standard conversion", `convert.toBool("false")`, false, false},
		{"failed conversion", `convert.toInt("bad") == 1`, false, true},
		{"checked arithmetic", `convert.toInt("2") + 1 == 3`, true, false},
		{"package names in strings", `convert.toString("math.pi") == "math.pi"`, true, false},
		{"different packages", `math.sqrt(convert.toFloat("4")) == 2.0 && math.absInt(-7) == 7`, true, false},
		{"shadowed conversion package", `true.let { convert -> convert && "1".toInt()? == 1 }`, true, false},
		{"binding in when branch", `convert.toBool("true") && (when (true) {
			true -> true.let { convert -> convert && "1".toInt()? == 1 }
			false -> false
		})`, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "model Probe @noTime { id: Int @id secret: String? @visible { " + sample.condition + " } }"
			assertions := strings.NewReplacer("EXPECT_VISIBLE", strconv.FormatBool(sample.visible), "EXPECT_ERROR", strconv.FormatBool(sample.fail)).Replace(visibleImportAssertions)
			runGeneratedFixture(t, source, assertions, StableIDs{ModelFields: map[string]map[string]int{"Probe": {"id": 1, "secret": 2}}})
		})
	}
}

const visibleImportAssertions = `package generated

import (
 "bytes"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestVisibleUtility(t *testing.T) {
 const marker = "visible-utility-marker"
 value := Probe{Id: 1, Secret: new(marker)}
 mask, err := codec.AppendSelectionMask(nil, []byte{3}, nil)
 if err != nil { t.Fatal(err) }
 writers := map[string]func(*api.ResponseBuf) error{
  "row": func(out *api.ResponseBuf) error { return value.WriteLuxo(out, mask) },
  "column pointers": func(out *api.ResponseBuf) error { return WriteColumnarProbe(out, []*Probe{&value}, mask) },
  "column values": func(out *api.ResponseBuf) error { return WriteColumnarProbeValues(out, []Probe{value}, mask) },
 }
 for name, write := range writers {
  t.Run(name, func(t *testing.T) {
   out := &api.ResponseBuf{}
   if err := write(out); (err != nil) != EXPECT_ERROR { t.Fatalf("unexpected error: %v", err) }
   if present := bytes.Contains(out.B, []byte(marker)); present != EXPECT_VISIBLE {
    t.Fatalf("visibility = %t, want %t", present, EXPECT_VISIBLE)
   }
  })
 }
}
`

func TestGeneratedTypeVisibleUtilityImports(t *testing.T) {
	runGeneratedFixture(t, `
type Payload {
  secret: String? @visible {
    (1).let { count ->
      when (count > 0) {
        true -> convert.toBool("true")
        false -> false
      }
    }
  }
}

fn echo(value: Payload): Payload { return value }
`, `package generated

import (
 "bytes"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
)

func TestTypeVisibility(t *testing.T) {
 const marker = "visible-type-marker"
 value := Payload{Secret: new(marker)}
 writers := map[string]func(*api.ResponseBuf) error{
  "row": func(out *api.ResponseBuf) error { return value.WriteLuxo(out, nil) },
  "column": func(out *api.ResponseBuf) error { return WriteColumnarPayload(out, []Payload{value}, nil) },
 }
 for name, write := range writers {
  t.Run(name, func(t *testing.T) {
   out := &api.ResponseBuf{}
   if err := write(out); err != nil { t.Fatal(err) }
   if !bytes.Contains(out.B, []byte(marker)) { t.Fatal("selected field is missing") }
  })
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Payload": {"secret": 1}}})
}

func TestCheckedVisibleSourceFragmentCompilesAndExecutes(t *testing.T) {
	result := analyzePermissionFixture(t, `type Payload {
  secret: String? @visible { true.let { convert -> convert && "1".toInt()? == 1 } }
}`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	field := result.Files[0].Types[0].Fields[0]
	condition := compileVisibleDirectiveExprWithEnums(field, nil)
	code := "package generated\nimport \"github.com/light-speak/luxo/pkg/lux/convert\"\n" +
		"func visible() (bool, error) { return " + condition + " }\n"
	runGeneratedCompilation(t, &GenerateResult{Files: map[string][]byte{"visible.gen.go": []byte(code)}}, `package generated
import "testing"

func TestCheckedVisibleFragment(t *testing.T) {
 if got, err := visible(); err != nil || !got { t.Fatal(got, err) }
}
`)
}
