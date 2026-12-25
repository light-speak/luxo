package codegen

import "testing"

const writebackClientModels = `
model Publisher @noTime { id: Int @id name: String }
model Author @noTime { id: Int @id publisherId: Int publisher: Publisher? @by(publisherId -> id) }
model Article @noTime { id: Int @id authorId: Int author: Author? @by(authorId -> id) }
model Holder @noTime { id: Int @id article: Article? @by(id -> id) }
type Pair { left: Article? right: Article? }
fn populate(holder: Holder): Boolean {
  holder.article = Article.where(id: holder.id).first()
  return true
}
fn fill(left: Holder, right: Holder) {
  populate(left)
  populate(right)
}
fn attach(holder: Holder, item: Article?) { holder.article = item }
fn fromLoader(holder: Holder) { holder.article = Article.load(holder.id) }
api loaded(): Article? {
  val holder = Holder { id: 2, article: null }
  fromLoader(holder)
  return holder.article
}
api loadedArgument(): Article? {
  val holder = Holder { id: 1, article: null }
  attach(holder, Article.load(holder.id))
  return holder.article
}
api staticLoader(): String {
  val holder = Holder { id: 1, article: null }
  fromLoader(holder)
  val item = holder.article ?: throw error.NotFound
  val author = item.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  return publisher.name
}
api byPublisher(): Article? {
  val holder = Holder { id: 2, article: null }
  populate(holder)
  val item = holder.article ?: throw error.NotFound
  val author = item.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  if publisher.name == "South" { return item }
  return null
}
fn forward(holder: Holder, again: Boolean = true): Boolean {
  if again { return forward(holder: holder, again: false) }
  return populate(holder)
}
api viaForward(): Article? {
  val holder = Holder { id: 1, article: null }
  if forward(holder) { return holder.article }
  return null
}
api unselected(): Int {
  val holder = Holder { id: 2, article: null }
  populate(holder)
  val item = holder.article ?: throw error.NotFound
  return item.id
}
api internalName(): String {
  val holder = Holder { id: 2, article: null }
  populate(holder)
  val article = holder.article ?: throw error.NotFound
  val author = article.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  return publisher.name
}
api writeAgain(): Article? {
  val holder = Holder { id: 2, article: null }
  populate(holder)
  attach(holder, holder.article)
  return holder.article
}
api checkedItem(): Article? {
  val holder = Holder { id: 1, article: null }
  populate(holder)
  val item = holder.article ?: throw error.NotFound
  if item.id == 1 { return item }
  return null
}
api single(): Article? {
  val holder = Holder { id: 1, article: null }
  if populate(holder) { return holder.article }
  return null
}
api assigned(): Article? {
  val holder = Holder { id: 1, article: null }
  attach(holder, Article.where(id: 1).first())
  return holder.article
}
api paired(): Pair {
  val a = Holder { id: 1, article: null }
  val b = Holder { id: 2, article: null }
  fill(a, b)
  return Pair { left: a.article, right: b.article }
}
api changed(): Article? {
  val holder = Holder { id: 1, article: null }
  populate(holder)
  val item = holder.article ?: throw error.NotFound
  item.author = null
  return item
}
`

// A stored query can also be reached by ordinary callers of the same helper.
const writebackSharedQueries = `
model Draft @noTime {
  id: Int @id
  title: String
  approved: Boolean @hidden
  revision: Int @internal
  authorId: Int
  author: Author? @by(authorId -> id)
}
model DraftBox @noTime { id: Int @id draft: Draft? @by(id -> id) }
fn loadDraft(box: DraftBox) { box.draft = Draft.where(id: box.id).first() }
api canPublish(): Boolean {
  val box = DraftBox { id: 1, draft: null }
  loadDraft(box)
  val item = box.draft ?: throw error.NotFound
  return item.approved && item.revision == 7
}
api draftPreview(): Draft? {
  val box = DraftBox { id: 1, draft: null }
  loadDraft(box)
  return box.draft
}
fn readDraft(box: DraftBox): Draft { return Draft.find(id: box.id) }
fn assignDraft(box: DraftBox) { box.draft = readDraft(box) }
fn readById(id: Int): Draft { return readDraft(DraftBox { id: id, draft: null }) }
api assignedDraft(): Draft? {
  val box = DraftBox { id: 1, draft: null }
  assignDraft(box)
  return box.draft
}
api draftTitle(): String {
  val box = DraftBox { id: 1, draft: null }
  val item = readDraft(box)
  return item.title
}
api draftById(): Draft { return readById(1) }
api appendTitle(): String {
  val box = DraftBox { id: 1, draft: null }
  val item = readDraft(box)
  item.title = item.title + "!"
  item.save()
  return item.title
}
`

