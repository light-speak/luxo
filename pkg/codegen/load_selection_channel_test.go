package codegen

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const channelProjectionModels = `
model CarrierPublisher @noTime { id: Int @id name: String }
model CarrierAuthor @noTime {
  id: Int @id
  publisherId: Int
  publisher: CarrierPublisher? @by(publisherId -> id)
}
model CarrierArticle @noTime {
  id: Int @id
  authorId: Int
  author: CarrierAuthor? @by(authorId -> id)
}
`

const channelProjectionQueries = channelForwarding + channelModelCases + channelAsyncAnonymous + `
type CarrierBox { row: CarrierArticle }
`

const channelAsyncAnonymous = `
api channelAsyncAnonymous(): String {
  val inq = Channel<CarrierArticle>(1)
  val result = Channel<String>(1)
  async {
    val item = <-inq
    result <- (item.author?.publisher?.name ?: "")
  }
  inq <- CarrierArticle.find(1)
  return <-result
}
`

const channelForwarding = `
fn forwardQueue(input: Channel<CarrierArticle>): Channel<CarrierArticle> {
  return input
}
api channelForward(): String {
  val out = Channel<CarrierArticle>(1)
  val forwarded = forwardQueue(out)
  out <- CarrierArticle.find(1)
  val row = <-forwarded
  return row.author?.publisher?.name ?: ""
}
`

const channelModelCases = `
api channelNested(): String {
  val inner = Channel<CarrierArticle>(1)
  val outer = Channel<Channel<CarrierArticle>>(1)
  outer <- inner
  val forwarded = <-outer
  inner <- CarrierArticle.find(1)
  val row = <-forwarded
  return row.author?.publisher?.name ?: ""
}
api channelBox(): String {
  val out = Channel<CarrierBox>(1)
  out <- CarrierBox { row: CarrierArticle.find(1) }
  val item = <-out
  return item.row.author?.publisher?.name ?: ""
}
api channelList(): String {
  val out: Channel<[CarrierArticle]> = Channel(1)
  out <- CarrierArticle.findMany(id: 1)
  val rows = <-out
  for item in rows {
    return item.author?.publisher?.name ?: ""
  }
  return ""
}
api channelNullable(): String {
  val out: Channel<CarrierArticle?> = Channel(2)
  out <- null
  out <- CarrierArticle.find(1)
  val first = <-out
  if first != null { return "" }
  val second = <-out
  return second?.author?.publisher?.name ?: ""
}
api channelAsyncFactoryPair(): String {
  val left = carrierQueue()
  val right = carrierQueue()
  val result = Channel<String>(1)
  startCarrierReader(right, result)
  val id = Channel<Int>(1)
  async { id <- carrierID(left) }
  val _ = sendCarrier(left, 1)
  val _ = sendCarrier(right, 2)
  val key = <-id
  val name = <-result
  if key == 1 { return name }
  return ""
}
api channelAsyncSender(): String {
  val queue = carrierQueue()
  async { queue <- CarrierArticle.find(1) }
  return carrierPublisher(queue)
}
fn startCarrierReader(queue: Channel<CarrierArticle>, result: Channel<String>) {
  async {
    result <- carrierPublisher(queue)
  }
}
api channelAsyncAcrossFunctions(): String {
  val out = carrierQueue()
  val result = Channel<String>(1)
  startCarrierReader(out, result)
  val _ = sendCarrier(out, 2)
  return <-result
}
api channelAsyncRelay(): String {
  val first = Channel<CarrierArticle>(0)
  val second = Channel<CarrierArticle>(0)
  val result = Channel<String>(1)
  startCarrierReader(second, result)
  async {
    val _ = relayCarrier(first, second)
  }
  val _ = sendCarrier(first, 1)
  return <-result
}
api channelAsyncReturn(): CarrierArticle {
  val first = Channel<CarrierArticle>(0)
  val second = Channel<CarrierArticle>(0)
  async {
    val _ = relayCarrier(first, second)
  }
  val _ = sendCarrier(first, 1)
  return <-second
}
fn drainCarrier(incoming: Channel<CarrierArticle>): String {
  var name = ""
  for item in incoming { name = item.author?.publisher?.name ?: "" }
  return name
}
api channelLoopReader(): String {
  val out = Channel<CarrierArticle>(1)
  val _ = sendCarrier(out, 1)
  out.close()
  return drainCarrier(out)
}
api channelDrop(): Int {
  val out = Channel<CarrierArticle>(1)
  out <- CarrierArticle.find(1)
  return when {
    <-out -> 1
    else -> 0
  }
}
api channelSendLoop(): String {
  val out = Channel<CarrierArticle>(1)
  for id in [1] {
    out <- CarrierArticle.find(id)
  }
  return carrierPublisher(out)
}
api channelAsyncConsumer(): String {
  val out = Channel<CarrierArticle>(0)
  val result = Channel<String>(1)
  async {
    result <- carrierPublisher(out)
  }
  val _ = sendCarrier(out, 1)
  return <-result
}
fn sendCarrier(out: Channel<CarrierArticle>, id: Int): Int {
  out <- CarrierArticle.find(id)
  return 1
}
fn carrierID(incoming: Channel<CarrierArticle>): Int {
  val item = <-incoming
  return item.id
}
fn carrierPublisher(incoming: Channel<CarrierArticle>): String {
  val item = <-incoming
  return item.author?.publisher?.name ?: ""
}
fn carrierRow(incoming: Channel<CarrierArticle>): CarrierArticle {
  return <-incoming
}
fn relayCarrier(incoming: Channel<CarrierArticle>, outgoing: Channel<CarrierArticle>): Int {
  val article = <-incoming
  outgoing <- article
  return 1
}
fn carrierQueue(): Channel<CarrierArticle> {
  val out = Channel<CarrierArticle>(1)
  return out
}
api channelBuffered(): String {
  val out: Channel<CarrierArticle> = Channel(1)
  val sent = sendCarrier(out, 1)
  if sent == 1 { return carrierPublisher(out) }
  return ""
}
api channelParallel(): String {
  val selected: Channel<CarrierArticle> = Channel(0)
  val other: Channel<CarrierArticle> = Channel(0)
  val alias = selected
  val (name, sent, id, written) = await {
    carrierPublisher(alias)
    sendCarrier(selected, 1)
    carrierID(other)
    sendCarrier(other, 2)
  }
  if sent + written == id { return name }
  return ""
}
api channelInline(): String {
  val out: Channel<CarrierArticle> = Channel(1)
  out <- CarrierArticle.find(1)
  val item = <-out
  return item.author?.publisher?.name ?: ""
}
api channelResponse(): CarrierArticle {
  val out: Channel<CarrierArticle> = Channel(0)
  val (item, sent) = await { carrierRow(out) sendCarrier(out, 1) }
  if sent == 1 { return item }
  throw error.NotFound
}
api channelBranch(): String {
  val left: Channel<CarrierArticle> = Channel(1)
  val right: Channel<CarrierArticle> = Channel(1)
  val _ = sendCarrier(right, 1)
  return when {
    <-left -> { item -> item.author?.publisher?.name ?: "left" }
    <-right -> { item -> item.author?.publisher?.name ?: "" }
    else -> ""
  }
}
api channelRelay(): String {
  val first: Channel<CarrierArticle> = Channel(0)
  val second: Channel<CarrierArticle> = Channel(0)
  val (name, relayed, sent) = await {
    carrierPublisher(second)
    relayCarrier(first, second)
    sendCarrier(first, 1)
  }
  if relayed + sent == 2 { return name }
  return ""
}
api channelLoop(): String {
  val out = carrierQueue()
  val _ = sendCarrier(out, 1)
  out.close()
  var name = ""
  for article in out {
    name = article.author?.publisher?.name ?: ""
  }
  return name
}
`

