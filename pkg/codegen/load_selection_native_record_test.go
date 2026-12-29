package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/semantic"
)

func TestGeneratedNativeRecordAliases(t *testing.T) {
	source := writebackArticleModels + nativeRecordSource
	input := analyzePermissionFixture(t, source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	view, err := semantic.CompilationView(input)
	if err != nil {
		t.Fatal(err)
	}
	var genericRecord string
	for name, origin := range view.ConcreteTypeOrigins() {
		if origin == "NativeRecordBox" {
			genericRecord = name
		}
	}
	if genericRecord == "" {
		t.Fatal("missing concrete NativeRecordBox<Article?>")
	}
	assertions := strings.ReplaceAll(nativeRecordAssertions, "CONCRETE_RECORD_BOX", genericRecord)
	runGeneratedFixture(t, source, assertions, StableIDs{ModelFields: map[string]map[string]int{
		"Publisher":        {"id": 1, "name": 2},
		"Author":           {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":          {"id": 1, "authorId": 2, "author": 3},
		"NativeRecord":     {"article": 1},
		"NativeRecordNest": {"record": 1},
		"NativeRecordBox":  {"value": 1},
	}})
}

const nativeRecordSource = `
type NativeRecord { article: Article? }
type NativeRecordNest { record: NativeRecord }
type NativeRecordBox<T> { value: T }

fn takeRecord(input: NativeRecord): Result<Article?> @native
fn takeRecordList(input: [NativeRecord]): Result<Article?> @native
fn takeRecordPointer(input: NativeRecord?): Result<Article?> @native
fn takeNestedRecord(input: NativeRecordNest): Result<Article?> @native
fn makeRecord(input: Article?): Result<NativeRecord> @native
fn makeNestedRecord(input: Article?): Result<NativeRecordNest> @native
fn copyRecord(input: NativeRecord): Result<NativeRecord> @native
fn echoRecordPointer(input: NativeRecord?): Result<NativeRecord?> @native
fn takeGenericRecord(input: NativeRecordBox<Article?>): Result<Article?> @native
fn makeGenericRecord(input: Article?): Result<NativeRecordBox<Article?>> @native

api nativeRecordInput(): String {
  val row = Article.find(id: 1)
  val picked = takeRecord(NativeRecord { article: row })?
  return picked?.author?.publisher?.name ?: "missing"
}

api nativeRecordInputPointer(): String {
  val row = Article.find(id: 1)
  val input: NativeRecord? = NativeRecord { article: row }
  val picked = takeRecordPointer(input)?
  return picked?.author?.publisher?.name ?: "missing"
}

api nativeRecordNestedInput(): String {
  val row = Article.find(id: 1)
  val input = NativeRecordNest { record: NativeRecord { article: row } }
  val picked = takeNestedRecord(input)?
  return picked?.author?.publisher?.name ?: "missing"
}

api nativeRecordOutput(): String {
  val row = Article.find(id: 1)
  val output = makeRecord(row)?
  return output.article?.author?.publisher?.name ?: "missing"
}

api nativeRecordNestedOutput(): String {
  val row = Article.find(id: 1)
  val output = makeNestedRecord(row)?
  return output.record.article?.author?.publisher?.name ?: "missing"
}

api nativeRecordBothDirections(): String {
  val row = Article.find(id: 1)
  val output = makeRecord(row)?
  val picked = takeRecord(output)?
  return picked?.author?.publisher?.name ?: "missing"
}

api nativeRecordValueCopy(): String {
  val original = NativeRecord { article: Article.find(id: 1) }
  val copied = copyRecord(original)?
  copied.article = Article.find(id: 2)
  if (copied.article?.id ?: 0) != 2 { throw error.Conflict }
  return original.article?.author?.publisher?.name ?: "missing"
}

api nativeRecordSharedChild(): String {
  val original = NativeRecord { article: Article.find(id: 1) }
  val copied = copyRecord(original)?
  val shared = copied.article ?: throw error.NotFound
  shared.author = Author.find(id: 7)
  return original.article?.author?.publisher?.name ?: "missing"
}

api nativeRecordPointerCopy(): String {
  val original: NativeRecord? = NativeRecord { article: null }
  val alias = echoRecordPointer(original)?
  if alias != null { alias.article = Article.load(1) }
  return original?.article?.author?.publisher?.name ?: "missing"
}

api nativeRecordUnwrappedValue(): String {
  val original: NativeRecord? = NativeRecord { article: null }
  val copy = echoRecordPointer(original)? ?: throw error.NotFound
  copy.article = Article.load(1)
  if copy.article?.id != 1 { throw error.Conflict }
  return original?.article?.author?.publisher?.name ?: "missing"
}

fn loadNativeRecord(): NativeRecord {
  return NativeRecord { article: Article.find(id: 1) }
}

api nativeRecordFromQuery(): String {
  val output = takeRecord(loadNativeRecord())?
  return output?.author?.publisher?.name ?: "missing"
}

fn loadNativeRecordList(): [NativeRecord] {
  return [NativeRecord { article: Article.find(id: 1) }]
}

api nativeRecordListFromQuery(): String {
  val output = takeRecordList(loadNativeRecordList())?
  return output?.author?.publisher?.name ?: "missing"
}

api nativeRecordListFromQueryID(): Int {
  val output = takeRecordList(loadNativeRecordList())?
  return output?.id ?: 0
}

api nativeRecordGenericInput(): String {
  val row = Article.find(id: 1)
  val picked = takeGenericRecord(NativeRecordBox<Article?>(value: row))?
  return picked?.author?.publisher?.name ?: "missing"
}

api nativeRecordGenericOutput(): String {
  val row = Article.find(id: 1)
  val output = makeGenericRecord(row)?
  return output.value?.author?.publisher?.name ?: "missing"
}

api nativeRecordDirectID(): Int {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return row.id
}

api nativeRecordNativeID(): Int {
  val row = Article.find(id: 1)
  val output = makeRecord(row)?
  return output.article?.id ?: 0
}
`

const nativeRecordAssertions = `package generated

import (
 "context"
 "encoding/json"
 "net/http/httptest"
 "strings"
 "sync"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

type nativeRecordResolver struct{}

func (nativeRecordResolver) TakeRecord(_ context.Context, input NativeRecord) (*Article, error) {
 return input.Article, nil
}

func (nativeRecordResolver) TakeRecordList(_ context.Context, input []NativeRecord) (*Article, error) {
 if len(input) == 0 { return nil, nil }
 return input[0].Article, nil
}

func (nativeRecordResolver) TakeRecordPointer(_ context.Context, input *NativeRecord) (*Article, error) {
 return input.Article, nil
}

func (nativeRecordResolver) TakeNestedRecord(_ context.Context, input NativeRecordNest) (*Article, error) {
 return input.Record.Article, nil
}

func (nativeRecordResolver) MakeRecord(_ context.Context, input *Article) (NativeRecord, error) {
 return NativeRecord{Article: input}, nil
}

func (nativeRecordResolver) MakeNestedRecord(_ context.Context, input *Article) (NativeRecordNest, error) {
 return NativeRecordNest{Record: &NativeRecord{Article: input}}, nil
}

func (nativeRecordResolver) CopyRecord(_ context.Context, input NativeRecord) (NativeRecord, error) {
 return input, nil
}

func (nativeRecordResolver) EchoRecordPointer(_ context.Context, input *NativeRecord) (*NativeRecord, error) {
 return input, nil
}

func (nativeRecordResolver) TakeGenericRecord(_ context.Context, input CONCRETE_RECORD_BOX) (*Article, error) {
 return input.Value, nil
}

func (nativeRecordResolver) MakeGenericRecord(_ context.Context, input *Article) (CONCRETE_RECORD_BOX, error) {
 return CONCRETE_RECORD_BOX{Value: input}, nil
}
` + writebackTraceAssertions + `
func TestNativeRecordHTTP(t *testing.T) {
 db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _, statement := range []string{
  "CREATE TABLE articles(id bigint PRIMARY KEY, author_id bigint NOT NULL); INSERT INTO articles VALUES (1,4),(2,7)",
  "CREATE TABLE authors(id bigint PRIMARY KEY, publisher_id bigint NOT NULL); INSERT INTO authors VALUES (4,9),(7,10)",
  "CREATE TABLE publishers(id bigint PRIMARY KEY, name text NOT NULL); INSERT INTO publishers VALUES (9,'North'),(10,'South')",
 } {
  if _, err := pg.Exec(t.Context(), db, statement); err != nil { t.Fatal(err) }
 }
 app := NewFromDB(db)
 app.Resolver = nativeRecordResolver{}
 app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }

 for _, test := range []struct {
  name, data string
  publisher bool
 }{
  {"nativeRecordInput", "\"North\"", true},
  {"nativeRecordInputPointer", "\"North\"", true},
  {"nativeRecordNestedInput", "\"North\"", true},
  {"nativeRecordOutput", "\"North\"", true},
  {"nativeRecordNestedOutput", "\"North\"", true},
  {"nativeRecordBothDirections", "\"North\"", true},
  {"nativeRecordValueCopy", "\"North\"", true},
  {"nativeRecordSharedChild", "\"South\"", true},
  {"nativeRecordUnwrappedValue", "\"missing\"", false},
  {"nativeRecordFromQuery", "\"North\"", true},
  {"nativeRecordListFromQuery", "\"North\"", true},
  {"nativeRecordListFromQueryID", "1", false},
  {"nativeRecordPointerCopy", "\"North\"", true},
  {"nativeRecordGenericInput", "\"North\"", true},
  {"nativeRecordGenericOutput", "\"North\"", true},
  {"nativeRecordDirectID", "1", false},
  {"nativeRecordNativeID", "1", false},
 } {
  t.Run(test.name, func(t *testing.T) {
   trace := &writebackTrace{}
   req := httptest.NewRequest("POST", "/luvia", strings.NewReader("{\"$api\":\""+test.name+"\"}"))
   req = req.WithContext(lux.WithDatabaseTraceSink(t.Context(), trace))
   req.Header.Set("Content-Type", "application/json")
   res := httptest.NewRecorder()
   router.ServeHTTP(res, req)
   trace.mu.Lock()
   sql := append([]string(nil), trace.statements...)
   trace.mu.Unlock()

   var result struct{ Data json.RawMessage }
   err := json.Unmarshal(res.Body.Bytes(), &result)
   t.Logf("HTTP %d %s; SQL %q", res.Code, res.Body, sql)
   if err != nil || res.Code != 200 || string(result.Data) != test.data {
    t.Errorf("expected HTTP 200 containing %s, got %d %s (%v)", test.data, res.Code, res.Body, err)
   }
   publisher := false
   for _, statement := range sql {
    if strings.Contains(statement, "FROM \"publishers\"") && strings.Contains(statement, "\"name\"") {
     publisher = true
    }
   }
   if publisher != test.publisher {
    t.Errorf("expected publisher name SQL %t, got %q", test.publisher, sql)
   }
   var wantedTables []string
   switch test.name {
   case "nativeRecordListFromQuery":
    wantedTables = []string{"articles", "authors", "publishers"}
   case "nativeRecordListFromQueryID":
    wantedTables = []string{"articles"}
   }
   if len(wantedTables) != 0 {
    if len(sql) != len(wantedTables) {
     t.Fatalf("expected %d SELECTs, got %q", len(wantedTables), sql)
    }
    for index, table := range wantedTables {
     if !strings.Contains(sql[index], "FROM \"" + table + "\"") {
      t.Errorf("query %d should read %s, got %q", index, table, sql[index])
     }
    }
   }
   if test.name == "nativeRecordDirectID" && (len(sql) != 1 || !strings.HasPrefix(sql[0], "SELECT \"id\" FROM \"articles\"")) {
    t.Errorf("expected the direct ID query to read only ID, got %q", sql)
   }
  })
 }
}
`
