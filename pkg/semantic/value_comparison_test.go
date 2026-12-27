package semantic

import (
	"strings"
	"testing"
)

func TestEmptyListStillRequiresAListContext(t *testing.T) {
	const declarations = `model Entry @noTime { id: Int @id label: String? }
fn echo(value: Int): Int { return value }
`
	for _, sample := range []struct{ source, diagnostic string }{
		{`fn read(): Int { return [] }`, "return expects 'Int'"},
		{`fn read(): Int? { return [] }`, "return expects 'Int?'"},
		{`fn read(): Int { val n: Int = [] return n }`, "variable 'n' expects 'Int'"},
		{`fn read(): Int { var n = 1 n = [] return n }`, "expects 'Int'"},
		{`fn read(): Int { return echo([]) }`, "argument 'value' expects 'Int'"},
		{`fn read(): Entry { return Entry.find([]) }`, "filter field 'id' expects 'Int'"},
		{`fn read(): Entry? { return Entry.load([]) }`, "load key expects 'Int'"},
		{`fn read(): [Int] { return [[1]] }`, "list elements must be non-null"},
		{`fn read(a: Int?): [Int] { return [a] }`, "list elements must be non-null"},
		{`fn read(v: Bytes?): [Bytes] { return [v] }`, "list elements must be non-null"},
		{`fn read(rows: [Entry]): [String] { return for row in rows { row.label } }`, "list elements must be non-null"},
		{`fn read(rows: [Int]): [Int] { return for row in rows { [row] } }`, "list elements must be non-null"},
	} {
		t.Run(sample.source, func(t *testing.T) {
			expectError(t, analyze(t, declarations+sample.source), sample.diagnostic)
		})
	}
	expectNoErrors(t, analyze(t, declarations+`
fn keep(values: [Int]): [Int] { return values }
fn typed(): [Int] { var items: [Int] = [] items = [] return items }
fn argument(): [Int] { return keep([]) }
fn typedReturn(): [Int]? { return [] }
fn normalized(a: Int?): [Int] { return [a ?: 0] }
fn bytes(value: Bytes): [Bytes] { return [value] }
fn labels(rows: [Entry]): [String] { return for row in rows { row.label ?: "" } }
`))
}

func TestEnumComparisonProducesOneActionableError(t *testing.T) {
	const model = `enum Stage { READY DONE }
model Job @noTime { id: Int @id stage: Stage }
`
	for _, sample := range []struct{ body, want string }{
		{`fn match(stage: Stage): Boolean { return stage == "READY" }`, "cannot compare enum 'Stage' with String"},
		{`fn match(stage: Stage): Boolean { return "DONE" != stage }`, "cannot compare String with enum 'Stage'"},
		{`api jobs(): [Job] { return Job.where(it.stage == "READY").all() }`, "cannot compare enum 'Stage' with String"},
		{`fn match(stages: [Stage], names: [String]): Boolean { return stages == names }`, "cannot compare incompatible types '[Stage]' and '[String]'"},
	} {
		r := analyze(t, model+sample.body)
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0].Message, sample.want) {
			t.Errorf("%s: expected only %q, got %v", sample.body, sample.want, r.Errors)
		}
	}
}

func TestValueComparisonRejectsIncompatibleRepresentations(t *testing.T) {
	const declarations = `model Parent @noTime { id: Int @id }
model Child : Parent @noTime { label: String }
type Box<T> { value: T }
type SliceValue { values: [Int] }
type ByteValue { data: Bytes }
type JSONValue { data: JSON }
`
	for _, test := range []struct {
		name, params, expr, location, message string
	}{
		{"lists", "left: [Int], right: [Int]", "left == right", "==", "does not support equality"},
		{"empty list", "left: [Int]", "when(left) { [] -> true else -> false }", "[]", "does not support equality"},
		{"untyped list", "left: Int", "left == []", "==", "does not support equality"},
		{"untyped subject", "right: Int", "[] != right", "!=", "does not support equality"},
		{"bytes", "left: Bytes, right: Bytes", "left != right", "!=", "does not support equality"},
		{"json pattern", "left: JSON, right: JSON", "when(left) { right -> true else -> false }", "right", "does not support equality"},
		{"list field", "left: SliceValue, right: SliceValue", "left == right", "==", "does not support equality"},
		{"byte field", "left: ByteValue, right: ByteValue", "left != right", "!=", "does not support equality"},
		{"json field", "left: JSONValue, right: JSONValue", "when(left) { right -> true else -> false }", "right", "does not support equality"},
		{"channel payload", "left: Channel<Int>, right: Channel<String>", "left == right", "==", "'Channel<Int>' and 'Channel<String>'"},
		{"channel pattern", "left: Channel<Int>, right: Channel<String>", "when(left) { right -> true else -> false }", "right", "'Channel<Int>' and 'Channel<String>'"},
		{"nested channel", "left: Channel<Channel<Int>>, right: Channel<Channel<Int?>>", "left != right", "!=", "'Channel<Channel<Int>>' and 'Channel<Channel<Int?>>'"},
		{"generic types", "left: Box<Int>, right: Box<String>", "left != right", "!=", "'Box<Int>' and 'Box<String>'"},
		{"generic list field", "left: Box<[Int]>, right: Box<[Int]>", "left == right", "==", "does not support equality"},
		{"different concrete models", "left: Parent, right: Child", "left == right", "==", "'Parent' and 'Child'"},
		{"ordered descendant", "left: Parent, right: Child", "left < right", "<", "requires orderable type"},
		{"ordered ancestor", "left: Child, right: Parent", "left >= right", ">=", "requires orderable type"},
		{"model pattern", "left: Parent, right: Child", "when(left) { right -> true else -> false }", "right", "'Parent' and 'Child'"},
	} {
		t.Run(test.name, func(t *testing.T) {
			line := "  return " + test.expr
			result := analyze(t, declarations+"fn compare("+test.params+"): Boolean {\n"+line+"\n}")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one diagnostic, got %v", result.Errors)
			}
			diagnostic := result.Errors[0]
			if wantColumn := strings.Index(line, test.location) + 1; diagnostic.Pos.Line != 8 || diagnostic.Pos.Col != wantColumn {
				t.Fatalf("diagnostic position = %v, want 8:%d", diagnostic.Pos, wantColumn)
			}
			if !strings.Contains(diagnostic.Message, test.message) {
				t.Fatalf("diagnostic = %q, want %q", diagnostic.Message, test.message)
			}
		})
	}
}

