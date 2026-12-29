package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestProjectionNativeAliasTraversal(t *testing.T) {
	node := &ast.ModelDecl{Name: "Node", Fields: []*ast.FieldDecl{
		{Name: "parent", Type: &ast.TypeRef{Name: "Node", Nullable: true}},
	}}
	a := loadDemandAnalysis{models: map[string]*ast.ModelDecl{node.Name: node}}
	left, right, other := newLoadObject(nil), newLoadObject(nil), newLoadObject(nil)
	left.set("parent", []loadOrigin{loadObjectOrigin(right)})
	right.set("parent", []loadOrigin{loadObjectOrigin(left)})
	left.set("untyped", []loadOrigin{loadObjectOrigin(other)})
	var seen nativeWalk
	refs := a.nativeReferences([]loadOrigin{loadObjectOrigin(left)}, "Node", false, nil, &seen)
	if actual := a.nativeReferences([]loadOrigin{loadObjectOrigin(other)}, "String", true, refs, &seen); actual != refs {
		t.Fatal("a scalar native argument cannot introduce a model reference")
	}
	aliases := a.nativeAliases(refs, node, nil)
	if len(aliases) != 2 || len(seen.objects) != 2 || !hasLoadOrigin(aliases, loadObjectOrigin(left)) || !hasLoadOrigin(aliases, loadObjectOrigin(right)) {
		t.Fatalf("expected both sides of the declared cycle, got %v", aliases)
	}
}

func TestProjectionNativeCaptureKeepsSharedChild(t *testing.T) {
	holder := &ast.ModelDecl{Name: "Holder"}
	a := loadDemandAnalysis{models: map[string]*ast.ModelDecl{holder.Name: holder}}
	child, envelope := newLoadObject(nil), newLoadObject(nil)
	envelope.origin.opaqueMembers = true
	envelope.initialFields().native = &nativeReference{model: nativeReferenceModel{decl: holder}, origins: []loadOrigin{loadObjectOrigin(child)}}
	child.set("parent", []loadOrigin{loadObjectOrigin(envelope)})
	frozen := newLoadCapture()
	values := frozen.origins([]loadOrigin{loadObjectOrigin(envelope), loadObjectOrigin(child)})
	copy := values[0].demand.object
	saved := values[1].demand.object
	child.set("parent", nil)
	if copy == envelope || saved == child || !copy.origin.opaqueMembers ||
		!hasLoadOrigin(a.nativeAliases(copy.initial.native, holder, nil), values[1]) ||
		!hasLoadOrigin(saved.values("parent"), values[0]) {
		t.Fatal("native input did not retain the captured alias and cycle")
	}
}

func TestProjectionNativeCaptureKeepsUnopenedChild(t *testing.T) {
	holder := &ast.ModelDecl{Name: "Holder"}
	envelope := &ast.ModelDecl{Name: "Envelope", Fields: []*ast.FieldDecl{
		{Name: "holder", Type: &ast.TypeRef{Name: holder.Name, Nullable: true}},
	}}
	a := loadDemandAnalysis{models: map[string]*ast.ModelDecl{holder.Name: holder, envelope.Name: envelope}}
	input, output := newLoadObject(nil), newLoadObject(nil)
	input.origin.opaqueMembers, output.origin.opaqueMembers = true, true
	var seen nativeWalk
	output.initialFields().native = a.nativeReferences([]loadOrigin{loadObjectOrigin(input)}, envelope.Name, false, nil, &seen)
	if input.initial != nil {
		t.Fatal("native argument materialized a field before it was read")
	}
	frozen := newLoadCapture().origins([]loadOrigin{loadObjectOrigin(input), loadObjectOrigin(output)})
	member := &ast.MemberExpr{Field: "holder"}
	member.SetTypeTag(holder.Name)
	aliases := a.objectField(frozen[1].demand.object, member)
	child := a.objectField(frozen[0].demand.object, member)
	if len(child) != 1 || !hasLoadOrigin(aliases, child[0]) || input.initial != nil {
		t.Fatal("captured copy and input did not resolve the same unopened field")
	}
}

func BenchmarkNativeHolderProjection(b *testing.B) {
	benchmarkNativeProjection(b, writebackHolderModels+nativeHolderWriteback)
}
func benchmarkNativeProjection(b *testing.B, source string) {
	input := analyzePermissionFixture(b, source)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	b.ReportAllocs()
	for b.Loop() {
		if analyzeQueryWritebacks(input, models, functions) == nil {
			b.Fatal("missing writeback analysis")
		}
	}
}

func TestGeneratedNativeHolderWriteback(t *testing.T) {
	runGeneratedFixture(t, writebackHolderModels+nativeHolderWriteback+nativeStoredInputs, nativeHolderWritebackAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Publisher":       {"id": 1, "name": 2},
		"Author":          {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":         {"id": 1, "authorId": 2, "author": 3},
		"Holder":          {"id": 1, "article": 2},
		"NativeBox":       {"id": 1, "top": 2, "rows": 3},
		"Bin":             {"id": 1, "rows": 2},
		"NativeEnvelope":  {"id": 1, "holder": 2, "backup": 3},
		"PackedNativeBox": {"id": 1, "top": 2, "next": 3},
		"NativeStep":      {"id": 1, "nextId": 2, "next": 3, "authorId": 4, "author": 5},
	}})
}

