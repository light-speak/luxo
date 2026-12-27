package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestScopeBindingsWalkDeclarationsWithoutAnEnvelope(t *testing.T) {
	c := newCompiler(makeModels("Record"))
	plain := &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "allowed"}}}}
	if n := testing.AllocsPerRun(100, func() {
		if c.scopeBindings(plain) != nil {
			t.Fatal("plain scope introduced local names")
		}
	}); n != 0 {
		t.Fatalf("plain scope binding allocated %v times", n)
	}
	lambda := &ast.LambdaExpr{Params: []string{"ctx"}, Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "Record", Value: &ast.Ident{Name: "_luxoParam0"}},
	}}}
	names := c.scopeBindings(lambda)
	if names["ctx"] == "" || names["Record"] == "" || names["ctx"] == names["Record"] || names["ctx"] == "_luxoParam0" || names["Record"] == "_luxoParam0" {
		t.Fatalf("scope locals were not isolated from declarations and references: %+v", names)
	}
}

func TestScopeExpansionRestoresCallerBindings(t *testing.T) {
	models := makeModels("Record")
	c := newCompiler(models)
	c.generator.globalValues = map[string]generatedGlobalValue{"allowed": {reference: "declarationLimit"}}
	c.bindings = localBindings{"allowed": "requestLimit"}
	caller := valType{name: "Int"}
	c.vars["allowed"] = caller
	c.paginationTotals["allowed"] = "callerTotal"
	predicate := &ast.BinaryExpr{Left: &ast.Ident{Name: "id"}, Op: "==", Right: &ast.Ident{Name: "allowed"}}
	scope := &ast.ScopeDecl{
		Name: "visible",
		Expr: &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{{Value: predicate}}},
	}
	var query strings.Builder
	c.compileScopeExpr(&query, "Record", scope)
	if got := query.String(); got != "app.Record.Where(RecordWhere.Id.Eq(declarationLimit))" {
		t.Fatalf("scope query = %s", got)
	}
	if c.vars["allowed"] != caller || c.bindings.name("allowed") != "requestLimit" || c.paginationTotals["allowed"] != "callerTotal" {
		t.Fatal("caller bindings changed after applying a scope")
	}
}

func TestUntaggedSQLBindingRespectsLocalEnumShadowing(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"State": true}
	c.vars["State"] = valType{name: "Filter"}
	value := &ast.MemberExpr{Object: &ast.Ident{Name: "State"}, Field: "key"}
	if c.isWhereEnum(value) {
		t.Fatal("untagged member of a local value must respect enum shadowing")
	}
}

func TestGeneratedSQLBindingWithShadowedEnumName(t *testing.T) {
	runGeneratedFixture(t, `
enum State { OPEN CLOSED }
type Filter { key: Int }
model Record @noTime {
  id: Int @id
  state: State
  scope open = where(it.state == State.OPEN)
}
fn matching(State: Filter): Int { return Record.where(it.id == State.key).count() }
api scoped(State: Int): Int @scope(open) { return Record.count() }
`, "package generated\n", StableIDs{ModelFields: map[string]map[string]int{
		"Record": {"id": 1, "state": 2},
		"Filter": {"key": 1},
	}})
}

