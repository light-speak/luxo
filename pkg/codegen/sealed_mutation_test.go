package codegen

import "testing"

func TestGeneratedSealedMutationCopiesValueSlots(t *testing.T) {
	runGeneratedFixture(t, `type Box<T> { value: T }
sealed Outcome { Value(value: Int, box: Box<Int>) Pending }
fn change(value: Outcome): Int {
 val before = value
 return when(value) {
  is Value -> {
   value.box.value = 9
   when(before) { is Value -> before.box.value is Pending -> 0 }
  }
  is Pending -> 0
 }
}
fn compound(value: Outcome): Int {
 val before = value
 return when(value) {
  is Value -> {
   value.box.value += 1
   when(before) { is Value -> before.box.value is Pending -> 0 }
  }
  is Pending -> 0
 }
}
fn nested(value: Outcome): Int {
 val before = value
 return when(value) {
  is Value -> {
   value.box.value = 9
   when(before) { is Value -> before.box.value is Pending -> 0 }
  }
  is Pending -> 0
 }
}
fn nullable(value: Outcome?): Int {
 return when(value) { null -> 0 is Value -> { value.box.value += 1 value.box.value } is Pending -> 0 }
}
`, sealedMutationAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Box": {"value": 1}, "Outcome": {"Value": 1, "Pending": 2}, "Outcome.Value": {"value": 1, "box": 2},
	}})
}

const sealedMutationAssertions = `package generated
import("context";"testing")
func TestSealedMutationValueSlots(t *testing.T){
 app:=&App{};var source Outcome;if err:=source.ReadJSONInput([]byte("{\"Value\":{\"value\":7,\"box\":{\"value\":7}}}"));err!=nil{t.Fatal(err)}
 for _,call:=range []struct{name string;run func(context.Context,Outcome)(int64,error)}{{"assign",app.change},{"compound",app.compound},{"nested",app.nested}}{
  result,err:=call.run(t.Context(),source);if err!=nil||result!=7||source.AsVariant1().F1!=7||source.AsVariant1().F2.Value!=7{t.Fatal(call.name,result,source,err)}
 }
 result,err:=app.nullable(t.Context(),&source);if err!=nil||result!=8||source.AsVariant1().F2.Value!=8{t.Fatal("nullable storage alias",result,source,err)}
}
`

func TestGeneratedScalarDestructuringKeepsBindings(t *testing.T) {
	batch := newGeneratedCompilationBatch(t)
	for _, sample := range []struct {
		name, definition string
	}{
		{"ordinary", "val (first, current) = observe(source, seen)\n" + inspectDestructuredOutcome},
		{"await scalar", "val (first, current) = await { observe(source, seen) }\n" + inspectDestructuredOutcome},
		{"await tuple", "val (first, current) = await {\n1\nobserve(source, seen)\n}\n" + inspectDestructuredOutcome},
		{"discard first", "val (_, current) = observe(source, seen)\n" + inspectDestructuredOutcome},
		{"discard await", "val (_, current) = await { observe(source, seen) }\n" + inspectDestructuredOutcome},
		{"discard all", "val (_, _) = observe(source, seen)\nreturn 7"},
		{"shadow a different owner", shadowDestructuredOutcome},
		{"mutate payload", "var (first, current) = observe(source, seen)\n" + mutateDestructuredOutcome},
		{"standalone await", scalarDestructuringInAwait},
		{"standalone await all discarded", "await { val (_, _) = observe(source, seen) }\nreturn 7"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := scalarDestructuringSource + "fn inspect(source: Outcome, seen: Channel<Int>): Int {\n" + sample.definition + "\n}\n"
			ids := StableIDs{ModelFields: map[string]map[string]int{
				"AuditBox": {"value": 1}, "Outcome": {"Value": 1, "Pending": 2}, "Outcome.Value": {"box": 1},
				"Other": {"Value": 1}, "Other.Value": {"number": 1},
			}}
			batch.add(t, generateCompilationFixture(t, source, ids), scalarDestructuringAssertions)
		})
	}
	batch.run(t)
}

const scalarDestructuringSource = `
type AuditBox { value: Int }
sealed Outcome { Value(box: AuditBox) Pending }
sealed Other { Value(number: Int) }
fn observe(source: Outcome, seen: Channel<Int>): Outcome {
 seen <- 1
 return source
}
`

const inspectDestructuredOutcome = "return when(current) { is Value -> current.box.value is Pending -> 0 }"

const shadowDestructuredOutcome = `
val current = Other.Value(number: 8)
if true {
 val (first, current) = await { observe(source, seen) }
 return when(current) { is Value -> current.box.value is Pending -> 0 }
}
return when(current) { is Value -> current.number }
`

const mutateDestructuredOutcome = `
return when(current) {
 is Value -> {
  current.box.value = 12
  when(first) { is Value -> first.box.value is Pending -> 0 }
 }
 is Pending -> 0
}
`

const scalarDestructuringInAwait = `
var result = 0
await {
 val (first, current) = observe(source, seen)
 val selected = when(current) { is Value -> current.box.value is Pending -> 0 }
 result = selected
}
return result
`

