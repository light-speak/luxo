package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const sealedConstructorDeclaration = `sealed Outcome {
 Success(value: Int, note: String = "ok")
 Failure(reason: String)
 Pending
}`

func TestSealedConstructorsUseDeclaredPayloads(t *testing.T) {
	for _, expression := range []string{
		`Outcome.Success(7)`, `Outcome.Success(note: "named", value: 7)`,
		`Outcome.Failure(reason: "failed")`, `Outcome.Pending()`,
	} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+"\napi probe(): Outcome { return "+expression+" }")
			if len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
			member := call.Func.(*ast.MemberExpr)
			if !member.SealedConstructor || call.ConstructorType == nil || call.ConstructorType.Name != "Outcome" || call.GetTypeTag() != "Outcome" {
				t.Fatal("constructor lost its concrete sealed owner")
			}
		})
	}
}

func TestSealedConstructorsValidateArguments(t *testing.T) {
	for _, sample := range []struct{ expression, error string }{
		{`Outcome.Missing()`, "unknown sealed variant"},
		{`Outcome.Success()`, "missing required argument"},
		{`Outcome.Success(other: 7)`, "unknown argument"},
		{`Outcome.Success(value: "wrong")`, "expects 'Int'"},
		{`Outcome.Success(value: null)`, "expects 'Int'"},
		{`Outcome.Success(value: 1, value: 2)`, "duplicate argument"},
		{`Outcome.Success(value: 1, "after")`, "positional argument cannot follow"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+"\napi probe(): Outcome { return "+sample.expression+" }")
			expectError(t, result, sample.error)
		})
	}
}

func TestSealedPayloadUsesStaticListInsteadOfVariadicParameters(t *testing.T) {
	expectError(t, analyze(t, `sealed Outcome { Values(...items: Int) }`), "cannot be variadic")
	expectNoErrors(t, analyze(t, `sealed Outcome { Values(items: [Int]) }
api echo(items: [Int]): Outcome { return Outcome.Values(items) }
`))
}

func TestSealedCompilationNormalizesLargePayloads(t *testing.T) {
	var fields, values strings.Builder
	for index := range 17 {
		if index != 0 {
			fields.WriteString(", ")
			values.WriteString(", ")
		}
		fmt.Fprintf(&fields, "field%d: Int", index)
		fmt.Fprintf(&values, "%d", index)
	}
	source := analyze(t, "sealed Outcome { Value("+fields.String()+") } api create(): Outcome { return Outcome.Value("+values.String()+") }")
	expectNoErrors(t, source)
	view, err := CompilationView(source)
	if err != nil {
		t.Fatal(err)
	}
	original := source.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	compiled := view.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	if len(compiled.Args) != 17 {
		t.Fatal("large payload lost arguments")
	}
	for index, argument := range compiled.Args {
		if argument.Name != fmt.Sprintf("field%d", index) || argument.ExpectedType == nil || argument.ExpectedType.Name != "Int" || original.Args[index].Name != "" || original.Args[index].ExpectedType != nil {
			t.Fatal("large payload normalization changed source or lost a field", index)
		}
	}
}

func TestSealedConstructorHonorsModuleVisibility(t *testing.T) {
	for _, owner := range []string{"common", "private"} {
		t.Run(owner, func(t *testing.T) {
			declaration := parseFileWithName(t, `sealed Outcome { Pending }`, "origin/"+owner+"/outcome.luxo")
			caller := parseFileWithName(t, `api create(): Outcome { return Outcome.Pending() }`, "origin/consumer/use.luxo")
			result := AnalyzeModules([]*ast.File{declaration, caller})
			if owner == "common" {
				expectNoErrors(t, result)
			} else {
				expectError(t, result, "from module 'private'")
			}
		})
	}
}

func TestSealedListWhenRejectsVariantPatterns(t *testing.T) {
	result := analyze(t, `sealed Outcome { Pending }
api inspect(values: [Outcome]): Int { return when(values) { is Pending -> 1 } }
`)
	expectError(t, result, "sealed variant patterns require a scalar subject")
	expectError(t, result, "when expression must have 'else' branch")
}