const nativeHolderWriteback = `
model NativeEnvelope @noTime {
  id: Int @id
  holder: Holder? @by(id -> id)
  backup: Holder? @by(id -> id)
}
model NativeBox @noTime {
  id: Int @id
  top: NativeEnvelope? @by(id -> id)
  rows: [Holder] @by(id -> id)
}
model PackedNativeBox @noTime {
  id: Int @id
  top: NativeEnvelope? @by(id -> id)
  next: PackedNativeBox? @by(id -> id)
}
fn fixtureBox(): Result<NativeBox> @native
fn pickTop(input: NativeBox): Result<Holder?> @native
fn pickFirst(input: NativeBox): Result<Holder?> @native
fn packBox(input: Holder?): Result<PackedNativeBox?> @native
fn unpackBox(input: PackedNativeBox): Result<Holder?> @native
fn unpackArticle(input: PackedNativeBox): Result<Article?> @native
fn packRows(input: Holder?): Result<NativeBox> @native
fn unpackRowArticle(input: NativeBox): Result<Article?> @native
fn echoPackedBox(input: PackedNativeBox?): Result<PackedNativeBox?> @native
fn wrapPackedValue(input: PackedNativeBox): Result<PackedNativeBox> @native
fn unpackWrappedArticle(input: PackedNativeBox): Result<Article?> @native
fn pickNextHolder(box: PackedNativeBox): Result<Holder?> @native
fn fixturePackedBox(): Result<PackedNativeBox> @native
fn makeHolder(): Result<Holder> @native
fn maybeHolder(): Result<Holder?> @native
fn freshHolder(holder: Holder?): Result<Holder?> @native
fn echoHolder(holder: Holder?): Result<Holder?> @native
fn authorOf(article: Article): Result<Author?> @native
model NativeStep @noTime {
  id: Int @id
  nextId: Int
  next: NativeStep? @by(nextId -> id)
  authorId: Int
  author: Author? @by(authorId -> id)
}
fn advanceStep(step: NativeStep): Result<NativeStep?> @native
fn nestedArticle(holder: Holder): Result<Article?> @native
fn holderNumber(): Result<Int> @native
fn copyHolder(holder: Holder): Result<Holder> @native
fn copyEnvelope(envelope: NativeEnvelope): Result<NativeEnvelope> @native
fn newEnvelope(): Result<NativeEnvelope> @native
fn packHolder(id: Int, input: Holder?): Result<NativeEnvelope> @native
fn switchSlots(input: NativeEnvelope): Result<NativeEnvelope> @native
fn echoHolders(input: [Holder]): Result<[Holder]> @native
fn makeHolders(include: Boolean): Result<[Holder]> @native

fn putNativeArticle(holder: Holder) {
  holder.article = Article.find(id: holder.id)
}

fn readNativePublisher(holder: Holder): String {
  val article = holder.article ?: throw error.NotFound
  val author = article.author ?: throw error.NotFound
  val publisher = author.publisher ?: throw error.NotFound
  return publisher.name
}

fn putNativeThenSignal(ready: Channel<Int>, holder: Holder): Int {
  putNativeArticle(holder)
  ready <- 1
  return 1
}

fn readNativeAfterSignal(ready: Channel<Int>, holder: Holder): String {
  val _ = <-ready
  return readNativePublisher(holder)
}

fn readNativeUsingAwait(holder: Holder): String {
  val ready: Channel<Int> = Channel(0)
  val (name, sent) = await { readNativeAfterSignal(ready, holder) putNativeThenSignal(ready, holder) }
  if sent != 1 { throw error.NotFound }
  return name
}

api nativeName(): String {
  val holder = makeHolder()?
  putNativeArticle(holder)
  return readNativePublisher(holder)
}

api directNativeValue(): String {
  val holder = makeHolder()?
  holder.article = Article.find(id: holder.id)
  return holder.article?.author?.publisher?.name ?: "missing"
}
api directNativePointer(): String {
  val holder = maybeHolder()? ?: throw error.NotFound
  holder.article = Article.find(id: holder.id)
  return holder.article?.author?.publisher?.name ?: "missing"
}

api directNativeLoadID(): Int {
  val holder = makeHolder()?
  holder.article = Article.load(holder.id)
  return holder.article?.id ?: 0
}

api directNativeLoad(): String {
  val holder = makeHolder()?
  holder.article = Article.load(holder.id)
  return holder.article?.author?.publisher?.name ?: "missing"
}

api nativeAlias(): String {
  val original = Holder { id: 1, article: null }
  val holder = echoHolder(original)? ?: throw error.NotFound
  putNativeArticle(holder)
  return readNativePublisher(original)
}

api nativeFresh(): String {
  val original = Holder { id: 1, article: null }
  putNativeArticle(original)
  val holder = freshHolder(original)? ?: throw error.NotFound
  putNativeArticle(holder)
  return readNativePublisher(original)
}

api nativeNestedAlias(): String {
  val input = Holder { id: 1, article: Article.find(id: 1) }
  val article = nestedArticle(input)? ?: throw error.NotFound
  article.author = Author.find(id: 7)
  return readNativePublisher(input)
}

api nativeNullable(): String {
  val holder = maybeHolder()? ?: throw error.NotFound
  putNativeArticle(holder)
  return readNativePublisher(holder)
}

api nativeScalar(): String {
  val holder = Holder { id: holderNumber()?, article: null }
  putNativeArticle(holder)
  return readNativePublisher(holder)
}

api nativeAwaitName(): String {
  val holder = makeHolder()?
  return readNativeUsingAwait(holder)
}

api nativeID(): Int {
  val original = Holder { id: 1, article: null }
  val holder = copyHolder(original)?
  putNativeArticle(holder)
  if original.article != null { throw error.Conflict }
  return holder.article?.id ?: 0
}

fn replaceThroughNativeCopy(input: Holder, output: Holder) {
  val copied = copyHolder(input)?
  val article = copied.article ?: throw error.NotFound
  article.author = Author.find(id: 7)
  output.article = article
}

api nativeNestedInput(): String {
  val input = Holder { id: 1, article: Article.find(id: 1) }
  val output = Holder { id: 2, article: null }
  replaceThroughNativeCopy(input, output)
  return readNativePublisher(input)
}

api nativeNestedOutput(): String {
  val input = Holder { id: 1, article: Article.find(id: 1) }
  val output = Holder { id: 2, article: null }
  replaceThroughNativeCopy(input, output)
  return readNativePublisher(output)
}

api nativeEnvelopeWriteCopy(): String {
  val input = NativeEnvelope { id: 1, holder: Holder { id: 1, article: null } }
  val copied = copyEnvelope(input)?
  val holder = copied.holder ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return input.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeReadCopy(): String {
  val input = NativeEnvelope { id: 1, holder: Holder { id: 1, article: null } }
  val copied = copyEnvelope(input)?
  val holder = input.holder ?: throw error.NotFound
  holder.article = Article.load(1)
  return copied.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeWithoutCopy(): String {
  val input = NativeEnvelope { id: 1, holder: Holder { id: 1, article: null } }
  val holder = input.holder ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return input.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeFreshChild(): String {
  val envelope = newEnvelope()?
  val holder = envelope.holder ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return envelope.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeBorrowedChild(): String {
  val holder = Holder { id: 1, article: null }
  val envelope = packHolder(1, input: holder)?
  val other = envelope.holder ?: throw error.NotFound
  other.article = Article.find(id: 1)
  return holder.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeOtherSlot(): String {
  val input = NativeEnvelope { id: 1, holder: Holder { id: 1, article: null } }
  val envelope = switchSlots(input)?
  val other = envelope.backup ?: throw error.NotFound
  other.article = Article.load(1)
  return input.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeReplaceHolder(): Int {
  val input = NativeEnvelope { id: 1, holder: Holder { id: 1, article: null } }
  val copied = copyEnvelope(input)?
  copied.holder = Holder { id: 2, article: null }
  val holder = copied.holder ?: throw error.NotFound
  holder.article = Article.load(1)
  if (input.holder?.id ?: 0) != 1 { throw error.Conflict }
  return holder.article?.id ?: 0
}

api nativeUnopenedGrandchild(): String {
  val input = fixtureBox()?
  val holder = pickTop(input)? ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return input.top?.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeUnopenedRows(): String {
  val input = fixtureBox()?
  val holder = pickFirst(input)? ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  for row in input.rows {
    return row.article?.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeDirectRows(): String {
  val input = fixtureBox()?
  for row in input.rows {
    row.article = Article.find(id: 1)
    return row.article?.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeSiblingsPreserveWrittenArticle(): String {
  val box = fixturePackedBox()?
  val left = unpackBox(box)? ?: throw error.NotFound
  val right = pickNextHolder(box)? ?: throw error.NotFound
  left.article = Article.find(id: 1)
  right.article = null
  if right.article != null { throw error.Conflict }
  return left.article?.author?.publisher?.name ?: "missing"
}

api nativePrivateBoxesDoNotShare(): Int {
  val other = fixturePackedBox()?
  val box = fixturePackedBox()?
  val source = unpackBox(box)? ?: throw error.NotFound
  source.article = Article.find(id: 1)
  val separate = unpackBox(other)? ?: throw error.NotFound
  if separate.article?.author?.publisher?.name == "North" { throw error.Conflict }
  return source.article?.id ?: 0
}

api nativeQueryKeepsAuthorPath(): String {
  val source = Holder.find(id: 1) ?: throw error.NotFound
  val article = nestedArticle(source)? ?: throw error.NotFound
  val author = authorOf(article)? ?: throw error.NotFound
  source.article = null
  return author.publisher?.name ?: "missing"
}

api nativeQueryRecursivePath(): String {
  val source = NativeStep.find(id: 1) ?: throw error.NotFound
  val first = advanceStep(source)? ?: throw error.NotFound
  val second = advanceStep(first)? ?: throw error.NotFound
  source.next = null
  return second.author?.publisher?.name ?: "missing"
}

api nativePackAfterWrite(): String {
  val original = Holder { id: 1, article: null }
  original.article = Article.find(id: 1)
  val box = packBox(original)? ?: throw error.NotFound
  val unpacked = unpackBox(box)? ?: throw error.NotFound
  return unpacked.article?.author?.publisher?.name ?: "missing"
}

api nativeWriteAfterUnpack(): String {
  val original = Holder { id: 1, article: null }
  val box = packBox(original)? ?: throw error.NotFound
  val unpacked = unpackBox(box)? ?: throw error.NotFound
  unpacked.article = Article.find(id: 1)
  return original.article?.author?.publisher?.name ?: "missing"
}

api nativeUnpackWrittenArticle(): String {
  val original = Holder { id: 1, article: null }
  val box = packBox(original)? ?: throw error.NotFound
  original.article = Article.find(id: 1)
  val article = unpackArticle(box)?
  return article?.author?.publisher?.name ?: "missing"
}

api nativeUnpackWrittenRowArticle(): String {
  val original = Holder { id: 1, article: null }
  val box = packRows(original)?
  original.article = Article.find(id: 1)
  val article = unpackRowArticle(box)?
  return article?.author?.publisher?.name ?: "missing"
}

api nativeUnpackedArticleRetainsPointer(): String {
  val original = Holder { id: 1, article: null }
  val box = packBox(original)? ?: throw error.NotFound
  original.article = Article.find(id: 1)
  val before = unpackArticle(box)? ?: throw error.NotFound
  original.article = Article { id: 2, authorId: 7, author: null }
  val after = unpackArticle(box)? ?: throw error.NotFound
  if before.id != 1 || after.id != 2 { throw error.Conflict }
  return before.author?.publisher?.name ?: "missing"
}

api nativeUnpackAcrossValueWrapper(): String {
  val original = Holder { id: 1, article: null }
  val inner = packBox(original)? ?: throw error.NotFound
  val outer = wrapPackedValue(inner)?
  original.article = Article.find(id: 1)
  val article = unpackWrappedArticle(outer)?
  return article?.author?.publisher?.name ?: "missing"
}

api nativeUnpackWrittenDescendant(): String {
  val box = fixturePackedBox()?
  val holder = unpackBox(box)? ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  val article = unpackArticle(box)?
  return article?.author?.publisher?.name ?: "missing"
}

api nativeRecursiveForward(): String {
  val original = Holder { id: 1, article: null }
  val box = packBox(original)? ?: throw error.NotFound
  val anchor = box.top?.holder ?: throw error.NotFound
  box.next = box
  val first = echoPackedBox(box)? ?: throw error.NotFound
  val second = echoPackedBox(first)? ?: throw error.NotFound
  val alias = second.next?.top?.holder ?: throw error.NotFound
  alias.article = Article.find(id: 1)
  return anchor.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeLazyCopy(): String {
  val upper = newEnvelope()?
  val copied = copyEnvelope(upper)?
  val holder = copied.holder ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return upper.holder?.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeOpenedCopy(): String {
  val upper = newEnvelope()?
  val original = upper.holder ?: throw error.NotFound
  val copied = copyEnvelope(upper)?
  val holder = copied.holder ?: throw error.NotFound
  holder.article = Article.find(id: 1)
  return original.article?.author?.publisher?.name ?: "missing"
}

api nativeEnvelopeRetainsUnopenedChild(): Int {
  val upper = newEnvelope()?
  val copied = copyEnvelope(upper)?
  upper.holder = Holder { id: 2, article: null }
  val old = copied.holder ?: throw error.NotFound
  old.article = Article.load(1)
  val name = upper.holder?.article?.author?.publisher?.name ?: "empty"
  if name != "empty" { throw error.Conflict }
  return old.article?.id ?: 0
}

api nativeListAlias(): String {
  val original = Holder { id: 1, article: null }
  val rows = echoHolders([original])?
  for row in rows { row.article = Article.find(id: 1) }
  return original.article?.author?.publisher?.name ?: "missing"
}

api nativeQueryListOutput(): String {
  val original = Holder.where(id: 2).all()
  val copied = echoHolders(original)?
  for row in copied {
    row.article = Article.find(id: 1)
    return row.article?.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeQueryListInput(): String {
  val original = Holder.where(id: 2).all()
  val copied = echoHolders(original)?
  for row in copied { row.article = Article.load(1) }
  for row in original { return row.article?.author?.publisher?.name ?: "missing" }
  return "empty"
}

api nativeQueryListID(): Int {
  val original = Holder.where(id: 2).all()
  val copied = echoHolders(original)?
  for row in copied {
    row.article = Article.load(1)
    return row.article?.id ?: 0
  }
  return 0
}

api nativeQueryListSeparate(): Int {
  val original = Holder.where(id: 2).all()
  val unrelated = Holder.where(id: 2).all()
  val copied = echoHolders(original)?
  var id = 0
  for row in copied {
    row.article = Article.load(1)
    id = row.article?.id ?: 0
  }
  for row in unrelated {
    if (row.article?.author?.publisher?.name ?: "empty") != "empty" { throw error.Conflict }
  }
  return id
}

fn nativeListName(include: Boolean): String {
  val rows = makeHolders(include)?
  for row in rows {
    row.article = Article.load(row.id)
    return row.article?.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeCreatedList(): String { return nativeListName(true) }
api nativeEmptyList(): String { return nativeListName(false) }
`