func TestGeneratedChannelModelProjection(t *testing.T) {
	runChannelProjectionFixture(t, "", channelProjectionQueries, channelProjectionCases)
}

const loopChannelRelations = `
model CarrierNode @noTime {
  id: Int @id
  name: String
  parentId: Int?
  parent: CarrierNode? @by(parentId -> id)
}
type CarrierState { row: CarrierNode? }

api directSelfChain(): String {
  val row = CarrierNode.find(id: 1)
  return row.parent?.parent?.parent?.parent?.parent?.name ?: "missing"
}

api loopSelfChain(): String {
  val state = CarrierState { row: CarrierNode.find(id: 1) }
  for step in [1, 2, 3, 4, 5] {
    val row = state.row
    state.row = row?.parent
  }
  return state.row?.name ?: "missing"
}

api channelSelfChain(): String {
  val queue = Channel<CarrierNode?>(1)
  queue <- CarrierNode.find(id: 1)
  for step in [1, 2, 3, 4, 5] {
    val row = <-queue
    queue <- row?.parent
  }
  val row = <-queue
  return row?.name ?: "missing"
}

api pairSelfChain(): String {
  val state = CarrierState { row: CarrierNode.find(id: 1) }
  for step in [1, 2] {
    state.row = state.row?.parent
  }
  return state.row?.name ?: "missing"
}
api localShortChain(): String {
  val steps = [1]
  val state = CarrierState { row: CarrierNode.find(id: 1) }
  for step in steps {
    state.row = state.row?.parent
  }
  return state.row?.parent?.name ?: "missing"
}

api reboundSelfChain(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1,2,3,4,5] {
    row = row?.parent
  }
  return row?.name ?: "missing"
}

api countSelfChain(steps: [Int]): String {
  val state = CarrierState { row: CarrierNode.find(id: 1) }
  for step in steps {
    state.row = state.row?.parent
  }
  return state.row?.name ?: "missing"
}

api countChannelChain(steps: [Int]): String {
  val queue = Channel<CarrierNode?>(1)
  queue <- CarrierNode.find(id: 1)
  for step in steps {
    val row = <-queue
    queue <- row?.parent
  }
  val row = <-queue
  return row?.name ?: "missing"
}

api countReboundChain(MaxRelationDepth: [Int]): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in (MaxRelationDepth) {
    row = row?.parent
  }
  return row?.name ?: "missing"
}

api overDepthSelfChain(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2, 3, 4, 5, 6] {
    row = row?.parent
  }
  return row?.name ?: "missing"
}

api nullBeforeDepthSelfChain(): String {
  var row: CarrierNode? = CarrierNode.find(id: 6)
  for step in [1, 2, 3, 4, 5, 6] {
    row = row?.parent
  }
  return row?.name ?: "missing"
}

api variableSelfChain(): String {
  val steps = [1, 2, 3, 4, 5]
  val state = CarrierState { row: CarrierNode.find(id: 1) }
  for step in steps {
    state.row = state.row?.parent
  }
  return state.row?.name ?: "missing"
}
`