const scalarDestructuringAssertions = `package generated

import "testing"

func TestInspect(t *testing.T) {
	var value Outcome
	if err := value.ReadJSONInput([]byte("{\"Value\":{\"box\":{\"value\":7}}}")); err != nil {
		t.Fatal(err)
	}
	seen := make(chan int64, 2)
	got, err := (&App{}).inspect(t.Context(), value, seen)
	if err != nil || got != 7 || value.AsVariant1().F1.Value != 7 || len(seen) != 1 {
		t.Fatalf("result = %d, %v, original = %v, initializer calls = %d", got, err, value, len(seen))
	}
}
`

func TestGeneratedSealedPayloadViewsFollowBindings(t *testing.T) {
	runGeneratedFixture(t, `sealed Outcome { Ready(value: Int) Changed(value: Int) Pending }
fn probe(value: Outcome?): Int {
 return when(value) {
  null -> 0
  is Ready -> {
   var alias = value
   val before = alias?.value ?: 0
   alias = Outcome.Changed(value: before + 1)
   val next = when(alias) { is Changed -> alias.value else -> 0 }
   next + value.value
  }
  is Changed -> value.value
  is Pending -> 0
 }
}
fn exclusive(value: Outcome, update: Boolean): Int {
 return when(value) {
  is Ready -> {
   var alias = value
   when {
    update -> {
     alias = Outcome.Pending()
     0
    }
    else -> alias.value
   }
  }
  else -> 0
 }
}
fn repeat(value: Outcome): Int {
 var current = value
 var total = 0
 for item in [1,2] {
  when(current) {
   is Ready -> {
    total += current.value + item
    current = Outcome.Pending()
   }
   else -> {}
  }
 }
 return total
}
fn skippedPaths(value: Outcome): Int {
 var current = value
 return when(current) {
  is Ready -> {
   for item in [] { current = Outcome.Pending() }
   for item in (2+3)..(1+2) { current = Outcome.Pending() }
   val selected = true || (when {
    true -> { current = Outcome.Pending() true }
    else -> false
   })
   var total = 0
   for item in [1,2] {
    val rejected = false && (when {
     true -> { current = Outcome.Pending() true }
     else -> false
    })
    total += current.value + item
   }
   total + current.value
  }
  else -> 0
 }
}
fn firstMatch(value: Outcome): Int {
 var current = value
 return when(current) {
  is Ready -> {
   var amount = 0
   val found = [1,2].any {
    amount = current.value + it
    current = Outcome.Pending()
    true
   }
   when { found -> amount else -> 0 }
  }
  else -> 0
 }
}
fn oneIteration(value: Outcome): Int {
 var current = value
 return when(current) {
  is Ready -> {
   var amount = 0
   for item in 1..1 {
    amount = current.value + item
    current = Outcome.Pending()
   }
   amount
  }
  else -> 0
 }
}
fn shadow(value: Outcome): Int {
 var current = value
 return when(current) {
  is Ready -> {
   when(current) {
    is Ready -> {
     var current = Outcome.Changed(value: 88)
     current = Outcome.Pending()
    }
    else -> {}
   }
   current.value
  }
  else -> 0
 }
}
`, `package generated
import "testing"
func TestPayloadViewsFollowBindings(t *testing.T) {
 var value Outcome
 if err := value.ReadJSONInput([]byte("{\"Ready\":{\"value\":7}}")); err != nil {
  t.Fatal(err)
 }
 got, err := (&App{}).probe(t.Context(), &value)
 if err != nil || got != 15 || value.AsVariant1().F1 != 7 {
  t.Fatalf("probe = %d, %v, original = %v", got, err, value)
 }
 got, err = (&App{}).shadow(t.Context(), value)
 if err != nil || got != 7 {
  t.Fatalf("shadow = %d, %v", got, err)
 }
 for update, want := range map[bool]int64{false: 7, true: 0} {
  got, err = (&App{}).exclusive(t.Context(), value, update)
  if err != nil || got != want {
   t.Fatalf("exclusive(%v) = %d, %v; want %d", update, got, err, want)
  }
 }
 got, err = (&App{}).repeat(t.Context(), value)
 if err != nil || got != 8 {
  t.Fatalf("repeat = %d, %v; want 8", got, err)
 }
 got, err = (&App{}).skippedPaths(t.Context(), value)
 if err != nil || got != 24 {
  t.Fatalf("skippedPaths = %d, %v; want 24", got, err)
 }
 got, err = (&App{}).firstMatch(t.Context(), value)
 if err != nil || got != 8 {
  t.Fatalf("firstMatch = %d, %v; want 8", got, err)
 }
 got, err = (&App{}).oneIteration(t.Context(), value)
 if err != nil || got != 8 {
  t.Fatalf("oneIteration = %d, %v; want 8", got, err)
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Outcome":       {"Ready": 1, "Changed": 2, "Pending": 3},
		"Outcome.Ready": {"value": 1}, "Outcome.Changed": {"value": 1},
	}})
}
