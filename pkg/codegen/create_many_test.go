package codegen

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestCreateManyTracksOnlyPotentiallyAbsentInputs(t *testing.T) {
	const model = `model Tag @noTime { id: Int @id @auto @serial name: String }`
	const api = `api insert(records: [Tag]): [Tag] { return Tag.createMany(records) }`
	const implicit = `api insertMore(records: [Tag]): [Tag] { createMany(Tag, records) }`
	const helper = `fn other(rows: [Tag]): [Tag] { return Tag.createMany(rows) }`
	for _, tc := range []struct {
		name, source string
		marker       bool
	}{
		{"only checked arguments", model + api + implicit, false},
		{"additional unchecked input", model + api + helper, true},
		{"additional local construction", model + api + `api copy(): [Tag] { return Tag.createMany([Tag { name: "f" }]) }`, true},
		{"local construction first", model + `api copy(): [Tag] { return Tag.createMany([]) }` + api, true},
		{"nested call", model + `api countTags(records: [Tag]): Int { return Tag.createMany(records).size }`, true},
		{"assignment before call", model + `api write(records: [Tag]): [Tag] { val alias = records return Tag.createMany(alias) }`, true},
		{"hidden", strings.Replace(model, "name: String", "name: String @hidden", 1) + api, true},
		{"default", strings.Replace(model, "name: String", `name: String = "new"`, 1) + api, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := analyzePermissionFixture(t, tc.source)
			if len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			ids := StableIDs{ModelFields: map[string]map[string]int{"Tag": {"id": 1, "name": 2}}}
			g := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(result, ids)})
			files, err := g.Generate(result, "generated", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(files.Files["model.gen.go"]), "_luxoSaveOmitted"); got != tc.marker {
				t.Fatalf("omission marker present = %v, want %v", got, tc.marker)
			}
			if !tc.marker {
				runGeneratedCompilation(t, files, `package generated

import (
  "strings"
  "testing"
  "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestCompleteBatchInput(t *testing.T) {
  if _, err := ReadJSONInputTagList([]byte("[{}]")); err == nil || !strings.Contains(err.Error(), "Tag.name") {
    t.Fatalf("JSON accepted missing name or failed for a different reason: %v", err)
  }
  var tag Tag
  dec := codec.NewDecoder([]byte{0, 0}) // Empty arena and end of object.
  tag.ReadLuxoInput(dec)
  if err := dec.Finish(); err == nil || !strings.Contains(err.Error(), "Tag.name") {
    t.Fatalf("Binary accepted missing name or failed for a different reason: %v", err)
  }
}
`)
			}
		})
	}
}

func TestCreateManyRequiresMatchingInputParameter(t *testing.T) {
	rows := &ast.Ident{Name: "records"}
	call := &ast.CallExpr{TypeTagged: ast.TypeTagged{TypeTag: "Tag"}}
	api := &ast.ApiDecl{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: call}}}}
	for _, param := range []*ast.ParamDecl{
		{Name: "other", Type: &ast.TypeRef{Name: "Tag", IsList: true}},
		{Name: "records", Type: &ast.TypeRef{Name: "Tag", IsList: true}, Default: &ast.ListExpr{}},
		{Name: "records", Type: &ast.TypeRef{Name: "Tag", IsList: true, Nullable: true}},
		{Name: "records", Type: &ast.TypeRef{Name: "Other", IsList: true}},
		{Name: "records", Type: &ast.TypeRef{Name: "Tag"}},
	} {
		api.Params = []*ast.ParamDecl{param}
		if directBatchInput(api, call, rows) {
			t.Fatalf("unexpected complete input for %+v", param)
		}
	}
}