func TestSealedConstructorRespectsLexicalBindings(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn identity(Outcome: Int): Int { return Outcome }
api probe(Outcome: Int): Int { return identity(Outcome) }
`)
	expectNoErrors(t, result)
	result = analyze(t, sealedConstructorDeclaration+`
api probe(Outcome: Outcome): Outcome { return Outcome.Success(7) }
`)
	expectError(t, result, "has no field")
}

func TestSealedDeclarationDoesNotReplaceSameNameFunction(t *testing.T) {
	for _, source := range []string{
		`fn Outcome(value: Int): Int { return value }
api probe(): Int { return Outcome(7) }`,
		`fn Outcome(value: Outcome): Outcome { return value }
api probe(input: Outcome): Outcome { return Outcome(input) }`,
	} {
		expectNoErrors(t, analyze(t, sealedConstructorDeclaration+"\n"+source))
	}
}

func TestSealedFunctionShadowCannotActAsVariantNamespace(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn Outcome(value: Outcome): Outcome { return value }
api probe(): Outcome { return Outcome.Success(7) }
`)
	expectError(t, result, "must be called directly")
}

func TestSealedCompilationNamesOnlyClonedPositionalArguments(t *testing.T) {
	for _, sample := range []struct {
		expression string
		want       []string
	}{
		{`Outcome.Success(7, "positional")`, []string{"value", "note"}},
		{`Outcome.Success(7, note: "mixed")`, []string{"value", "note"}},
		{`Outcome.Success(7)`, []string{"value"}},
		{`Outcome.Success(note: "named", value: 7)`, []string{"note", "value"}},
		{`Outcome.Pending()`, nil},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			source := analyze(t, sealedConstructorDeclaration+"\napi probe(): Outcome { return "+sample.expression+" }")
			expectNoErrors(t, source)
			original := source.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
			names := make([]string, len(original.Args))
			expected := make([]*ast.TypeRef, len(original.Args))
			for index, argument := range original.Args {
				names[index], expected[index] = argument.Name, argument.ExpectedType
			}
			view, err := CompilationView(source)
			if err != nil {
				t.Fatal(err)
			}
			cloned := view.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
			if cloned == original || len(cloned.Args) != len(sample.want) {
				t.Fatal("compilation must own its constructor without materializing omitted defaults")
			}
			for index, argument := range cloned.Args {
				if argument.Name != sample.want[index] || argument.ExpectedType == nil || argument.ExpectedType.Name != []string{"Int", "String"}[sealedArgumentTestPosition(argument.Name)] {
					t.Fatalf("argument %d lost its declared payload binding: %#v", index, argument)
				}
				if original.Args[index].Name != names[index] || original.Args[index].ExpectedType != expected[index] {
					t.Fatal("compilation modified the editor argument metadata")
				}
			}
		})
	}
}

func TestSealedCompilationPreservesGenericPayloadArgumentType(t *testing.T) {
	source := analyze(t, `type Box<T> { value: T }
sealed Outcome { Value(box: Box<Int>) }
api probe(): Outcome { return Outcome.Value(Box<Int>(value: 7)) }
`)
	expectNoErrors(t, source)
	original := source.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	view, err := CompilationView(source)
	if err != nil {
		t.Fatal(err)
	}
	cloned := view.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	argument := cloned.Args[0]
	if argument.Name != "box" || argument.ExpectedType.Name == "Box" || len(argument.ExpectedType.TypeArgs) != 0 {
		t.Fatalf("compiled payload argument did not retain its concrete type: %#v", argument)
	}
	if original.Args[0].Name != "" || original.Args[0].ExpectedType != nil {
		t.Fatal("generic payload normalization changed the source argument")
	}
}

func sealedArgumentTestPosition(name string) int {
	if name == "value" {
		return 0
	}
	return 1
}

func TestSealedConstructorReanalysisClearsMetadata(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+"\napi probe(): Outcome { return Outcome.Success(7) }")
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	member := call.Func.(*ast.MemberExpr)
	member.Field = "Missing"
	result = Analyze(result.Files)
	expectError(t, result, "unknown sealed variant")
	if member.SealedConstructor || call.ConstructorType != nil {
		t.Fatal("rejected edited source retained constructor authority")
	}
}

