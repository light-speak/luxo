package codegen

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestEmbeddedLoaderGenerationForEnumOnlyExtension(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"common": "enum Stage { Open Closed }",
		"owner":  "model Ticket @noTime { id: Int @id stage: Stage }",
		"reader": "extend Ticket { stage: Stage } api readTicket(id: Int): Ticket? { return Ticket.load(id) }",
	})
	modules := compileEntryContracts(t, project)
	entry, err := GenerateEntryFileChecked(project, "example.com/projection", EntryBackends{}.WithRPCModules(modules))
	if err != nil {
		t.Fatal(err)
	}
	if source := string(entry); strings.Contains(source, "bindEmbeddedLoaders") ||
		!strings.Contains(source, "readerApp.SetLoaders(reader_luxo.NewDefaultLoaders(readerApp, dlCfg))") {
		t.Fatal("an enum-only extension must use the ordinary default loaders")
	}
}

func TestEmbeddedRelationViewsStayLocalToTheirConsumer(t *testing.T) {
	owned := map[string]bool{"items": true}
	view := &ast.ModelDecl{Name: "Ticket", Fields: []*ast.FieldDecl{{Name: "items", Type: &ast.TypeRef{Name: "TicketItem", IsList: true}}}}
	plan := embeddedLoaderPlan{models: map[string]map[string]*ast.ModelDecl{
		"catalog": {"Ticket": view, "TicketItem": {Name: "TicketItem"}},
		"billing": {"TicketItem": {Name: "TicketItem"}},
	}}
	if got := plan.projectedRelations(owned, "catalog", "Ticket"); !slices.Equal(got, []string{"items"}) {
		t.Fatalf("catalog lost its declared items: %v", got)
	}
	if got := plan.projectedRelations(owned, "billing", "Ticket"); len(got) != 0 {
		t.Fatalf("billing acquired another module's Ticket projection: %v", got)
	}
}

func BenchmarkEmbeddedArenaGeneration(b *testing.B) {
	plain := &ast.FieldDecl{Name: "slug", Type: &ast.TypeRef{Name: "String"}}
	detail := &ast.FieldDecl{Name: "detail", Type: &ast.TypeRef{Name: "String", Nullable: true}}
	model := &ast.ModelDecl{Name: "Ticket", Fields: []*ast.FieldDecl{plain, detail}}
	w := writeJSONContext{}
	w.ids.ModelFields = map[string]map[string]int{"Ticket": {"slug": 1, "detail": 2}}
	for _, sample := range []struct {
		name    string
		policy  bool
		compact bool
	}{
		{"plain", false, false},
		{"projected", true, false},
		{"compact", true, true},
	} {
		b.Run(sample.name, func(b *testing.B) {
			writer := w
			if sample.policy {
				writer.embeddedOutput = map[*ast.FieldDecl]embeddedOutputPolicy{detail: {visibility: true}}
			}
			b.ReportAllocs()
			for b.Loop() {
				var dst strings.Builder
				dst.Grow(320)
				if !writer.writeArenaLenCalc(&dst, model, "r", nil, true, "\t", sample.compact) {
					b.Fatal("missing arena")
				}
			}
		})
	}
}

