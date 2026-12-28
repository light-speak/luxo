package codegen

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestVisiblePlanRetainsInlineAndFallibleConditions(t *testing.T) {
	for _, example := range []struct {
		source             string
		fallible, identity bool
	}{
		{"true", false, false},
		{"false", false, false},
		{"my.id == 1", false, true},
		{"true.let { active -> active }", true, false},
		{"true.let { active -> active && my.id == 1 }", true, true},
	} {
		t.Run(example.source, func(t *testing.T) {
			result := analyzePermissionFixture(t, visibilityBenchmarkSource(example.source))
			if len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			field := result.Files[0].Models[1].Fields[1]
			plan := compileVisibleDirectivePlan(field, nil)
			if plan.code == "" || plan.fallible != example.fallible ||
				strings.Contains(plan.code, "api.NewIdentityReader") != example.identity {
				t.Fatalf("wrong visibility plan: %+v", plan)
			}
			if !example.fallible && !example.identity && plan.code != example.source {
				t.Fatalf("literal changed to %q", plan.code)
			}
		})
	}
}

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
	batch := newGeneratedCompilationBatch(t)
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
		{"simple when", `when (false) { true -> false false -> true }`, true, false},
		{"string length", `"active".length == 6`, true, false},
		{"uncalled branch", `when (true) { true -> true false -> my.id == 1 }`, true, false},
		{"visible membership condition", `when (2) { in [1, 2] -> true else -> false }`, true, false},
		{"method with implicit subject", `"active".startsWith("a")`, true, false},
		{"membership", `1 in [1, 2]`, true, false},
		{"template", `"key-${1}" == "key-1"`, true, false},
		{"binding in when branch", `convert.toBool("true") && (when (true) {
			true -> true.let { convert -> convert && "1".toInt()? == 1 }
			false -> false
		})`, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "model Probe @noTime { id: Int @id secret: String? @visible { " + sample.condition + " } }"
			assertions := strings.NewReplacer("EXPECT_VISIBLE", strconv.FormatBool(sample.visible), "EXPECT_ERROR", strconv.FormatBool(sample.fail)).Replace(visibleImportAssertions)
			ids := StableIDs{ModelFields: map[string]map[string]int{"Probe": {"id": 1, "secret": 2}}}
			batch.add(t, generateCompilationFixture(t, source, ids), assertions)
		})
	}
	batch.run(t)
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

func TestGeneratedVisibleCallsStaticFunction(t *testing.T) {
	source := `
fn member(role: String): Boolean { return role == "member" }
fn allowed(role: String): Boolean { return member(role) }
model Probe @noTime {
 id: Int @id
 secret: String? @visible { allowed("member") && member("member") }
}
`
	assertions := strings.NewReplacer("EXPECT_VISIBLE", "true", "EXPECT_ERROR", "false").Replace(visibleImportAssertions)
	runGeneratedFixture(t, source, assertions, StableIDs{ModelFields: map[string]map[string]int{"Probe": {"id": 1, "secret": 2}}})
}

func TestGeneratedVisibleNestedIdentity(t *testing.T) {
	runGeneratedFixture(t, `
model Account @noTime @withAuth(stores: [id, role]) { id: Int @id role: String }
model Probe @noTime {
 id: Int @id
 secret: String? @visible { true.let { active -> my.id == 1 && active } }
 role: String? @visible { true.let { convert -> convert && (when (true) {
   true -> !(my.role == "guest")
   false -> false
 }) } }
 public: String? @visible { true.let { active -> active || my.id == 1 } }
}
`, visibleNestedAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Account": {"id": 1, "role": 2},
		"Probe":   {"id": 1, "secret": 2, "role": 3, "public": 4},
	}})
}

const visibleNestedAssertions = `package generated

import (
 "bytes"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/auth"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestNestedIdentity(t *testing.T) {
 value := Probe{Id: 1, Secret: new("secret-marker"), Role: new("role-marker"), Public: new("public-marker")}
 writers := map[string]func(*api.ResponseBuf, []byte) error{
  "row": value.WriteLuxo,
  "column pointers": func(b *api.ResponseBuf, mask []byte) error { return WriteColumnarProbe(b, []*Probe{&value}, mask) },
  "column values": func(b *api.ResponseBuf, mask []byte) error { return WriteColumnarProbeValues(b, []Probe{value}, mask) },
 }
 mask, err := codec.AppendSelectionMask(nil, []byte{15}, nil)
 if err != nil { t.Fatal(err) }
 cfg := &auth.Config{Secret: "nested-visible", Expires: time.Hour}
 identity := func(subject, raw string) any {
  t.Helper()
  token, err := auth.SignForSubject(cfg, subject, func(dst []byte) ([]byte, error) { return append(dst, raw...), nil })
  if err != nil { t.Fatal(err) }
  claims, err := auth.Verify(cfg, token)
  if err != nil { t.Fatal(err) }
  return claims
 }
 const valid = "{\"id\":1,\"role\":\"editor\"}"
 for _, s := range []struct{ name string; claims any; secret, role bool }{
  {"owner", identity("Account", valid), true, true},
  {"guest", identity("Account", "{\"id\":1,\"role\":\"guest\"}"), true, false},
  {"missing", identity("Account", "{\"id\":2}"), false, false},
  {"malformed", identity("Account", "{\"id\":\"1\",\"role\":3}"), false, false},
  {"other", identity("Other", valid), false, false},
  {"anonymous", nil, false, false},
 } {
  for name, write := range writers {
   t.Run(s.name+"/"+name, func(t *testing.T) {
    out := &api.ResponseBuf{Identity:s.claims}
    if err := write(out, mask); err != nil { t.Fatal(err) }
    for marker, want := range map[string]bool{"secret-marker":s.secret, "role-marker":s.role, "public-marker":true} {
     if bytes.Contains(out.B, []byte(marker)) != want { t.Errorf("expected %s visible = %t", marker, want) }
    }
   })
  }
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