func TestGeneratedRecursiveRelationWalkControl(t *testing.T) {
	runChannelProjectionFixture(t, "Walk", loopChannelRelations+`
api walkRange(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkDescendingRange(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 2..1 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkMaximumRange(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 9223372036854775807..9223372036854775807 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkBreakAtZeroDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2] {
    if step == 1 { break }
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkBreakAtOneDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..6 {
    if step > 1 { break }
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkContinue(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..4 {
    if step <= 3 { continue }
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkHolderRange(): String {
  val state = CarrierState {row: CarrierNode.find(id: 1)}
  for step in 1..3 {
    val row = state.row
    state.row = row?.parent
  }
  return state.row?.name ?: "missing"
}
api walkChannelContinue(): String {
  val queue = Channel<CarrierNode?>(1)
  queue <- CarrierNode.find(id: 1)
  for step in 1..4 {
    if step == 1 { continue }
    val row = <-queue
    queue <- row?.parent
  }
  val row = <-queue
  return row?.name ?: "missing"
}
api walkNullAtZeroDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 7)
  for step in 1..3 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkNullAtOneDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 6)
  for step in 1..3 {
    if row == null { break }
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkZeroDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkRangeOverDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..6 { row = row?.parent }
  return row?.name ?: "missing"
}
api walkRangeRaisedDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..6 { row = row?.parent }
  return row?.name ?: "missing"
}
`, `{
  {"walkRange", "", "\"three\"", 0, 0, 3},
  {"walkDescendingRange", "", "\"one\"", 0, 0, 1},
  {"walkMaximumRange", "", "\"two\"", 0, 0, 2},
  {"walkBreakAtZeroDepth", "", "\"one\"", 0, 0, 1},
  {"walkBreakAtOneDepth", "", "\"two\"", 0, 0, 2},
  {"walkContinue", "", "\"two\"", 0, 0, 2},
  {"walkHolderRange", "", "\"four\"", 0, 0, 4},
  {"walkChannelContinue", "", "\"four\"", 0, 0, 4},
  {"walkNullAtZeroDepth", "", "\"missing\"", 0, 0, 1},
  {"walkNullAtOneDepth", "", "\"missing\"", 0, 0, 2},
  {"walkZeroDepth", "", "!RelationDepthExceeded", 0, 0, 1},
  {"walkRangeOverDepth", "", "!RelationDepthExceeded", 0, 0, 6},
  {"walkRangeRaisedDepth", "", "\"beyond\"", 0, 0, 7},
}`)
}

func TestGeneratedRecursiveRelationWalkReads(t *testing.T) {
	models := strings.Replace(loopChannelRelations, "  parent: CarrierNode? @by(parentId -> id)", `  parent: CarrierNode? @by(parentId -> id)
  authorId: Int?
  author: CarrierPublisher? @by(authorId -> id)`, 1)
	runChannelProjectionFixture(t, "Reads", models+`
api walkPostParent(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  return row?.parent?.name ?: "missing"
}
api walkPostDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  return row?.parent?.name ?: "missing"
}
api walkPostSkipped(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    if step == 1 { break }
    row = row?.parent
  }
  return row?.parent?.name ?: "missing"
}
api walkLastAuthor(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    row = row?.parent
    name = row?.author?.name ?: name
  }
  return name
}
api walkFilteredAuthor(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..3 {
    if step == 2 { continue }
    row = row?.parent
    if step == 3 { name = row?.author?.name ?: name }
  }
  return name
}
api walkNullAuthor(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 6)
  for step in 1..1 {
    row = row?.parent
    name = row?.author?.name ?: name
  }
  return name
}
api walkAuthorBeforeAdvance(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..3 {
    name = row?.author?.name ?: name
    row = row?.parent
  }
  return name
}
api walkThroughLocal(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2, 3] { row = row?.parent }
  val name = row?.name ?: "missing"
  return name
}
api walkThroughTwoLocals(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2, 3] { row = row?.parent }
  val last = row
  val name = last?.name ?: "missing"
  return name
}
api walkThroughManyLocals(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2, 3] { row = row?.parent }
  val last = row
  val name = last?.name
  val fallback = "missing"
  val result = name ?: fallback
  return result
}
api walkTailAuthor(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  return row?.author?.name ?: "missing"
}
api walkLazyFallback(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    row = row?.parent
    name = row?.name ?: (row?.author?.name ?: name)
  }
  return name
}
api walkShortCircuit(): String {
  var name = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    row = row?.parent
    if step > 2 && (row?.author?.name ?: "") == "South" { name = "unexpected" }
  }
  return name
}
api walkScalarFallback(fallback: String): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2, 3] { row = row?.parent }
  return row?.name ?: fallback
}
api walkVariableFallback(): String {
  val fallback = "local fallback"
  var row: CarrierNode? = CarrierNode.find(id: 7)
  for step in [1, 2, 3] { row = row?.parent }
  return row?.name ?: fallback
}
`, `{
  {"walkPostParent", "", "\"four\"", 0, 0, 4},
  {"walkPostDepth", "", "!RelationDepthExceeded", 0, 0, 3},
  {"walkPostSkipped", "", "\"two\"", 0, 0, 2},
  {"walkLastAuthor", "", "\"South\"", 0, 0, 5},
  {"walkFilteredAuthor", "", "\"South\"", 0, 0, 4},
  {"walkNullAuthor", "", "\"missing\"", 0, 0, 2},
  {"walkAuthorBeforeAdvance", "", "\"South\"", 0, 0, 6},
  {"walkThroughLocal", "", "\"four\"", 0, 0, 4},
  {"walkThroughTwoLocals", "", "\"four\"", 0, 0, 4},
  {"walkThroughManyLocals", "", "\"four\"", 0, 0, 4},
  {"walkTailAuthor", "", "\"South\"", 0, 0, 4},
  {"walkLazyFallback", "", "\"three\"", 0, 0, 3},
  {"walkShortCircuit", "", "\"missing\"", 0, 0, 3},
  {"walkScalarFallback", "", "\"four\"", 0, 0, 4},
  {"walkVariableFallback", "", "\"local fallback\"", 0, 0, 1},
}`)
}

