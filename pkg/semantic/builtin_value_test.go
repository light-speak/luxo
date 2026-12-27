package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestPrimitiveTypeNamesAreNotRuntimeValues(t *testing.T) {
	for _, sample := range []struct{ name, source string }{
		{"DateTime", `fn run(): Duration { return time.until(DateTime) }`},
		{"String", `fn run(): DateTime { return time.parse(String, "2006") }`},
		{"print", `fn run() { print(String) }`},
		{"Duration", `fn run(stamp: DateTime): DateTime { return stamp.add(Duration) }`},
		{"Int", `fn run(): Int { return Int }`},
		{"IntCall", `fn run(): Int { return Int() }`},
		{"argument", `fn id(value: Int): Int { return value } fn run(): Int { return id(Int) }`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectError(t, analyze(t, sample.source), "cannot be used as a value")
		})
	}
}

func TestTypeNamedFunctionsRemainCallableAndChecked(t *testing.T) {
	for _, name := range []string{"Int", "Box", "Page", "Channel"} {
		t.Run(name, func(t *testing.T) {
			prefix := `type Box<T> { value: T } fn ` + name + `(key: Int): Int { return key } `
			expectNoErrors(t, analyze(t, prefix+`fn run(): Int { return `+name+`(42) }`))
			expectNoErrors(t, analyze(t, prefix+`fn run(`+name+`: Int): Int { return `+name+` }`))
			expectError(t, analyze(t, prefix+`fn run(`+name+`: Int): Int { return `+name+`(7) }`), "not callable")
			expectError(t, analyze(t, prefix+`fn run(): Int { return `+name+`("wrong") }`), "expects")
			expectError(t, analyze(t, prefix+`fn run(): Int { return `+name+` }`), "must be called directly")
		})
	}
}

func TestDeclaredChannelFunctionAndTypedConstructor(t *testing.T) {
	const prefix = `fn Channel(n: Int): Int { return n + 1 } `
	expectNoErrors(t, analyze(t, prefix+`
fn exercise(): Int {
 val number = Channel(40)
 val queue = Channel<Int>(1)
 queue <- number
 return Channel(<-queue)
}`))
	expectError(t, analyze(t, prefix+`fn invalid() { val queue = Channel("bad") }`), "expects")
	expectError(t, analyze(t, `fn invalid(Channel: Int) { val queue: Channel<Int> = Channel(7) }`), "not callable")
}

func TestTypeFunctionIndexPreservesModelBindings(t *testing.T) {
	file := parseFileWithName(t, `model Reading @noTime { id: Int @id }
type Wrapper { value: Int }
fn Reading(): Int { return 1 }
fn Wrapper(): Int { return 2 }
fn elapsed(): Int { return 3 }`, "origin/callables.luxo")
	a := New()
	a.files = []*ast.File{file}
	a.collectDeclarations(file)
	a.indexFunctionDeclarations()
	if a.scope.LookupLocal("Reading").Kind != SymModel || a.functions["Reading"] != nil {
		t.Fatal("a function shadowed by a model entered the call index")
	}
	if a.functions["Wrapper"] != file.Functions[1] || a.functions["elapsed"] != file.Functions[2] {
		t.Fatal("a callable declaration was lost while indexing a model name collision")
	}
}

func TestSameNamedFunctionDoesNotReplaceTypeInPublicScope(t *testing.T) {
	result := analyze(t, `type Item { value: Int }
fn Item(value: Int): Int { return value }
fn inspectItem(value: Item): Int { return Item(value.value) }`)
	expectNoErrors(t, result)
	if got := result.Scope.LookupLocal("Item"); got.Kind != SymType || got.Type != result.Types["Item"] {
		t.Fatalf("source type lost its identity: %+v", got)
	}
}

func TestTypeNamedFunctionAcrossFiles(t *testing.T) {
	for _, first := range []bool{false, true} {
		for _, sample := range []struct{ call, want string }{
			{"Box(7)", ""},
			{`Box("seven")`, "expects"},
			{"Box", "must be called directly"},
			{"Box<Int>(value: 7)", "generic type constructor"},
		} {
			files := []*ast.File{
				parseFileWithName(t, `type Box<T> { value: T }`, "origin/data.luxo"),
				parseFileWithName(t, `fn Box(key: Int): Int { return key }
fn lookupValue(): Int { return `+sample.call+` }`, "origin/functions.luxo"),
			}
			if first {
				files[0], files[1] = files[1], files[0]
			}
			result := AnalyzeModules(files)
			if sample.want == "" {
				expectNoErrors(t, result)
			} else {
				expectError(t, result, sample.want)
			}
			if got := result.Scope.LookupLocal("Box"); got.Kind != SymType || got.Type != result.Types["Box"] {
				t.Fatalf("function first %v, %s lost the source type", first, sample.call)
			}
		}
	}
}

func TestMultipleTypeNamedFunctionsPreserveLexicalBindings(t *testing.T) {
	const declarations = `
type Box<T> { value: T }
fn Box(value: Int): Int { return value }
fn Int(value: String): String { return value }`
	result := analyze(t, declarations+`
fn read(value: Box<Int>): String { return Int("${Box(value.value)}") }
fn shadow(Box: Int, Int: String): String { return "${Box}${Int}" }`)
	expectNoErrors(t, result)
	for _, name := range []string{"Box", "Int"} {
		if symbol := result.Scope.LookupLocal(name); symbol == nil || symbol.Kind != SymType || symbol.Type != result.Types[name] {
			t.Fatalf("type %s lost its public binding: %+v", name, symbol)
		}
	}
	expectError(t, analyze(t, declarations+`fn invalid(): String { return Int(7) }`), "expects")
	expectError(t, analyze(t, declarations+`fn invalid(Int: Int): String { return Int("text") }`), "not callable")
}

func TestPrimitiveValueCheckPreservesTypeAndValueContexts(t *testing.T) {
	expectIdentityContextDiagnostic(t, analyze(t, `fn invalid() { print(Identity) }`))
	expectNoErrors(t, analyze(t, `
model Item @noTime { id: Int @id }
enum State { OPEN CLOSED }
sealed Outcome { Ready() Failed(reason: String) }
type Box<T> { value: T }
fn positional(key: Int): Item { return find(Item, key) }
fn static(key: Int): Item { return Item.find(key) }
fn state(): State { return State.OPEN }
fn outcome(): Outcome { return Outcome.Ready() }
fn boxed(): Box<Int> { return Box<Int>(value: 1) }
fn shadow(DateTime: DateTime, String: String): Duration {
 print(String, true, false, 42, 0.5, 1s)
 return time.until(DateTime)
}
fn typeTests(Int: Int): Boolean {
 return Int is Int && when (Int) { is Int -> true else -> false }
}
fn keepsNull(): Boolean { return null is String }
`))
}
