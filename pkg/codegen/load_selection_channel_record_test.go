package codegen

import (
	"strings"
	"testing"
)

// A correct response alone does not prove that the right read supplied the
// fields. Check both the value and how many queries selected the foreign key.
const channelRecordSend = `
type CarrierBox { row: CarrierArticle }
api sentAwaitedBox(): Int {
  val out = Channel<CarrierBox>(0)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val (got, id) = await { <-out sendAndReplace(out, box) }
  if id == 2 { return got.row.authorId }
  return 0
}
api sentAsyncBox(): Int {
  val out = Channel<CarrierBox>(0)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val done = Channel<Int>(1)
  async { done <- sendAndReplace(out, box) }
  val got = <-out
  val id = <-done
  if id == 2 { return got.row.authorId }
  return 0
}
api sentRecordKey(): Int {
  val out = Channel<CarrierBox>(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  out <- box
  box.row = CarrierArticle.find(2)
  val got = <-out
  return got.row.authorId
}
api sentRecordName(): String {
  val out = Channel<CarrierBox>(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  out <- box
  box.row = CarrierArticle.find(2)
  val got = <-out
  return got.row.author?.publisher?.name ?: ""
}
api sentBoxedValue(): Int {
  val out: Channel<CarrierBox?> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  out <- box
  box.row = CarrierArticle.find(2)
  val got = <-out
  if got != null { return got.row.authorId }
  return 0
}
api sentPointer(): Int {
  val out: Channel<CarrierBox?> = Channel(1)
  val box: CarrierBox? = CarrierBox { row: CarrierArticle.find(1) }
  out <- box
  if box != null { box.row = CarrierArticle.find(2) }
  val got = <-out
  if got != null { return got.row.authorId }
  return 0
}
type CarrierEnvelope { row: CarrierBox }
api sentNestedPointer(): Int {
  val out = Channel<CarrierEnvelope>(1)
  val envelope = CarrierEnvelope { row: CarrierBox { row: CarrierArticle.find(1) } }
  out <- envelope
  envelope.row.row = CarrierArticle.find(2)
  val got = <-out
  return got.row.row.authorId
}
fn sendAndReplace(out: Channel<CarrierBox>, box: CarrierBox): Int {
  out <- box
  box.row = CarrierArticle.find(2)
  return box.row.id
}
api sentByHelper(): Int {
  val out = Channel<CarrierBox>(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val _ = sendAndReplace(out, box)
  val got = <-out
  return got.row.authorId
}
api sentInList(): Int {
  val out: Channel<[CarrierBox]> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val items = [box]
  box.row = CarrierArticle.find(2)
  out <- items
  val received = <-out
  for item in received { return item.row.authorId }
  return 0
}
api sentTwiceSelect(): Int {
  val out = Channel<CarrierBox>(2)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  out <- box
  out <- box
  when {
    <-out -> { first -> first.row = replacement }
    else -> {}
  }
  val remaining = <-out
  return remaining.row.authorId
}
api sentTwiceRange(): Int {
  val out = Channel<CarrierBox>(2)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  out <- box
  out <- box
  out.close()
  for first in out {
    first.row = replacement
    break
  }
  val remaining = <-out
  return remaining.row.authorId
}
api sentNarrowed(): Int {
  val out = Channel<CarrierBox>(1)
  val box: CarrierBox? = CarrierBox { row: CarrierArticle.find(1) }
  if box != null {
    out <- box
    box.row = CarrierArticle.find(2)
    val received = <-out
    return received.row.authorId
  }
  return 0
}
api sentTwicePointer(): Int {
  val out: Channel<CarrierBox?> = Channel(2)
  val box: CarrierBox? = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  out <- box
  out <- box
  val first = <-out
  if first != null { first.row = replacement }
  val remaining = <-out
  if remaining != null { return remaining.row.authorId }
  return 0
}
api sentTwiceList(): Int {
  val out: Channel<[CarrierBox]> = Channel(2)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  val items = [box]
  out <- items
  out <- items
  val first = <-out
  for item in first { item.row = replacement }
  val remaining = <-out
  for item in remaining { return item.row.authorId }
  return 0
}
api sentFiltered(): Int {
  val out: Channel<[CarrierBox]> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  val items = [box].filter { item ->
    item.row = replacement
    true
  }
  out <- items
  val received = <-out
  for item in received { return item.row.authorId }
  return 0
}
api sentSorted(): Int {
  val out: Channel<[CarrierBox]> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val replacement = CarrierArticle.find(2)
  val items = [box].sortBy { item ->
    item.row = replacement
    item.row.id
  }
  out <- items
  val received = <-out
  for item in received { return item.row.authorId }
  return 0
}
api sentExplicitYield(): Int {
  val out: Channel<CarrierBox?> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val item = for number in [1] { yield box }
  out <- item
  box.row = CarrierArticle.find(2)
  val received = <-out
  if received != null { return received.row.authorId }
  return 0
}
api sentListLiteral(): Int {
  val out: Channel<[CarrierBox]> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  out <- [box]
  box.row = CarrierArticle.find(2)
  val received = <-out
  for item in received { return item.row.authorId }
  return 0
}
`