func TestGeneratedEmbeddedProjectionTypes(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"common": "enum Stage { Open Closed }",
		"owner": `
model Ticket @noTime {
  ref: UUID @id
  account: UUID
  slug: String
  stage: Stage @transform { Stage.Closed }
  prior: Stage? @transform { Stage.Closed }
  history: [Stage] @transform { normalizeHistory(it) }
  embeddedValue5_Stage: String
  privateKey: String @hidden
  hiddenByReader: String @mask
  detail: String? @visible(1 == 1)
  limitedByOwner: String? @visible(1 == 2)
  summary: String @transform { "ok" }
  items: [TicketItem] @by(ref -> ticketRef)
  val itemCount: Int get @count(items)
}
model TicketItem @noTime { id: Int @id ticketRef: UUID note: String }
fn normalizeHistory(value: [Stage]): [Stage] { return [Stage.Closed] }
fn BindEmbeddedLoadDB(): Int { return 1 }
fn ReadEmbeddedBatchTicket(): Int { return 2 }
fn ReadEmbeddedNamedTicketByAccountAndSlug(): Int { return 3 }
api collisions(): Int { return BindEmbeddedLoadDB() + ReadEmbeddedBatchTicket() + ReadEmbeddedNamedTicketByAccountAndSlug() }
api ownerItemCount(ref: UUID): Int {
  val ticket = Ticket.load(ref) ?: throw error.NotFound
  return ticket.itemCount
}
`,
		"reader": `
extend Ticket {
  account: UUID
  slug: String
  stage: Stage
  prior: Stage?
  history: [Stage]
  privateKey: String
  hiddenByReader: String @hidden
  detail: String? @visible(1 == 2)
  limitedByOwner: String?
  summary: String
  items: [TicketItem] @by(ref -> ticketRef)
  notes: [ReaderNote] @by(ref -> ticketRef)
}
extend TicketItem { note: String }
model ReaderNote @noTime { id: Int @id ticketRef: UUID }
api readTicket(ref: UUID): Ticket? { return Ticket.load(ref) }
api readNamedTicket(account: UUID, slug: String): [Ticket] { return Ticket.load(account: account, slug: slug) }
`,
		"sparse": "extend Ticket {}",
	})
	dir := newGeneratedFixtureDir(t)
	modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
	modules := compileEmbeddedProjectionModules(t, project, dir, modulePath)
	entry, err := GenerateEntryFileChecked(project, modulePath, EntryBackends{}.WithRPCModules(modules))
	if err != nil {
		t.Fatal(err)
	}
	text := string(entry)
	for _, want := range []string{
		`"github.com/google/uuid"`,
		"owner_luxo.Ticket)(nil).EmbeddedValue5_Stage_",
		"sparseApp.SetLoaders(sparse_luxo.NewDefaultLoaders(sparseApp, dlCfg))",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("entry missing %q", want)
		}
	}
	ownerHandler := string(modules["owner"].Files["handler.gen.go"])
	for _, want := range []string{
		"func (app *App) ReadEmbeddedBatchTicket(",
		"func (app *App) ReadEmbeddedNamedTicketByAccountAndSlug(",
		"resolveTicketComputedFields(ctx, app, rows, selected)",
	} {
		if !strings.Contains(ownerHandler, want) {
			t.Errorf("owner handler missing %q", want)
		}
	}
	if !strings.Contains(string(modules["owner"].Files["app.gen.go"]), "txApp.SetLoaders(a.loaders.rebind(&txApp))") {
		t.Error("transaction must rebind the owner's computed loaders")
	}
	_, bindings, found := strings.Cut(text, "\nfunc bindEmbeddedLoaders(")
	if !found {
		t.Fatal("missing embedded bindings")
	}
	bindings = strings.NewReplacer("owner_luxo.", "owner.", "reader_luxo.", "reader.", "sparse_luxo.", "sparse.").Replace(bindings)
	writeProtocolFixtureFiles(t, dir, "package generated\n", strings.ReplaceAll(embeddedProjectionTypeAssertions+"\nfunc bindEmbeddedLoaders("+bindings, "FIXTURE_PATH", modulePath))
	command := generatedCompilationCommand(dir, []string{"."}, false)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated projection failed: %v\n%s", err, output)
	}
}

func TestGeneratedEmbeddedLoaderNames(t *testing.T) {
	for _, sample := range []struct {
		name, declarations string
	}{
		{"owner helpers", "type newOwnerLoader { flag: Boolean }\ntype _newOwnerLoader { flag: Boolean }\ntype newExtensionLoaders { flag: Boolean }"},
		{"binding helpers", "type bindEmbeddedBatch { flag: Boolean }\ntype bindExtensionBatch { flag: Boolean }"},
		{"row helpers", "type appendExtensionRow { flag: Boolean }\ntype appendExtensionRows { flag: Boolean }"},
		{"relation helpers", "type ownerFieldsReview { flag: Boolean }\ntype resolveExtendedReview { flag: Boolean }"},
		{"extension import", "type errors { flag: Boolean }\ntype _errors { flag: Boolean }"},
		{"embedded constructor", "type NewEmbeddedLoaders { flag: Boolean }\ntype EmbeddedLoaderBindings { flag: Boolean }\ntype EmbeddedLoaderBindings_ { flag: Boolean }"},
		{"remote defaults", "type luxoRemoteDefaults { flag: Boolean }\ntype _luxoRemoteDefaults { flag: Boolean }"},
		{"reader helper", "type readResolveNoteByReviewId { flag: Boolean }\ntype _readResolveNoteByReviewId { flag: Boolean }"},
		{"group helper", "type groupResolvedNoteByReviewId { flag: Boolean }"},
		{"handler helper", "type handleResolveNoteByReviewId { flag: Boolean }\ntype writeResolveNoteByReviewIdGroups { flag: Boolean }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			project := analyzeEmbeddedModules(t, map[string]string{
				"owner": `
model Parent @noTime { id: Int @id profile: Profile? @by(id -> parentId) }
model Profile @noTime { id: Int @id parentId: Int }
model Review @noTime { id: Int @id parentId: Int parent: Review? @by(parentId -> id) }
`,
				"reader": sample.declarations + `
extend Parent { profile: Profile? }
extend Profile { parentId: Int }
extend Review { parent: Review? notes: [Note] @by(id -> reviewId) }
model Note @noTime { id: Int @id reviewId: Int }
api readParent(id: Int): Parent? { return Parent.load(id) }
`,
			})
			dir := newGeneratedFixtureDir(t)
			compileEmbeddedProjectionModules(t, project, dir, "github.com/light-speak/luxo/.tmp/"+filepath.Base(dir))
			command := generatedCompilationCommand(dir, []string{"./owner", "./reader"}, false)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated loaders failed to compile: %v\n%s", err, output)
			}
		})
	}
}

