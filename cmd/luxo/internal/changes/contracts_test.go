package changes

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestCompareAcceptsGeneratedCRUDOmissionRules(t *testing.T) {
	const source = `model Order @noTime @crud {id: Int @id title: String note: String?}
api checkOrders(limit: Int = 20): Int { return limit }`
	base := compiledProject(t, source)
	target := compiledProject(t, strings.Replace(source, "limit: Int = 20", "limit: Int", 1))
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "wire-contract")
	if len(change.Details) != 1 || change.Details[0].Path != "origin/shop.luxo" || change.Details[0].Line != 2 {
		t.Fatalf("CRUD artifacts obscured the real source change: %+v", change)
	}
}

func compiledProject(t testing.TB, source string) string {
	t.Helper()
	return compiledProjectWithLock(t, source, lockfile.New())
}

func compiledProjectWithLock(t testing.TB, source string, lf *lockfile.LockFile) string {
	t.Helper()
	const name = "origin/shop.luxo"
	tokens, lexical := lexer.New(source, name).Tokenize()
	file, syntactic := parser.New(tokens).Parse(name)
	if len(lexical) != 0 || len(syntactic) != 0 {
		t.Fatalf("invalid fixture %v / %v", lexical, syntactic)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
	view, err := semantic.CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	encoded, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	generator, err := plan.NewGenerator(lf.IDs(), codegen.DriverPG, "")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := generator.BuildSchemaJSON(view, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeArtifact(t, dir, name, source)
	writeArtifact(t, dir, lockPath, string(encoded))
	writeArtifact(t, dir, schemaPath, string(doc))
	return dir
}

func TestComparePreservesRetiredNumberingAndQueryChanges(t *testing.T) {
	const old = `enum State { Active Paused }
model Order @noTime @crud { id: Int @id label: String @filterable @sortable state: State }
type LegacyInput { option: String }
api retired(value: LegacyInput): Boolean { return true }`
	const next = `enum State { Active }
model Order @noTime @crud { id: Int @id label: String state: State }`
	base := compiledProject(t, old)
	working, err := lockfile.LoadExisting(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	target := compiledProjectWithLock(t, next, working)
	report := compareFixtures(t, base, target)
	changes := reportChange(t, report, "wire-contract")
	for _, name := range []string{"API listOrders · 过滤 label", "API listOrders · 排序字段", "枚举 State · 可选值", "API retired · 服务与调用方式"} {
		found := false
		for _, detail := range changes.Details {
			if detail.Subject == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing locked change %s: %+v", name, changes)
		}
	}
	numbers := reportChange(t, report, "numbering")
	if numbers.Impact != "编号或分配历史变化" {
		t.Fatalf("retiring a method was mistaken for rebinding: %+v", numbers)
	}
}

func TestCompareRequiredParameterLocation(t *testing.T) {
	const old = `api listOrders(): Int { return 1 }`
	const next = `api listOrders(limit: Int): Int { return limit }`
	base := compiledProject(t, old)
	target := compiledProject(t, next)
	entry := reportChange(t, compareFixtures(t, base, target), "wire-contract")
	for _, detail := range entry.Details {
		if detail.Subject == "API listOrders · 参数 limit · 类型" {
			if detail.Path != "origin/shop.luxo" || detail.Line != 1 {
				t.Fatalf("required argument addition was not bound to its declaration: %+v", detail)
			}
			return
		}
	}
	t.Fatalf("missing required argument: %+v", entry)
}

func TestSnapshotRejectsInvalidContractInputs(t *testing.T) {
	if _, err := readV3Lock([]byte("{\"version\":2,\"unknown_member\":true}")); err == nil || !strings.Contains(err.Error(), "unsupported lock version 2") {
		t.Fatalf("missing recovery diagnostic for an older lock: %v", err)
	}
	lf := lockfile.New()
	if matchesSchema(lf, &schema.Schema{}) {
		t.Fatal("missing API and model tables were accepted")
	}
	public := &schema.Schema{APIs: map[string]*schema.API{"unexpected": {}}, Models: map[string]*schema.Model{}}
	if matchesSchema(lf, public) {
		t.Fatal("accepted public API absent from the lock")
	}

	after, err := readSnapshot(t.Context(), Input{Directory: compiledProject(t, relationFixture)}, true)
	if err != nil {
		t.Fatal(err)
	}
	source := new(snapshotSource)
	if source.verify(after) == nil {
		t.Fatal("valid target could not be reproduced")
	}
	lf.Version = 0
	if new(Report).annotateContract(&Change{}, snapshot{lock: lf}, after, source) {
		t.Fatal("attached source to invalid baseline")
	}
}

func TestFieldFactsRedactUnprintableSourceNames(t *testing.T) {
	scope := facts{}
	addFields(scope, facts{}, "Order.", "Order", map[string]lockfile.Field{
		"total": {ID: 1, Type: "Decimal", FieldOptions: &lockfile.FieldOptions{Source: "service\nsensitive"}},
	})
	got := scope["Order.total · 字段元数据"].display
	if strings.Contains(got, "sensitive") || !strings.Contains(got, "名称略") {
		t.Fatalf("unexpected source label %q", got)
	}
}