func TestSealedWhenRejectsUnknownVariant(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
api probe(value: Outcome): Int {
 return when(value) { is Missing -> 1 else -> 0 }
}
`)
	expectError(t, result, "unknown sealed variant")
}

func TestNullableSealedWhenRequiresNullCoverage(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
api probe(value: Outcome?): Int {
 return when(value) { is Success -> 1 is Failure -> 2 is Pending -> 3 }
}
`)
	expectError(t, result, "null")
}

func TestSealedWhenPreservesTheWholeSubject(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn identity(value: Outcome): Outcome {
 return when(value) { is Success -> value is Failure -> value is Pending -> value }
}

`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	when := result.Files[0].Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	for _, branch := range when.Branches {
		if branch.Body.GetTypeTag() != "Outcome" || branch.Body.IsModelType() {
			t.Fatal("sealed narrowing changed the value into a database model")
		}
	}
}

func TestSealedRequiresAVariantConstructor(t *testing.T) {
	for _, expression := range []string{`Outcome()`, `Outcome{}`, `Outcome`} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+"\napi probe(): Outcome { return "+expression+" }")
			expectError(t, result, "requires a variant constructor")
		})
	}
}

func TestEmptySealedIsUninhabited(t *testing.T) {
	for _, body := range []string{
		`api probe(value: Empty?): Empty? { return value }`,
		`api probe(values: [Empty]): [Empty] { return values }`,
		`api probe(): [Empty] { return [] }`,
		`api probe(): Empty? { return null }`,
	} {
		t.Run(body, func(t *testing.T) {
			expectNoErrors(t, analyze(t, "sealed Empty {}\n"+body))
		})
	}
	for _, expression := range []string{`Empty()`, `Empty{}`, `Empty`, `Empty.Missing()`} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, "sealed Empty {}\napi probe(): Empty { return "+expression+" }")
			if len(result.Errors) == 0 {
				t.Fatal("an uninhabited sealed declaration acquired a value")
			}
		})
	}
}

func TestEmptySealedWhenRequiresAnInferredValueType(t *testing.T) {
	result := analyze(t, `sealed Empty {}
api probe(value: Empty): Int { return when(value) {} }
`)
	expectError(t, result, "cannot infer the result type")
}

func TestSealedCaseNarrowingIsInvalidatedByReassignment(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
api probe(value: Outcome): Int {
 var current = value
 return when(current) {
  is Success -> {
   current = Outcome.Pending()
   current.value
  }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
	expectError(t, result, "has no field")
}

func TestSealedPayloadViewDoesNotOutliveItsProof(t *testing.T) {
	for _, sample := range []struct {
		name  string
		guard string
	}{
		{"reassigned alias", "var alias = current\nalias = Outcome.Pending()\nalias.value"},
		{"reassigned nested subject", `when(current) {
   is Success -> { current = Outcome.Pending() }
   is Failure -> {}
   is Pending -> {}
  }
  current.value`},
		{"mixed value branches", `val alias = when { flag -> current else -> Outcome.Pending() }
  alias.value`},
		{"computed receiver", `(when { flag -> current else -> Outcome.Pending() }).value`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome, flag: Boolean): Int {
 var current = value
 return when(current) {
  is Success -> { `+sample.guard+` }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
			expectError(t, result, "has no field")
		})
	}
}

func TestNullableSealedWhenPreservesNarrowedValueTag(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome?): Outcome {
 return when(value) {
  null -> Outcome.Pending()
  is Success -> value
  is Failure -> value
  is Pending -> value
 }
}
`)
	expectNoErrors(t, result)
	when := result.Files[0].Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	for _, branch := range when.Branches {
		if branch.IsType == "" {
			continue
		}
		value := branch.Body.(*ast.Ident)
		if !value.NarrowedTag || value.IsNullable() || value.IsModelType() || value.GetTypeTag() != "Outcome" {
			t.Fatal("nullable sealed branch lost its original value representation")
		}
	}
}