func TestEmbeddedBindingViews(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"owner":  "model Ticket @noTime { id: Int @id label: String @transform { it } child: Ticket? @by(id -> id) }",
		"reader": "extend Ticket { label: String child: Ticket? } api read(id: Int): Ticket? { return Ticket.load(id) }",
	})
	g := defaultGenerator()
	g.events = BuildEventContext(project.Files, "")
	enums := collectEnums(project)
	whole := g.bindingContext(project, enums)
	if whole.bindingPlan.storedBatch != nil {
		t.Fatal("a locally owned model needs no projection of its own extension")
	}
	view := *project
	view.Files = project.Files[1:]
	direct := g.generateDataLoaderFile(&view, "luxo", enums, nil)
	writer := g.generateWriteJSONFile(&view, "luxo", enums)
	bound := g.bindingContext(&view, enums)
	name := bound.storedBatchProjectionName("Ticket")
	if name == "" || !strings.Contains(string(direct), name) || !strings.Contains(string(writer), "luxoOwnerOutput") {
		t.Fatal("standalone generators did not use the reader's projection plan")
	}
	if !bound.bindingPlan.contains(name) || bound.bindingPlan.contains(name+"Field") {
		t.Fatal("only emitted projection names must be reserved for local bindings")
	}
	if g.bindingPlan != nil || g.storedBatchProjectionName("Ticket") != "" {
		t.Fatal("reader declarations escaped into the shared generator")
	}
	modules, err := (EntryBackends{}).validatedModules(project)
	if err != nil {
		t.Fatal(err)
	}
	invalid := *project
	invalid.Errors = []semantic.Error{{Message: "invalid projection"}}
	if code, err := emitCompiledEntryFile(&invalid, modules, "", EntryBackends{}); err == nil || !strings.Contains(err.Error(), "invalid projection") || code != nil {
		t.Fatalf("invalid module compilation returned partial bindings or lost its error: %v", err)
	}
}

func TestGeneratedNamedLoadsOfLowercaseModel(t *testing.T) {
	for _, sample := range []struct {
		name, declaration string
		hiddenGrouping    bool
	}{
		{"ascii", "api read(label: String): [ticket] { return ticket.load(label: label) }", false},
		{"unicode", "api read(flag: Int): [ticket] { return ticket.load(标记: flag) }", false},
		{"composite", "api read(rank: Int, flag: Int): [ticket] { return ticket.load(_rank: rank, 标记: flag) }", true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			project := analyzeEmbeddedModules(t, map[string]string{
				"owner": `
model ticket @noTime {
  id: Int @id
  child: ticket? @by(id -> id)
  label: String
  标记: Int
  _rank: Int @hidden
}
`,
				"reader": "extend ticket { child: ticket? label: String 标记: Int _rank: Int }\n" + sample.declaration,
			})
			dir := newGeneratedFixtureDir(t)
			modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
			modules := writeEmbeddedPrivateTypeServices(t, project, dir, modulePath, true)
			entry, err := GenerateEntryFileChecked(project, modulePath, EntryBackends{}.WithRPCModules(modules))
			if err != nil {
				t.Fatal(err)
			}
			if sample.hiddenGrouping {
				source := string(entry)
				if !strings.Contains(source, "key := keys[index]") || strings.Contains(source, "EmbeddedLoadGet5__rank") {
					t.Fatal("embedded grouping must use caller key positions without reading the owner's hidden field")
				}
			}
			writeStatelessFixtureFile(t, dir, "main.gen.go", entry)
			command := generatedCompilationCommand(dir, []string{"."}, false)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated entry failed to build: %v\n%s", err, output)
			}
		})
	}
}