const nativeStoredInputs = `
model Bin @noTime { id: Int @id rows: [Article] @by(id -> id) }

fn binHead(input: Bin): Result<Article?> @native
fn makeArticle(): Result<Article> @native
fn copyArticle(input: Article): Result<Article> @native

api nativeStoredList(): String {
  val bin = Bin.find(id: 1) ?: throw error.NotFound
  val row = binHead(bin)?
  return row?.author?.publisher?.name ?: "missing"
}

api nativeStoredWrite(): String {
  val bin = Bin.find(id: 1) ?: throw error.NotFound
  val row = binHead(bin)? ?: throw error.NotFound
  row.author = Author.load(7)
  for stored in bin.rows {
    return stored.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeStoredAfterRead(): String {
  val bin = Bin.find(id: 1) ?: throw error.NotFound
  for stored in bin.rows {
    if stored.id != 1 { throw error.Conflict }
  }
  val row = binHead(bin)? ?: throw error.NotFound
  row.author = Author.load(7)
  for stored in bin.rows {
    return stored.author?.publisher?.name ?: "missing"
  }
  return "empty"
}

api nativeCopyFreshFirst(): String {
  val memory = false
  val row = when {
    memory -> makeArticle()?
    else -> Article.find(id: 1) ?: throw error.NotFound
  }
  val copied = copyArticle(row)?
  return copied.author?.publisher?.name ?: "missing"
}

fn nativeWrappedCopy(input: Article): Article {
  return copyArticle(input)?
}
api nativeCopyWrapped(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  val copied = nativeWrappedCopy(row)
  return copied.author?.publisher?.name ?: "missing"
}
api nativeCopyWrappedID(): Int {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return nativeWrappedCopy(row).author?.id ?: 0
}
fn nativeRecursiveCopy(input: Article, remaining: Int): Article {
  if remaining == 0 { return nativeWrappedCopy(input) }
  return nativeRecursiveCopy(input, remaining - 1)
}
api nativeCopyWrappedRecursive(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return nativeRecursiveCopy(row, 2).author?.publisher?.name ?: "missing"
}
api nativeCopyWrappedLoad(): String {
  val row = Article.load(1) ?: throw error.NotFound
  return nativeWrappedCopy(row).author?.publisher?.name ?: "missing"
}
fn forwardedArticle(input: Article): Article { return input }

api nativeCopyThenForward(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  val copied = copyArticle(row)?
  return forwardedArticle(copied).author?.publisher?.name ?: "missing"
}

api nativeForwardThenCopy(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  val copied = copyArticle(forwardedArticle(row))?
  return copied.author?.publisher?.name ?: "missing"
}

api forwardedArticleName(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return forwardedArticle(row).author?.publisher?.name ?: "missing"
}

fn nestedArticleName(row: Article): String {
  return forwardedArticle(row).author?.publisher?.name ?: "missing"
}
api indirectlyForwardedName(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return nestedArticleName(row)
}

fn localOrInput(row: Article, local: Boolean): Article {
  if local { return Article.find(id: 1) ?: throw error.NotFound }
  return row
}
api forwardedOrLocalName(): String {
  val row = Article.load(1) ?: throw error.NotFound
  return localOrInput(row, false).author?.publisher?.name ?: "missing"
}

fn copiedArticleName(row: Article): String {
  val copied = copyArticle(row)?
  return copied.author?.publisher?.name ?: "missing"
}
api nativeCopyScalar(): String {
  val row = Article.find(id: 1) ?: throw error.NotFound
  return copiedArticleName(row)
}
api nativeCopyQueryFirst(): String {
  val stored = true
  val row = when {
    stored -> Article.find(id: 1) ?: throw error.NotFound
    else -> makeArticle()?
  }
  val copied = copyArticle(row)?
  return copied.author?.publisher?.name ?: "missing"
}
`

