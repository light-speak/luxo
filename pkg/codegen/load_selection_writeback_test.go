package codegen

import (
	"fmt"
	"strings"
	"testing"
)

const writebackArticleModels = `
model Publisher @noTime { id: Int @id name: String }
model Author @noTime { id: Int @id publisherId: Int publisher: Publisher? @by(publisherId -> id) }
model Article @noTime { id: Int @id authorId: Int author: Author? @by(authorId -> id) }
`

const writebackHolderModels = writebackArticleModels + `
model Holder @noTime { id: Int @id article: Article? @by(id -> id) }
`

const writebackClientModels = writebackArticleModels + `
model Holder @noTime { id: Int @id article: Article? @by(id -> id) other: Article? @by(id -> id) }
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

const writebackScopeQueries = `
model Gate @noTime {
  id: Int @id
  scope chosen = where(id: selectedAuthorId())
  scope byFind = where(id: getArticleAuthor(Article.find(id: 1)))
  scope direct = where(id: Article.find(id: 1).author?.id ?: 0)
  scope byLoad = where(id: getArticleAuthor(Article.load(1)))
  scope combined = where(id: getArticleAuthor(Article.load(1))).where(id: Article.find(id: 1).author?.id ?: 0)
}
fn getArticleAuthor(item: Article?): Int {
  val holder = Holder { id: 1, article: null }
  attach(holder, item)
  val article = holder.article ?: throw error.NotFound
  val author = article.author ?: throw error.NotFound
  return author.id
}
api scopeFind(): Int @scope(byFind) { return Gate.count() }
api existsGate(): Boolean @scope(byFind)
api scopeFindDirect(): Int @scope(direct) { return Gate.count() }
api scopeCombined(): Int @scope(combined) { return Gate.count() }
api scopeLoad(): Int @scope(byLoad) { return Gate.count() }
fn selectedAuthorId(): Int {
  val holder = Holder { id: 1, article: null }
  populate(holder)
  val article = holder.article ?: throw error.NotFound
  return article.authorId
}
api chosenGates(): Int @scope(chosen) { return Gate.count() }
api countGates(): Int @scope(chosen)
`

const writebackSignalQueries = `
fn populateThenSignal(signal: Channel<Int>, holder: Holder): Int {
  populate(holder)
  signal <- 1
  return 1
}
fn observeAfterSignal(signal: Channel<Int>, holder: Holder): Article {
  val _ = <-signal
  return holder.article ?: throw error.NotFound
}
fn readAfterSignal(signal: Channel<Int>, holder: Holder): Int {
  val article = observeAfterSignal(signal, holder)
  return article.authorId
}
fn readOptionalAfterSignal(signal: Channel<Int>, holder: Holder): Int {
  val _ = <-signal
  val article = holder.article
  if article != null { return article.authorId }
  return 0
}
fn transferThenSignal(signal: Channel<Int>, holder: Holder, prior: Article?): Int {
  holder.article = prior
  signal <- 1
  return 1
}
fn publisherAfterSignal(signal: Channel<Int>, holder: Holder): String {
  val item = observeAfterSignal(signal, holder)
  val author = item.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  return publisher.name
}
fn forwardAfterSignal(ready: Channel<Int>, origin: Holder): String {
  val _ = <-ready
  val holder = Holder { id: 1, article: null }
  val signal: Channel<Int> = Channel(0)
  val (name, sent) = await { publisherAfterSignal(signal, holder) transferThenSignal(signal, holder, origin.article) }
  if sent == 1 { return name }
  return ""
}
fn copyOnSignal(ready: Channel<Int>, done: Channel<Int>, fromHolder: Holder, toHolder: Holder): Int {
  val _ = <-ready
  toHolder.article = fromHolder.article
  done <- 1
  return 1
}
api chainedHandoff(): String {
  val a = Holder { id: 1, article: null }
  val b = Holder { id: 2, article: null }
  val c = Holder { id: 3, article: null }
  val first: Channel<Int> = Channel(0)
  val second: Channel<Int> = Channel(0)
  val third: Channel<Int> = Channel(0)
  val (name, last, middle, sent) = await {
    publisherAfterSignal(third, c)
    copyOnSignal(second, third, b, c)
    copyOnSignal(first, second, a, b)
    populateThenSignal(first, a)
  }
  if last + middle + sent == 3 { return name }
  return ""
}
fn takeNested(holder: Holder): Article {
  val gate: Channel<Int> = Channel(0)
  val (seen, sent) = await { observeAfterSignal(gate, holder) populateThenSignal(gate, holder) }
  if sent == 1 { return seen }
  throw error.NotFound
}
fn stagedHandoff(): String {
  return stagedFor(Holder { id: 1, article: null })
}
fn stagedFor(before: Holder): String {
  val gate: Channel<Int> = Channel(0)
  val (name, sent) = await { publisherAfterSignal(gate, before) populateThenSignal(gate, before) }
  val later = Holder { id: 2, article: null }
  populate(later)
  val item = later.article ?: throw error.NotFound
  before.article = item
  if sent == 1 && item.id == 2 { return name }
  return ""
}
api stages(): String {
  val (name, number) = await { stagedHandoff() 1 }
  if number == 1 { return name }
  return ""
}
api outerStages(): String {
  val before = Holder { id: 1, article: null }
  val unrelated = Holder { id: 2, article: null }
  val (name, number) = await { stagedFor(before) unrelated.id }
  if number == 2 { return name }
  return ""
}
api separateHandoffs(): String {
  val a = Holder { id: 1, article: null }
  val b = Holder { id: 2, article: null }
  val (first, second) = await { takeNested(a) takeNested(b) }
  if first.id != 1 { throw error.NotFound }
  val author = second.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  return publisher.name
}
api nestedHandoff(): String {
  val holder = Holder { id: 1, article: null }
  val ready: Channel<Int> = Channel(0)
  val (name, sent) = await { forwardAfterSignal(ready, holder) populateThenSignal(ready, holder) }
  if sent == 1 { return name }
  return ""
}
api repeatedHandoff(): Int {
  val outside = Holder { id: 1, article: null }
  var total = 0
  for n in [1, 2] {
    val prior = outside.article
    val holder = Holder { id: n, article: null }
    val signal: Channel<Int> = Channel(0)
    val (seen, sent) = await { readOptionalAfterSignal(signal, holder) transferThenSignal(signal, holder, prior) }
    total += seen + sent - 1
    populate(outside)
  }
  return total
}
fn relayAfterSignal(signal: Channel<Int>, out: Channel<Int>, holder: Holder): Int {
  val value = readAfterSignal(signal, holder)
  out <- value
  return value
}
api handoffStatement(): Int {
  val holder = Holder { id: 1, article: null }
  val signal: Channel<Int> = Channel(0)
  val out: Channel<Int> = Channel(1)
  await {
    val _ = relayAfterSignal(signal, out, holder)
    val _ = populateThenSignal(signal, holder)
  }
  val article = holder.article ?: throw error.NotFound
  val seen = <-out
  return seen + article.id - 1
}
api handoff(): Int {
  val holder = Holder { id: 1, article: null }
  val signal: Channel<Int> = Channel(0)
  val (seen, sent) = await { readAfterSignal(signal, holder) populateThenSignal(signal, holder) }
  val article = holder.article ?: throw error.NotFound
  return seen + sent - article.id
}
api handoffArticle(): Article? {
  val holder = Holder { id: 2, article: null }
  val alias = holder
  val signal: Channel<Int> = Channel(1)
  val (seen, sent) = await { observeAfterSignal(signal, alias) populateThenSignal(signal, holder) }
  if sent == 1 { return seen }
  return null
}
`

const writebackStageObservers = `
fn forwardTwice(ready: Channel<Int>, origin: Holder): String {
  val _ = <-ready
  val inner = Holder { id: 2, article: null }
  val sink = Holder { id: 3, article: null }
  val first: Channel<Int> = Channel(0)
  val second: Channel<Int> = Channel(0)
  val (name, middle, sent) = await {
    publisherAfterSignal(second, sink)
    copyOnSignal(first, second, inner, sink)
    transferThenSignal(first, inner, origin.article)
  }
  if middle + sent == 2 { return name }
  return ""
}
api nestedPair(): String {
  val source = Holder { id: 1, article: null }
  val ready: Channel<Int> = Channel(0)
  val (name, sent) = await { forwardTwice(ready, source) populateThenSignal(ready, source) }
  if sent == 1 { return name }
  return ""
}
api observeOuterId(): String {
  val before = Holder { id: 1, article: null }
  val (name, number) = await { stagedFor(before) before.id }
  if number == 1 { return name }
  return ""
}
fn holderNumber(value: Holder): Int {
  return value.id
}
api observeOuterAlias(): String {
  val before = Holder { id: 1, article: null }
  val alias = before
  val (number, name) = await { holderNumber(alias) stagedFor(before) }
  if number == 1 { return name }
  return ""
}
` + writebackTouchOther + `api observeOuterWriter(): String {
  val before = Holder { id: 1, article: null }
  val alias = before
  val (name, touched) = await { stagedFor(before) touchOther(alias) }
  if touched == 1 { return name }
  return ""
}
api observeOuterStatement(): Int {
  val before = Holder { id: 1, article: null }
  await {
    val _ = stagedFor(before)
    val _ = touchOther(before)
  }
  return before.article?.id ?: 0
}
fn readSiblingThenReplace(ready: Channel<Int>, before: Holder): String {
  val _ = <-ready
  val inner = Holder { id: 1, article: null }
  val signal: Channel<Int> = Channel(0)
  val (name, sent) = await { publisherAfterSignal(signal, inner) transferThenSignal(signal, inner, before.article) }
  val later = Holder { id: 2, article: null }
  populate(later)
  val item = later.article ?: throw error.NotFound
  before.article = item
  if sent == 1 && item.id == 2 { return name }
  return ""
}
api observeSiblingWriter(): String {
  val before = Holder { id: 1, article: null }
  val alias = before
  val ready: Channel<Int> = Channel(0)
  val (name, sent) = await { readSiblingThenReplace(ready, before) populateThenSignal(ready, alias) }
  if sent == 1 { return name }
  return ""
}
fn runNestedStage(before: Holder): String {
  val (name, touched) = await { stagedFor(before) touchOther(before) }
  if touched == 1 { return name }
  return ""
}
fn touchOutside(before: Holder, outside: Holder): Int {
  outside.other = null
  return before.id
}
api observeNestedWriter(): String {
  val before = Holder { id: 1, article: null }
  val outside = Holder { id: 2, article: null }
  val (name, touched) = await { runNestedStage(before) touchOutside(before, outside) }
  if touched == 1 { return name }
  return ""
}
fn readLoopHandoff(ready: Channel<Int>, origin: Holder, carried: Holder): String {
  val _ = <-ready
  var name = ""
  for step in [1, 2] {
    if step == 2 { name = carried.article?.author?.publisher?.name ?: "missing" }
    carried.article = origin.article
  }
  return name
}
api observeLoopHandoff(): String {
  val origin = Holder { id: 1, article: null }
  val carried = Holder { id: 2, article: null }
  val ready: Channel<Int> = Channel(0)
  val (name, sent) = await { readLoopHandoff(ready, origin, carried) populateThenSignal(ready, origin) }
  if sent == 1 { return name }
  return ""
}
`

const writebackTouchOther = `fn touchOther(holder: Holder): Int {
  holder.other = null
  return 1
}
`

const writebackJoinedQueries = `
fn publishBeforeRebind(before: Holder, output: Channel<String>): Int {
  val gate: Channel<Int> = Channel(0)
  val (name, sent) = await { publisherAfterSignal(gate, before) populateThenSignal(gate, before) }
  output <- name
  return sent
}
fn runAwaitRebind(input: Holder): String {
  var before = input
  val output: Channel<String> = Channel(1)
  await {
    val _ = publishBeforeRebind(before, output)
    val later = Holder { id: 2, article: null }
    val _ = populate(later)
    before = later
  }
  val item = before.article ?: throw error.NotFound
  val name = <-output
  if item.id == 2 { return name }
  return ""
}
api observeConditionalRebind(): String {
  var before = Holder { id: 1, article: null }
  val output: Channel<String> = Channel(1)
  await {
    val _ = publishBeforeRebind(before, output)
    val later = Holder { id: 2, article: null }
    val _ = populate(later)
    if later.id == 2 { before = later }
  }
  val item = before.article ?: throw error.NotFound
  val name = <-output
  if item.id == 2 { return name }
  return ""
}
api observeFieldAfterJoin(): String {
  val before = Holder { id: 1, article: null }
  val output: Channel<String> = Channel(1)
  await {
    val _ = publishBeforeRebind(before, output)
    val later = Holder { id: 2, article: null }
    val _ = populate(later)
    before.article = later.article
  }
  val item = before.article ?: throw error.NotFound
  val name = <-output
  if item.id == 2 { return name }
  return ""
}
api observeJoinedTuple(): String {
  val before = Holder { id: 1, article: null }
  val output: Channel<String> = Channel(1)
  val (sent, item) = await {
    publishBeforeRebind(before, output)
    val later = Holder { id: 2, article: null }
    val _ = populate(later)
    before.article = later.article
    later.article ?: throw error.NotFound
  }
  val name = <-output
  if sent == 1 && item.id == 2 { return name }
  return ""
}
api observeAwaitRebind(): String {
  return runAwaitRebind(Holder { id: 1, article: null })
}
api observeNestedAwaitRebind(): String {
  val before = Holder { id: 1, article: null }
  val (name, touched) = await { runAwaitRebind(before) touchOther(before) }
  if touched == 1 { return name }
  return ""
}
api observeAwaitLocal(): String {
  val ready: Channel<Int> = Channel(0)
  var name = ""
  await {
    val before = Holder { id: 1, article: null }
    val observed = publisherAfterSignal(ready, before)
    val _ = populateThenSignal(ready, before)
    name = observed
  }
  return name
}
api observeAwaitLocalTuple(): String {
  val ready: Channel<Int> = Channel(0)
  val (entered, seen, sent) = await {
    val before = Holder { id: 1, article: null }
    before.id
    publisherAfterSignal(ready, before)
    populateThenSignal(ready, before)
  }
  if entered == sent { return seen }
  return ""
}
fn chooseAfter(token: Int, holder: Holder): Article {
  if token != 1 { throw error.Conflict }
  return holder.article ?: throw error.NotFound
}
api observeAwaitLexical(): String {
  val before = Holder { id: 1, article: null }
  populate(before)
  val (item, id, alt) = await {
    val token = 1
    chooseAfter(token, before)
    val before = Holder { id: 2, article: null }
    7
    before.id
  }
  val author = item.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  if id == 7 && alt == 2 { return publisher.name }
  return ""
}
fn replaceAfterLevel(before: Holder, completed: Boolean): Int {
  if !completed { throw error.Conflict }
  val later = Holder { id: 2, article: null }
  populate(later)
  val item = later.article ?: throw error.NotFound
  before.article = item
  return item.id
}
api observeAwaitDependentLevel(): String {
  val before = Holder { id: 1, article: null }
  val output: Channel<String> = Channel(1)
  var id = 0
  await {
    val sent = publishBeforeRebind(before, output)
    val replaced = replaceAfterLevel(before, sent == 1)
    id = replaced
  }
  val name = <-output
  val item = before.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
api observeAwaitIndependentLevel(): String {
  val before = Holder { id: 1, article: null }
  val ready: Channel<Int> = Channel(0)
  var name = ""
  var id = 0
  await {
    val observed = forwardAfterSignal(ready, before)
    val replaced = replaceAfterLevel(before, observed == "North")
    val _ = populateThenSignal(ready, before)
    name = observed
    id = replaced
  }
  val item = before.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
fn readBeforeLevelShadow(marker: Int, ready: Channel<Int>, holder: Holder): String {
  if marker != 1 { throw error.Conflict }
  return publisherAfterSignal(ready, holder)
}
fn fillBeforeLevelShadow(marker: Int, ready: Channel<Int>, holder: Holder): Int {
  if marker != 1 { throw error.Conflict }
  return populateThenSignal(ready, holder)
}
fn nestedAwaitLevelShadow(source: Holder): String {
  val before = Holder { id: source.id, article: null }
  val ready: Channel<Int> = Channel(0)
  var name = ""
  await {
    val marker = 1
    val observed = readBeforeLevelShadow(marker, ready, before)
    val filled = fillBeforeLevelShadow(marker, ready, before)
    val before = Holder { id: 2, article: null }
    val shadowID = before.id + marker - 1
    if filled != 1 || shadowID != 2 { throw error.Conflict }
    name = observed
  }
  return name
}
api observeAwaitNestedLevelShadow(): String {
  val source = Holder { id: 1, article: null }
  val (name, touched) = await { nestedAwaitLevelShadow(source) touchOther(source) }
  if touched == 1 { return name }
  return ""
}
`

const writebackOrderQueries = `
fn peekAwaitPhase(holder: Holder): String {
  return holder.article?.author?.publisher?.name ?: "missing"
}
fn peekAwaitPhaseLocal(holder: Holder): String {
  val name = holder.article?.author?.publisher?.name ?: "missing"
  return name + "!"
}
type ReaderAlias { target: Holder }
fn peekThroughAlias(holder: Holder, alias: ReaderAlias): String {
  if holder.id != alias.target.id { return "invalid" }
  return alias.target.article?.author?.publisher?.name ?: "missing"
}
api observeAwaitReadAlias(): String {
  val holder = Holder { id: 1, article: null }
  populate(holder)
  val alias = ReaderAlias { target: holder }
  val (name, id) = await { peekThroughAlias(holder, alias) replaceAfterLevel(holder, true) }
  val item = holder.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
api observeAwaitPhaseLocalRead(): String {
  val holder = Holder { id: 1, article: null }
  val (name, id) = await { peekAwaitPhaseLocal(holder) replaceAfterLevel(holder, true) }
  val item = holder.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
api observeAwaitPhaseReadBeforeWrite(): String {
  val holder = Holder { id: 1, article: null }
  val (name, id) = await { peekAwaitPhase(holder) replaceAfterLevel(holder, true) }
  val item = holder.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
api observeAwaitPhaseWriteBeforeRead(): String {
  val holder = Holder { id: 1, article: null }
  val (id, name) = await { replaceAfterLevel(holder, true) peekAwaitPhase(holder) }
  val item = holder.article ?: throw error.NotFound
  if id == 2 && item.id == 2 { return name }
  return ""
}
api observeAwaitReturnBeforeDeepRead(): Int {
  await {
    val row = Article.find(id: 1)
    return row.id
    val _ = row.author?.publisher?.name
  }
  return 0
}
api observeAwaitDeepReadBeforeReturn(): String {
  await {
    val row = Article.find(id: 1)
    val name = row.author?.publisher?.name ?: "missing"
    return name
  }
  return ""
}
`

const writebackOrderConditions = `
fn peekAwaitPhaseID(holder: Holder): Int {
  return holder.article?.id ?: 0
}
api observeAwaitTrailingLiteral(): String {
  val holder = Holder { id: 1, article: null }
  val (name, id, marker) = await { peekAwaitPhase(holder) replaceAfterLevel(holder, true) 1 }
  if id == 2 && marker == 1 { return name }
  return "invalid"
}
api observeAwaitLeadingLiteral(): String {
  val holder = Holder { id: 1, article: null }
  val (marker, name, id) = await { 1 peekAwaitPhase(holder) replaceAfterLevel(holder, true) }
  if id == 2 && marker == 1 { return name }
  return "invalid"
}
api observeAwaitTrailingReader(): String {
  val holder = Holder { id: 1, article: null }
  val (name, id, observed) = await { peekAwaitPhase(holder) replaceAfterLevel(holder, true) peekAwaitPhaseID(holder) }
  if id == 2 && observed == 2 { return name }
  return "invalid"
}
api observeAwaitTrailingDeepReader(): String {
  val holder = Holder { id: 1, article: null }
  val (old, id, name) = await { peekAwaitPhaseID(holder) replaceAfterLevel(holder, true) peekAwaitPhase(holder) }
  if old == 0 && id == 2 { return name }
  return "invalid"
}
api observeAwaitSeveralEarlierReaders(): String {
  val holder = Holder { id: 1, article: null }
  val (first, second, id, observed) = await {
    peekAwaitPhase(holder)
    peekAwaitPhaseLocal(holder)
    replaceAfterLevel(holder, true)
    peekAwaitPhaseID(holder)
  }
  if id == 2 && observed == 2 { return first + "/" + second }
  return "invalid"
}
fn observeAwaitPointerAliasOf(holder: Holder): String {
  val alias = holder
  val (name, id) = await { peekAwaitPhase(alias) replaceAfterLevel(holder, true) }
  if id == 2 && alias.article?.id == 2 { return name }
  return "invalid"
}
api observeAwaitPointerAlias(): String {
  return observeAwaitPointerAliasOf(Holder { id: 1, article: null })
}
api observeAwaitTrailingLiteralAtZeroDepth(): String {
  val holder = Holder { id: 1, article: null }
  val (name, id, _) = await { peekAwaitPhase(holder) replaceAfterLevel(holder, true) 1 }
  if id == 2 { return name }
  return "invalid"
}
api observeAwaitAlwaysReturns(): Int {
  await {
    val row = Article.find(id: 1)
    if true { return row.id }
    val _ = row.author?.publisher?.name
  }
  return 0
}
api observeAwaitMayReturn(): String {
  await {
    val row = Article.find(id: 1)
    if row.id == 2 { return "early" }
    return row.author?.publisher?.name ?: "missing"
  }
  return "invalid"
}
`

func sharedWriteGraph(depth int) string {
	var source strings.Builder
	source.WriteString(writebackClientModels)
	source.WriteString(`
model Branch @noTime {
  id: Int @id
  leftId: Int?
  left: Branch? @by(leftId -> id)
  rightId: Int?
  right: Branch? @by(rightId -> id)
  article: Article? @by(id -> id)
}
fn storeBranch(target: Branch, incoming: Branch): Int {
  target.left = incoming
  return 1
}
api sharedBranch(): Int {
  val destination = Branch { id: 1, leftId: null, left: null, rightId: null, right: null, article: null }
  val node0 = Branch { id: 1, leftId: null, left: null, rightId: null, right: null, article: Article.find(1) }
`)
	for i := range depth {
		fmt.Fprintf(&source, "  val node%d = Branch { id: 1, leftId: null, left: node%d, rightId: null, right: node%d, article: null }\n", i+1, i, i)
	}
	fmt.Fprintf(&source, "  val second = Branch { id: 2, leftId: null, left: null, rightId: null, right: null, article: null }\n  val (first, other) = await { storeBranch(destination, node%[1]d) storeBranch(second, node%[1]d) }\n  return first + other\n}\n", depth)
	return source.String()
}

func BenchmarkAwaitSharedGraphProjection(b *testing.B) {
	for _, depth := range []int{4, 11} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			benchmarkWritebackProjection(b, sharedWriteGraph(depth))
		})
	}
}

func BenchmarkAwaitReadOnlyProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+`
fn readArticleId(holder: Holder): Int {
 val item = holder.article ?: throw error.NotFound
 return item.id
}
fn readAuthorId(holder: Holder): Int {
 val item = holder.article ?: throw error.NotFound
 return item.authorId
}
api readOnly(): Int {
 val holder = Holder { id: 1, article: null }
 populate(holder)
 val (a, b) = await { readArticleId(holder) readAuthorId(holder) }
 return a + b
}
`)
}

func BenchmarkAwaitWritebackProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+writebackSignalQueries)
}

func BenchmarkAwaitSiblingProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+writebackSignalQueries+writebackStageObservers)
}

const writebackOrderModel = writebackClientModels + writebackOrderQueries + `
fn replaceAfterLevel(holder: Holder, completed: Boolean): Int {
  if !completed { throw error.Conflict }
  holder.article = Article.find(id: 2)
  return 2
}
`

func BenchmarkAwaitOrderedProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackOrderModel)
}

func BenchmarkGenerateAwaitOrdered(b *testing.B) {
	benchmarkGenerateAwaitOrdered(b, writebackOrderModel)
}

func BenchmarkGenerateAwaitOrderConditions(b *testing.B) {
	benchmarkGenerateAwaitOrdered(b, writebackOrderModel+writebackOrderConditions)
}

func benchmarkGenerateAwaitOrdered(b *testing.B, source string) {
	input := analyzePermissionFixture(b, source)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	config := GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, writebackModelIDs())}
	b.ReportAllocs()
	for b.Loop() {
		if output, err := Generate(input, "generated", config); err != nil || output == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAwaitJoinedProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+writebackSignalQueries+writebackTouchOther+writebackJoinedQueries)
}

func BenchmarkScopedWritebackProjection(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+writebackScopeQueries)
}

func BenchmarkSimpleScopeWithWritebacks(b *testing.B) {
	benchmarkWritebackProjection(b, writebackClientModels+`
model Gate @noTime { id: Int @id scope chosen = where(id: 1) }
api chosenGates(): Int @scope(chosen) { return Gate.count() }
`)
}

func TestGeneratedQueryWritebackClientFields(t *testing.T) {
	runGeneratedFixture(t, writebackClientModels+writebackSharedQueries+writebackCheckedQueries+writebackScopeQueries+writebackSignalQueries+writebackStageObservers+writebackJoinedQueries+writebackOrderQueries+writebackOrderConditions, writebackClientAssertions, writebackModelIDs())
	t.Run("withoutFunctions", testScopeReadPlanWithoutFunctions)
}

func writebackModelIDs() StableIDs {
	return StableIDs{ModelFields: map[string]map[string]int{
		"Gate":        {"id": 1},
		"Publisher":   {"id": 1, "name": 2},
		"Author":      {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":     {"id": 1, "authorId": 2, "author": 3},
		"Holder":      {"id": 1, "article": 2, "other": 3},
		"Pair":        {"left": 1, "right": 2},
		"ReaderAlias": {"target": 1},
		"Draft":       {"id": 1, "title": 2, "approved": 3, "revision": 4, "authorId": 5, "author": 6},
		"DraftBox":    {"id": 1, "draft": 2},
	}}
}

func testScopeReadPlanWithoutFunctions(t *testing.T) {
	output := generateCompilationFixture(t, `
model Author @noTime { id: Int @id }
model Article @noTime { id: Int @id authorId: Int author: Author? @by(authorId -> id) }
model Gate @noTime {
  id: Int @id
  scope byFind = where(id: Article.find(id: 1).author?.id ?: 0)
  scope byLoad = where(id: Article.load(1)?.author?.id ?: 0)
}
api countGates(): Int @scope(byFind)
api scopeLoad(): Int @scope(byLoad) { return Gate.count() }
`, StableIDs{ModelFields: map[string]map[string]int{
		"Author": {"id": 1}, "Article": {"id": 1, "authorId": 2, "author": 3}, "Gate": {"id": 1},
	}})
	handler := string(output.Files["handler.gen.go"])
	if calls := strings.Count(handler, "resolveArticleRelations(ctx, app, result,"); calls != 2 {
		t.Fatalf("expected both scoped reads to hydrate their article, got %d", calls)
	}
}

const writebackTraceAssertions = queryTraceAssertions + `
type writebackTrace struct {
 genericFunctionTrace
 mu sync.Mutex
}
func(s *writebackTrace)StartDatabaseQuery(ctx context.Context, meta lux.DatabaseTraceMeta)context.Context {
 s.mu.Lock()
 defer s.mu.Unlock()
 return s.genericFunctionTrace.StartDatabaseQuery(ctx,meta)
}
`

const writebackClientAssertions = `package generated

import (
 "bytes"
 "context"
 "encoding/json"
 "fmt"
 "net/http/httptest"
 "strings"
 "sync"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

` + writebackTraceAssertions + `
func TestCallerSelection(t *testing.T) {
 ctx := t.Context()
 db,err := pg.NewDB(ctx,fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _,statement := range []string{
  "CREATE TABLE gates(id bigint PRIMARY KEY); INSERT INTO gates VALUES (4),(7)",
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
  {"handoffStatement", "", "4", 1},
  {"chainedHandoff", "", "\"North\"", 3},
  {"nestedHandoff", "", "\"North\"", 3},
  {"nestedPair", "", "\"North\"", 3},
  {"separateHandoffs", "", "\"South\"", 4},
  {"stages", "", "\"North\"", 4},
  {"outerStages", "", "\"North\"", 4},
  {"observeOuterId", "", "\"North\"", 4},
  {"observeOuterAlias", "", "\"North\"", 4},
  {"observeOuterWriter", "", "\"North\"", 4},
  {"observeOuterStatement", "", "2", 4},
  {"observeSiblingWriter", "", "\"North\"", 4},
  {"observeNestedWriter", "", "\"North\"", 4},
  {"observeLoopHandoff", "", "\"North\"", 3},
  {"observeConditionalRebind", "", "\"North\"", 4},
  {"observeJoinedTuple", "", "\"North\"", 4},
  {"observeFieldAfterJoin", "", "\"North\"", 4},
  {"observeAwaitRebind", "", "\"North\"", 4},
  {"observeNestedAwaitRebind", "", "\"North\"", 4},
  {"observeAwaitLexical", "", "\"North\"", 3},
  {"observeAwaitLocal", "", "\"North\"", 3},
  {"observeAwaitLocalTuple", "", "\"North\"", 3},
  {"observeAwaitDependentLevel", "", "\"North\"", 4},
  {"observeAwaitIndependentLevel", "", "\"North\"", 4},
  {"observeAwaitNestedLevelShadow", "", "\"North\"", 3},
  {"observeAwaitReadAlias", "", "\"North\"", 4},
  {"observeAwaitPhaseLocalRead", "", "\"missing!\"", 1},
  {"observeAwaitPhaseReadBeforeWrite", "", "\"missing\"", 1},
  {"observeAwaitTrailingLiteral", "", "\"missing\"", 1},
  {"observeAwaitLeadingLiteral", "", "\"missing\"", 1},
  {"observeAwaitTrailingReader", "", "\"missing\"", 1},
  {"observeAwaitTrailingDeepReader", "", "\"South\"", 3},
  {"observeAwaitSeveralEarlierReaders", "", "\"missing/missing!\"", 1},
  {"observeAwaitPointerAlias", "", "\"missing\"", 1},
  {"observeAwaitTrailingLiteralAtZeroDepth", "", "\"missing\"", 1},
  {"observeAwaitAlwaysReturns", "", "1", 1},
  {"observeAwaitMayReturn", "", "\"North\"", 3},
  {"observeAwaitPhaseWriteBeforeRead", "", "\"South\"", 3},
  {"observeAwaitReturnBeforeDeepRead", "", "1", 1},
  {"observeAwaitDeepReadBeforeReturn", "", "\"North\"", 3},
  {"repeatedHandoff", "", "4", 2},
  {"handoff", "", "4", 1},
  {"handoffArticle", "id", "{\"id\":2}", 1},
  {"handoffArticle", "author{publisher{name}}", "{\"author\":{\"publisher\":{\"name\":\"South\"}}}", 3},
  {"chosenGates", "", "1", 2},
  {"countGates", "", "1", 2},
  {"scopeFind", "", "1", 3},
  {"existsGate", "", "true", 3},
  {"scopeFindDirect", "", "1", 3},
  {"scopeLoad", "", "1", 3},
  {"scopeCombined", "", "1", 5},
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
   if test.name == "observeAwaitTrailingLiteralAtZeroDepth" {
    before := MaxRelationDepth
    MaxRelationDepth = 0
    t.Cleanup(func() { MaxRelationDepth = before })
   }
   sink := &writebackTrace{}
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
   case "observeOuterWriter","observeOuterStatement","observeSiblingWriter","observeNestedWriter":
    if !strings.HasPrefix(sink.statements[3], "SELECT \"id\" FROM \"articles\"") {
     t.Fatalf("post-await article must read only id: %v", sink.statements)
    }
   case "observeAwaitDependentLevel","observeAwaitIndependentLevel","observeAwaitReadAlias":
    if !strings.Contains(sink.statements[0], "\"author_id\"") || !strings.Contains(sink.statements[0], "FROM \"articles\"") ||
       !strings.Contains(sink.statements[1], "FROM \"authors\"") || !strings.Contains(sink.statements[2], "FROM \"publishers\"") ||
       !strings.HasPrefix(sink.statements[3], "SELECT \"id\" FROM \"articles\"") {
     t.Fatalf("first level must hydrate North before the dependent ID-only read: %v", sink.statements)
    }
   case "observeAwaitNestedLevelShadow","observeAwaitPhaseWriteBeforeRead","observeAwaitDeepReadBeforeReturn","observeAwaitTrailingDeepReader":
    if !strings.Contains(sink.statements[0], "\"author_id\"") || !strings.Contains(sink.statements[0], "FROM \"articles\"") ||
       !strings.Contains(sink.statements[1], "FROM \"authors\"") || !strings.Contains(sink.statements[2], "FROM \"publishers\"") {
     t.Fatalf("expected article, author and publisher reads in source order: %v", sink.statements)
    }
   case "observeAwaitPhaseReadBeforeWrite","observeAwaitPhaseLocalRead","observeAwaitReturnBeforeDeepRead",
        "observeAwaitTrailingLiteral","observeAwaitLeadingLiteral","observeAwaitTrailingReader","observeAwaitSeveralEarlierReaders",
        "observeAwaitPointerAlias","observeAwaitTrailingLiteralAtZeroDepth","observeAwaitAlwaysReturns":
    if !strings.HasPrefix(sink.statements[0], "SELECT \"id\" FROM \"articles\"") {
     t.Fatalf("the article query must read only id: %v", sink.statements)
    }
   case "outerStages","observeOuterId","observeOuterAlias","observeAwaitRebind","observeNestedAwaitRebind","observeConditionalRebind","observeJoinedTuple","observeFieldAfterJoin","stages","separateHandoffs":
    articles, authors := 0,0
    for _,sql:=range sink.statements{
     if strings.Contains(sql, "FROM \"articles\""){
      articles++
      if strings.Contains(sql,"author_id"){authors++}
     }
    }
    if articles!=2 || authors!=1{t.Fatalf("mixed fields across independent calls: %v",sink.statements)}
   case "handoff":
    if !strings.Contains(sink.statements[0],"author_id"){t.Fatalf("missing field observed by the receiving task: %v",sink.statements)}
   case "handoffArticle":
    if test.fields=="id"&&strings.Contains(sink.statements[0],"author_id"){t.Fatalf("unrelated selection from another caller: %v",sink.statements)}
   case "chosenGates", "countGates":
    if !strings.Contains(sink.statements[0], "author_id") || !strings.Contains(sink.statements[1],"COUNT(") {
     t.Fatalf("scope lost the stored article's author key: %v",sink.statements)
    }
   case "scopeFind", "existsGate", "scopeFindDirect", "scopeLoad":
    if !strings.Contains(sink.statements[0], "author_id") || !strings.Contains(sink.statements[1], "FROM \"authors\"") || !strings.Contains(sink.statements[2], "FROM \"gates\"") {
     t.Fatalf("scope did not hydrate the article before querying its gate: %v",sink.statements)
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