func TestGeneratedRecursiveRelationWalkSteps(t *testing.T) {
	models := strings.Replace(loopChannelRelations, "  parentId: Int?", "  parentId: Int? @unique", 1)
	models = strings.Replace(models, "  parent: CarrierNode? @by(parentId -> id)", `  parent: CarrierNode? @by(parentId -> id)
  child: CarrierNode? @by(id -> parentId)`, 1)
	ids := channelProjectionIDs("Steps")
	ids.ModelFields["StepsCarrierNode"]["child"] = 7
	runChannelProjectionFixtureWithIDs(t, "Steps", models+`
api walkTwoAdvances(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    row = row?.parent
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkTwoAdvancesAtLimit(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    row = row?.parent
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkConditionalAdvance(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..5 {
    if step != 2 { row = row?.parent }
  }
  return row?.name ?: "missing"
}
api walkConditionalSkip(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if step == 2 { row = row?.parent }
  }
  return row?.name ?: "missing"
}
api walkAfterAlias(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent }
  val alias = row
  return alias?.parent?.name ?: "missing"
}
api walkAdvanceThroughAlias(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..3 {
    val next = row?.parent
    row = next
  }
  return row?.name ?: "missing"
}
api walkRepeatEdge(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    if row?.parent?.name == "absent" { break }
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkPriorPointer(): String {
  var result = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    val prior = row
    row = row?.parent
    result = prior?.parent?.name ?: result
  }
  return result
}
api walkInterleavedPointers(): String {
  var result = "missing"
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    val prior = row
    val first = prior?.parent?.name ?: ""
    row = row?.parent
    val second = row?.parent?.name ?: ""
    result = first + second + (prior?.parent?.name ?: "")
  }
  return result
}
api walkRepeatDeepMissing(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    if row?.child?.child?.name == "absent" { break }
    row = row?.child
  }
  return row?.name ?: "missing"
}
api walkRepeatMissing(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    if row?.child?.name == "absent" { break }
    row = row?.child
  }
  return row?.name ?: "missing"
}
`, `{
  {"walkTwoAdvances", "", "\"five\"", 0, 0, 5},
  {"walkTwoAdvancesAtLimit", "", "!RelationDepthExceeded", 0, 0, 4},
  {"walkConditionalAdvance", "", "\"five\"", 0, 0, 5},
  {"walkConditionalSkip", "", "\"one\"", 0, 0, 1},
  {"walkAfterAlias", "", "\"four\"", 0, 0, 4},
  {"walkAdvanceThroughAlias", "", "\"four\"", 0, 0, 4},
  {"walkRepeatEdge", "", "\"three\"", 0, 0, 3},
  {"walkPriorPointer", "", "\"two\"", 0, 0, 2},
  {"walkInterleavedPointers", "", "\"twothreetwo\"", 0, 0, 3},
  {"walkRepeatDeepMissing", "", "\"missing\"", 0, 0, 2},
  {"walkRepeatMissing", "", "\"missing\"", 0, 0, 2},
}`, ids)
}

func TestGeneratedRecursiveRelationWalkEscapes(t *testing.T) {
	runChannelProjectionFixture(t, "Escape", loopChannelRelations+`
fn retainCursor(value: CarrierNode?): CarrierNode? { return value }
api walkEscapedThroughFunction(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = retainCursor(row?.parent?.parent) }
  return row?.name ?: "missing"
}
api walkEscapedResult(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent?.parent }
  return row
}
`, `{
  {"walkEscapedThroughFunction", "", "\"five\"", 0, 0, 5},
  {"walkEscapedResult", "name", "{\"name\":\"five\"}", 0, 0, 5},
  {"walkEscapedResult", "id", "{\"id\":5}", 0, 0, 5},
  {"walkEscapedResult", "parent{name}", "{\"parent\":{\"name\":\"tail\"}}", 0, 0, 6},
  {"walkEscapedResult", "parent{parent{name}}", "!RelationDepthExceeded", 0, 0, 6},
}`)
}

func TestGeneratedRecursiveRelationWalkOverlap(t *testing.T) {
	runChannelProjectionFixture(t, "Overlap", loopChannelRelations+`
api walkAncestorGuard(): Int {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    if row?.parent?.parent?.id == 99 { break }
    row = row?.parent
  }
  return row?.id ?: 0
}
api walkAncestorGuardAlias(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if row?.parent?.parent?.parent?.id == 99 { break }
    val child = row?.parent
    if child?.parent?.id == 99 { break }
    row = row?.parent?.parent?.parent
  }
  return row?.name ?: "missing"
}
api walkGuardedReturn(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if row?.parent?.name == "two" { break }
    row = row?.parent
  }
  return row
}
api walkGuardedReturnMissingColumn(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if row?.parent?.id == 2 { break }
    row = row?.parent
  }
  return row
}
api walkGuardedReturnNextRow(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1, 2] {
    if step == 2 { break }
    if row?.parent?.name != "two" { break }
    row = row?.parent
  }
  return row
}
api walkAfterWrite(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    CarrierNode.where(id: 2).update(name: "renamed")
    row = row?.parent
  }
  return row?.name ?: "missing"
}
api walkReadWrittenNode(): String {
  return CarrierNode.find(id: 2)?.name ?: "missing"
}
`, `{
  {"walkAncestorGuard", "", "2", 0, 0, 3},
  {"walkAncestorGuardAlias", "", "\"four\"", 0, 0, 9},
  {"walkGuardedReturn", "parent{name}", "{\"parent\":{\"name\":\"two\"}}", 0, 0, 2},
  {"walkGuardedReturnMissingColumn", "parent{name}", "{\"parent\":{\"name\":\"two\"}}", 0, 0, 3},
  {"walkGuardedReturnNextRow", "parent{name}", "{\"parent\":{\"name\":\"three\"}}", 0, 0, 3},
  {"walkAfterWrite", "", "\"two\"", 0, 0, 3},
  {"walkReadWrittenNode", "", "\"renamed\"", 0, 0, 1},
}`)
}