const nativeHolderWritebackAssertions = `package generated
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

type nativeHolderResolver struct{}
func (nativeHolderResolver) BinHead(_ context.Context, s Bin) (*Article,error) {
 if len(s.Rows) == 0 { return nil,nil }
 return s.Rows[0],nil
}
func (nativeHolderResolver) MakeArticle(context.Context) (Article,error) { return Article{},nil }
func (nativeHolderResolver) CopyArticle(_ context.Context, row Article) (Article,error) { return row,nil }
func (nativeHolderResolver) FixtureBox(context.Context) (NativeBox, error) {
 return NativeBox{Id:1,Top:&NativeEnvelope{Id:1,Holder:&Holder{Id:1}},Rows:[]*Holder{{Id:1}}}, nil
}
func (nativeHolderResolver) PickTop(_ context.Context, box NativeBox) (*Holder,error) { return box.Top.Holder,nil }
func (nativeHolderResolver) PickFirst(_ context.Context, box NativeBox) (*Holder,error) { return box.Rows[0],nil }
func (nativeHolderResolver) PackBox(_ context.Context, input *Holder) (*PackedNativeBox, error) {
 return &PackedNativeBox{Id: 1, Top: &NativeEnvelope{Id: 1, Holder: input}}, nil
}
func (nativeHolderResolver) UnpackBox(_ context.Context, box PackedNativeBox) (*Holder, error) {
 return box.Top.Holder, nil
}
func (nativeHolderResolver) UnpackArticle(_ context.Context, box PackedNativeBox) (*Article, error) {
 return box.Top.Holder.Article, nil
}
func (nativeHolderResolver) PackRows(_ context.Context, input *Holder) (NativeBox, error) {
 return NativeBox{Id: 1, Rows: []*Holder{input}}, nil
}
func (nativeHolderResolver) UnpackRowArticle(_ context.Context, box NativeBox) (*Article, error) {
 return box.Rows[0].Article, nil
}
func (nativeHolderResolver) EchoPackedBox(_ context.Context, box *PackedNativeBox) (*PackedNativeBox, error) {
 return box, nil
}
func (nativeHolderResolver) WrapPackedValue(_ context.Context, box PackedNativeBox) (PackedNativeBox, error) {
 return PackedNativeBox{Id: 2, Next: &box}, nil
}
func (nativeHolderResolver) UnpackWrappedArticle(_ context.Context, box PackedNativeBox) (*Article, error) {
 return box.Next.Top.Holder.Article, nil
}
func (nativeHolderResolver) PickNextHolder(_ context.Context, box PackedNativeBox) (*Holder,error) {
 return box.Next.Top.Holder,nil
}
func (nativeHolderResolver) FixturePackedBox(context.Context) (PackedNativeBox, error) {
 sibling := &PackedNativeBox{Id: 2, Top: &NativeEnvelope{Id: 2, Holder: &Holder{Id: 2}}}
 return PackedNativeBox{Id: 1, Top: &NativeEnvelope{Id: 1, Holder: &Holder{Id: 1}}, Next: sibling}, nil
}
func (nativeHolderResolver) FreshHolder(context.Context, *Holder) (*Holder, error) { return &Holder{Id: 1}, nil }
func (nativeHolderResolver) EchoHolder(_ context.Context, holder *Holder) (*Holder, error) { return holder, nil }
func (nativeHolderResolver) AuthorOf(_ context.Context, article Article) (*Author,error) { return article.Author,nil }
func (nativeHolderResolver) AdvanceStep(_ context.Context, step NativeStep) (*NativeStep,error) { return step.Next,nil }
func (nativeHolderResolver) NestedArticle(_ context.Context, holder Holder) (*Article, error) { return holder.Article, nil }
func (nativeHolderResolver) MaybeHolder(context.Context) (*Holder, error) { return &Holder{Id: 1}, nil }
func (nativeHolderResolver) HolderNumber(context.Context) (int64, error) { return 1, nil }
func (nativeHolderResolver) MakeHolder(context.Context) (Holder, error) { return Holder{Id: 1}, nil }
func (nativeHolderResolver) CopyHolder(_ context.Context, holder Holder) (Holder, error) { return holder, nil }
func (nativeHolderResolver) NewEnvelope(context.Context) (NativeEnvelope, error) { return NativeEnvelope{Id:1, Holder:&Holder{Id:1}}, nil }
func (nativeHolderResolver) PackHolder(_ context.Context, id int64, input *Holder) (NativeEnvelope, error) { return NativeEnvelope{Id:id, Holder:input}, nil }
func (nativeHolderResolver) SwitchSlots(_ context.Context, input NativeEnvelope) (NativeEnvelope, error) { return NativeEnvelope{Id:1, Backup:input.Holder}, nil }
func (nativeHolderResolver) CopyEnvelope(_ context.Context, envelope NativeEnvelope) (NativeEnvelope, error) { return envelope, nil }
func (nativeHolderResolver) EchoHolders(_ context.Context, input []*Holder) ([]*Holder, error) { return input, nil }
func (nativeHolderResolver) MakeHolders(_ context.Context, include bool) ([]*Holder, error) {
 if !include { return []*Holder{}, nil }
 return []*Holder{{Id:1}}, nil
}
` + writebackTraceAssertions + `
func TestNativeHolderHTTP(t *testing.T) {
 db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _, statement := range []string{
  "CREATE TABLE bins(id bigint PRIMARY KEY); INSERT INTO bins VALUES (1)",
  "CREATE TABLE native_steps(id bigint PRIMARY KEY, next_id bigint, author_id bigint); INSERT INTO native_steps VALUES (1,2,7),(2,3,7),(3,4,4)",
  "CREATE TABLE holders(id bigint PRIMARY KEY); INSERT INTO holders VALUES (1),(2)",
  "CREATE TABLE articles(id bigint PRIMARY KEY, author_id bigint); INSERT INTO articles VALUES (1,4)",
  "CREATE TABLE authors(id bigint PRIMARY KEY, publisher_id bigint); INSERT INTO authors VALUES (4,9),(7,10)",
  "CREATE TABLE publishers(id bigint PRIMARY KEY, name text); INSERT INTO publishers VALUES (9,'North'),(10,'South')",
 } {
  if _, err := pg.Exec(t.Context(), db, statement); err != nil { t.Fatal(err) }
 }
 app := NewFromDB(db)
 app.Resolver = nativeHolderResolver{}
 app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 for _, test := range []struct{name, data string; reads int}{
  {"nativeStoredList", "\"North\"", 4},
  {"nativeStoredWrite", "\"South\"", 6},
  {"nativeStoredAfterRead", "\"South\"", 6},
  {"nativeCopyScalar", "\"North\"", 3},
  {"nativeCopyThenForward", "\"North\"", 3},
  {"nativeForwardThenCopy", "\"North\"", 3},
  {"forwardedArticleName", "\"North\"", 3},
  {"indirectlyForwardedName", "\"North\"", 3},
  {"forwardedOrLocalName", "\"North\"", 3},
  {"nativeCopyFreshFirst", "\"North\"", 3},
  {"nativeCopyQueryFirst", "\"North\"", 3},
  {"nativeCopyWrapped", "\"North\"", 3},
  {"nativeCopyWrappedID", "4", 2},
  {"nativeCopyWrappedRecursive", "\"North\"", 3},
  {"nativeCopyWrappedLoad", "\"North\"", 3},
  {"nativeFresh", "\"North\"", 6},
  {"directNativeValue", "\"North\"", 3},
  {"directNativePointer", "\"North\"", 3},
  {"directNativeLoadID", "1", 1},
  {"directNativeLoad", "\"North\"", 3},
  {"nativeAlias", "\"North\"", 3},
  {"nativeNestedAlias", "\"South\"", 5},
  {"nativeNullable", "\"North\"", 3},
  {"nativeScalar", "\"North\"", 3},
  {"nativeName", "\"North\"", 3},
  {"nativeAwaitName", "\"North\"", 3},
  {"nativeID", "1", 1},
  {"nativeNestedInput", "\"South\"", 5},
  {"nativeNestedOutput", "\"South\"", 5},
  {"nativeEnvelopeWriteCopy", "\"North\"", 3},
  {"nativeEnvelopeReadCopy", "\"North\"", 3},
  {"nativeEnvelopeWithoutCopy", "\"North\"", 3},
  {"nativeEnvelopeFreshChild", "\"North\"", 3},
  {"nativeEnvelopeBorrowedChild", "\"North\"", 3},
  {"nativeEnvelopeOtherSlot", "\"North\"", 3},
  {"nativeEnvelopeReplaceHolder", "1", 1},
  {"nativeUnopenedGrandchild", "\"North\"", 3},
  {"nativeUnopenedRows", "\"North\"", 3},
  {"nativeDirectRows", "\"North\"", 3},
  {"nativeSiblingsPreserveWrittenArticle", "\"North\"", 3},
  {"nativePrivateBoxesDoNotShare", "1", 1},
  {"nativeQueryKeepsAuthorPath", "\"North\"", 4},
  {"nativeQueryRecursivePath", "\"North\"", 9},
  {"nativePackAfterWrite", "\"North\"", 3},
  {"nativeWriteAfterUnpack", "\"North\"", 3},
  {"nativeUnpackWrittenArticle", "\"North\"", 3},
  {"nativeUnpackWrittenRowArticle", "\"North\"", 3},
  {"nativeUnpackedArticleRetainsPointer", "\"North\"", 3},
  {"nativeUnpackAcrossValueWrapper", "\"North\"", 3},
  {"nativeUnpackWrittenDescendant", "\"North\"", 3},
  {"nativeRecursiveForward", "\"North\"", 3},
  {"nativeEnvelopeLazyCopy", "\"North\"", 3},
  {"nativeEnvelopeOpenedCopy", "\"North\"", 3},
  {"nativeEnvelopeRetainsUnopenedChild", "1", 1},
  {"nativeListAlias", "\"North\"", 3},
  {"nativeQueryListOutput", "\"North\"", 5},
  {"nativeQueryListInput", "\"North\"", 5},
  {"nativeQueryListID", "1", 3},
  {"nativeQueryListSeparate", "1", 5},
  {"nativeCreatedList", "\"North\"", 3},
  {"nativeEmptyList", "\"empty\"", 0},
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
    t.Errorf("expected 200 %s, got %v", test.data, err)
   }
   if test.name == "nativeEmptyList" && len(sql) != 0 { t.Fatalf("empty list queried the database: %v", sql) }
   if len(sql) != test.reads { t.Fatalf("expected %d SELECTs, got %d", test.reads, len(sql)) }
   if test.name == "nativeQueryRecursivePath" {
    for _, table := range []string{"native_steps", "authors", "publishers"} {
     reads := 0
     for _, statement := range sql {
      if strings.Contains(statement, "FROM \"" + table + "\"") {
       reads++
      }
     }
     if reads != 3 {
      t.Fatalf("expected three reads of %s, got %d: %q", table, reads, sql)
     }
    }
    return
   }
   if strings.HasPrefix(test.name, "nativeStored") {
    want := []string{"bins","articles","authors","publishers","authors","publishers"}
    for i,query := range sql {
     if !strings.Contains(query, "FROM \""+want[i]+"\"") { t.Fatalf("query %d should read %s", i, want[i]) }
    }
    return
   }
   if test.name=="nativeQueryKeepsAuthorPath" {
    if !strings.Contains(sql[0], "FROM \"holders\"") { t.Fatalf("missing original query: %v",sql) }
    sql=sql[1:]
   }
   if strings.HasPrefix(test.name, "nativeQueryList") {
    if !strings.Contains(sql[0], "FROM \"holders\"") || !strings.Contains(sql[1], "FROM \"articles\"") {
     t.Fatalf("native argument did not retain its declared fields: %v", sql)
    }
    sql = sql[2:]
    if test.name == "nativeQueryListSeparate" {
     if !strings.Contains(sql[0], "FROM \"holders\"") || !strings.Contains(sql[1], "FROM \"articles\"") {
      t.Fatalf("independent list did not read its own relation: %v", sql)
     }
     sql = sql[2:]
    }
   }
   if len(sql) == 1 {
    if !strings.HasPrefix(sql[0], "SELECT \"id\" FROM \"articles\"") {
     t.Fatal("ID-only entry loaded unrelated fields")
    }
    return
   }
   tables := []string{"FROM \"articles\"", "FROM \"authors\"", "FROM \"publishers\""}
   switch test.name {
   case "nativeFresh":
    tables = append(tables, tables...)
   case "nativeNestedAlias", "nativeNestedInput", "nativeNestedOutput":
    tables = append(tables, tables[1:]...)
   }
   for i, want := range tables[:min(len(sql), len(tables))] {
    if !strings.Contains(sql[i], want) { t.Fatalf("query %d should read %s", i, want) }
   }
  })
 }
}
`