func TestSealedAliasKeepsItsProofInAnExclusiveBranch(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome, update: Boolean): Int {
 return when(value) {
  is Success -> {
   var alias = value
   when {
    update -> {
     alias = Outcome.Pending()
     0
    }
    else -> alias.value
   }
  }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
	expectNoErrors(t, result)
}

func TestSealedPayloadProofAccountsForRepeatedExecution(t *testing.T) {
	for _, tc := range []struct {
		name, statement string
	}{
		{"loop", `for item in [1,2] {
    total += current.value + item
    current = Outcome.Pending()
   }`},
		{"collecting loop", `val totals = for item in [1,2] {
    total += current.value + item
    current = Outcome.Pending()
    return total
   }`},
		{"collection callback", `[1,2].forEach {
    total += current.value + it
    current = Outcome.Pending()
   }`},
		{"continue after write", `for item in [1,2] {
    total += current.value + item
    if total > 0 {
     current = Outcome.Pending()
     continue
    }
   }`},
		{"callback return after write", `[1,2].map {
    total += current.value + it
    current = Outcome.Pending()
    return total
   }`},
		{"any continues after false", `val found = [1,2].any {
    total += current.value + it
    current = Outcome.Pending()
    false
   }`},
		{"break from nested loop", `for item in [1,2] {
    total += current.value + item
    for nested in [1,2] {
     current = Outcome.Pending()
     break
    }
   }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome): Int {
 var current = value
 var total = 0
 return when(current) {
  is Success -> {
   `+tc.statement+`
   total
  }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
			expectError(t, result, "has no field")
		})
	}
}

func TestRepeatedSealedPayloadProofKeepsReachableGuards(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"write before break", `for item in [1,2] {
    total += current.value + item
    current = Outcome.Pending()
    break
   }`},
		{"one iteration", `for item in [1] {
    total += current.value + item
    current = Outcome.Pending()
   }`},
		{"one callback invocation", `[1].forEach {
    total += current.value + it
    current = Outcome.Pending()
   }`},
		{"one range iteration", `for item in 1..1 {
    total += current.value + item
    current = Outcome.Pending()
   }`},
		{"any stops at true tail", `val found = [1,2].any {
    total += current.value + it
    current = Outcome.Pending()
    true
   }`},
		{"any stops at conditional return", `val found = [1,2].any {
    total += current.value + it
    if stop {
     current = Outcome.Pending()
     return true
    }
    false
   }`},
		{"conditional break", `for item in [1,2] {
    total += current.value + item
    if stop {
     current = Outcome.Pending()
     break
    }
   }`},
		{"local shadow", `for item in [1,2] {
    total += current.value + item
    var current = Outcome.Pending()
    current = Outcome.Pending()
   }`},
		{"callback parameter shadow", `[1,2].forEach { current -> total += current }`},
		{"loop binding shadow", `for current in 0..1 {
    total += current
    var other = Outcome.Success(current)
    other = Outcome.Pending()
   }`},
		{"condition with no iterations", `for false { current = Outcome.Pending() }`},
		{"throws after write", `for item in [1,2] {
    total += current.value + item
    if stop {
     current = Outcome.Pending()
     throw error.NotFound
    }
   }`},
		{"unreachable write", `for item in [1,2] {
    total += current.value + item
    if false { current = Outcome.Pending() }
   }`},
		{"callback parameter in loop", `for item in [1,2] {
    total += current.value + item
    [1,2].forEach { current -> total += current }
   }`},
		{"independent async snapshot", `for item in [1,2] {
    total += current.value + item
    async { current = Outcome.Pending() }
   }`},
		{"fresh per-iteration proof", `for item in [1,2] {
    when(current) {
     is Success -> {
      total += current.value + item
      current = Outcome.Pending()
     }
     is Failure -> {}
     is Pending -> {}
    }
   }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome, stop: Boolean): Int {
 var current = value
 var total = 0
 return when(current) {
  is Success -> {
   `+tc.body+`
   total
  }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
			expectNoErrors(t, result)
		})
	}
}

func TestSealedPayloadProofAccountsForLoopExitWrites(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome): Int {
 var current = value
 return when(current) {
  is Success -> {
   for item in [1,2] {
    current = Outcome.Pending()
    break
   }
   current.value
  }
  is Failure -> 0
  is Pending -> 0
 }
}
`)
	expectError(t, result, "has no field")
}

func TestSealedProofSurvivesEmptyLoops(t *testing.T) {
	for _, collection := range []string{"[]", "2..1", "(2+3)..(1+2)", "(-(1+2))..(-4)"} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nested=%v", collection, nested), func(t *testing.T) {
				body := "for unused in " + collection + " { current = Outcome.Pending() }"
				if nested {
					body = "for item in [1,2] { total += current.value + item\n " + body + "\n }"
				}
				result := analyze(t, sealedProofAfterStatement(body))
				expectNoErrors(t, result)
			})
		}
	}
}

func TestSealedProofAccountsForRangeHeaderWrites(t *testing.T) {
	result := analyze(t, sealedProofAfterStatement(`for unused in (when {
    true -> { current = Outcome.Pending() 2 }
    else -> 2
   })..1 {}`))
	expectError(t, result, "has no field")
}

func TestSealedProofAccountsForUnknownCollectionSize(t *testing.T) {
	result := analyze(t, sealedProofAfterStatement(`val items = [1,2]
   for item in items { current = Outcome.Pending() }`))
	expectError(t, result, "has no field")
}

func TestSealedProofSurvivesSkippedLogicalOperand(t *testing.T) {
	for _, tc := range []struct {
		prefix   string
		executes bool
	}{
		{"true ||", false},
		{"false &&", false},
		{"true &&", true},
		{"false ||", true},
		{"stop ||", true},
	} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nested=%v", tc.prefix, nested), func(t *testing.T) {
				body := "val taken = " + tc.prefix + ` (when {
     true -> {
      current = Outcome.Pending()
      true
     }
     else -> false
    })`
				if nested {
					body = "for item in [1,2] { total += current.value + item\n " + body + "\n }"
				}
				result := analyze(t, sealedProofAfterStatement(body))
				if tc.executes {
					expectError(t, result, "has no field")
				} else {
					expectNoErrors(t, result)
				}
			})
		}
	}
}

func TestSkippedLogicalOperandStillReportsItsTypeErrors(t *testing.T) {
	result := analyze(t, sealedProofAfterStatement(`val taken = true || (when {
    true -> {
     current = Outcome.Pending()
     42
    }
    else -> 0
   })`))
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "Boolean") {
		t.Fatalf("expected the skipped operand's Boolean diagnostic, got %v", result.Errors)
	}
}

func TestSkippedLogicalOperandChecksItsOwnProofs(t *testing.T) {
	for _, right := range []string{
		`when {
     true -> { current = Outcome.Pending() current.value > 0 }
     else -> false
    }`,
		`when {
     (when { true -> { current = Outcome.Pending() true } else -> false }) -> current.value > 0
     else -> false
    }`,
		`when(when { true -> { current = Outcome.Pending() true } else -> false }) {
     true -> current.value > 0
     else -> false
    }`,
		`(when { true -> { current = Outcome.Pending() true } else -> false }) == (current.value > 0)`,
	} {
		t.Run(right, func(t *testing.T) {
			result := analyze(t, sealedProofAfterStatement("val taken = true || ("+right+")"))
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "has no field") {
				t.Fatalf("expected a diagnostic only after the assignment inside the skipped operand, got %v", result.Errors)
			}
		})
	}
	result := analyze(t, sealedProofAfterStatement("val taken = true || current.value > 0"))
	expectNoErrors(t, result)
}

func TestSealedProofStillDiagnosesMissingObjectFieldsInLoop(t *testing.T) {
	valid := analyze(t, "type Envelope { amount: Int }\n"+sealedProofAfterStatement(`for item in [1,2] {
    val envelope = Envelope { amount: current.value + item }
   }`))
	expectNoErrors(t, valid)
	ret := valid.Files[0].Functions[0].Body.Stmts[2].(*ast.ReturnStmt)
	match := ret.Value.(*ast.WhenExpr)
	branch := match.Branches[0].Body.(*ast.LambdaExpr).Body
	loop := branch.Stmts[0].(*ast.ForStmt)
	object := loop.Body.Stmts[0].(*ast.ValStmt).Value.(*ast.ObjectExpr)
	object.Fields = append([]*ast.NamedArg{nil}, object.Fields...)
	result := Analyze(valid.Files)
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "object field entry requires a name and value") {
		t.Fatalf("expected object field diagnostic, got %v", result.Errors)
	}
}

func BenchmarkAnalyzeSealedReachability(b *testing.B) {
	for _, sample := range []struct{ name, body string }{
		{"empty-list", `for unused in [] { current = Outcome.Pending() }`},
		{"empty-range", `for unused in (2+3)..(1+2) { current = Outcome.Pending() }`},
		{"short-circuit", `val skipped = true || (when {
     true -> { current = Outcome.Pending() true }
     else -> false
    })`},
		{"short-circuit-composed", `val skipped = true || ((when {
     true -> { current = Outcome.Pending() true }
     else -> false
    }) == (before > 0))`},
	} {
		var source strings.Builder
		source.WriteString(sealedConstructorDeclaration)
		for i := range 128 {
			fmt.Fprintf(&source, `
fn reach%d(value: Outcome): Int {
 var current = value
 return when(current) {
  is Success -> {
   val before = current.value
   %s
   before
  }
  else -> 0
 }
}
`, i, sample.body)
		}
		file := parseFile(b, source.String())
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func sealedProofAfterStatement(body string) string {
	return sealedConstructorDeclaration + `
fn probe(value: Outcome, stop: Boolean): Int {
 var current = value
 var total = 0
 return when(current) {
  is Success -> {
   ` + body + `
   total + current.value
  }
  else -> 0
 }
}
`
}

func TestSealedPayloadProofAccountsForAnyMatchWrites(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome): Int {
 var current = value
 return when(current) {
  is Success -> {
   val found = [1,2].any {
    current = Outcome.Pending()
    true
   }
   current.value
  }
  else -> 0
 }
}
`)
	expectError(t, result, "has no field")
}