func TestValueComparisonRejectsUnsupportedNullableValues(t *testing.T) {
	const declarations = `type Box<T> { value: T }
type Row { id: Int }
type Raw { data: JSON }
`
	for _, test := range []struct{ name, params, expression string }{
		{"nullable bytes", "a: Bytes?, b: Bytes?", "a == b"},
		{"mixed bytes", "a: Bytes?, b: Bytes", "a != b"},
		{"nullable json", "a: JSON?, b: JSON?", "a != b"},
		{"mixed json", "a: JSON, b: JSON?", "a == b"},
		{"nullable bytes pattern", "a: Bytes?, b: Bytes?", "when(a) { b -> true else -> false }"},
		{"nullable json pattern", "a: JSON?, b: JSON", "when(a) { b -> true else -> false }"},
		{"nullable lists", "a: [Int]?, b: [Int]?", "a == b"},
		{"mixed list pattern", "a: [Int], b: [Int]?", "when(a) { b -> true else -> false }"},
		{"nullable compound", "a: Raw?, b: Raw?", "a == b"},
		{"nullable generic", "a: Box<[Int]>?, b: Box<[Int]>?", "a != b"},
		{"mixed nullable generic", "a: Box<Bytes>?, b: Box<Bytes>", "when(a) { b -> true else -> false }"},
		{"nullable page", "a: Page<Row>?, b: Page<Row>?", "a == b"},
		{"nullable cursor pattern", "a: Cursor<Row>?, b: Cursor<Row>?", "when(a) { b -> true else -> false }"},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectError(t, analyze(t, declarations+"fn compare("+test.params+"): Boolean { return "+test.expression+" }"), "does not support equality")
		})
	}
}

func TestValueComparisonPreservesEstablishedEquality(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Item @noTime { id: Int @id values: [Int] }
type Box<T> { value: T }
type Inner { payload: [Int] }
type Outer { nested: Inner nullable: Bytes? }
enum Status { GOOD BAD }
fn numeric(left: Float, right: Float): Boolean { return left == right }
fn time(left: DateTime, right: DateTime): Boolean { return when(left) { right -> true else -> false } }
fn decimal(left: Decimal, right: Decimal): Boolean { return left != right }
fn enumeration(left: Status, right: Status): Boolean { return left == right }
fn scalarNull(left: Int?, right: Int): Boolean { return left == right }
fn listNull(value: [Int]?): Boolean { return value == null }
fn bytesNull(value: Bytes?): Boolean { return value != null }
fn jsonNull(value: JSON?): Boolean { return when(value) { null -> true else -> false } }
fn genericNull(value: Box<[Int]>?): Boolean { return value == null }
fn computedNull(value: Bytes?): Boolean { return value == (transaction { null }) }
fn ordinary(left: Outer, right: Outer): Boolean { return left == right }
fn generic(left: Box<Int>, right: Box<Int>): Boolean { return left != right }
fn channel(left: Channel<Channel<Int?>>, right: Channel<Channel<Int?>>): Boolean {
  return when(left) { right -> true else -> false }
}
fn modelValue(left: Item, right: Item): Boolean { return when(left) { right -> true else -> false } }
fn sql(id: Int): [Item] { return Item.where(it.id == id).all() }
`))
}
