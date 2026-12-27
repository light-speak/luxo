package codegen

import "testing"

func TestGeneratedTransactionValue(t *testing.T) {
	runGeneratedFixture(t, `
model Item @noTime {
  id: Int @id
  label: String
  children: [Line] @by(id -> itemId)
  val total: Int get @count(children)
}
model Line @noTime { id: Int @id itemId: Int }

fn published() @native
fn storedLabel(id: Int): String {
  val result = transaction { return Item.find(id: id).label }
  return result + "!"
}
fn explicitEmpty(): Int? { return transaction { return null } }
fn explicitWrite(id: Int, label: String): Item {
  return transaction { return Item.create(id: id, label: label) }
}
fn empty(): Int? { return transaction { null } }
fn emptyBound(): Int? { val none: Int? = transaction { null } return none }
fn emptyFallback(id: Int): Int { return transaction { Line.create(id: id, itemId: 2) null } ?: 7 }
fn emptySubject(): Int { return when(transaction { null }) { null -> 4 else -> 5 } }
fn emptyStatement(): Int {
  var n = 0
  when(transaction { null }) { null -> { n = 6 } else -> { n = 7 } }
  return n
}
fn emptyCondition(): Boolean { return transaction { null } != transaction { null } }
fn emptyType(): Boolean { return (transaction { null }) is Int }
fn emptyGuard() { transaction { null } ?: throw error.NotFound }
fn ignored(flag: Boolean) {
  when { flag -> (transaction { published() }) else -> (transaction { published() }) }
}
fn doubled(values: [Int]): [Int] { return values.map { transaction { it * 2 } } }
fn drain(done: Channel<Int>) { return transaction { return done.close() } }
fn create(id: Int, label: String): Item {
  val item = transaction { Item.create(id: id, label: label) }
  published()
  return item
}
fn nested(id: Int, fail: Boolean): Item {
  return transaction {
    val item = transaction { Item.create(id: id, label: "nested") }
    if fail { throw error.NotFound }
    item
  }
}
fn read(id: Int): String {
  transaction {
    Item.find(id: id).label
  }
}
api direct(id: Int): Item { return transaction { Item.find(id: id) } }
api bound(id: Int): Item {
  val item = transaction { Item.find(id: id) }
  item
}
`, transactionValueAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Item": {"id": 1, "label": 2, "children": 3, "total": 4},
		"Line": {"id": 1, "itemId": 2},
	}})
}

const transactionValueAssertions = `package generated

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "net/http/httptest"
 "os"
 "slices"
 "testing"

 "github.com/jackc/pgx/v5/pgconn"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

type transactionValueResolver struct { published int }

func (r *transactionValueResolver) Published(context.Context) error {
 r.published++
 return nil
}

func TestValuesAreAvailableOnlyAfterSuccessfulTransaction(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" {
  t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
 }
 ctx := t.Context()
 db, err := pg.NewDB(ctx, connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(ctx, db, "CREATE TABLE items(id bigint PRIMARY KEY, label text UNIQUE DEFERRABLE INITIALLY DEFERRED); CREATE TABLE lines(id bigint PRIMARY KEY, item_id bigint NOT NULL); INSERT INTO lines VALUES (1,1),(2,1)"); err != nil {
  t.Fatal(err)
 }
 resolver := &transactionValueResolver{}
 app := NewFromDB(db)
 app.Resolver = resolver
 app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
 first, err := app.create(ctx, 1, "first")
 if err != nil || first == nil || first.Id != 1 || first.Label != "first" || resolver.published != 1 {
  t.Fatalf("successful value: item=%+v published=%d err=%v", first, resolver.published, err)
 }
 label, err := app.read(ctx, 1)
 if err != nil || label != "first" { t.Fatalf("implicit result: %q %v", label, err) }
 if v,err:=app.storedLabel(ctx,1);err!=nil||v!="first!" {t.Fatal("explicit return left its caller",v,err)}
 if v,err:=app.explicitEmpty(ctx);err!=nil||v!=nil {t.Fatal("explicit null",v,err)}
 if v,err:=app.explicitWrite(ctx,2,"first");err==nil||v!=nil {t.Fatal("explicit result escaped a failed commit",v,err)}
 duplicate, err := app.create(ctx, 2, "first")
 var conflict *pgconn.PgError
 if duplicate != nil || !errors.As(err, &conflict) || conflict.Code != "23505" || resolver.published != 1 {
  t.Fatalf("commit failure exposed the value: item=%+v published=%d err=%v", duplicate, resolver.published, err)
 }
 rolledBack, err := app.nested(ctx, 3, true)
 if rolledBack != nil || !errors.Is(err, luxerrors.NotFound) {
  t.Fatalf("rollback exposed nested value: item=%+v err=%v", rolledBack, err)
 }
 committed, err := app.nested(ctx, 3, false)
 if err != nil || committed == nil || committed.Id != 3 {
  t.Fatalf("nested success: item=%+v err=%v", committed, err)
 }
 empty, err := app.empty(ctx)
 if err != nil || empty != nil { t.Fatalf("null result: %v %v", empty, err) }
 empty, err = app.emptyBound(ctx)
 if err != nil || empty != nil { t.Fatalf("bound null result: %v %v", empty, err) }
 if got,err:=app.emptyFallback(ctx,10);err!=nil||got!=7 {t.Fatal(got,err)}
 if _,err:=app.emptyFallback(ctx,10);err==nil {t.Fatal("fallback ignored an insert failure")}
 if got,err:=app.emptySubject(ctx);err!=nil||got!=4 {t.Fatal(got,err)}
 if got,err:=app.emptyStatement(ctx);err!=nil||got!=6 {t.Fatal(got,err)}
 if equal,err:=app.emptyCondition(ctx);err!=nil||equal {t.Fatal(equal,err)}
 if typed,err:=app.emptyType(ctx);err!=nil||typed {t.Fatal(typed,err)}
 if err:=app.emptyGuard(ctx);!errors.Is(err,luxerrors.NotFound) {t.Fatal(err)}
 if err:=app.ignored(ctx,true);err!=nil||resolver.published!=2 {t.Fatal(err,resolver.published)}
 if err:=app.ignored(ctx,false);err!=nil||resolver.published!=3 {t.Fatal(err,resolver.published)}
 doubled, err := app.doubled(ctx, []int64{2,3})
 if err != nil || !slices.Equal(doubled, []int64{4,6}) { t.Fatalf("lexical capture: %v %v", doubled, err) }
 done := make(chan int64)
 if err := app.drain(ctx, done); err != nil { t.Fatal(err) }
 if _, open := <-done; open { t.Fatal("void transaction did not close channel") }
 checkTransactionResponses(t, app)
 count, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM items")
 if err != nil || count != 2 {
  t.Fatalf("committed rows: count=%d err=%v", count, err)
 }
}
func checkTransactionResponses(t *testing.T, app *App) {
 t.Helper()
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 for _, name := range []string{"direct", "bound"} {
  response := groupedResponse(t, router, name, "id,label,total", []byte{11}, true, map[string]any{"id": int64(1)})
  if response.Code != 200 { t.Fatalf("%s: %d %s", name, response.Code, response.Body.String()) }
  decoder := codec.NewDecoder(response.Body.Bytes())
  var item Item
  item.ReadLuxo(decoder)
  if err := decoder.Finish(); err != nil || item.Id != 1 || item.Label != "first" || item.Total != 2 {
   t.Fatalf("%s: unexpected result %+v %v", name, item, err)
  }
 }
}
`