const writebackCheckedQueries = `
fn checkedDraft(box: DraftBox): Draft {
  val row = Draft.find(id: box.id)
  if row.revision < 1 { throw error.NotFound }
  return row
}
fn storeChecked(box: DraftBox) { box.draft = checkedDraft(box) }
api storedChecked(): Draft? {
  val box = DraftBox { id: 1, draft: null }
  storeChecked(box)
  return box.draft
}
api directChecked(): String {
  val row = checkedDraft(DraftBox { id: 1, draft: null })
  return row.title
}
`

func TestProjectionWritebackKeepsDirectQueryReturnSelection(t *testing.T) {
	input := analyzePermissionFixture(t, writebackClientModels+writebackSharedQueries)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	writebacks := analyzeQueryWritebacks(input, models, functions)
	if writebacks.calls != nil || len(writebacks.sites) != 0 {
		t.Fatal("writeback analysis retained per-entry call state")
	}
	if len(writebacks.inputs[functions["readDraft"]]) != 0 || len(writebacks.inputs[functions["assignDraft"]]) != 1 {
		t.Fatal("the writer should pass its projection through the reader's normal return selection")
	}
}

func TestGeneratedQueryWritebackClientFields(t *testing.T) {
	runGeneratedFixture(t, writebackClientModels+writebackSharedQueries+writebackCheckedQueries, writebackClientAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Publisher": {"id": 1, "name": 2},
		"Author":    {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":   {"id": 1, "authorId": 2, "author": 3},
		"Holder":    {"id": 1, "article": 2},
		"Pair":      {"left": 1, "right": 2},
		"Draft":     {"id": 1, "title": 2, "approved": 3, "revision": 4, "authorId": 5, "author": 6},
		"DraftBox":  {"id": 1, "draft": 2},
	}})
}