func TestGeneratedRecursiveRelationWalkChains(t *testing.T) {
	runChannelProjectionFixture(t, "Chains", loopChannelRelations+`
api walkChainAssign(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent?.parent }
  return row?.name ?: "missing"
}
api walkChainAlias(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    val next = row?.parent?.parent
    row = next
  }
  return row?.name ?: "missing"
}
api walkChainDepth(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    val next = row?.parent?.parent
    row = next
  }
  return row?.name ?: "missing"
}
api walkChainNull(): String {
  var row: CarrierNode? = CarrierNode.find(id: 6)
  for step in 1..2 { row = row?.parent?.parent }
  return row?.name ?: "missing"
}
api walkChainSkip(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..1 {
    if step == 2 { row = row?.parent?.parent }
  }
  return row?.name ?: "missing"
}
api walkChainConditionalAlias(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    if step == 2 {
      val next = row?.parent?.parent
      row = next
    }
  }
  return row?.name ?: "missing"
}
api walkChainRepeat(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 {
    if row?.parent?.parent?.name == "absent" { break }
    row = row?.parent?.parent
  }
  return row?.name ?: "missing"
}
`, `{
  {"walkChainAssign", "", "\"five\"", 0, 0, 5},
  {"walkChainAlias", "", "\"five\"", 0, 0, 5},
  {"walkChainDepth", "", "!RelationDepthExceeded", 0, 0, 4},
  {"walkChainNull", "", "\"missing\"", 0, 0, 2},
  {"walkChainSkip", "", "\"one\"", 0, 0, 1},
  {"walkChainConditionalAlias", "", "\"three\"", 0, 0, 3},
  {"walkChainRepeat", "", "\"five\"", 0, 0, 5},
}`)
}

func TestGeneratedChannelModelProjectionPrefilled(t *testing.T) {
	models, _, _ := strings.Cut(loopChannelRelations, "api directSelfChain")
	runChannelProjectionFixture(t, "Prefilled", models+`
fn Channel(capacity: Int): Channel<CarrierNode?> {
  val made = Channel<CarrierNode?>(capacity + 1)
  made <- CarrierNode.find(id: 7)
  return made
}
api walkPrefilled(): CarrierNode? {
  val queue: Channel<CarrierNode?> = Channel(1)
  queue <- CarrierNode.find(id: 6)
  for step in 1..1 {
    val stepRow = <-queue
    queue <- stepRow?.parent
  }
  val row = <-queue
  val unused = 0
  return row
}
`, `{
  {"walkPrefilled", "parent{name}", "{\"parent\":{\"name\":\"beyond\"}}", 0, 0, 3},
}`)
}

func TestGeneratedChannelModelProjectionShadow(t *testing.T) {
	runChannelProjectionFixture(t, "Shadow", `
fn Channel(input: Channel<CarrierArticle>): Channel<CarrierArticle> { return input }
fn forwardQueue(input: Channel<CarrierArticle>): Channel<CarrierArticle> { return input }
api channelShadowProjection(): String {
  val source = Channel<CarrierArticle>(1)
  val forwarded: Channel<CarrierArticle> = Channel(source)
  source <- CarrierArticle.find(id: 1)
  val row = <-forwarded
  return row.author?.publisher?.name ?: "missing"
}
api channelForwardProjection(): String {
  val source = Channel<CarrierArticle>(1)
  val forwarded: Channel<CarrierArticle> = forwardQueue(source)
  source <- CarrierArticle.find(id: 1)
  val row = <-forwarded
  return row.author?.publisher?.name ?: "missing"
}
`, `{
  {"channelShadowProjection", "", "\"North\"", 1, 1, 3},
  {"channelForwardProjection", "", "\"North\"", 1, 1, 3},
}`)
}

func TestGeneratedChannelModelProjectionWithoutFunctions(t *testing.T) {
	runChannelProjectionFixture(t, "Inline", channelAsyncAnonymous+loopChannelRelations+`
api channelLoopLoad(): String {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- null
  var name = ""
  for step in [1, 2] {
    val row = <-out
    name = row?.author?.publisher?.name ?: name
    if step == 1 { out <- CarrierArticle.load(1) }
  }
  return name
}
api channelLoopID(): Int {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- null
  var key = 0
  for step in [1, 2] {
    val row = <-out
    key = row?.id ?: key
    if step == 1 { out <- CarrierArticle.load(1) }
  }
  return key
}
api channelInlineOnly(): String {
  val out: Channel<CarrierArticle> = Channel(1)
  out <- CarrierArticle.find(1)
  val article = <-out
  return article.author?.publisher?.name ?: ""
}
`, `{
  {"channelAsyncAnonymous", "", "\"North\"", 1, 1, 3},
  {"directSelfChain", "", "\"tail\"", 0, 0, 6},
  {"loopSelfChain", "", "\"tail\"", 0, 0, 6},
  {"channelSelfChain", "", "\"tail\"", 0, 0, 6},
  {"pairSelfChain", "", "\"three\"", 0, 0, 3},
  {"localShortChain", "", "\"three\"", 0, 0, 3},
  {"reboundSelfChain", "", "\"tail\"", 0, 0, 6},
  {"countSelfChain", "", "\"one\"", 0, 0, 1},
  {"countSelfChain", "", "\"three\"", 0, 0, 3},
  {"countSelfChain", "", "\"tail\"", 0, 0, 6},
  {"countSelfChain", "", "\"beyond\"", 0, 0, 7},
  {"countChannelChain", "", "\"one\"", 0, 0, 1},
  {"countChannelChain", "", "\"beyond\"", 0, 0, 7},
  {"countReboundChain", "", "\"three\"", 0, 0, 3},
  {"overDepthSelfChain", "", "!RelationDepthExceeded", 0, 0, 6},
  {"nullBeforeDepthSelfChain", "", "\"missing\"", 0, 0, 2},
  {"variableSelfChain", "", "\"tail\"", 0, 0, 6},
  {"channelLoopLoad", "", "\"North\"", 1, 1, 3},
  {"channelLoopID", "", "1", 1, 0, 1},
  {"channelInlineOnly", "", "\"North\"", 1, 1, 3},
}`)
}