func TestCreateManyProjectsDeclaredSoftDeleteColumn(t *testing.T) {
	const source = `
model ExplicitTag @soft @noTime { id: Int @id deletedAt: DateTime? }
model ImplicitTag @soft @noTime { id: Int @id }
model InternalTag @soft @noTime { id: Int @id deletedAt: DateTime? @internal }
fn createOne(id: Int, whenDeleted: DateTime): ExplicitTag {
  return ExplicitTag.create(id: id, deletedAt: whenDeleted)
}
fn createExplicit(rows: [ExplicitTag]): [ExplicitTag] { return ExplicitTag.createMany(rows) }
fn createImplicit(rows: [ImplicitTag]): [ImplicitTag] { return ImplicitTag.createMany(rows) }
fn createInternal(rows: [InternalTag]): [InternalTag] { return InternalTag.createMany(rows) }
`
	result := analyzePermissionFixture(t, source)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"ExplicitTag": {"id": 1, "deletedAt": 2},
		"ImplicitTag": {"id": 1, "deletedAt": 2},
		"InternalTag": {"id": 1, "deletedAt": 2},
	}}
	g := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	files, err := g.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(files.Files["handler.gen.go"]), ".SetDeletedAt(") {
		t.Fatal("single create did not bind the declared deletedAt")
	}
	batch := string(files.Files["create_many.gen.go"])
	for name, want := range map[string]bool{"ExplicitTag": true, "ImplicitTag": false, "InternalTag": false} {
		_, method, found := strings.Cut(batch, "func (c *"+name+"Client) createManyFromModels")
		body, _, _ := strings.Cut(method, "\n}\n")
		if !found || strings.Contains(body, "record.DeletedAt") != want {
			t.Errorf("%s projects deletedAt = %v, want %v\n%s", name, strings.Contains(body, "record.DeletedAt"), want, body)
		}
	}
}