// A recursive model can reach itself through a relation. Unrelated
// models and computed values never introduce a storage alias.
func TestProjectionNativeRelationGraph(t *testing.T) {
	for _, count := range []int{1, 32, 33, 40} {
		a, nodes := nativeTestGraph(count)
		unrelated := &ast.ModelDecl{Name: "Other"}
		a.models[unrelated.Name] = unrelated
		root, leaf := nodes[0], nodes[len(nodes)-1]
		root.Fields = append(root.Fields, &ast.FieldDecl{Name: "display", Type: &ast.TypeRef{Name: unrelated.Name}, Computed: &ast.ComputedField{}})
		if !a.nativeReaches(root, leaf) || !a.nativeReaches(root, root) || a.nativeReaches(root, unrelated) {
			t.Fatalf("wrong reachable types in a %d-model cycle", count)
		}
	}
}

func nativeTestGraph(count int) (*loadDemandAnalysis, []*ast.ModelDecl) {
	a := &loadDemandAnalysis{models: make(map[string]*ast.ModelDecl)}
	nodes := make([]*ast.ModelDecl, count)
	for i := range nodes {
		name := fmt.Sprintf("Model%d", i)
		nodes[i] = &ast.ModelDecl{Name: name}
		a.models[name] = nodes[i]
	}
	for i, node := range nodes {
		next := nodes[(i+1)%count]
		node.Fields = []*ast.FieldDecl{{Name: "next", Type: &ast.TypeRef{Name: next.Name, Nullable: true}},
			{Name: "root", Type: &ast.TypeRef{Name: nodes[0].Name, Nullable: true}}}
	}
	return a, nodes
}

