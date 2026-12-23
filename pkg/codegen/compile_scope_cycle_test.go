package codegen

import (
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"
)

const scopedCycleAPI = `
api scoped(): [Probe] @scope(allowed) {
 val _ = Probe.all()
 return Probe.all()
}
`

const scopedAwaitCycleAPI = `
fn mark(row: Probe): Int { row.flag = true return 1 }
api scoped(): [Probe] @scope(allowed) {
 val row = Probe { id: 1 flag: false }
 val (rows, changed) = await { Probe.where(flag: row.flag).all() mark(row) }
 return rows
}
`

func TestHandlerScopeExpansionStateIsOwnedByTheEmission(t *testing.T) {
	const model = `model Probe @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: true)
}`
	template := defaultGenerator()
	result := analyzePermissionFixture(t, model+scopedCycleAPI)
	declarations := template.collectSchemaAPIs(result, nil)
	first := template.withRequestDeclarations(declarations)
	second := template.withRequestDeclarations(declarations)
	if first.scopeExpansion == nil || second.scopeExpansion == nil || first.scopeExpansion == second.scopeExpansion {
		t.Fatal("each scoped handler emission needs independent expansion state")
	}
	scope := result.Files[0].Models[0].Scopes[0]
	if !first.beginQueryScope("Probe", scope) || first.beginQueryScope("Probe", scope) {
		t.Fatal("the first handler did not detect its recursive scope")
	}
	first.endQueryScope()
	if template.scopeExpansion != nil || !second.beginQueryScope("Probe", scope) || second.scopeExpansion.err != nil {
		t.Fatal("scope expansion affected another handler")
	}
	second.endQueryScope()

	unscoped := analyzePermissionFixture(t, model+`api read(): [Probe] { return Probe.all() }`)
	if bound := template.withRequestDeclarations(template.collectSchemaAPIs(unscoped, nil)); bound.scopeExpansion != nil {
		t.Fatal("an unscoped handler reserved scope expansion state")
	}
}

func TestScopeExpansionRejectsCycles(t *testing.T) {
	const childCase = "LUXO_TEST_SCOPE_CYCLE"
	child := os.Getenv(childCase)
	const self = `model Probe @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: Probe.count() > 0)
}`
	for _, sample := range []struct {
		name, source, path string
	}{
		{"direct", self + scopedCycleAPI, "Probe.allowed -> Probe.allowed"},
		{"await", self + scopedAwaitCycleAPI, "Probe.allowed -> Probe.allowed"},
		{"indirect", `model Probe @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: Gate.count() > 0)
}
model Gate @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: Probe.count() > 0)
}` + scopedCycleAPI, "Probe.allowed -> Gate.allowed -> Probe.allowed"},
	} {
		if child != "" {
			if child == sample.name {
				debug.SetMaxStack(256 << 10)
				assertScopeExpansionError(t, sample.source, sample.path)
				return
			}
			continue
		}
		t.Run(sample.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestScopeExpansionRejectsCycles$")
			command.Env = append(os.Environ(), childCase+"="+sample.name)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("scope generation child: %v\n%s", err, output)
			}
			// Once the bounded child proves termination, cover the generation
			// error in this process as well.
			assertScopeExpansionError(t, sample.source, sample.path)
		})
	}
}

func assertScopeExpansionError(t *testing.T, source, path string) {
	t.Helper()
	generated, err := generateScopeExpansion(t, source)
	if generated != nil || err == nil || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), path) {
		t.Fatalf("scope cycle %s: generated=%v, error=%v", path, generated != nil, err)
	}
}

func TestScopeExpansionPreservesNestedFilters(t *testing.T) {
	generated, err := generateScopeExpansion(t, `model Probe @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: Gate.count() > 0)
}
model Gate @noTime {
 id: Int @id
 flag: Boolean
 scope allowed = where(flag: true)
}`+scopedCycleAPI)
	if err != nil {
		t.Fatal(err)
	}
	text := string(generated.Files["handler.gen.go"])
	if strings.Count(text, "app.Gate.Where(GateWhere.Flag.Eq(true)).Count(ctx)") != 2 ||
		strings.Count(text, "app.Probe.Where(ProbeWhere.Flag.Eq(") != 2 {
		t.Fatalf("scope filters missing from nested query:\n%s", text)
	}
	runGeneratedCompilation(t, generated, "package generated\n")
}

func generateScopeExpansion(t *testing.T, source string) (*GenerateResult, error) {
	t.Helper()
	result := analyzePermissionFixture(t, source)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"Probe": {"id": 1, "flag": 2},
		"Gate":  {"id": 1, "flag": 2},
	}}
	return Generate(result, "generated", GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(result, ids)})
}