func TestGeneratedEmbeddedPrivateTypes(t *testing.T) {
	for _, sample := range []struct {
		name       string
		sharedEnum bool
	}{
		{"shared enum", true},
		{"module-local enum", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			project := analyzeEmbeddedModules(t, map[string]string{
				"common": "enum state { Open Closed } enum LuxoEmbeddedType { _6e6f7465_ Other }",
				"owner": `
model ticket @noTime {
  id: Int @id
  phase: state @transform { state.Closed }
  prior: state? @transform { it }
  history: [state] @transform { it }
  notes: [note] @by(id -> ticketId)
}
model note @noTime { id: Int @id ticketId: Int }
model unrelated @noTime { id: Int @id }
extend unrelated { id: Int }
`,
				"reader": `
type LuxoEmbeddedType_6e6f7465 { flag: Boolean }
type AliasReservation { value: LuxoEmbeddedType }
extend ticket { phase: state prior: state? history: [state] notes: [note] }
extend note {}
model Article @noTime { id: Int @id ticketId: Int ticket: ticket? @by(ticketId -> id) }
model _Article @noTime { id: Int @id ticketId: Int ticket: ticket? @by(ticketId -> id) }
model LuxoEmbeddedSlot_ @noTime { id: Int @id ticketId: Int ticket: ticket? @by(ticketId -> id) }
`,
			})
			dir := newGeneratedFixtureDir(t)
			modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
			writeEmbeddedPrivateTypeServices(t, project, dir, modulePath, sample.sharedEnum)
			entry, err := GenerateEntryFileChecked(project, modulePath)
			if err != nil {
				t.Fatal(err)
			}
			writeStatelessFixtureFile(t, dir, "main.gen.go", entry)
			command := generatedCompilationCommand(dir, []string{"."}, false)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated entry failed: %v\n%s", err, output)
			}
		})
	}
}

func writeEmbeddedPrivateTypeServices(t *testing.T, project *semantic.Result, dir, modulePath string, sharedEnum bool) map[string]*GenerateResult {
	t.Helper()
	plan, err := CompileWire(project.Files)
	if err != nil {
		t.Fatal(err)
	}
	lock := lockfile.New()
	if err := lock.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	generatorPath := ""
	if sharedEnum {
		generatorPath = modulePath
	}
	g, err := plan.NewGenerator(lock.IDs(), DriverPG, generatorPath)
	if err != nil {
		t.Fatal(err)
	}
	if sharedEnum {
		canonical, err := g.GenerateSharedEnums()
		if err != nil {
			t.Fatal(err)
		}
		writeStatelessFixtureFile(t, dir, "internal/luxotypes/enum.gen.go", canonical)
	}
	modules := make(map[string]*GenerateResult, len(project.Files))
	for _, file := range project.Files {
		module := moduleNameFromFile(file.Name)
		if module == "common" {
			continue
		}
		view := *project
		view.Files = []*ast.File{file}
		if !sharedEnum {
			view.Files = append(view.Files, &ast.File{Name: file.Name, Enums: project.Files[0].Enums})
		}
		generated, err := g.Generate(&view, "luxo", nil)
		if err != nil {
			t.Fatal(err)
		}
		modules[module] = generated
		models := string(generated.Files["model.gen.go"])
		if strings.Contains(models, embeddedTypeExportPrefix+"756e72656c61746564") {
			t.Fatalf("%s exported an unrelated model", module)
		}
		for name, data := range generated.Files {
			writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "luxo", name), data)
		}
		writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "resolver", "setup.go"), generateModuleResolver(modulePath, module))
	}
	return modules
}