func TestGeneratedChannelModelProjectionNativeConsumer(t *testing.T) {
	const source = channelProjectionModels + `
type CarrierEnvelope { row: CarrierArticle? }
fn readCarrier(out: Channel<CarrierArticle?>): Result<CarrierArticle?> @native
fn readEnvelope(out: Channel<CarrierEnvelope>): Result<CarrierArticle?> @native
api channelNativeNull(): String {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- null
  val row = readCarrier(out)?
  return row?.author?.publisher?.name ?: "empty"
}
api channelNativeRow(): String {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- CarrierArticle.find(1)
  val row = readCarrier(out)?
  return row?.author?.publisher?.name ?: "missing"
}
api channelNativeEnvelope(): String {
  val out: Channel<CarrierEnvelope> = Channel(1)
  out <- CarrierEnvelope { row: CarrierArticle.find(2) }
  val row = readEnvelope(out)?
  return row?.author?.publisher?.name ?: "missing"
}
fn readNested(out: Channel<Channel<CarrierArticle?>>): Result<CarrierArticle?> @native
fn readMany(out: Channel<[CarrierEnvelope]>): Result<CarrierArticle?> @native
api channelNativeNested(): String {
  val inner: Channel<CarrierArticle?> = Channel(1)
  val outer: Channel<Channel<CarrierArticle?>> = Channel(1)
  outer <- inner
  inner <- CarrierArticle.find(2)
  val row = readNested(outer)?
  return row?.author?.publisher?.name ?: "missing"
}
api channelNativeList(): String {
  val out: Channel<[CarrierEnvelope]> = Channel(1)
  out <- [CarrierEnvelope { row: CarrierArticle.find(1) }]
  val row = readMany(out)?
  return row?.author?.publisher?.name ?: "missing"
}
fn channelReader(out: Channel<CarrierArticle?>): String {
  val row = readCarrier(out)?
  return row?.author?.publisher?.name ?: "missing"
}
api channelNativeAsync(): String {
  val out: Channel<CarrierArticle?> = Channel(1)
  val result = Channel<String>(1)
  async { result <- channelReader(out) }
  out <- CarrierArticle.find(1)
  return <-result
}
fn inspectCarrier(out: Channel<CarrierArticle?>): Result<Int> @native
fn wrapped(out: Channel<CarrierArticle?>): Int { return inspectCarrier(out)? }
api channelNative(): Int {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- CarrierArticle.find(1)
  return wrapped(out)
}
api channelNativeDirect(): Int {
  val out: Channel<CarrierArticle?> = Channel(1)
  out <- CarrierArticle.find(1)
  return inspectCarrier(out)?
}
`
	assertions := strings.Replace(channelProjectionAssertions, "app := NewFromDB(db)", "app := NewFromDB(db); app.Resolver = channelInspector{}", 1) + `
type channelInspector struct{}
func (channelInspector) ReadCarrier(ctx context.Context, out chan *CarrierArticle) (*CarrierArticle, error) {
 return <-out, nil
}
func (channelInspector) ReadEnvelope(ctx context.Context, out chan CarrierEnvelope) (*CarrierArticle, error) {
 return (<-out).Row, nil
}
func (channelInspector) ReadNested(ctx context.Context, out chan chan *CarrierArticle) (*CarrierArticle, error) {
 return <-(<-out), nil
}
func (channelInspector) ReadMany(ctx context.Context, out chan []CarrierEnvelope) (*CarrierArticle, error) {
 return (<-out)[0].Row, nil
}
func (channelInspector) InspectCarrier(ctx context.Context, out chan *CarrierArticle) (int64, error) {
 return (<-out).AuthorId, nil
}
var channelCases = []channelCase{
 {"channelNativeNull", "", "\"empty\"", 0, 0, 0},
 {"channelNativeRow", "", "\"North\"", 1, 1, 3},
 {"channelNativeEnvelope", "", "\"South\"", 1, 1, 3},
 {"channelNativeNested", "", "\"South\"", 1, 1, 3},
 {"channelNativeList", "", "\"North\"", 1, 1, 3},
 {"channelNativeAsync", "", "\"North\"", 1, 1, 3},
 {"channelNative", "", "1", 1, 1, 2},
 {"channelNativeDirect", "", "1", 1, 1, 2},
}
`
	runGeneratedFixture(t, source, assertions, channelProjectionIDs(""))
}

func runChannelProjectionFixture(t *testing.T, prefix, apis, cases string) {
	t.Helper()
	runChannelProjectionFixtureWithIDs(t, prefix, apis, cases, channelProjectionIDs(prefix))
}

