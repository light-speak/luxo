package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestUnsupportedUpsertCannotFallThroughToInsert(t *testing.T) {
	var output strings.Builder
	defer func() {
		failure, ok := recover().(*InternalCompilerError)
		if !ok || !strings.Contains(failure.Error(), "item.luxo:7:3: upsert is unsupported") || output.Len() != 0 {
			t.Fatalf("invalid upsert produced %q, diagnostic %v", output.String(), failure)
		}
	}()
	link := chainLink{method: "upsert", expr: &ast.CallExpr{Pos: token.Position{File: "item.luxo", Line: 7, Col: 3}}}
	new(compiler).compileTerminalResult(&output, "Item", link)
}

func TestScopedCRUDWithoutPrimaryKey(t *testing.T) {
	for _, id := range []string{"", "id: Int", "id: String?", "id: Bytes", "id: [Int]", "id: Boolean"} {
		src := "model Report @crud(only: [list, create]) @noTime { " + id + " title: String }"
		result := analyzePermissionFixture(t, src)
		if len(result.Errors) != 0 {
			t.Fatal(result.Errors)
		}
		if modules := collectModules(result); len(modules) != 1 || modules[0].hasBatchRPC || !modules[0].hasCrud {
			t.Fatalf("unexpected module registrations: %+v", modules)
		}
		ids := completeFixtureAPIIDs(result, StableIDs{ModelFields: map[string]map[string]int{"Report": {"title": 1, "id": 2}}})
		generator := mustNewGenerator(t, GeneratorConfig{IDs: ids})
		if ids.APIs["svc:batchLoad:Report"] != 0 || ids.APIs["listReports"] == 0 || ids.APIs["createReport"] == 0 {
			t.Fatalf("wrong routes: %v", ids.APIs)
		}
		data, err := generator.BuildSchemaJSON(result, nil)
		if err != nil || strings.Contains(string(data), `"primaryKey":true`) {
			t.Fatalf("wrong key metadata %v: %s", err, data)
		}
		generated, err := generator.Generate(result, "generated", nil)
		if err != nil {
			t.Fatalf("generate ordinary field %q: %v", id, err)
		}
		if strings.Contains(string(generated.Files["schema.gen.go"]), "PrimaryKey: true") || strings.Contains(string(generated.Files["handler.gen.go"]), "handleBatchLoadReport") {
			t.Fatal("generated nonexistent primary-key operations")
		}
	}
}

func TestCRUDParameterValidationStillRejectsInvalidDeclaredKeys(t *testing.T) {
	for _, typ := range []*ast.TypeRef{{Name: "String", Nullable: true}, {Name: "Int", IsList: true}, {Name: "Bytes"}} {
		model := &ast.ModelDecl{Name: "Report", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "String"}},
			{Name: "reference", Type: typ, Directives: []*ast.Directive{{Name: "id"}}},
		}}
		if err := validateCRUDParameterTypes(model); err == nil || !strings.Contains(err.Error(), "primary key reference") {
			t.Fatalf("invalid declared key %+v: %v", typ, err)
		}
	}
}

func TestQueryClientDoesNotInferIDTypeByName(t *testing.T) {
	for _, typ := range []*ast.TypeRef{{Name: "Int", Nullable: true}, {Name: "Int", IsList: true}, {Name: "Bytes"}, {Name: "Int"}} {
		var out strings.Builder
		defaultGenerator().generateClient(&out, "Record", "records", []*ast.FieldDecl{{Name: "id", Type: typ}}, false)
		if strings.Contains(out.String(), " Find(") {
			t.Fatalf("generated a primary key lookup for a regular field %+v", typ)
		}
	}
}

func TestPartialCRUDIdentity(t *testing.T) {
	key := &ast.FieldDecl{Name: "key", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "serial"}}}
	keyed, plain := &ast.ModelDecl{Name: "Member", Fields: []*ast.FieldDecl{key}}, &ast.ModelDecl{Name: "Report"}
	for _, list := range [][]*ast.ModelDecl{{keyed, plain}, {plain, keyed}} {
		if got := collectBatchLoadModels(list, list); len(got) != 1 || got[0] != keyed {
			t.Fatalf("got %v", got)
		}
	}
}