func BenchmarkNativeRelationGraph(b *testing.B) {
	for _, count := range []int{4, 32, 128, 1024} {
		a, nodes := nativeTestGraph(count)
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if !a.nativeReaches(nodes[0], nodes[count-1]) {
					b.Fatal("missing child")
				}
			}
		})
	}
}

// Two wrapper fields of the same declared type can reach one shared
// descendant. Follow its current child once without inventing a copy.
func TestProjectionNativeSharedDescendant(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	parent, child := newLoadObject(nil), newLoadObject(nil)
	parent.set("next", []loadOrigin{loadObjectOrigin(child)})
	slots := &loadInitial{}
	slots.set(node.Name, []loadOrigin{loadObjectOrigin(parent)})
	model := nativeReferenceModel{decl: node, descendants: slots}
	inputs := &nativeReference{model: model, next: &nativeReference{model: model}}
	var seen nativeWalk
	refs := a.nativeArgumentChildren(node, inputs, nil, &seen)
	actual := a.nativeAliases(refs, node, nil)
	if len(seen.objects) != 2 || len(actual) != 1 || actual[0].demand.object != child {
		t.Fatalf("shared descendant resolved to %v from %d objects", actual, len(seen.objects))
	}
}

func BenchmarkNativeWrapperChain(b *testing.B) {
	for _, count := range []int{2, 8, 24} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString(writebackHolderModels)
			source.WriteString(`
model Layer @noTime {
  id: Int @id
  nested: Layer? @by(id -> id)
  post: Holder? @by(id -> id)
}
fn createLayer(input: Holder?): Result<Layer> @native
fn addLayer(input: Layer): Result<Layer> @native
fn readArticle(input: Layer): Result<Article?> @native

fn addPost(holder: Holder) { holder.article = Article.find(id: 1) }
api readThroughLayers(): String {
  val original = Holder { id: 1, article: null }
  val wrapper0 = createLayer(original)?
`)
			for i := range count {
				fmt.Fprintf(&source, "  val wrapper%d = addLayer(wrapper%d)?\n", i+1, i)
			}
			fmt.Fprintf(&source, `  addPost(original)
  val article = readArticle(wrapper%d)?
  return article?.author?.publisher?.name ?: "missing"
}
`, count)
			benchmarkNativeProjection(b, source.String())
		})
	}
}

// A native echo can return any reachable pointer, including a new one.
// Merely passing the result on must not enumerate all paths in a cycle.
func TestProjectionNativeRecursiveEcho(t *testing.T) {
	for _, kind := range []string{"opaque", "external", "query"} {
		t.Run(kind, func(t *testing.T) {
			a, nodes := nativeTestGraph(1)
			node := nodes[0]
			original := newLoadObject(nil)
			switch kind {
			case "opaque":
				original.origin.opaqueMembers = true
			case "external":
				a.markExternal(original, true)
			case "query":
				original.base = []loadOrigin{{demand: &loadDemand{model: node.Name}}}
			}
			values := []loadOrigin{loadObjectOrigin(original)}
			for step := 1; step <= 6; step++ {
				var seen nativeWalk
				refs := a.nativeReferences(values, node.Name, true, nil, &seen)
				fresh := newLoadObject(nil)
				fresh.origin.opaqueMembers = true
				fresh.initialFields().native = refs
				values = a.nativeAliases(refs, node, []loadOrigin{loadObjectOrigin(fresh)})
				if !hasLoadOrigin(values, loadObjectOrigin(original)) || len(values) > 1+step*(len(node.Fields)+2) {
					t.Fatalf("echo %d retained %d roots for a two-field recursive %s", step, len(values), kind)
				}
			}
		})
	}
}

func BenchmarkNativeRecursiveEcho(b *testing.B) {
	for _, count := range []int{2, 4, 6, 16, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString(`
model Node @noTime {
 id: Int @id
 left: Node? @by(id -> id)
 right: Node? @by(id -> id)
}
fn newNode(): Result<Node?> @native
fn echoNode(node: Node?): Result<Node?> @native
fn addLeft(node: Node) { node.left = Node.find(id: 1) }
api recursive(): Int {
 val n0 = newNode()?
`)
			for i := range count {
				fmt.Fprintf(&source, "  val n%d = echoNode(n%d)?\n", i+1, i)
			}
			fmt.Fprintf(&source, `  val result = n%d
  if result != null {
    addLeft(result)
    return result.left?.id ?: 0
  }
  return 0
}
`, count)
			benchmarkNativeProjection(b, source.String())
		})
	}
}

// Mutating one concrete row replaces its old pointer. A slot representing
// several possible descendants still needs the other rows' references.
func TestProjectionNativeOverwritingDescendants(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	member := &ast.MemberExpr{Field: "next"}
	member.SetTypeTag(node.Name)
	member.SetNullable(true)
	stmt := &ast.AssignStmt{Target: member, Value: member, Op: "="}
	slots := &loadInitial{}
	ref := &nativeReference{model: nativeReferenceModel{decl: node, descendants: slots}}
	for _, captured := range []bool{false, true} {
		summary := a.nativeAliases(ref, node, nil)
		if captured {
			summary = newLoadCapture().origins(summary)
		}
		for _, base := range [][]loadOrigin{summary, {loadObjectOrigin(newLoadObject(nil))}} {
			object := base[0].demand.object
			old, other := loadObjectOrigin(newLoadObject(nil)), loadObjectOrigin(newLoadObject(nil))
			object.set(member.Field, []loadOrigin{old})
			if !a.assignObject(base, member, []loadOrigin{other}, stmt) || !a.assignObject(base, member, nil, stmt) {
				t.Fatal("assignment failed")
			}
			values := a.objectField(object, member)
			if object == summary[0].demand.object {
				if !hasLoadOrigin(values, old) || !hasLoadOrigin(values, other) {
					t.Fatalf("one write erased another possible descendant (capture=%v)", captured)
				}
			} else if len(values) != 0 {
				t.Fatal("ordinary replacement retained an obsolete pointer")
			}
		}
	}
}

// A resolver can keep a reference to an input field before it is opened.
// A later write through that field must still be visible at the next call.
func TestProjectionNativeOpensCapturedMember(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	root, child := newLoadObject(nil), newLoadObject(nil)
	a.markExternal(root, true)
	var seen nativeWalk
	refs := a.nativeReferences([]loadOrigin{loadObjectOrigin(root)}, node.Name, false, nil, &seen)
	bound := a.nativeAliases(refs, node, nil)
	if len(bound) != 2 {
		t.Fatalf("expected the two distinct input slots, got %d", len(bound))
	}
	bound[0].demand.object.set("next", []loadOrigin{loadObjectOrigin(child)})
	seen = nativeWalk{}
	deeper := a.nativeArgumentChildren(node, refs, nil, &seen)
	if !hasLoadOrigin(a.nativeAliases(deeper, node, nil), loadObjectOrigin(child)) {
		t.Fatal("the earlier handle lost its current query")
	}
}

// Each input group describes the same set of possible descendants wherever
// it is referenced. Parallel edges must not multiply the reference journal.
func TestProjectionNativeParallelEdges(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	left, right := newLoadObject(nil), newLoadObject(nil)
	left.origin.opaqueMembers, right.origin.opaqueMembers = true, true
	values := []loadOrigin{loadObjectOrigin(left), loadObjectOrigin(right)}
	var seen nativeWalk
	refs := a.nativeReferences(values, node.Name, true, nil, &seen)
	aliases := a.nativeAliases(refs, node, nil)
	if len(aliases) != 4 {
		t.Fatalf("separate native arguments were conflated: %d", len(aliases))
	}
	seen = nativeWalk{}
	again := a.nativeReferences(aliases, node.Name, true, nil, &seen)
	groups := make(map[*loadInitial]int)
	for r := again; r != nil; r = r.next {
		if group := r.model.descendants; group != nil {
			groups[group]++
		}
	}
	if len(groups) != 2 {
		t.Fatalf("expected one descendant group per fresh input, got %d", len(groups))
	}
	for _, count := range groups {
		if count != 1 {
			t.Fatalf("forwarded the same group %d times", count)
		}
	}
}