func runChannelProjectionFixtureWithIDs(t *testing.T, prefix, apis, cases string, ids StableIDs) {
	t.Helper()
	source := strings.ReplaceAll(channelProjectionModels+apis, "Carrier", prefix+"Carrier")
	assertions := channelProjectionAssertions + "\nvar channelCases = []channelCase" + cases + "\n"
	if prefix != "" {
		assertions = strings.ReplaceAll(assertions, "carrier_", strings.ToLower(prefix)+"_carrier_")
	}
	runGeneratedFixture(t, source, assertions, ids)
}

func channelProjectionIDs(prefix string) StableIDs {
	return StableIDs{
		ModelFields: map[string]map[string]int{
			prefix + "CarrierNode":      {"id": 1, "name": 2, "parentId": 3, "parent": 4, "authorId": 5, "author": 6},
			prefix + "CarrierState":     {"row": 1},
			prefix + "CarrierBox":       {"row": 1},
			prefix + "CarrierEnvelope":  {"row": 1},
			prefix + "CarrierPublisher": {"id": 1, "name": 2},
			prefix + "CarrierAuthor":    {"id": 1, "publisherId": 2, "publisher": 3},
			prefix + "CarrierArticle":   {"id": 1, "authorId": 2, "author": 3},
		},
	}
}

func BenchmarkGenerateChannelProjection(b *testing.B) {
	for _, sample := range []struct{ name, source string }{
		{"forwarding", channelForwarding},
		{"async", channelAsyncAnonymous},
		{"combined", channelProjectionQueries},
		{"records", channelRecordSend},
	} {
		b.Run(sample.name, func(b *testing.B) {
			input := analyzePermissionFixture(b, channelProjectionModels+sample.source)
			if len(input.Errors) != 0 {
				b.Fatal(input.Errors)
			}
			config := GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, channelProjectionIDs(""))}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Generate(input, "generated", config); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkChannelModelProjection(b *testing.B) {
	benchmarkWritebackProjection(b, channelProjectionModels+channelProjectionQueries)
}

func TestProjectionChannelOpaqueConsumer(t *testing.T) {
	model := &ast.ModelDecl{Name: "Article", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "author", Type: &ast.TypeRef{Name: "Author"}},
	}}
	models := map[string]*ast.ModelDecl{model.Name: model}
	query := &loadDemand{model: model.Name}
	channel := newLoadObject(nil)
	channel.origin.usage |= loadChannelReference
	channel.set(channelPayloadSlot, []loadOrigin{{demand: query}})
	analysis := loadDemandAnalysis{models: models, channels: &loadChannelFlow{}, scopes: []map[string][]loadOrigin{
		{"out": {loadObjectOrigin(channel)}},
	}}
	analysis.consumeCallArguments(&ast.CallExpr{
		Func: &ast.Ident{Name: "nativeReceiver"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "out"}}},
	})
	if !channel.origin.usedAs(loadChannelEscapes) || !slices.EqualFunc(query.paths, [][]string{{"id"}, {"author"}}, slices.Equal[[]string]) {
		t.Fatalf("opaque channel consumer lost the declared fields: %v", query.paths)
	}
}

const channelProjectionCases = `{
  {"channelForward", "", "\"North\"", 1, 1, 3},
  {"channelNested", "", "\"North\"", 1, 1, 3},
  {"channelBox", "", "\"North\"", 1, 1, 3},
  {"channelList", "", "\"North\"", 1, 1, 3},
  {"channelNullable", "", "\"North\"", 1, 1, 3},
  {"channelAsyncFactoryPair", "", "\"South\"", 2, 1, 4},
  {"channelAsyncAnonymous", "", "\"North\"", 1, 1, 3},
  {"channelAsyncSender", "", "\"North\"", 1, 1, 3},
  {"channelAsyncAcrossFunctions", "", "\"South\"", 1, 1, 3},
  {"channelAsyncRelay", "", "\"North\"", 1, 1, 3},
  {"channelAsyncReturn", "id", ` + "`" + `{"id":1}` + "`" + `, 1, 0, 1},
  {"channelAsyncReturn", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 1, 1, 3},
  {"channelLoopReader", "", "\"North\"", 1, 1, 3},
  {"channelDrop", "", "1", 1, 0, 1},
  {"channelSendLoop", "", "\"North\"", 1, 1, 3},
  {"channelAsyncConsumer", "", "\"North\"", 1, 1, 3},
  {"channelBuffered", "", "\"North\"", 1, 1, 3},
  {"channelParallel", "", "\"North\"", 2, 1, 4},
  {"channelInline", "", "\"North\"", 1, 1, 3},
  {"channelResponse", "id", ` + "`" + `{"id":1}` + "`" + `, 1, 0, 1},
  {"channelResponse", "author{publisher{name}}", ` + "`" + `{"author":{"publisher":{"name":"North"}}}` + "`" + `, 1, 1, 3},
  {"channelBranch", "", "\"North\"", 1, 1, 3},
  {"channelRelay", "", "\"North\"", 1, 1, 3},
  {"channelLoop", "", "\"North\"", 1, 1, 3},
}`

func TestProjectionChannelForwardOnly(t *testing.T) {
	assertInlineChannelProjection(t, channelForwarding)
}

func TestProjectionChannelInlineSender(t *testing.T) {
	assertInlineChannelProjection(t, `
fn carrierPublisher(incoming: Channel<CarrierArticle>): String {
  val item = <-incoming
  return item.author?.publisher?.name ?: ""
}
api inlineSender(): String {
  val out: Channel<CarrierArticle> = Channel(1)
  out <- CarrierArticle.find(1)
  return carrierPublisher(out)
}
`)
}