func TestGeneratedCreateManyCalls(t *testing.T) {
	runGeneratedFixture(t, `
model Tag @soft {
  id: Int @id @auto
  name: String @beforeSave { rejectTag(it) }
  hiddenLabel: String = "safe" @internal
  detail: String?
  deletedAt: DateTime?
}
model Empty @noTime { id: Int @id @auto }
fn rejectTag(value: String): String {
  if value == "blocked" { throw error.NotFound }
  return value
}
fn countTags(records: [Tag]): Int { return records.size }
fn produceTags(): Result<[Tag]> @native
fn directTags(records: [Tag]): [Tag] { return Tag.createMany(records) }
fn aliasTags(records: [Tag]): [Tag] { return createMany(Tag, records) }
fn nestedTags(): Int { return countTags(Tag.createMany(produceTags()?)) }
fn directSize(records: [Tag]): Int { return Tag.createMany(records).size }
fn directMap(records: [Tag]): [String] { return createMany(Tag, records).map { it.name } }
fn boundTags(records: [Tag]): [Tag] {
  val inserted: [Tag] = createMany(Tag, records)
  return inserted
}
fn collectedTags(records: [Tag]): Int {
  val inserted = Tag.createMany(records)
  return inserted.size
}
fn discardTags(records: [Tag]) { Tag.createMany(records) }
fn repeatTags(records: [Tag]) {
  for record in records { Tag.createMany([record]) }
}
fn emptyTags(): [Tag] { return Tag.createMany([]) }
fn emptyBatch(): [Empty] { return Empty.createMany([]) }
fn literalTags(): [Tag] { return Tag.createMany([Tag { name: "blocked" }]) }
fn awaitTags(records: [Tag]): [Tag] { return await { Tag.createMany(records) } }
api batchTags(records: [Tag]): [Tag] { return Tag.createMany(records) }
`, `package generated

import (
  "context"
  "errors"
  "testing"

  luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

type batchResolver struct{ calls int }
func (r *batchResolver) ProduceTags(context.Context) ([]*Tag, error) {
  r.calls++
  return []*Tag{}, nil
}

func TestBatchCalls(t *testing.T) {
  app := NewFromDB(nil)
  resolver := &batchResolver{}
  app.Resolver = resolver
  ctx := t.Context()
  for name, run := range map[string]func(context.Context, []*Tag) ([]*Tag, error){
    "direct": app.directTags,
    "alias": app.aliasTags,
    "await": app.awaitTags,
    "binding": app.boundTags,
  } {
    t.Run(name, func(t *testing.T) {
      rows, err := run(ctx, []*Tag{})
      if err != nil || len(rows) != 0 { t.Fatal(rows, err) }
      rows, err = run(ctx, []*Tag{{Name: "ok"}, nil})
      var problem *luxerrors.AppError
      if len(rows) != 0 || !errors.As(err, &problem) || problem.Code != 400 {
        t.Fatal(rows, err)
      }
      if data, ok := problem.Data.(luxerrors.ParamError); !ok || data.Param != "records[1]" {
        t.Fatal(problem.Data)
      }
      rows, err = run(ctx, []*Tag{{Name: "ok"}, {Name: "blocked"}})
      if len(rows) != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(rows, err) }
    })
  }
  if got, err := app.nestedTags(ctx); err != nil || got != 0 || resolver.calls != 1 {
    t.Fatal(got, err, resolver.calls)
  }
  if got, err := app.collectedTags(ctx, nil); err != nil || got != 0 { t.Fatal(got, err) }
  if got, err := app.directSize(ctx, nil); err != nil || got != 0 { t.Fatal(got, err) }
  if got, err := app.directMap(ctx, nil); err != nil || len(got) != 0 { t.Fatal(got, err) }
  blocked := []*Tag{{Name: "blocked"}}
  if got, err := app.directSize(ctx, blocked); got != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(got, err) }
  if got, err := app.directMap(ctx, blocked); len(got) != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(got, err) }
  if err := app.discardTags(ctx, []*Tag{{Name: "blocked"}, nil}); !errors.Is(err, luxerrors.NotFound) { t.Fatal(err) }
  if err := app.repeatTags(ctx, nil); err != nil { t.Fatal(err) }
  if err := app.repeatTags(ctx, blocked); !errors.Is(err, luxerrors.NotFound) { t.Fatal(err) }
  if got, err := app.emptyTags(ctx); err != nil || len(got) != 0 { t.Fatal(got, err) }
  if got, err := app.emptyBatch(ctx); err != nil || len(got) != 0 { t.Fatal(got, err) }
  if got, err := app.literalTags(ctx); len(got) != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(got, err) }
}

func BenchmarkCreateManyProjection(b *testing.B) {
  app := NewFromDB(nil)
  records := make([]*Tag, 128)
  for i := range records {
    records[i] = &Tag{Name: "valid"}
  }
  // Fail after preparing the preceding rows to measure projection without SQL.
  records[len(records)-1].Name = "blocked"
  b.Run("modelList", func(b *testing.B) {
    ctx := b.Context()
    b.ReportAllocs()
    for b.Loop() {
      if _, err := app.directTags(ctx, records); !errors.Is(err, luxerrors.NotFound) { b.Fatal(err) }
    }
  })
  b.Run("builder", func(b *testing.B) {
    ctx := b.Context()
    b.ReportAllocs()
    for b.Loop() {
      batch := app.Tag.CreateMany()
      batch.rows = make([]TagCreateInput, 0, len(records))
      for _, row := range records {
        batch.Add(TagCreateInput{Name: row.Name, Detail: row.Detail})
      }
      if _, err := batch.Exec(ctx); !errors.Is(err, luxerrors.NotFound) { b.Fatal(err) }
    }
  })
  b.Run("checkedBuilder", func(b *testing.B) {
    ctx := b.Context()
    b.ReportAllocs()
    for b.Loop() {
      batch := app.Tag.CreateMany()
      batch.rows = make([]TagCreateInput, 0, len(records))
      var err error
      for _, row := range records {
        if row == nil {
          err = luxerrors.BadRequest
          break
        }
        batch.Add(TagCreateInput{Name: row.Name, Detail: row.Detail})
        if batch._prepareErr != nil {
          err = batch._prepareErr
          break
        }
      }
      if err == nil { _, err = batch.Exec(ctx) }
      if !errors.Is(err, luxerrors.NotFound) { b.Fatal(err) }
    }
  })
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Tag":   {"id": 1, "name": 2, "hiddenLabel": 3, "detail": 4, "createdAt": 5, "updatedAt": 6, "deletedAt": 7},
		"Empty": {"id": 1},
	}})
}

func TestCreateManyKeepsDeclaredFunction(t *testing.T) {
	source := `
model Tag @noTime { id: Int @id }
fn createMany(seed: Tag, records: [Tag]): [Tag] {
  if records.size > 0 { return records }
  return [seed]
}
fn callDeclared(Tag: Tag, records: [Tag]): [Tag] { return createMany(Tag, records) }
`
	result := analyzePermissionFixture(t, source)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Tag": {"id": 1}}}
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	generated, err := generator.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := generated.Files["create_many.gen.go"]; ok {
		t.Fatal("declared function emitted a batch writer")
	}
	runGeneratedCompilation(t, generated, `package generated

import "testing"

func TestDeclaredCreateMany(t *testing.T) {
  app := NewFromDB(nil)
  seed := &Tag{Id: 73}
  got, err := app.callDeclared(t.Context(), seed, nil)
  if err != nil || len(got) != 1 || got[0] != seed { t.Fatal(got, err) }
}
`)
}

func TestCreateManyCallValidation(t *testing.T) {
	model := &ast.Ident{Name: "Tag", TypeTagged: ast.TypeTagged{TypeTag: "Tag", ModelTypeTag: true}}
	records := &ast.ListExpr{TypeTagged: ast.TypeTagged{TypeTag: "Tag", ListTypeTag: true, ModelTypeTag: true}}
	arg := &ast.NamedArg{Value: records}
	modelArg := &ast.NamedArg{Value: model}
	meta := ast.TypeTagged{TypeTag: "Tag", ListTypeTag: true, ModelTypeTag: true}
	target := &ast.MemberExpr{Object: model, Field: "createMany"}
	builtin := &ast.Ident{Name: "createMany"}
	compiler := newCompiler(map[string]*ast.ModelDecl{"Tag": {Name: "Tag"}})
	for _, tc := range []struct {
		name   string
		call   *ast.CallExpr
		wanted bool
	}{
		{"method", &ast.CallExpr{TypeTagged: meta, Func: target, Args: []*ast.NamedArg{arg}}, true},
		{"builtin", &ast.CallExpr{TypeTagged: meta, Func: builtin, Args: []*ast.NamedArg{modelArg, arg}}, true},
		{"unchecked", &ast.CallExpr{Func: target, Args: []*ast.NamedArg{arg}}, false},
		{"other method", &ast.CallExpr{TypeTagged: meta, Func: &ast.MemberExpr{Object: model, Field: "all"}}, false},
		{"safe call", &ast.CallExpr{TypeTagged: meta, Func: &ast.MemberExpr{Object: model, Field: "createMany", SafeCall: true}, Args: []*ast.NamedArg{arg}}, false},
		{"field", &ast.CallExpr{TypeTagged: meta, Func: &ast.MemberExpr{Object: model, Field: "createMany", DeclaredField: true}, Args: []*ast.NamedArg{arg}}, false},
		{"other function", &ast.CallExpr{TypeTagged: meta, Func: &ast.Ident{Name: "findMany"}, Args: []*ast.NamedArg{modelArg, arg}}, false},
		{"declared target", &ast.CallExpr{TypeTagged: meta, Func: &ast.Ident{Name: "createMany", TypeTagged: meta}, Args: []*ast.NamedArg{modelArg, arg}}, false},
		{"invalid target", &ast.CallExpr{TypeTagged: meta, Func: records, Args: []*ast.NamedArg{arg}}, false},
		{"wrong receiver", &ast.CallExpr{TypeTagged: meta, Func: &ast.MemberExpr{Object: records, Field: "createMany"}, Args: []*ast.NamedArg{arg}}, false},
		{"unowned model", &ast.CallExpr{TypeTagged: ast.TypeTagged{TypeTag: "Other", ListTypeTag: true, ModelTypeTag: true}, Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Other"}, Field: "createMany"}, Args: []*ast.NamedArg{arg}}, false},
		{"method arity", &ast.CallExpr{TypeTagged: meta, Func: target}, false},
		{"builtin arity", &ast.CallExpr{TypeTagged: meta, Func: builtin, Args: []*ast.NamedArg{modelArg}}, false},
		{"missing model", &ast.CallExpr{TypeTagged: meta, Func: builtin, Args: []*ast.NamedArg{nil, arg}}, false},
		{"named model", &ast.CallExpr{TypeTagged: meta, Func: builtin, Args: []*ast.NamedArg{{Name: "model", Value: model}, arg}}, false},
		{"missing argument", &ast.CallExpr{TypeTagged: meta, Func: target, Args: []*ast.NamedArg{nil}}, false},
		{"named argument", &ast.CallExpr{TypeTagged: meta, Func: target, Args: []*ast.NamedArg{{Name: "records", Value: records}}}, false},
		{"missing records", &ast.CallExpr{TypeTagged: meta, Func: target, Args: []*ast.NamedArg{{}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantModel := ""
			var wantRecords ast.Expr
			if tc.wanted {
				wantModel, wantRecords = "Tag", records
			}
			if gotModel, gotRecords := compiler.createManyCall(tc.call); gotModel != wantModel || gotRecords != wantRecords {
				t.Fatalf("got (%q, %v), want (%q, %v)", gotModel, gotRecords, wantModel, wantRecords)
			}
		})
	}
}

func TestGeneratedCreateManyPreparesInternalDefaults(t *testing.T) {
	const source = `
enum Tier { OPEN CLOSED }
model BatchDefault {
  id: Int @id @auto
  name: String
  secret: String = "default" @internal @hash @beforeSave { it + "-prepared" }
  label: String? = "label" @internal @beforeSave { it + "-prepared" }
  note: String? = "note" @internal @beforeSave { it + "-prepared" }
  score: Int = 10 @internal @beforeSave { it + 1 }
  tier: Tier = OPEN @internal @beforeSave { it }
  createdAt: DateTime? = null @internal @beforeSave { it + 1h }
}
model RejectedDefault @noTime {
  id: Int @id @auto
  hiddenValue: String = "blocked" @internal @beforeSave { denyDefault(it) }
}
fn denyDefault(value: String): String {
  if value == "blocked" { throw error.NotFound }
  return value
}
fn insertRejectedDefaults(records: [RejectedDefault]): [RejectedDefault] {
  return RejectedDefault.createMany(records)
}
fn insertInternalDefaults(records: [BatchDefault]): [BatchDefault] {
  return BatchDefault.createMany(records)
}
api batchInternalDefaults(records: [BatchDefault]): [BatchDefault] {
  return createMany(BatchDefault, records)
}
`
	result := analyzePermissionFixture(t, source)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	state, err := ComputeState(result, CollectEnumsFromResult(result), pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	changes := mustMigrationDiff(t, &SchemaState{Models: map[string]*ModelState{}}, state, nil)
	sql, _, err := GenerateMigrationSQL(changes, state, pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedFixture(t, source, internalBatchDefaultAssertions+"\nconst internalBatchDefaultSQL = "+strconv.Quote(sql), StableIDs{
		ModelFields: map[string]map[string]int{
			"BatchDefault":    {"id": 1, "name": 2, "secret": 3, "label": 4, "note": 5, "score": 6, "tier": 7, "createdAt": 8, "updatedAt": 9},
			"RejectedDefault": {"id": 1, "hiddenValue": 2},
		},
	})
}

const internalBatchDefaultAssertions = `package generated

import (
  "encoding/json"
  "errors"
  "net/http/httptest"
  "strings"
  "testing"
  "time"

  "github.com/light-speak/luxo/pkg/lux/api"
  "github.com/light-speak/luxo/pkg/lux/crypto"
  luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
  "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestInternalBatchDefaults(t *testing.T) {
  ctx := t.Context()
  db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
  if err != nil { t.Fatal(err) }
  t.Cleanup(db.Close)
  if _, err := pg.Exec(ctx, db, internalBatchDefaultSQL); err != nil { t.Fatal(err) }
  app := NewFromDB(db)
  before := time.Now().Add(time.Hour-time.Second)
  goRows, err := app.BatchDefault.CreateMany().
    Add(BatchDefaultCreateInput{Name: "go-one"}).
    Add(BatchDefaultCreateInput{Name: "go-two"}).Exec(ctx)
  if err != nil { t.Fatal(err) }
  checkInternalDefaults(t, goRows, before)

  rejected := "untrusted"
  values := []*BatchDefault{
    {Name: "luxo-one", Secret: rejected, Label: &rejected, Score: 99, Tier: TierCLOSED},
    {Name: "luxo-two", Note: &rejected, Score: 99},
  }
  luxoRows, err := app.insertInternalDefaults(ctx, values)
  if err != nil { t.Fatal(err) }
  checkInternalDefaults(t, luxoRows, before)
  if values[0].Secret != rejected || *values[0].Label != rejected || values[0].Score != 99 {
    t.Fatal("input changed during preparation")
  }

  router := api.NewRouter()
  if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
  if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
  if err := router.Prepare(); err != nil { t.Fatal(err) }
  request := httptest.NewRequest("POST", "/luvia", strings.NewReader(
    "{\"$api\":\"batchInternalDefaults\",\"$select\":\"id,name\",\"records\":[{\"name\":\"wire\"}]}"))
  request.Header.Set("Content-Type", "application/json")
  response := httptest.NewRecorder()
  router.ServeHTTP(response, request)
  if response.Code != 200 { t.Fatal(response.Code, response.Body.String()) }
  var body struct{ Data []map[string]json.RawMessage }
  if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil { t.Fatal(err) }
  if len(body.Data) != 1 || len(body.Data[0]) != 2 || string(body.Data[0]["name"]) != "\"wire\"" {
    t.Fatal("unexpected visible fields", response.Body.String())
  }
  count, err := pg.QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM batch_defaults WHERE score = 11")
  if err != nil || count != 5 { t.Fatal(count, err) }
  t.Run("failed preparation", func(t *testing.T) { checkRejectedDefaults(t, app, db) })
}

func checkRejectedDefaults(t *testing.T, app *App, db *pg.DB) {
  t.Helper()
  ctx := t.Context()
  if rows, err := app.RejectedDefault.CreateMany().Exec(ctx); err != nil || len(rows) != 0 { t.Fatal(rows, err) }
  goRows, err := app.RejectedDefault.CreateMany().Add(RejectedDefaultCreateInput{}).Exec(ctx)
  if len(goRows) != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(goRows, err) }
  luxoRows, err := app.insertRejectedDefaults(ctx, []*RejectedDefault{{HiddenValue: "untrusted"}})
  if len(luxoRows) != 0 || !errors.Is(err, luxerrors.NotFound) { t.Fatal(luxoRows, err) }
  count, err := pg.QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM rejected_defaults")
  if err != nil || count != 0 { t.Fatal(count, err) }
}

func checkInternalDefaults(t *testing.T, rows []*BatchDefault, before time.Time) {
  t.Helper()
  if len(rows) != 2 { t.Fatal("expected two returned rows", len(rows)) }
  for _, row := range rows {
    if row.Score != 11 || row.Tier != TierOPEN ||
      row.Label == nil || *row.Label != "label-prepared" || row.Note == nil || *row.Note != "note-prepared" ||
      row.CreatedAt == nil || row.CreatedAt.Before(before) || row.CreatedAt.After(time.Now().Add(time.Hour+time.Second)) {
      t.Fatal("unexpected transformed fields")
    }
    if !crypto.VerifyPassword("default-prepared", row.Secret) { t.Fatal("default hash preparation") }
  }
  if rows[0].Secret == rows[1].Secret { t.Fatal("two rows reused a prepared password hash") }
}
`