func TestGeneratedScopeBindsDeclarationValues(t *testing.T) {
	runGeneratedFixture(t, `
val allowed = 1
model Record @noTime {
  id: Int @id
  score: Int
  scope selected = where(it.id == allowed)
}
api scopedWrite(allowed: Int): Int @scope(selected) {
  return Record.where(it.id <= allowed).update(score: 1)
}
`, `package generated
import (
 "net/http/httptest"
 "os"
 "strings"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestScopeBindsDeclarationValues(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 ctx := t.Context()
 db, err := pg.NewDB(ctx, connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(ctx,db,"CREATE TABLE records(id bigint PRIMARY KEY,score bigint); INSERT INTO records VALUES (1,0),(2,0)"); err != nil { t.Fatal(err) }
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, NewFromDB(db)); err != nil { t.Fatal(err) }
 req := httptest.NewRequest("POST", "/", strings.NewReader("{\"$api\":\"scopedWrite\",\"allowed\":2}"))
 req.Header.Set("Content-Type", "application/json")
 response := httptest.NewRecorder()
 router.ServeHTTP(response, req)
 if response.Code != 200 { t.Fatalf("HTTP %d: %s",response.Code,response.Body.String()) }
 if id, err := pg.QueryScalar[int64](ctx,db,"SELECT id FROM records WHERE score = 1"); err != nil || id != 1 { t.Fatalf("modified row: %d %v, want 1",id,err) }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Record": {"id": 1, "score": 2}}})
}

func TestGeneratedSQLStringOrdering(t *testing.T) {
	runGeneratedFixture(t, `
model Record @noTime {
  id: Int @id
  title: String
  body: String @search
  score: Int
  scope below = where(it.body < "c")
}
fn above(t: String): Int { return Record.where(it.title > t).count() }
fn through(t: String): Int { return Record.findMany(where: it.title <= t).size }
fn mark(t: String): Int { return Record.where(it.body >= t).update(score: 1) }
api scopedRecords(): Int @scope(below) { return Record.count() }
`, `package generated
import (
 "bytes"
 "encoding/json"
 "net/http/httptest"
 "os"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestStringOrdering(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 ctx := t.Context()
 db, err := pg.NewDB(ctx, connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(ctx,db,"CREATE TABLE records(id bigint PRIMARY KEY,title text COLLATE \"C\",body text COLLATE \"C\",score bigint); INSERT INTO records VALUES (1,'a','c',0),(2,'b','a',0),(3,'c','b',0)"); err != nil { t.Fatal(err) }
 app := NewFromDB(db)
 if count, err := app.above(ctx,"b"); err != nil || count != 1 { t.Fatalf(">: %d %v",count,err) }
 if count, err := app.through(ctx,"b"); err != nil || count != 2 { t.Fatalf("<=: %d %v",count,err) }
 if count, err := app.mark(ctx,"b"); err != nil || count != 2 { t.Fatalf(">=: %d %v",count,err) }
 if id, err := pg.QueryScalar[int64](ctx,db,"SELECT id FROM records WHERE score = 0"); err != nil || id != 2 { t.Fatalf("untouched row: %d %v",id,err) }
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 for _, binary := range []bool{false, true} {
  response := groupedResponse(t, router, "scopedRecords", "", nil, binary)
  if response.Code != 200 { t.Fatalf("HTTP %d: %s",response.Code,response.Body.String()) }
  var count int64
  if binary {
   decoder := codec.NewDecoder(response.Body.Bytes())
   count = decoder.ReadInt()
   if err := decoder.Finish(); err != nil { t.Fatal(err) }
  } else {
   var envelope struct { Data int64 }
   if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
   count = envelope.Data
  }
  if count != 2 { t.Fatalf("scope <: %d, binary=%t",count,binary) }
 }
}
`+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{"Record": {"id": 1, "title": 2, "body": 3, "score": 4}}})
}

func TestGeneratedNullableSQLPredicateColumns(t *testing.T) {
	runGeneratedFixture(t, `
model Report @noTime {
 id: Int @id
 approved: Boolean?
 score: Int?
 publishedAt: DateTime?
 scope approvedOnly = where(approved)
 scope rejectedOnly = where(!it.approved)
 scope aboveLimit = where(score > 10)
 scope combined = where { row -> row.approved && row.score >= 10 }
}
api approvedRows(): Int @scope(approvedOnly) { return Report.count() }
api rejectedRows(): Int @scope(rejectedOnly) { return Report.count() }
api scoredRows(): Int @scope(aboveLimit) { return Report.count() }
api combinedRows(): Int @scope(combined) { return Report.count() }
fn missingApproval(): Int { return Report.where(it.approved == null).count() }
fn negatedCombination(): Int { return Report.where { row -> !(row.approved && row.score > 10) }.count() }
fn either(): Int { return Report.where(it.approved || it.score > 10).count() }
fn lexical(score: Int): Int { return Report.where(score >= score).count() }
fn mixed(it: Int, enabled: Boolean): Int { return Report.where { row -> row.score > it || (enabled && !row.approved) }.count() }
fn before(cutoff: DateTime): Int { return Report.where(it.publishedAt < cutoff).count() }
`, nullableSQLPredicateAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Report": {"id": 1, "approved": 2, "score": 3, "publishedAt": 4},
	}})
}

const nullableSQLPredicateAssertions = `package generated

import (
 "bytes"
 "encoding/json"
 "net/http/httptest"
 "os"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestNullableSQLPredicateColumns(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 ctx := t.Context()
 db, err := pg.NewDB(ctx, connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 setup := "CREATE TABLE reports (id bigint PRIMARY KEY, approved boolean, score bigint, published_at timestamptz);" +
  "INSERT INTO reports VALUES (1,true,12,'2020-02-01Z'),(2,false,12,'2020-02-01Z'),(3,NULL,12,'2020-02-01Z')," +
  "(4,true,NULL,NULL),(5,true,8,'2019-12-31Z'),(6,false,NULL,'2019-12-31Z')"
 if _, err := pg.Exec(ctx, db, setup); err != nil { t.Fatal(err) }
 app := NewFromDB(db)
 for _, test := range []struct {
  name string
  query func() (int64, error)
  want int64
 }{
  {"explicit null", func() (int64, error) { return app.missingApproval(ctx) }, 1},
  {"negated conjunction", func() (int64, error) { return app.negatedCombination(ctx) }, 3},
  {"disjunction", func() (int64, error) { return app.either(ctx) }, 5},
  {"same-name bound value", func() (int64, error) { return app.lexical(ctx, 12) }, 3},
  {"named row and lexical boolean", func() (int64, error) { return app.mixed(ctx, 20, true) }, 2},
  {"false lexical boolean", func() (int64, error) { return app.mixed(ctx, 20, false) }, 0},
  {"nullable timestamp", func() (int64, error) { return app.before(ctx, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) }, 2},
 } {
  if count, err := test.query(); err != nil || count != test.want {
   t.Errorf("%s: got %d, %v; want %d", test.name, count, err, test.want)
  }
 }

 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 for name, want := range map[string]int64{"approvedRows": 3, "rejectedRows": 2, "scoredRows": 3, "combinedRows": 1} {
  for _, binary := range []bool{false, true} {
   response := groupedResponse(t, router, name, "", nil, binary)
   if response.Code != 200 { t.Fatalf("%s binary=%v: HTTP %d: %s", name, binary, response.Code, response.Body) }
   var got int64
   if binary {
    dec := codec.NewDecoder(response.Body.Bytes())
    got = dec.ReadInt()
    if err := dec.Finish(); err != nil { t.Fatal(err) }
   } else {
    var envelope struct { Data int64 }
    if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
    got = envelope.Data
   }
   if got != want { t.Errorf("%s binary=%v: got %d, want %d", name, binary, got, want) }
  }
 }
}
`

func TestGeneratedRowIndependentTypePredicates(t *testing.T) {
	runGeneratedFixture(t, `
model Record @noTime { id: Int @id }
api countRecords(value: Int): Int { return Record.where(value is Int).count() }
fn matching(value: DateTime?): Int {
  return Record.findMany(where: (value is DateTime) && it.id > 1).size
}
fn inverted(value: DateTime?): Int { return Record.where(!(value is DateTime)).count() }
`, `package generated
import (
 "os"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestTypePredicates(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 ctx := t.Context()
 db, err := pg.NewDB(ctx, connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err = pg.Exec(ctx, db, "CREATE TABLE records(id bigint PRIMARY KEY); INSERT INTO records VALUES (1),(2)"); err != nil { t.Fatal(err) }
 app := NewFromDB(db)
 stamp := time.Date(2020,1,1,0,0,0,0,time.UTC)
 for _, sample := range []struct{ name string; query func() (int64,error); want int64 }{
  {"matching present", func() (int64,error) { return app.matching(ctx, &stamp) }, 1},
  {"matching absent", func() (int64,error) { return app.matching(ctx, nil) }, 0},
  {"negated present", func() (int64,error) { return app.inverted(ctx, &stamp) }, 0},
  {"negated absent", func() (int64,error) { return app.inverted(ctx, nil) }, 2},
 } {
  if count, err := sample.query(); err != nil || count != sample.want {
   t.Errorf("%s: count = %d, %v, want %d", sample.name, count, err, sample.want)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Record": {"id": 1}}})
}

func TestGeneratedManagedTimeFilters(t *testing.T) {
	runGeneratedFixture(t, `
model Record { id: Int @id title: String scope older = where(it.createdAt < now()) }
model Manual @noTime { id: Int @id createdAt: Int }
fn exact(t: DateTime): Int { return Record.where(createdAt: t).count() }
fn later(t: DateTime): Int { return Record.where(it.updatedAt > t).count() }
fn nullable(t: DateTime?): Int { return Record.where(it.updatedAt == t).count() }
fn missing(): Int { return Record.where(it.createdAt == null).count() }
fn matches(stamps: [DateTime]): Int { return Record.where(it.updatedAt in stamps).count() }
fn emptyList(): Int { return Record.where(it.createdAt in []).count() }
fn lookup(t: DateTime): Int { return Record.findMany(createdAt: t).size }
fn delayed(t: DateTime): Int { return await { Record.where(updatedAt: t).count() } }
fn rename(t: DateTime): Int { return Record.where(it.createdAt <= t).update(title:"new") }
fn erase(t: DateTime): Int { return Record.deleteMany(where: it.createdAt > t) }
fn custom(t: Int): Int { return Manual.where(createdAt: t).count() }
api olderCount(): Int @scope(older) { return Record.where().count() }
`, managedTimeAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Record": {"id": 1, "title": 2},
		"Manual": {"id": 1, "createdAt": 2},
	}})
}

const managedTimeAssertions = `package generated
import (
 "bytes"
 "encoding/json"
 "net/http/httptest"
 "os"
 "testing"
 "time"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestManagedTimeFilters(t *testing.T) {
 connection:=os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection=="" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 ctx:=t.Context()
 db,err:=pg.NewDB(ctx,connection)
 if err!=nil {t.Fatal(err)}
 t.Cleanup(db.Close)
 if _,err=pg.Exec(ctx,db,"CREATE TABLE records(id bigint PRIMARY KEY, title text, created_at timestamptz, updated_at timestamptz); INSERT INTO records VALUES(1,'a','2020-01-01Z','2020-01-02Z'),(2,'b','2020-01-02Z','2020-01-01Z'); CREATE TABLE manuals(id bigint PRIMARY KEY,created_at bigint); INSERT INTO manuals VALUES(1,77)"); err!=nil {t.Fatal(err)}
 app:=NewFromDB(db)
 stamp:=time.Date(2020,1,1,0,0,0,0,time.UTC)
 for _, op:=range []struct{name string; query func()(int64,error); want int64}{
  {"created",func()(int64,error){return app.exact(ctx,stamp)},1},
  {"updated",func()(int64,error){return app.later(ctx,stamp)},1},
  {"maybe",func()(int64,error){return app.nullable(ctx,&stamp)},1},
  {"nil",func()(int64,error){return app.nullable(ctx,nil)},0},
  {"literal_null",func()(int64,error){return app.missing(ctx)},0},
  {"in",func()(int64,error){return app.matches(ctx,[]time.Time{stamp})},1},
  {"empty",func()(int64,error){return app.emptyList(ctx)},0},
  {"find",func()(int64,error){return app.lookup(ctx,stamp)},1},
  {"await",func()(int64,error){return app.delayed(ctx,stamp)},1},
  {"custom",func()(int64,error){return app.custom(ctx,77)},1},
  {"rename",func()(int64,error){return app.rename(ctx,stamp)},1},
  {"erase",func()(int64,error){return app.erase(ctx,stamp)},1},
 }{
  if n,err:=op.query();err!=nil||n!=op.want { t.Fatalf("%s = %d,%v, want %d",op.name,n,err,op.want) }
 }
 records,err:=app.Record.Where().All(ctx)
 if err!=nil||len(records)!=1||records[0].Id!=1||records[0].Title!="new" { t.Fatalf("rows after mutations = %+v,%v",records,err) }
 if _,err=pg.Exec(ctx,db,"INSERT INTO records VALUES(3,'future',now() + interval '1 day',now())");err!=nil{t.Fatal(err)}
 router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil {t.Fatal(err)}
 if err:=RegisterHandlers(router,app);err!=nil {t.Fatal(err)}
 for _,binary:=range []bool{false,true}{
  response:=groupedResponse(t,router,"olderCount","",nil,binary)
  if response.Code!=200 { t.Fatalf("HTTP %d: %s",response.Code,response.Body.String()) }
  var count int64
  if binary{
   decoder:=codec.NewDecoder(response.Body.Bytes())
   count=decoder.ReadInt()
   if err:=decoder.Finish();err!=nil {t.Fatal(err)}
  }else{
   var envelope struct{Data int64}
   if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil {t.Fatal(err)}
   count=envelope.Data
  }
  if count!=1{t.Fatalf("scope count=%d",count)}
 }
}
`

func TestGeneratedSQLValueComparison(t *testing.T) {
	runGeneratedFixture(t, `
model Report @noTime {
 id: Int @id
 bits: Bytes?
 data: JSON?
 years: [Int]
 requiredBits: Bytes
 requiredData: JSON
}
fn countBits(input: Bytes): Int { return Report.where(it.bits == input).count() }
fn countDocument(input: JSON): Int { return Report.where(it.data == input).count() }
api filterBits(bits: Bytes): Int { return Report.where(it.bits == bits).count() }
api filterOtherBits(input: Bytes): Int { return Report.where { row -> row.bits != input }.count() }
api filterOptionalBits(input: Bytes?): Int { return Report.where(it.bits == input).count() }
api filterNamedBits(input: Bytes?): Int { return Report.where(bits: input).count() }
api filterBitsPresent(): Int { return Report.where(it.bits != null).count() }
api filterDocument(data: JSON): Int { return Report.where(it.data == data).count() }
api filterOtherDocument(input: JSON): Int { return Report.where { row -> row.data != input }.count() }
api filterOptionalDocument(input: JSON?): Int { return Report.where(it.data == input).count() }
api filterNamedDocument(input: JSON?): Int { return Report.where(data: input).count() }
api filterNamedDocumentNull(): Int { return Report.where(data: null).count() }
api filterFindDocument(input: JSON?): Int { return Report.findMany(data: input).size }
api filterRequiredBits(input: Bytes?): Int { return Report.where(requiredBits: input).count() }
api filterRequiredDocument(input: JSON?): Int { return Report.where(it.requiredData == input).count() }
`, sqlValueComparisonAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Report": {"id": 1, "bits": 2, "data": 3, "years": 4, "requiredBits": 5, "requiredData": 6},
	}})
}

const sqlValueComparisonAssertions = `package generated

import (
 "bytes"
 "encoding/json"
 "fmt"
 "net/http/httptest"
 "os"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestSQLValueComparison(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 db, err := pg.NewDB(t.Context(), connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(t.Context(), db, "CREATE TABLE reports(id bigint PRIMARY KEY,bits bytea,data jsonb,years bigint[] NOT NULL); INSERT INTO reports VALUES (1,decode('0001','hex'),'{\"b\":2,\"a\":1}',ARRAY[1]),(2,decode('','hex'),'null',ARRAY[2]),(3,NULL,NULL,ARRAY[3]),(4,decode('02','hex'),'{\"a\":2}',ARRAY[4]),(5,NULL,NULL,ARRAY[5]); ALTER TABLE reports ADD COLUMN required_bits bytea NOT NULL DEFAULT decode('0001','hex'), ADD COLUMN required_data jsonb NOT NULL DEFAULT '{\"a\":1,\"b\":2}'"); err != nil { t.Fatal(err) }
 app := NewFromDB(db)
 if count, err := app.countBits(t.Context(), nil); err != nil || count != 1 { t.Fatalf("nil Bytes value must compare as empty bytea: %d %v", count, err) }
 if count, err := app.countDocument(t.Context(), json.RawMessage("null")); err != nil || count != 1 { t.Fatalf("JSON document null must match the JSONB value: %d %v", count, err) }

 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 object := json.RawMessage("{\"a\":1.0,\"b\":2}")
 for _, binary := range []bool{false, true} {
  for _, sample := range []struct { name, parameter string; value any; count int64 }{
   {"filterBits", "bits", []byte{0,1}, 1},
   {"filterBits", "bits", []byte{}, 1},
   {"filterOtherBits", "input", []byte{0,1}, 2},
   {"filterOptionalBits", "input", nil, 2},
   {"filterOptionalBits", "input", []byte{}, 1},
   {"filterNamedBits", "input", nil, 2},
   {"filterNamedBits", "input", []byte{0,1}, 1},
   {"filterBitsPresent", "", nil, 3},
   {"filterDocument", "data", object, 1},
   {"filterOtherDocument", "input", object, 2},
   {"filterOptionalDocument", "input", nil, 2},
   {"filterOptionalDocument", "input", object, 1},
   {"filterNamedDocument", "input", nil, 2},
   {"filterNamedDocument", "input", object, 1},
   {"filterNamedDocumentNull", "", nil, 2},
   {"filterFindDocument", "input", nil, 2},
   {"filterFindDocument", "input", object, 1},
   {"filterRequiredBits", "input", nil, 0},
   {"filterRequiredBits", "input", []byte{0,1}, 5},
   {"filterRequiredDocument", "input", nil, 0},
   {"filterRequiredDocument", "input", object, 5},
  } {
   t.Run(fmt.Sprintf("%s/%t/%v", sample.name, binary, sample.value), func(t *testing.T) {
    parameters := map[string]any{}
    if sample.parameter != "" { parameters[sample.parameter] = sample.value }
    response := groupedResponse(t, router, sample.name, "", nil, binary, parameters)
    if response.Code != 200 { t.Fatalf("HTTP %d: %s", response.Code, response.Body.String()) }
    var count int64
    if binary {
     decoder := codec.NewDecoder(response.Body.Bytes())
     count = decoder.ReadInt()
     if err := decoder.Finish(); err != nil { t.Fatal(err) }
    } else {
     var envelope struct { Data int64 }
     if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
     count = envelope.Data
    }
    if count != sample.count { t.Fatalf("count=%d, want %d", count, sample.count) }
   })
  }
 }
}
`