func assertInlineChannelProjection(t *testing.T, source string) {
	t.Helper()
	input := analyzePermissionFixture(t, channelProjectionModels+source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	writebacks := analyzeQueryWritebacks(input, models, functions)
	if writebacks == nil || len(writebacks.fields) != 1 {
		t.Fatal("an inline sender must inherit the model paths from a separate receiver")
	}
	for _, fields := range writebacks.fields {
		if want := compileSelectionLiteral([][]string{{"author", "publisher", "name"}}); fields != want {
			t.Fatalf("inline sender selection = %s, want %s", fields, want)
		}
	}
}

const channelProjectionAssertions = `package generated

import (
 "bytes"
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

` + queryTraceAssertions + `
type channelProjectionTrace struct {
 genericFunctionTrace
 mu sync.Mutex
}

func (s *channelProjectionTrace) StartDatabaseQuery(ctx context.Context, meta lux.DatabaseTraceMeta) context.Context {
 s.mu.Lock()
 defer s.mu.Unlock()
 return s.genericFunctionTrace.StartDatabaseQuery(ctx, meta)
}

type channelCase struct {
 name, fields, expected string
 articles, authorKeys, reads int
}

func TestChannelProjection(t *testing.T) {
 ctx := t.Context()
 db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 for _, statement := range []string{
  "CREATE TABLE carrier_nodes(id bigint PRIMARY KEY, name text NOT NULL, parent_id bigint REFERENCES carrier_nodes(id), author_id bigint);" +
  "INSERT INTO carrier_nodes VALUES (1,'one',2,NULL),(2,'two',3,1),(3,'three',4,2),(4,'four',5,1),(5,'five',6,NULL),(6,'tail',7,1),(7,'beyond',NULL,NULL)",
  "CREATE TABLE carrier_publishers(id bigint PRIMARY KEY, name text); INSERT INTO carrier_publishers VALUES (1,'North'),(2,'South')",
  "CREATE TABLE carrier_authors(id bigint PRIMARY KEY, publisher_id bigint); INSERT INTO carrier_authors VALUES (1,1),(2,2)",
  "CREATE TABLE carrier_articles(id bigint PRIMARY KEY, author_id bigint); INSERT INTO carrier_articles VALUES (1,1),(2,2)",
 } {
  if _, err := pg.Exec(ctx, db, statement); err != nil { t.Fatal(err) }
 }
 app := NewFromDB(db)
 app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 for _, sample := range channelCases {
  t.Run(sample.name+"/"+sample.fields, func(t *testing.T) {
   previousDepth := MaxRelationDepth
   switch sample.name {
   case "walkBreakAtZeroDepth", "walkNullAtZeroDepth", "walkZeroDepth", "walkConditionalSkip", "walkChainSkip":
    MaxRelationDepth = 0
   case "walkPrefilled", "walkBreakAtOneDepth", "walkNullAtOneDepth", "walkPostSkipped", "walkNullAuthor":
    MaxRelationDepth = 1
   case "walkPostDepth":
    MaxRelationDepth = 2
   case "walkLastAuthor", "walkFilteredAuthor", "walkAuthorBeforeAdvance":
    MaxRelationDepth = 3
   case "walkRepeatEdge", "walkInterleavedPointers":
    MaxRelationDepth = 2
   case "walkTwoAdvancesAtLimit", "walkChainDepth":
    MaxRelationDepth = 3
   case "walkRangeRaisedDepth":
    MaxRelationDepth = 6
   }
   if MaxRelationDepth != previousDepth {
    t.Cleanup(func() { MaxRelationDepth = previousDepth })
   }
   sink := &channelProjectionTrace{}
   body, err := json.Marshal(map[string]string{"$api":sample.name,"$select":sample.fields})
   if sample.name == "walkScalarFallback" {
    body, err = json.Marshal(map[string]string{"$api": sample.name, "fallback": "parameter fallback"})
   }
   if sample.name == "countSelfChain" || sample.name == "countChannelChain" || sample.name == "countReboundChain" {
    if sample.reads > 6 {
     previous := MaxRelationDepth
     MaxRelationDepth = 8
     t.Cleanup(func() { MaxRelationDepth = previous })
    }
    parameter := "steps"
    if sample.name == "countReboundChain" { parameter = "MaxRelationDepth" }
    body, err = json.Marshal(map[string]any{"$api": sample.name, parameter: make([]int, sample.reads-1)})
   }
   if err != nil { t.Fatal(err) }
   request := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body)).WithContext(lux.WithDatabaseTraceSink(ctx, sink))
   request.Header.Set("Content-Type", "application/json")
   response := httptest.NewRecorder()
   router.ServeHTTP(response, request)
   var result struct{ Data json.RawMessage; Error string }
   err = json.Unmarshal(response.Body.Bytes(), &result)
   status, actual := 200, string(result.Data)
   if wantError, ok := strings.CutPrefix(sample.expected, "!"); ok {
    if result.Error != wantError { t.Fatalf("error = %q, want %q", result.Error, wantError) }
    status, actual = 400, sample.expected
   }
   if err != nil || response.Code != status || actual != sample.expected {
    t.Fatalf("HTTP %d %s (%v), SQL %v", response.Code, response.Body, err, sink.statements)
   }
   articles, authorKeys := 0, 0
   for _, sql := range sink.statements {
    if strings.Contains(sql, "FROM \"carrier_articles\"") {
     articles++
     if strings.Contains(sql, "\"author_id\"") { authorKeys++ }
    }
   }
   if articles != sample.articles || authorKeys != sample.authorKeys || len(sink.statements) != sample.reads {
    t.Fatalf("unexpected channel projection: %v", sink.statements)
   }
   if (sample.name == "countSelfChain" || sample.name == "countChannelChain") && sample.reads == 1 &&
      strings.Contains(sink.statements[0], "\"parent_id\"") {
    t.Fatalf("zero steps selected an unused foreign key: %v", sink.statements)
   }
  })
 }
}
`