func TestGeneratedEmbeddedOutputBindingNames(t *testing.T) {
	for _, sample := range []struct {
		name, declarations, suffix string
		shared                     string
		noPolicy                   bool
	}{
		{"available", "", "", "enum BindEmbeddedOutput { Policies }", false},
		{"type", "type EmbeddedOutputPolicies { flag: Boolean }", "_", "", false},
		{"pointer", "type embeddedOutputPolicies { flag: Boolean }", "_", "", false},
		{"binder", "type BindEmbeddedOutputPolicies { flag: Boolean }", "_", "", false},
		{"escaped type", "type EmbeddedOutputPolicies { flag: Boolean }\ntype EmbeddedOutputPolicies_ { flag: Boolean }", "__", "", false},
		{"shared enum constant", "type Filter { field: BindEmbeddedOutput }", "_", "enum BindEmbeddedOutput { Policies }", false},
		{"shared sealed alias", "fn echoPolicy(value: EmbeddedOutputPolicies): EmbeddedOutputPolicies { return value }", "_", "sealed EmbeddedOutputPolicies { Local }", false},
		{"no output policies", "type EmbeddedOutputPolicies { flag: Boolean }", "", "", true},
		{"loader binding without policies", "type EmbeddedLoaderBindings { flag: Boolean }", "_", "", true},
		{"loader constructor with policies", "type NewEmbeddedLoaders { flag: Boolean }", "_", "", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			policy := `@transform { it + " output" }`
			visibility := "@visible(1 == 1)"
			if sample.noPolicy {
				policy, visibility = "", ""
			}
			modulesSource := map[string]string{
				"owner": `
model Ticket @noTime {
  id: Int @id
  label: String ` + policy + `
  note: String? ` + visibility + `
  child: Ticket? @by(id -> id)
  embeddedValue5_Label: String
}
`,
				"reader": sample.declarations + `
extend Ticket { label: String note: String? child: Ticket? }
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`,
			}
			if sample.shared != "" {
				modulesSource["common"] = sample.shared
			}
			project := analyzeEmbeddedModules(t, modulesSource)
			dir := newGeneratedFixtureDir(t)
			modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
			modules := compileEmbeddedProjectionModules(t, project, dir, modulePath)
			for module, generated := range modules {
				for name, data := range generated.Files {
					writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "luxo", name), data)
				}
				writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "resolver", "setup.go"), generateModuleResolver(modulePath, module))
			}
			entry, err := GenerateEntryFileChecked(project, modulePath)
			if err != nil {
				t.Fatal(err)
			}
			source := string(entry)
			if sample.noPolicy {
				if strings.Contains(source, "reader_luxo.BindEmbeddedOutputPolicies") ||
					!strings.Contains(source, "reader_luxo.NewEmbeddedLoaders"+sample.suffix+"(") {
					t.Fatal("the entry used unexpected bindings for a projection without policies")
				}
			} else {
				for _, want := range []string{
					"reader_luxo.BindEmbeddedOutputPolicies" + sample.suffix + "(reader_luxo.EmbeddedOutputPolicies" + sample.suffix + "{",
					"owner_luxo.Ticket)(nil).EmbeddedValue5_Label_",
				} {
					if !strings.Contains(source, want) {
						t.Errorf("entry missing %q", want)
					}
				}
				assertions := strings.ReplaceAll(embeddedOutputBindingAssertions, "FIXTURE_PATH", modulePath)
				writeStatelessFixtureFile(t, dir, "main_test.go", []byte(assertions))
			}
			writeStatelessFixtureFile(t, dir, "main.gen.go", entry)
			command := generatedCompilationCommand(dir, []string{"."}, false)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated entry failed: %v\n%s", err, output)
			}
		})
	}
}