func TestKeylessReportsDoNotInventID(t *testing.T) {
	runGeneratedFixture(t, `model Report @noTime { title: String }
fn firstTitle(): String { return Report.find(title: "new").title }
fn reports(): [Report] { return Report.where(title: "new").all() }
fn clear(): Int { return Report.where(title: "new").delete() }
fn add(): Report { return Report.create(title: "new") }`, `package generated
import (
  "testing"
  "github.com/light-speak/luxo/pkg/lux/pg"
  "github.com/light-speak/luxo/pkg/lux/selection"
)
func TestKeyless(t *testing.T) {
  ctx:=t.Context()
  db,err:=pg.NewDB(ctx,fixturePostgresConnection(t))
  if err!=nil {t.Fatal(err)}
  t.Cleanup(db.Close)
  if _,err:=pg.Exec(ctx,db,"CREATE TABLE reports(title text NOT NULL)");err!=nil {t.Fatal(err)}
  app:=NewFromDB(db)
  if _,err:=app.add(ctx);err!=nil {t.Fatal(err)}
  if got,err:=app.reports(ctx,nil);err!=nil||len(got)!=1||got[0].Title!="new" {t.Fatal(got,err)}
  if got,err:=app.reports(ctx,[]*selection.Field{{Name:"title"}});err!=nil||len(got)!=1||got[0].Title!="new" {t.Fatal(got,err)}
  if got,err:=app.firstTitle(ctx);err!=nil||got!="new" { t.Fatal(got,err) }
  if n,err:=app.clear(ctx);err!=nil||n!=1 {t.Fatal(n,err)}
}
`, StableIDs{ModelFields: map[string]map[string]int{"Report": {"title": 1}}})
}