func TestGeneratedChannelListCopies(t *testing.T) {
	const source = `
api NAME(): Int {
  val out: Channel<[CarrierBox]> = Channel(1)
  val box = CarrierBox { row: CarrierArticle.find(1) }
  val items = ITEMS
  val replacement = CarrierArticle.find(2)
  out <- items
  MUTATE
  val received = <-out
  for item in received { return item.row.authorId }
  return 0
}
`
	var methods, cases strings.Builder
	methods.WriteString("type CarrierBox { row: CarrierArticle }\n")
	cases.WriteString("{\n")
	for _, tc := range []struct{ name, values, write string }{
		{"sentMapped", "[1].map { box }", "box.row = replacement"},
		{"sentLoop", "for number in [1] { box }", "box.row = replacement"},
		{"sentMapLoop", "[box].map { it }", "box.row = replacement"},
		{"sentForEach", "[box]", "items.forEach { item -> item.row = replacement }"},
	} {
		methods.WriteString(strings.NewReplacer("NAME", tc.name, "ITEMS", tc.values, "MUTATE", tc.write).Replace(source))
		cases.WriteString(`{"` + tc.name + `", "", "1", 2, 1, 2},`)
	}
	cases.WriteString("}")
	runChannelProjectionFixture(t, "Stored", methods.String(), cases.String())
}

func TestGeneratedChannelRecordSend(t *testing.T) {
	runChannelProjectionFixture(t, "Snapshot", channelRecordSend, `{
		{"sentRecordKey", "", "1", 2, 1, 2},
		{"sentAwaitedBox", "", "1", 2, 1, 2},
		{"sentAsyncBox", "", "1", 2, 1, 2},
		{"sentTwiceSelect", "", "1", 2, 1, 2},
		{"sentTwiceRange", "", "1", 2, 1, 2},
		{"sentListLiteral", "", "1", 2, 1, 2},
		{"sentExplicitYield", "", "1", 2, 1, 2},
		{"sentFiltered", "", "2", 2, 2, 2},
		{"sentSorted", "", "2", 2, 2, 2},
		{"sentNarrowed", "", "1", 2, 1, 2},
		{"sentTwicePointer", "", "2", 2, 2, 2},
		{"sentTwiceList", "", "1", 2, 1, 2},
		{"sentBoxedValue", "", "1", 2, 1, 2},
		{"sentPointer", "", "2", 2, 2, 2},
		{"sentNestedPointer", "", "2", 2, 1, 2},
		{"sentByHelper", "", "1", 2, 1, 2},
		{"sentInList", "", "1", 2, 1, 2},
		{"sentRecordName", "", "\"North\"", 2, 1, 4},
	}`)
}