const embeddedOutputBindingAssertions = `package main

import (
	"testing"

	owner "FIXTURE_PATH/service/owner/luxo"
	reader "FIXTURE_PATH/service/reader/luxo"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestBoundOwnerOutput(t *testing.T) {
	if err := bindEmbeddedLoaders(dataloader.DefaultConfig(), &owner.App{}, &reader.App{}); err != nil {
		t.Fatal(err)
	}
	row := &reader.Ticket{Label: "raw"}
	var buf api.ResponseBuf
	if err := row.WriteLuxo(&buf, nil); err != nil {
		t.Fatal(err)
	}
	var decoded reader.Ticket
	decoder := codec.NewDecoder(buf.B)
	decoded.ReadLuxo(decoder)
	if err := decoder.Finish(); err != nil || decoded.Label != "raw output" {
		t.Fatalf("row label = %q, error = %v", decoded.Label, err)
	}
	complete := buf.B
	buf.B = nil
	if err := reader.WriteColumnarTicket(&buf, []*reader.Ticket{row}, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := reader.ReadColumnarTicket(buf.B)
	if err != nil || len(rows) != 1 || rows[0].Label != "raw output" {
		t.Fatalf("columnar rows = %+v, error = %v", rows, err)
	}
	registry := schema.New()
	if err := reader.RegisterSchema(registry); err != nil { t.Fatal(err) }
	model := registry.Models["Ticket"]
	fields := []*selection.Field{{Name: "label"}, {Name: "note"}}
	mask, err := schema.SelectToFieldMask(fields, model, registry)
	if err != nil { t.Fatal(err) }
	check := func(row *reader.Ticket, expected string) {
		t.Helper()
		var out api.ResponseBuf
		if err := row.WriteLuxo(&out, mask); err != nil { t.Fatal(err) }
		data, err := schema.BinaryToJSON(nil, out.B, model, registry)
		if err != nil || string(data) != expected { t.Fatalf("re-encoded %s, want %s: %v", data, expected, err) }
	}
	check(&decoded, "{\"label\":\"raw output\",\"note\":null}")
	check(&rows[0], "{\"label\":\"raw output\",\"note\":null}")
	narrow, err := schema.SelectToFieldMask(fields[:1], model, registry)
	if err != nil { t.Fatal(err) }
	buf.B = nil
	if err := reader.WriteColumnarTicket(&buf, []*reader.Ticket{row}, narrow); err != nil { t.Fatal(err) }
	rows, err = reader.ReadColumnarTicket(buf.B)
	if err != nil || len(rows) != 1 { t.Fatalf("narrow rows: %v, %v", rows, err) }
	check(&rows[0], "{\"label\":\"raw output\"}")
	buf.B = nil
	if err := reader.WriteColumnarTicket(&buf, []*reader.Ticket{row, &rows[0]}, mask); err != nil { t.Fatal(err) }
	mixed, err := reader.ReadColumnarTicket(buf.B)
	if err != nil || len(mixed) != 2 { t.Fatalf("mixed rows: %v, %v", mixed, err) }
	for i := range mixed { check(&mixed[i], "{\"label\":\"raw output\"}") }
	decoder = codec.NewDecoder(complete)
	decoded.ReadLuxoInput(decoder)
	if err := decoder.Finish(); err != nil { t.Fatal(err) }
	decoded.Label = "edited"
	check(&decoded, "{\"label\":\"edited output\",\"note\":null}")
}
`

func TestGeneratedEmbeddedOutputCallbackImports(t *testing.T) {
	for _, sample := range []struct {
		name, policy, relation, declarations string
		wantJSON                             bool
	}{
		{"value", "@transform { it }", "child: Ticket? @by(id -> id)", "", true},
		{"no transform", "", "child: Ticket? @by(id -> id)", "", false},
		{"no embedded relation", "@transform { it }", "", "", false},
		{"atomic import", "@transform { it }", "child: Ticket? @by(id -> id)", "type atomic { flag: Boolean }\ntype atomic_ { flag: Boolean }", true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			project := analyzeEmbeddedModules(t, map[string]string{
				"owner": `
model Ticket @noTime {
  id: Int @id
  child: Ticket? @by(id -> id)
  label: JSON ` + sample.policy + `
  name: String @transform { it }
  started: DateTime @transform { it }
  duration: Duration @transform { it }
  token: UUID @transform { it }
  total: Decimal @transform { it }
}
`,
				"reader": sample.declarations + `
extend Ticket {
  label: JSON
  name: String
  started: DateTime
  duration: Duration
  token: UUID
  total: Decimal
  ` + sample.relation + `
}
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`,
			})
			dir := newGeneratedFixtureDir(t)
			modules := compileEmbeddedProjectionModules(t, project, dir, "github.com/light-speak/luxo/.tmp/"+filepath.Base(dir))
			for _, module := range []string{"owner", "reader"} {
				writer := string(modules[module].Files["writejson.gen.go"])
				if got := strings.Contains(writer, `"encoding/json"`); got != sample.wantJSON {
					t.Errorf("%s writer imports encoding/json = %t, want %t", module, got, sample.wantJSON)
				}
			}
			command := generatedCompilationCommand(dir, []string{"./owner", "./reader"}, false)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated writers failed to compile: %v\n%s", err, output)
			}
		})
	}
}