func TestSealedPayloadProofUsesCurrentMatchBinding(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome, update: Boolean): Int {
 var current = value
 return when(current) {
  (when {
   update -> {
    current = Outcome.Pending()
    Outcome.Failure("different")
   }
   else -> Outcome.Pending()
  }) -> 0
  is Success -> current.value
  else -> 0
 }
}
`)
	expectError(t, result, "has no field")
}

func TestSealedPayloadProofAccountsForAllSelectOperands(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome, update: Boolean, ch: Channel<Int>): Int {
 var current = value
 return when(current) {
  is Success -> {
   when {
    <-ch -> { current.value }
    <-(when {
     update -> {
      current = Outcome.Pending()
      ch
     }
     else -> ch
    }) -> 0
    else -> 0
   }
  }
  else -> 0
 }
}
`)
	expectError(t, result, "has no field")
}

func TestSealedPayloadProofTracksNestedExpressionEffects(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"yield expression", `val selected = for item in [1,2] {
    current = Outcome.Pending()
    yield item
   }`},
		{"callback nested in branch", `when {
    flag -> [1,2].forEach { item -> current = Outcome.Pending() }
    else -> {}
   }`},
		{"literal match guard", `when {
    false -> {}
    true -> { current = Outcome.Pending() }
    else -> {}
   }`},
		{"literal if guard", `if true { current = Outcome.Pending() }`},
		{"while entry condition", `for (when {
    flag -> {
     current = Outcome.Pending()
     true
    }
    else -> false
   }) { break }`},
		{"short circuit", `val flagOrChanged = flag || (when {
    flag -> false
    else -> {
     current = Outcome.Pending()
     true
    }
   })`},
		{"event argument", `emit Changed(value: when {
    flag -> {
     current = Outcome.Pending()
     1
    }
    else -> 2
   })`},
		{"object field", `val box = Envelope { value: when {
    flag -> {
     current = Outcome.Pending()
     1
    }
    else -> 2
   } }`},
		{"template part", `val description = "${when {
    flag -> {
     current = Outcome.Pending()
     1
    }
    else -> 2
   }}"`},
		{"fallback", `val number = fallback ?: (when {
    flag -> {
     current = Outcome.Pending()
     1
    }
    else -> throw error.NotFound
   })`},
		{"if guard", `if flag { throw error.NotFound }
   current = Outcome.Pending()`},
		{"await statement", `await { current = Outcome.Pending() }`},
		{"transaction", `transaction { current = Outcome.Pending() }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+`
type Envelope { value: Int }
event Changed(value: Int)
fn probe(value: Outcome, flag: Boolean, fallback: Int?): Int {
 var current = value
 var total = 0
 return when (current) {
  is Success -> {
   for item in [1,2] {
    total += current.value + item
    `+tc.body+`
   }
   total
  }
  else -> 0
 }
}
`)
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "has no field") {
				t.Fatalf("expected one missing-field diagnostic, got %v", result.Errors)
			}
		})
	}
}

func TestSealedProofFlowHandlesIncompleteAndTerminatedBlocks(t *testing.T) {
	assign := &ast.AssignStmt{Target: &ast.Ident{Name: "current"}}
	redirect := &ast.ReturnStmt{}
	block := &ast.Block{Stmts: []ast.Stmt{redirect, assign}}
	transaction := &ast.TransactionExpr{Body: &ast.Block{Stmts: []ast.Stmt{assign}}}
	object := &ast.ObjectExpr{TypeName: "Envelope", Fields: []*ast.NamedArg{nil, {Name: "value", Value: transaction}}}
	branch := &ast.LambdaExpr{Params: []string{"current"}, Body: transaction.Body}
	for _, tc := range []struct {
		name string
		flow sealedFlow
		want sealedFlow
	}{
		{"no block", sealedProofBlock(nil, "current", sealedPlainBlock), sealedFlow{exits: sealedNext}},
		{"unreachable assignment", sealedProofBlock(block, "current", sealedPlainBlock), sealedFlow{exits: sealedReturn}},
		{"terminated sequence", sealedFlow{exits: sealedReturn}.then(sealedProofStmt(assign, "current", sealedPlainBlock, true)), sealedFlow{exits: sealedReturn}},
		{"non-executable declaration", sealedProofStmt(&ast.OnDecl{}, "current", sealedPlainBlock, true), sealedFlow{exits: sealedNext}},
		{"transaction write", sealedProofExpr(transaction, "current"), sealedFlow{exits: sealedNext, writes: sealedNext}},
		{"incomplete object before a write", sealedProofExpr(object, "current"), sealedFlow{exits: sealedNext, writes: sealedNext}},
		{"channel receive binding shadow", sealedProofBranch(branch, "current", true), sealedFlow{exits: sealedNext}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.flow != tc.want {
				t.Fatalf("flow = %#v; want %#v", tc.flow, tc.want)
			}
		})
	}
}

func TestSealedConstructorRejectsMissingASTValues(t *testing.T) {
	for _, mutate := range []func(*ast.CallExpr){
		func(call *ast.CallExpr) { call.Args = []*ast.NamedArg{nil} },
		func(call *ast.CallExpr) { call.Args[0].Value = nil },
	} {
		result := analyze(t, sealedConstructorDeclaration+`api probe(): Outcome { return Outcome.Success(7) }`)
		expectNoErrors(t, result)
		call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
		mutate(call)
		checked := Analyze(result.Files)
		expectError(t, checked, "constructor argument requires a value")
		if call.ConstructorType != nil || call.Func.(*ast.MemberExpr).SealedConstructor {
			t.Fatal("damaged constructor retained authority")
		}
	}
}

func TestSealedGenericTemplateDefaultRemainsConstant(t *testing.T) {
	source := analyze(t, sealedConstructorDeclaration+`
type Box<T> { value: T outcome: Outcome = Outcome.Success(7) }
api probe(): Box<Int> { return Box<Int>(value: 1) }
`)
	expectError(t, source, "must be a compile-time constant")
}