const writebackClientAssertions = `package generated

import (
 "bytes"
 "context"
 "encoding/json"
 "fmt"
 "net/http/httptest"
 "strings"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

` + queryTraceAssertions + `
func TestCallerSelection(t *testing.T) {
 ctx := t.Context()
 db,err := pg.NewDB(ctx,fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _,statement := range []string{
  "CREATE TABLE articles(id bigint PRIMARY KEY, author_id bigint); INSERT INTO articles VALUES (1,4),(2,7)",
  "CREATE TABLE drafts(id bigint PRIMARY KEY, title text, approved boolean, revision bigint, author_id bigint); INSERT INTO drafts VALUES (1,'Article',true,7,4)",
  "CREATE TABLE authors(id bigint PRIMARY KEY, publisher_id bigint); INSERT INTO authors VALUES (4,9),(7,10)",
  "CREATE TABLE publishers(id bigint PRIMARY KEY, name text); INSERT INTO publishers VALUES (9,'North'),(10,'South')",
 } {
  if _,err := pg.Exec(ctx,db,statement);err != nil { t.Fatal(err) }
 }
 router := api.NewRouter()
 app := NewFromDB(db)
 app.SetLoaders(NewDefaultLoaders(app,dataloader.DefaultConfig()))
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router,app); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 for _,test := range []struct{name, fields, expected string; reads int}{
  {"single", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"single", "id", ` + "`" + `{"id":1}` + "`" + `, 1},
  {"viaForward", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"unselected", "", "2", 1},
  {"canPublish", "", "true", 1},
  {"storedChecked", "id", ` + "`" + `{"id":1}` + "`" + `, 1},
  {"directChecked", "", ` + "`" + `"Article"` + "`" + `, 1},
  {"draftPreview", "id", ` + "`" + `{"id":1}` + "`" + `, 1},
  {"assignedDraft", "id", ` + "`" + `{"id":1}` + "`" + `, 1},
  {"assignedDraft", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"draftById", "title", ` + "`" + `{"title":"Article"}` + "`" + `, 1},
  {"draftById", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"draftTitle", "", ` + "`" + `"Article"` + "`" + `, 1},
  {"appendTitle", "", ` + "`" + `"Article!"` + "`" + `, 1},
  {"internalName", "", ` + "`" + `"South"` + "`" + `, 3},
  {"loaded", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"South"}}}` + "`" + `, 3},
  {"loaded", "id", ` + "`" + `{"id":2}` + "`" + `, 1},
  {"loadedArgument", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"staticLoader", "", ` + "`" + `"North"` + "`" + `, 3},
  {"byPublisher", "id", ` + "`" + `{"id":2}` + "`" + `, 3},
  {"byPublisher", "authorId", ` + "`" + `{"authorId":7}` + "`" + `, 3},
  {"writeAgain", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"South"}}}` + "`" + `, 3},
  {"checkedItem", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"assigned", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 3},
  {"paired", "left{id},right{author{publisher{name}}}", ` + "`" + `{"left":{"id":1},"right":{"author":{"publisher":{"name":"South"}}}}` + "`" + `, 4},
  {"paired", "left{author{publisher{name}}},right{id}", ` + "`" + `{"left":{"author":{"publisher":{"name":"North"}}},"right":{"id":2}}` + "`" + `, 4},
  {"changed", "author{publisher{name}}", ` + "`" + `{"author":null}` + "`" + `, 0},
 } {
  t.Run(test.name+"/"+test.fields,func(t *testing.T){
   sink := &genericFunctionTrace{}
   body,err:=json.Marshal(map[string]string{"$api":test.name,"$select":test.fields})
   if err != nil { t.Fatal(err) }
   req:=httptest.NewRequest("POST","/luvia",bytes.NewReader(body)).WithContext(lux.WithDatabaseTraceSink(ctx,sink))
   req.Header.Set("Content-Type","application/json")
   res:=httptest.NewRecorder()
   router.ServeHTTP(res,req)
   var result struct{Data json.RawMessage}
   if err:=json.Unmarshal(res.Body.Bytes(),&result);err!=nil||res.Code!=200||string(result.Data)!=test.expected {
    t.Fatalf("HTTP %d %s (%v), SQL %s",res.Code,res.Body.String(),err,strings.Join(sink.statements," | "))
   }
   if test.reads != 0 && len(sink.statements)!=test.reads {t.Fatal(fmt.Sprintf("expected %d reads, got %v",test.reads,sink.statements))}
   switch test.name {
   case "draftPreview","assignedDraft","draftById","draftTitle":
    if strings.Contains(sink.statements[0],"approved") || strings.Contains(sink.statements[0],"revision") {
     t.Fatalf("unrelated caller read private fields: %v",sink.statements)
    }
   case "appendTitle":
    saved,err:=pg.QueryRow(ctx,db,scanDraft,"SELECT title,approved,revision,author_id FROM drafts WHERE id=1")
    if err!=nil || saved==nil || saved.Title!="Article!" || !saved.Approved || saved.Revision!=7 || saved.AuthorId!=4 {
     t.Fatalf("unexpected stored draft after save: %+v (%v)",saved,err)
    }
   }
  })
 }
}
`

func BenchmarkRecursiveWritebackProjection(b *testing.B) {
	benchmarkWritebackProjection(b, recursiveWritebackSource)
}