func compileEmbeddedProjectionModules(t *testing.T, project *semantic.Result, dir, modulePath string) map[string]*GenerateResult {
	t.Helper()
	project, err := semantic.CompilationView(project)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := CompileWire(project.Files)
	if err != nil {
		t.Fatal(err)
	}
	lock := lockfile.New()
	if err := lock.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	g, err := plan.NewGenerator(lock.IDs(), DriverPG, modulePath)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := g.GenerateSharedEnums()
	if err != nil {
		t.Fatal(err)
	}
	if len(canonical) != 0 {
		writeStatelessFixtureFile(t, dir, "internal/luxotypes/enum.gen.go", canonical)
	}
	modules := make(map[string]*GenerateResult, len(project.Files))
	for _, file := range project.Files {
		service := *project
		service.Files = []*ast.File{file}
		result, err := g.Generate(&service, "luxo", nil)
		if err != nil {
			t.Fatal(err)
		}
		name := moduleNameFromFile(file.Name)
		modules[name] = result
		for filename, source := range result.Files {
			writeStatelessFixtureFile(t, dir, filepath.Join(name, filename), source)
		}
	}
	return modules
}

func analyzeEmbeddedModules(t *testing.T, modules map[string]string) *semantic.Result {
	t.Helper()
	var files []*ast.File
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		files = append(files, parseStreamEnumSource(t, "origin/"+module+"/model.luxo", modules[module]))
	}
	result := semantic.AnalyzeModules(files)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	return result
}