// The same native input can contain both a leaf and an unrelated object.
// Passing only the leaf on cannot reintroduce the whole original wrapper.
func TestProjectionNativeForwardingNarrowsType(t *testing.T) {
	a, nodes := nativeTestGraph(4)
	wrapper, leaf, other, child := nodes[0], nodes[1], nodes[2], nodes[3]
	leaf.Fields = nil
	other.Fields = other.Fields[:1]
	child.Fields = nil
	wrapper.Fields[1].Type.Name = other.Name
	slot := &loadInitial{}
	refs := &nativeReference{model: nativeReferenceModel{decl: wrapper, descendants: slot}}
	leafSources := a.nativeAliases(refs, leaf, nil)
	otherSources := a.nativeAliases(refs, other, nil)
	if len(leafSources) != 1 || len(otherSources) != 1 {
		t.Fatal("both members should be reachable from the wrapper")
	}
	var seen nativeWalk
	forwarded := a.nativeReferences(leafSources, leaf.Name, false, nil, &seen)
	if len(a.nativeAliases(forwarded, other, nil)) != 0 {
		t.Fatal("a leaf cannot return its sibling")
	}
	seen = nativeWalk{}
	forwarded = a.nativeReferences(otherSources, other.Name, false, nil, &seen)
	if len(a.nativeAliases(forwarded, leaf, nil)) != 0 || len(a.nativeAliases(forwarded, other, nil)) != 0 || len(a.nativeAliases(forwarded, child, nil)) != 1 {
		t.Fatal("a value argument can return its child, not its own or sibling storage")
	}
}

// A type filter that rejects the first view may accept a later view
// of the same group. Visit both views, merging matching descendants.
func TestProjectionNativeSharedViews(t *testing.T) {
	a, nodes := nativeTestGraph(4)
	left, right, other, chosen := nodes[0], nodes[1], nodes[2], nodes[3]
	left.Fields = left.Fields[:1]
	left.Fields[0].Type.Name = other.Name
	right.Fields = right.Fields[:1]
	right.Fields[0].Type.Name = chosen.Name
	other.Fields = nil
	chosen.Fields = nil
	slots := &loadInitial{}
	leftView := nativeReferenceModel{decl: left, descendants: slots}
	rightView := nativeReferenceModel{decl: right, descendants: slots}
	refs := &nativeReference{model: leftView, next: &nativeReference{model: rightView}}
	if len(a.nativeAliases(refs, chosen, nil)) != 1 {
		t.Fatal("the unrelated view consumed the matching descendant")
	}
}

// A recursive model may offer two different next nodes to an opaque
// resolver. Both edges must keep their precise query source across calls.
func TestProjectionNativeRecursiveQueryEdges(t *testing.T) {
	source, models := parallelQueryDemand(3)
	root := nativeSelectionGraph(relationBusinessPaths(source, models), source.branches())
	for _, a := range []string{"root", "next"} {
		for _, b := range []string{"root", "next"} {
			for _, c := range []string{"root", "next"} {
				path := []string{a, b, c, "name"}
				node := root
				for _, field := range path {
					node = node.fields[field]
					if node == nil {
						t.Fatalf("missing %q in path %v", field, path)
					}
				}
				if len(node.fields) != 0 {
					t.Fatalf("scalar path %v has children", path)
				}
			}
		}
	}
}

func parallelQueryDemand(depth int) (*loadDemand, map[string]*ast.ModelDecl) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	node.Fields = append(node.Fields, &ast.FieldDecl{Name: "name", Type: &ast.TypeRef{Name: "String"}})
	source := &loadDemand{model: node.Name}
	values := []loadOrigin{loadObjectOrigin(newLoadObject([]loadOrigin{{demand: source}}))}
	for range depth {
		var seen nativeWalk
		refs := a.nativeReferences(values, node.Name, false, nil, &seen)
		values = a.nativeAliases(refs, node, nil)
	}
	member := &ast.MemberExpr{Field: "name"}
	member.SetTypeTag("String")
	a.consume(a.memberOrigins(values, member))
	return source, a.models
}

func parallelQueryProjection(depth int) loadProjection {
	source, models := parallelQueryDemand(depth)
	return projectionForDemand(source, pruneSelectionPrefixes(relationBusinessPaths(source, models)))
}

func TestProjectionNativeParallelQuerySize(t *testing.T) {
	const depth = 32
	plan := parallelQueryProjection(depth).logic
	for _, field := range []string{"root", "next", "name"} {
		count := strings.Count(plan, `Name: "`+field+`"`)
		if count == 0 || count > 2*depth {
			t.Fatalf("depth %d emits %d instances of %s in %d bytes of Go", depth, count, field, len(plan))
		}
	}
}

func BenchmarkNativeParallelProjection(b *testing.B) {
	for _, depth := range []int{3, 7} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if parallelQueryProjection(depth).logic == "" {
					b.Fatal("empty selection")
				}
			}
		})
	}
}

func TestProjectionNativeSharedBranchIsolation(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	for _, leaf := range []string{"title", "count", "name"} {
		node.Fields = append(node.Fields, &ast.FieldDecl{Name: leaf, Type: &ast.TypeRef{Name: "String"}})
	}
	child := &loadDemand{model: node.Name, paths: [][]string{{"name"}}}
	source := &loadDemand{model: node.Name, paths: [][]string{{"root", "next", "title"}, {"root", "next", "name"}, {"root", "root", "count"}}}
	names := []string{"next", "root"}
	source.addBranch(nativeBranch{prefix: []string{"root"}, names: names, child: child}, a.models)
	root := nativeSelectionGraph(source.paths, source.branches())
	left, right := root.fields["root"].fields["next"], root.fields["root"].fields["root"]
	if left.fields["title"] == nil || right.fields["count"] == nil || left.fields["count"] != nil || right.fields["title"] != nil || left.fields["name"] == nil || right.fields["name"] == nil {
		t.Fatalf("branch fields mixed: %v %v", left.fields, right.fields)
	}
	other := &loadDemand{model: node.Name}
	other.includeBranches(source, nil)
	other.addClientPath([]string{"next"}, []string{"row"})
	if !other.client || other.clientPaths() == nil || other.branches() == nil {
		t.Fatal("mapped client path dropped the static branch")
	}
	other.addClientPath(nil, nil)
	other.addClientPath([]string{"root"}, nil)
	projection := projectionForDemand(other, nil)
	if projection.clientSelection != nil || !projection.client || !projection.shared || !strings.Contains(mergeReadSelection(projection, "client"), "selection.MergeReadOnly(client, ") {
		t.Fatalf("full client selection lost static branches: %+v", projection)
	}
	if strings.Contains(projection.logic, "title") || strings.Contains(projection.logic, "count") || !strings.Contains(projection.logic, "name") {
		t.Fatalf("independent reads were mixed: %s", projection.logic)
	}
}

func TestProjectionNativeUnionSharesSuffix(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	node := nodes[0]
	empty := &loadDemand{model: node.Name}
	shared := &loadDemand{model: node.Name, paths: [][]string{{"id"}}}
	left := &loadDemand{model: node.Name}
	right := &loadDemand{model: node.Name}
	edge := nativeBranch{names: []string{"root", "next"}, child: shared}
	left.addBranch(edge, a.models)
	right.addBranch(edge, a.models)
	both := &loadDemand{model: node.Name}
	both.addBranch(nativeBranch{names: edge.names, child: left}, a.models)
	both.addBranch(nativeBranch{names: edge.names, child: right}, a.models)
	both.addBranch(nativeBranch{names: []string{"empty"}, child: empty}, a.models)
	root := nativeSelectionGraph(nil, both.branches())
	if root.fields["root"] != root.fields["next"] || root.fields["root"].fields["next"].fields["id"] == nil || root.fields["empty"] != nil {
		t.Fatalf("equivalent suffix pair not shared: %v", root.fields)
	}
}