func TestUnmarkedIDIsAnOrdinaryStoredField(t *testing.T) {
	runGeneratedFixture(t, `
model BlobRecord @noTime { id: Bytes label: String }
model Code @noTime { id: [Int] label: String }
model Report @noTime { id: String @notBlank label: String }
fn rename(label: String): Int { return Report.where(label: label).update(id: "new") }
`, `package generated
import (
  "testing"
  "github.com/light-speak/luxo/pkg/lux/pg"
)
func TestOrdinaryIDs(t *testing.T) {
  ctx := t.Context()
  db,err := pg.NewDB(ctx, fixturePostgresConnection(t))
  if err!=nil {t.Fatal(err)}
  t.Cleanup(db.Close)
  for _,stmt:=range []string{
    "CREATE TABLE blob_records(id bytea NOT NULL, label text NOT NULL)",
    "CREATE TABLE codes(id bigint[] NOT NULL, label text NOT NULL)",
    "CREATE TABLE reports(id text NOT NULL, label text NOT NULL)",
    "INSERT INTO blob_records VALUES ('','a')",
    "INSERT INTO codes VALUES ('{}','b')",
    "INSERT INTO reports VALUES ('old','x'),('keep','y')",
  }{
    if _,err:=pg.Exec(ctx,db,stmt);err!=nil {t.Fatal(err)}
  }
  app := NewFromDB(db)
  if n,err:=app.BlobRecord.Where().Update().SetId([]byte{1}).Exec(ctx);err!=nil||n!=1 {t.Fatal(n,err)}
  if n,err:=app.Code.Where().Update().SetId([]int64{2}).Exec(ctx);err!=nil||n!=1 {t.Fatal(n,err)}
  if n,err:=app.Report.Where().Update().SetId("  ").Exec(ctx);err==nil||n!=0 {t.Fatal(n,err)}
  if n,err:=app.Report.Where().Update().SetId("first").SetId("last").Exec(ctx);err!=nil||n!=2 {t.Fatal(n,err)}
  if n,err:=app.rename(ctx,"x");err!=nil||n!=1 {t.Fatal(n,err)}
  for _,query:=range []string{
    "SELECT id=decode('01','hex') FROM blob_records WHERE label='a'",
    "SELECT id='{2}' FROM codes WHERE label='b'",
    "SELECT array_agg(id ORDER BY label)='{new,last}' FROM reports",
  }{
    if ok,err:=pg.QueryScalar[bool](ctx,db,query);err!=nil||!ok {t.Fatal(query,err)}
  }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"BlobRecord": {"id": 1, "label": 2}, "Code": {"id": 1, "label": 2}, "Report": {"id": 1, "label": 2},
	}})
}

func TestGeneratedQueryContracts(t *testing.T) {
	runGeneratedFixture(t, `
model Entry @noTime {
  entryKey: Int @id
  total: Int @range(0,100)
  price: Float
}
type Container { row: Entry }
fn insertEntry(key: Int, total: Int, price: Float): Entry { return create(Entry, entryKey: key, total: total, price: price) }
fn remove(box: Container): Int { return box.row.delete() }
fn change(box: Container, n: Int): Int { return box.row.update(total: n) }
fn changeLocal(key: Int): Int {
  val row = Entry{entryKey: key, total: 1, price: 0.5}
  return row.update(total: 12)
}
fn removeLocal(key: Int): Int {
  val row = Entry{entryKey: key, total: 1, price: 0.5}
  return row.delete()
}
fn nextKey(): Result<Int> @native
fn nextEntries(): Result<Channel<Entry>> @native
fn changeReceived(): Int {
  val entries = nextEntries()?
  return (<-entries).update(total: 13)
}
fn removeReceived(): Int {
  val entries = nextEntries()?
  var removed = 0
  for entry in entries { removed += entry.delete() }
  return removed
}
fn updateWhileChangingKey(row: Entry): Int { return row.update(total: nextKey()?) }
fn inc(key: Int): Int { return Entry.find(entryKey: key).update(total: 7) }
fn sumTotal(): Int { return Entry.sum { it.total } }
fn minPrice(): Float { return Entry.min { it.price } }
fn maxPrice(): Float { return Entry.max { it.price } }
fn avgTotal(): Float { return Entry.avg { it.total } }
`, `package generated
import (
  "context"
  "testing"
  "github.com/light-speak/luxo/pkg/lux/pg"
)
type keyResolver struct{row *Entry}
func (r keyResolver) NextEntries(_ context.Context)(chan Entry,error){
  entries:=make(chan Entry,1)
  entries<-*r.row
  close(entries)
  return entries,nil
}
func (r keyResolver) NextKey(_ context.Context)(int64,error){
  r.row.EntryKey=2
  return 4,nil
}
func TestQueryWrites(t *testing.T){
  ctx := t.Context()
  db,err := pg.NewDB(ctx, fixturePostgresConnection(t))
  if err!=nil { t.Fatal(err) }
  t.Cleanup(db.Close)
  if _, err:=pg.Exec(ctx,db,"CREATE TABLE entrys(entry_key bigint PRIMARY KEY, total bigint NOT NULL, price double precision NOT NULL)"); err!=nil { t.Fatal(err) }
  app:=NewFromDB(db)
  if _,err:=app.insertEntry(ctx,8,101,4.0);err==nil { t.Fatal("invalid insert") }
  one,err:=app.insertEntry(ctx,1,5,2.5)
  if err!=nil {t.Fatal(err)}
  if _,err=app.insertEntry(ctx,2,9,4.5);err!=nil { t.Fatal(err) }
  box:=Container{Row:one}
  if _,err:=app.change(ctx,box,101);err==nil { t.Fatal("invalid update") }
  if n,err:=app.change(ctx,box,1);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.inc(ctx,2);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.sumTotal(ctx);n!=8||err!=nil { t.Fatal(n,err) }
  if n,err:=app.avgTotal(ctx);n!=4||err!=nil { t.Fatal(n,err) }
  if n,err:=app.minPrice(ctx);n!=2.5||err!=nil { t.Fatal(n,err) }
  if n,err:=app.maxPrice(ctx);n!=4.5||err!=nil { t.Fatal(n,err) }
  copy:=*one
  app.Resolver=keyResolver{&copy}
  if n,err:=app.updateWhileChangingKey(ctx,&copy);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.sumTotal(ctx);n!=11||err!=nil {t.Fatal(n,err)}
  if n,err:=app.remove(ctx,box);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.remove(ctx,box);n!=0||err!=nil { t.Fatal(n,err) }
  if n,err:=app.sumTotal(ctx);n!=7||err!=nil { t.Fatal(n,err) }
  if n,err:=app.changeLocal(ctx,2);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.sumTotal(ctx);n!=12||err!=nil { t.Fatal(n,err) }
  if n,err:=app.changeReceived(ctx);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.sumTotal(ctx);n!=13||err!=nil { t.Fatal(n,err) }
  if n,err:=app.removeLocal(ctx,1);n!=0||err!=nil { t.Fatal(n,err) }
  if n,err:=app.removeReceived(ctx);n!=1||err!=nil { t.Fatal(n,err) }
  if n,err:=app.removeLocal(ctx,2);n!=0||err!=nil { t.Fatal(n,err) }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"entryKey": 1, "total": 2, "price": 3}, "Container": {"row": 1}}})
}