const embeddedProjectionTypeAssertions = `package generated

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	owner "FIXTURE_PATH/owner"
	reader "FIXTURE_PATH/reader"
	sparse "FIXTURE_PATH/sparse"
	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestProjectionTypes(t *testing.T) {
	if err := reader.BindEmbeddedOutputPolicies(reader.EmbeddedOutputPolicies{}); err == nil {
		t.Fatal("accepted missing owner callbacks")
	}
	t.Run("unbound rows retain string preallocation", func(t *testing.T) {
		checkEmbeddedRowArena(t, false)
	})
	ownerApp := &owner.App{}
	if err := bindEmbeddedLoaders(dataloader.DefaultConfig(), ownerApp, &reader.App{}, &sparse.App{}); err != nil {
		t.Fatal(err)
	}
	t.Run("computed loaders bind to the caller's database", func(t *testing.T) {
		db := new(pg.DB)
		bound, err := ownerApp.BindEmbeddedLoadDB(db)
		if err != nil || bound == nil || bound == ownerApp || bound.DB != db || bound.Ticket == nil || ownerApp.DB != nil {
			t.Fatalf("owner database binding: %+v, %v", bound, err)
		}
		same, err := bound.BindEmbeddedLoadDB(db)
		if err != nil || same != bound {
			t.Fatalf("same database binding: %+v, %v", same, err)
		}
	})
	t.Run("copy business types and apply owner policies on output", checkEmbeddedTypeOutput)
	t.Run("owner policies preserve row arena bounds", func(t *testing.T) {
		checkEmbeddedRowArena(t, true)
	})
	t.Run("generated aliases preserve application methods", checkEmbeddedApplicationMethods)
}

func checkEmbeddedRowArena(t *testing.T, bound bool) {
	registry := schema.New()
	if err := reader.RegisterSchema(registry); err != nil {
		t.Fatal(err)
	}
	model := registry.Models["Ticket"]
	raw := strings.Repeat("x", 104)
	stage := reader.StageOpen
	row := reader.Ticket{Slug: "ticket", Stage: stage, Prior: &stage, Summary: raw, LimitedByOwner: &raw}
	check := func(fields, slug, summary string, size int) {
		t.Run(fields, func(t *testing.T) {
			var mask []byte
			if fields != "" {
				selectionFields, err := selection.Parse(fields)
				if err != nil { t.Fatal(err) }
				mask, err = schema.SelectToFieldMask(selectionFields, model, registry)
				if err != nil { t.Fatal(err) }
			}
			buf := &api.ResponseBuf{}
			if err := row.WriteLuxo(buf, mask); err != nil { t.Fatal(err) }
			got, n := codec.ReadVarint(buf.B, 0)
			if n <= 0 || got != uint64(size) {
				t.Errorf("string arena length = %d, want %d", got, size)
			}
			var decoded reader.Ticket
			dec := codec.NewDecoder(buf.B)
			decoded.ReadLuxo(dec)
			if err := dec.Finish(); err != nil || decoded.LimitedByOwner != nil || decoded.Summary != summary || decoded.Slug != slug {
				t.Errorf("read row: %+v, %v", decoded, err)
			}
			data, err := schema.BinaryToJSON(nil, buf.B, model, registry)
			if err != nil || strings.Contains(string(data), "limitedByOwner") || (fields == "limitedByOwner" && string(data) != "{}") {
				t.Errorf("convert row: %s, %v", data, err)
			}
		})
	}
	if !bound {
		check("summary", "", raw, len(raw))
		return
	}
	check("limitedByOwner", "", "", 0)
	check("summary", "", "ok", 0)
	check("slug,stage,prior,summary,limitedByOwner", row.Slug, "ok", len(row.Slug))
	check("", row.Slug, "ok", len(row.Slug))
}

func checkEmbeddedTypeOutput(t *testing.T) {
	registry := schema.New()
	if err := reader.RegisterSchema(registry); err != nil {
		t.Fatal(err)
	}
	value := owner.StageOpen
	detail := "owner permits, reader blocks"
	ref := uuid.MustParse("fc200f97-7b90-43d2-b898-afb09ea2f611")
	initial := &owner.Ticket{
		Ref: ref, Stage: owner.StageOpen, Prior: &value, History: []owner.Stage{owner.StageOpen},
		Detail: &detail, LimitedByOwner: &detail, PrivateKey: "owner private", HiddenByReader: "reader private", Items: []*owner.TicketItem{{Id: 9, Note: "visible"}},
	}
	selected, err := selection.Parse("stage,prior,history,detail,limitedByOwner,items{id,note}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := copyEmbeddedModel0(initial, selected)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != ref || got.Stage != reader.StageOpen || got.Prior == nil || *got.Prior != reader.StageOpen ||
		len(got.History) != 1 || got.History[0] != reader.StageOpen || got.Detail == nil ||
		got.PrivateKey != "" || got.HiddenByReader != "reader private" || len(got.Items) != 1 || got.Items[0].Id != 9 || got.Items[0].Note != "visible" {
		t.Fatalf("copy changed business values or included private data: %+v", got)
	}
	empty, err := copyEmbeddedModel0(&owner.Ticket{Ref: ref}, selected)
	if err != nil || empty.Prior != nil || empty.History != nil || empty.Items != nil {
		t.Fatalf("copy invented optional fields or relations: %+v, %v", empty, err)
	}
	model := registry.Models["Ticket"]
	for _, field := range []string{"privateKey", "hiddenByReader"} {
		if model.FieldByName(field) != nil {
			t.Fatalf("private field %q was registered", field)
		}
	}
	mask, err := schema.SelectToFieldMask(selected, model, registry)
	if err != nil {
		t.Fatal(err)
	}
	buf := &api.ResponseBuf{}
	if err := got.WriteLuxo(buf, mask); err != nil {
		t.Fatal(err)
	}
	decoded := reader.Ticket{}
	decoder := codec.NewDecoder(buf.B)
	decoded.ReadLuxo(decoder)
	if err := decoder.Finish(); err != nil {
		t.Fatal(err)
	}
	if decoded.Stage != reader.StageClosed || decoded.Prior == nil || *decoded.Prior != reader.StageClosed ||
		len(decoded.History) != 1 || decoded.History[0] != reader.StageClosed || decoded.Detail != nil || decoded.LimitedByOwner != nil ||
		len(decoded.Items) != 1 || decoded.Items[0].Note != "visible" {
		t.Fatalf("wrong owner transform or visibility: %+v", decoded)
	}
	if _, err := copyEmbeddedModel0(initial, []*selection.Field{{Name: "notes"}}); err == nil ||
		!strings.Contains(err.Error(), "Ticket.notes is not declared") {
		t.Fatalf("unverifiable owner projection accepted: %v", err)
	}
}

func checkEmbeddedApplicationMethods(t *testing.T) {
	router := api.NewRouter()
	if err := owner.RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := owner.RegisterHandlers(router, &owner.App{}); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader("{\"$api\":\"collisions\"}"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "\"data\":6") {
		t.Fatalf("application methods changed: HTTP %d %s", response.Code, response.Body.String())
	}
}
`
