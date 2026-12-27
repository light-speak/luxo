package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestDateTimeValuesAtExpressionBoundaries(t *testing.T) {
	expectNoErrors(t, analyze(t, `fn trace(stamp: DateTime?): DateTime? { return stamp?.d }`))
	expectError(t, analyze(t, `fn reject(now: DateTime) { throw now }`), "throw requires a built-in error or declared error constructor")
}

func TestTimeRejectsInvalidCalls(t *testing.T) {
	for _, sample := range []struct{ expression, message string }{
		{`time.now(1)`, "time.now expects 0 arguments, got 1"}, {`today(1)`, "today accepts no arguments"},
		{`time.parse("2026")`, "time.parse expects 2 arguments, got 1"},
		{`stamp.add(2.0.days)`, "has no field 'days'"},
		{`Int.days`, "requires an Int value"},
		{`today<Int>()`, "generic type constructor"},
		{`time.unknown(notDeclared)`, "notDeclared"},
		{`time.since(notDeclared)`, "notDeclared"},
		{`time.today()`, "use today()"}, {`time.unknown()`, "time.unknown"},
		{`time.After(1s)`, "time.After is not supported"},
		{`time.parse`, "must be called"}, {`time?.now()`, "does not accept safe access"},
		{`time.since(null)`, "requires non-null DateTime"},
		{`time.until(str: stamp)`, "unknown argument"},
		{`time.parse(1, "2006")`, "requires non-null String"},
		{`time.parse(str: "1970", str: "1970")`, "duplicate argument"},
		{`time.parse(layout: "2006", "1970")`, "positional after named"},
		{`stamp.format(offset)`, "requires non-null String"}, {`stamp.format`, "must be called"},
		{`stamp.add(2)`, "requires non-null Duration"}, {`stamp.sub()`, "DateTime.sub expects 1 argument, got 0"},
		{`stamp.before(offset)`, "requires non-null DateTime"},
		{`stamp.after(maybe)`, "requires non-null DateTime"},
		{`stamp.year()`, "not callable"}, {`maybe.month`, "nullable"},
		{`dates.day`, "list has no field"}, {`stamp.unknown`, "has no field"},
		{`DateTime.year`, "requires a DateTime value"},
		{`DateTime.format("2006")`, "requires a DateTime value"},
		{`stamp.year = 2026`, "assignment target is not writable"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			expectError(t, analyze(t, `fn run(stamp: DateTime, maybe: DateTime?, dates: [DateTime], offset: Duration) { `+sample.expression+` }`), sample.message)
		})
	}
}

func TestDurationOrderingComparesOnlyConcreteDurationValues(t *testing.T) {
	expectNoErrors(t, analyze(t, `
fn future(stamp: DateTime): Boolean { return time.until(stamp) > 0.seconds }
fn earlier(a: Duration, b: Duration): Boolean { return a < b || b >= a }
fn overdue(stamp: DateTime): Boolean { return time.since(stamp) >= 1.days }
`))
	for _, sample := range []struct{ expression, message string }{
		{"duration > 0", "incompatible types"},
		{"maybe <= duration", "non-null operands"},
		{"durations >= durations", "orderable type"},
		{"duration > durations", "orderable type"},
	} {
		expectError(t, analyze(t, "fn test(duration: Duration, maybe: Duration?, durations: [Duration]): Boolean { return "+sample.expression+" }"), sample.message)
	}
}

func TestTimeNamespaceRejectsGenericMethodAST(t *testing.T) {
	result := analyze(t, `api probe(): DateTime { return time.now() }`)
	expectNoErrors(t, result)
	call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	// A public AST may carry type arguments even when the parser forbids them.
	for _, arguments := range [][]*ast.TypeRef{{}, {{Name: "Int"}}} {
		call.TypeArgs = arguments
		expectError(t, Analyze(result.Files), "generic type constructor")
	}
}

func TestTimeNamespaceHonorsLexicalBindings(t *testing.T) {
	expectNoErrors(t, analyze(t, `
type Clock { now: String format: String year: Int }
fn field(time: Clock): String { return time.now + time.format }
fn yearField(time: Clock): Int { return time.year }
fn namedLikeAType(DateTime: DateTime): Int { return DateTime.year }
fn clock(): DateTime { return time.now() }
fn direct(): DateTime { return now() }
fn since(t: DateTime): Duration { return time.since(t: t) }
fn format(stamp: DateTime?): String? { return stamp?.format(layout: "2006") }
fn year(stamp: DateTime?): Int? { return stamp?.year }
`))
	expectError(t, analyze(t, `type Clock { now: String }
fn field(time: Clock): DateTime { return time.now() }`), "not callable")
}