func TestProjectionWritebackWithFreshRecursiveTargets(t *testing.T) {
	input := analyzePermissionFixture(t, writebackClientModels+`
fn nextHolder(holder: Holder, remaining: Int): Boolean {
  if remaining > 0 {
    return nextHolder(Holder { id: holder.id, article: null }, remaining - 1)
  }
  return populate(holder)
}
api bounded(): Article? {
  val holder = Holder { id: 3, article: null }
  nextHolder(holder, 0)
  return holder.article
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	w := analyzeQueryWritebacks(input, models, functions)
	if len(w.inputs[functions["nextHolder"]]) != 1 || w.calls != nil {
		t.Fatal("a fresh destination per call should still use one finite projection")
	}
}

func TestGeneratedRecursiveQueryWriteback(t *testing.T) {
	runGeneratedFixture(t, recursiveWritebackSource, recursiveWritebackAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Author":    {"id": 1, "name": 2, "teamId": 3, "team": 4},
		"Draft":     {"id": 1, "title": 2, "authorId": 3, "author": 4},
		"DraftBox":  {"id": 1, "draft": 2, "nextId": 3, "next": 4},
		"DraftPair": {"left": 1, "right": 2},
		"Team":      {"id": 1, "name": 2},
	}})
}

const recursiveWritebackSource = `
model Team @noTime { id: Int @id name: String }
model Author @noTime { id: Int @id name: String teamId: Int team: Team? @by(teamId -> id) }
model Draft @noTime { id: Int @id title: String authorId: Int author: Author? @by(authorId -> id) }
model DraftBox @noTime {
  id: Int @id
  draft: Draft? @by(id -> id)
  nextId: Int?
  next: DraftBox? @by(nextId -> id)
}
type DraftPair { left: Draft? right: Draft? }

fn storeDraft(box: DraftBox): Boolean {
  box.draft = Draft.find(box.id)
  return true
}
fn uncalledHelper(box: DraftBox): Boolean { return storeDraft(box) }
fn directDraft(box: DraftBox, again: Boolean): Boolean {
  if again { return directDraft(box, false) }
  return storeDraft(box)
}
fn forwardDraft(box: DraftBox, again: Boolean): Boolean {
  if again { return relayDraft(box) }
  return storeDraft(box)
}
fn relayDraft(box: DraftBox): Boolean { return forwardDraft(box, false) }
fn forwardPair(first: DraftBox, second: DraftBox, again: Boolean): Boolean {
  if again { return relayPair(second, first) }
  storeDraft(first)
  return storeDraft(second)
}
fn relayPair(second: DraftBox, first: DraftBox): Boolean { return forwardPair(first, second, false) }
fn swapPair(first: DraftBox, second: DraftBox, again: Boolean): Boolean {
  if again { return swapRelay(first, second) }
  storeDraft(first)
  return storeDraft(second)
}
fn swapRelay(left: DraftBox, right: DraftBox): Boolean {
  return swapPair(second: left, first: right, again: false)
}
fn fillOne(first: DraftBox, second: DraftBox, again: Boolean): Boolean {
  if again { return fillOne(second, first, false) }
  return storeDraft(first)
}
fn rotate(first: DraftBox, second: DraftBox, third: DraftBox, turns: Int): Boolean {
  if turns > 0 { return rotate(second, third, first, turns - 1) }
  return storeDraft(first)
}
fn fillChain(box: DraftBox, remaining: Int): Boolean {
  if remaining > 0 {
    val next = box.next ?: throw error.NotFound
    return fillChain(next, remaining - 1)
  }
  box.draft = Draft.find(box.id)
  return true
}

api recursivePreview(): Draft? {
  val box = DraftBox { id: 2, draft: null }
  forwardDraft(box, true)
  return box.draft
}
api saveDirectDraft(): String {
  val box = DraftBox { id: 1, draft: null }
  directDraft(box, true)
  val draft = box.draft ?: throw error.NotFound
  draft.title = draft.title + "!"
  draft.save()
  return draft.title
}
api saveForwardedDraft(): String {
  val box = DraftBox { id: 2, draft: null }
  forwardDraft(box, true)
  val draft = box.draft ?: throw error.NotFound
  draft.title = draft.title + "!"
  draft.save()
  return draft.title
}
api recursiveLoopPair(): DraftPair {
  val first = DraftBox { id: 3, draft: null }
  val second = DraftBox { id: 4, draft: null }
  for step in 1..2 {
    if step == 1 { forwardPair(first, second, true) }
    if step == 2 { forwardPair(second, first, true) }
  }
  return DraftPair { left: first.draft, right: second.draft }
}
api recursiveSwapPair(): DraftPair {
  val first = DraftBox { id: 3, draft: null }
  val second = DraftBox { id: 4, draft: null }
  swapPair(first, second, true)
  return DraftPair { left: first.draft, right: second.draft }
}
api recursiveSingleTarget(): String {
  val first = DraftBox { id: 3, draft: null }
  val second = DraftBox { id: 4, draft: null }
  fillOne(first, second, true)
  val draft = second.draft ?: throw error.NotFound
  draft.title = draft.title + "!"
  draft.save()
  return draft.title
}
api recursiveRotation(): Draft? {
  val first = DraftBox { id: 1, draft: null }
  val second = DraftBox { id: 2, draft: null }
  val third = DraftBox { id: 3, draft: null }
  rotate(first, second, third, 2)
  return third.draft
}
api recursiveShallowChain(): String {
  val last = DraftBox { id: 3, draft: null }
  val middle = DraftBox { id: 2, nextId: 3, next: last }
  val first = DraftBox { id: 1, nextId: 2, next: middle }
  fillChain(first, 2)
  return last.draft?.author?.team?.name ?: "missing"
}
api recursiveDeepChain(): String {
  val last = DraftBox { id: 6, draft: null }
  val fifth = DraftBox { id: 5, nextId: 6, next: last }
  val fourth = DraftBox { id: 4, nextId: 5, next: fifth }
  val third = DraftBox { id: 3, nextId: 4, next: fourth }
  val second = DraftBox { id: 2, nextId: 3, next: third }
  val first = DraftBox { id: 1, nextId: 2, next: second }
  fillChain(first, 5)
  return last.draft?.author?.team?.name ?: "missing"
}
`

const recursiveWritebackAssertions = `package generated

import (
 "bytes"
 "encoding/json"
 "net/http/httptest"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestRecursiveWriteback(t *testing.T) {
 ctx := t.Context()
 db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _, statement := range []string{
  "CREATE TABLE teams(id bigint PRIMARY KEY, name text NOT NULL); INSERT INTO teams VALUES (21,'Editorial'),(22,'Review')",
  "CREATE TABLE authors(id bigint PRIMARY KEY, name text NOT NULL, team_id bigint NOT NULL); INSERT INTO authors VALUES (11,'North',21),(12,'South',22)",
  "CREATE TABLE drafts(id bigint PRIMARY KEY, title text NOT NULL, author_id bigint NOT NULL); INSERT INTO drafts VALUES (1,'Direct',11),(2,'Forwarded',12),(3,'First',11),(4,'Second',12),(6,'Last',12)",
 } {
  if _, err := pg.Exec(ctx, db, statement); err != nil { t.Fatal(err) }
 }
 app := NewFromDB(db)
 app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 for _, sample := range []struct {
  name, fields, expected string
  savedID, authorID int64
  savedTitle string
 }{
  {name: "recursivePreview", fields: "title,author{name}", expected: "{\"title\":\"Forwarded\",\"author\":{\"name\":\"South\"}}"},
  {name: "saveDirectDraft", expected: "\"Direct!\"", savedID: 1, authorID: 11, savedTitle: "Direct!"},
  {name: "saveForwardedDraft", expected: "\"Forwarded!\"", savedID: 2, authorID: 12, savedTitle: "Forwarded!"},
  {name: "recursiveLoopPair", fields: "left{title},right{authorId}", expected: "{\"left\":{\"title\":\"First\"},\"right\":{\"authorId\":12}}"},
  {name: "recursiveLoopPair", fields: "left{authorId},right{title}", expected: "{\"left\":{\"authorId\":11},\"right\":{\"title\":\"Second\"}}"},
  {name: "recursiveSwapPair", fields: "left{title},right{authorId}", expected: "{\"left\":{\"title\":\"First\"},\"right\":{\"authorId\":12}}"},
  {name: "recursiveSwapPair", fields: "left{author{name}},right{title}", expected: "{\"left\":{\"author\":{\"name\":\"North\"}},\"right\":{\"title\":\"Second\"}}"},
  {name: "recursiveSingleTarget", expected: "\"Second!\"", savedID: 4, authorID: 12, savedTitle: "Second!"},
  {name: "recursiveRotation", fields: "title,author{name}", expected: "{\"title\":\"First\",\"author\":{\"name\":\"North\"}}"},
  {name: "recursiveShallowChain", expected: "\"Editorial\""},
  {name: "recursiveDeepChain", expected: "\"Review\""},
 } {
  t.Run(sample.name+"/"+sample.fields, func(t *testing.T) {
   body, err := json.Marshal(map[string]string{"$api": sample.name, "$select": sample.fields})
   if err != nil { t.Fatal(err) }
   request := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body)).WithContext(ctx)
   request.Header.Set("Content-Type", "application/json")
   response := httptest.NewRecorder()
   router.ServeHTTP(response, request)
   if sample.savedID != 0 {
    row, err := pg.QueryRow(ctx, db, scanDraft, "SELECT title, author_id FROM drafts WHERE id = $1", sample.savedID)
    if err != nil || row == nil || row.Title != sample.savedTitle || row.AuthorId != sample.authorID {
     t.Errorf("unexpected stored draft after save: %+v (%v)", row, err)
    }
   }
   var envelope struct{ Data json.RawMessage }
   if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != 200 || string(envelope.Data) != sample.expected {
    t.Fatalf("HTTP %d %s (%v), expected %s", response.Code, response.Body.String(), err, sample.expected)
   }
  })
 }
}
`