func TestProjectionNativeReadSelectionOnce(t *testing.T) {
	source, models := parallelQueryDemand(6)
	expr := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: source.model}, Field: "find"}}
	for _, client := range []bool{false, true} {
		source.client = client
		c := compiler{models: models, queryRelations: queryDemands{expr: source}.relations(models)}
		code := c.hydratedQuery(expr, "find()")
		if count := strings.Count(code, "func() []*selection.Field {"); count != 1 {
			t.Errorf("client %v emitted %d copies of the selection", client, count)
		}
	}
}

func TestProjectionNativeOpenedSibling(t *testing.T) {
	a, nodes := nativeTestGraph(1)
	model := nodes[0]
	source := &loadDemand{model: model.Name}
	row := newLoadObject([]loadOrigin{{demand: source}})
	row.origin.nativeIndirect = true
	left := &ast.MemberExpr{Field: "next"}
	left.SetTypeTag(model.Name)
	right := &ast.MemberExpr{Field: "root"}
	right.SetTypeTag(model.Name)
	before := a.initialObjectField(row, left)
	after := a.nativeInputField(row, right)
	if len(before) != 1 || len(after) != 1 || before[0].demand == after[0].demand || source.branches() != nil {
		t.Fatalf("an already-opened child was coalesced with its sibling")
	}
}

func TestProjectionNativeForwardedReadSelection(t *testing.T) {
	demand := &loadDemand{model: "Node"}
	demand.addClientPath(nil, []string{"left"})
	demand.addClientPath(nil, []string{"right"})
	paths := [][]string{{"author", "name"}}
	projection := projectionForDemand(demand, paths)
	for _, client := range []string{functionSelectionParameter, "_writeFields0"} {
		body := projectionSelection(projection, client)
		if strings.Count(body, "selection.MergeReadOnly(") != 2 || strings.Count(body, "selection.At("+client) != 2 {
			t.Errorf("forwarded projection must keep shared children: %s", body)
		}
	}
}

func nativeRecordFixture() loadDemandAnalysis {
	return loadDemandAnalysis{
		models: map[string]*ast.ModelDecl{
			"Story": {Name: "Story", Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "title", Type: &ast.TypeRef{Name: "String"}},
				{Name: "related", Type: &ast.TypeRef{Name: "Story", Nullable: true}},
				{Name: "computed", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{}},
			}},
		},
		records: map[string]*ast.TypeDecl{
			"Box": {Name: "Box", Fields: []*ast.FieldDecl{
				{Name: "story", Type: &ast.TypeRef{Name: "Story"}},
				{Name: "copy", Type: &ast.TypeRef{Name: "Story"}},
				{Name: "parent", Type: &ast.TypeRef{Name: "Box", Nullable: true}},
			}},
		},
	}
}

func TestProjectionNativeRecordLayout(t *testing.T) {
	a := nativeRecordFixture()
	q := &loadDemand{model: "Box"}
	for range 32 {
		a.nativeRecordRead(loadOrigin{demand: q})
	}
	a.nativeRecordRead(loadOrigin{demand: q, path: []string{"parent"}})
	other := &loadDemand{model: "Box"}
	a.nativeRecordRead(loadOrigin{demand: other})
	edges := q.branches().edges
	if len(edges) != 2 || len(edges[0].prefix) != 0 || strings.Join(edges[1].prefix, ".") != "parent" {
		t.Fatalf("repeated calls must share a layout without collapsing distinct prefixes, got %d branches", len(edges))
	}
	layout := edges[0].child
	if layout != edges[1].child || layout != other.branches().edges[0].child {
		t.Fatal("expected one immutable record layout per root type")
	}
	if fmt.Sprint(layout.paths) != "[[parent]]" {
		t.Fatalf("recursive slot must stay finite and selected: %v", layout.paths)
	}
	pair := layout.branches().edges
	if len(pair) != 2 || pair[0].child != pair[1].child || fmt.Sprint(pair[0].child.paths) != "[[id] [title]]" {
		t.Fatalf("stored fields under sibling wrappers = %v", pair)
	}
	for _, path := range [][]string{{"unknown"}, {"story", "title"}} {
		q := &loadDemand{model: "Box"}
		a.nativeRecordRead(loadOrigin{demand: q, path: path})
		if q.branches() != nil || len(q.paths) != 1 || strings.Join(q.paths[0], ".") != strings.Join(path, ".") {
			t.Fatalf("leaf should keep its exact read: %v", q.paths)
		}
	}
}

func BenchmarkNativeRecordLayout(b *testing.B) {
	for _, calls := range []int{1, 32} {
		b.Run(fmt.Sprint(calls), func(b *testing.B) {
			base := nativeRecordFixture()
			b.ReportAllocs()
			for b.Loop() {
				a := base
				q := &loadDemand{model: "Box"}
				for range calls {
					a.nativeRecordRead(loadOrigin{demand: q})
				}
				if q.branches() == nil {
					b.Fatal("missing record selection")
				}
			}
		})
	}
}

func TestProjectionNativeIndirectRecordSlots(t *testing.T) {
	a := nativeRecordFixture()
	source := &loadDemand{model: "Box"}
	row := newLoadObject([]loadOrigin{{demand: source}})
	row.origin.nativeIndirect = true
	read := func(name string) *loadObject {
		field := &ast.MemberExpr{Field: name}
		field.SetTypeTag("Story")
		values := a.nativeInputField(row, field)
		if len(values) != 1 || values[0].demand.object == nil {
			t.Fatalf("missing record slot %q", name)
		}
		return values[0].demand.object
	}
	story, copy := read("story"), read("copy")
	if story == copy || story != read("story") || copy != read("copy") {
		t.Fatal("distinct record slots must retain their own bindings")
	}
	title := &ast.MemberExpr{Field: "title"}
	title.SetTypeTag("String")
	a.memberOrigins(story.base, title)
	if fmt.Sprint(source.paths) != "[[story title]]" || source.branches() != nil {
		t.Fatalf("an indirect record field became a model relation: %v", source.paths)
	}
}

func TestProjectionNativeCyclicResponse(t *testing.T) {
	a := nativeRecordFixture()
	source := &loadDemand{model: "Story"}
	row := newLoadObject([]loadOrigin{{demand: source}})
	row.origin.nativeIndirect = true
	values := []loadOrigin{loadObjectOrigin(row)}
	row.set("related", values)
	a.resultType = &ast.TypeRef{Name: "Story"}
	a.returnedAt(&ast.Ident{Name: "row"}, values, nil, nil)
	if !source.client || !selectionPathCovered([]string{"title"}, source.paths) {
		t.Fatalf("lost response selection after a recursive slot: %+v", source)
	}
}

func TestProjectionNativeConvergingMembers(t *testing.T) {
	a := loadDemandAnalysis{}
	shared := loadObjectOrigin(newLoadObject(nil))
	other := loadObjectOrigin(newLoadObject(nil))
	var origins []loadOrigin
	for i := range 32 {
		outer := newLoadObject(nil)
		outer.origin.opaqueMembers = true
		fields := []loadOrigin{shared}
		if i == 15 {
			fields = append(fields, other)
		}
		outer.set("row", fields)
		origins = append(origins, loadObjectOrigin(outer))
	}
	actual := a.memberOrigins(origins, &ast.MemberExpr{Field: "row"})
	if len(actual) != 2 || actual[0].demand != shared.demand || actual[1].demand != other.demand {
		t.Fatalf("expected two distinct rows in encounter order, got %d origins", len(actual))
	}
}
