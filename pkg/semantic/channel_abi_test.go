package semantic

import "testing"

func TestIncompleteChannelPayloadDoesNotSelectNativeABI(t *testing.T) {
	if nativeChannelPayload(nil) {
		t.Fatal("missing channel payload acquired a native representation")
	}
}

func TestModelChannelABI(t *testing.T) {
	const declarations = `model Entry @noTime { id: Int @id }
fn nativeRead(input: Channel<Entry>): Result<Int> @native
fn nativeNext(): Result<Channel<Entry>> @native
fn nativeNullable(input: Channel<Entry?>): Result<Int> @native
fn nativeNested(input: Channel<Channel<Entry>>): Result<Int> @native
fn nativeNestedNext(): Result<Channel<Channel<Entry>>> @native
fn nativeNullableNestedNext(): Result<Channel<Channel<Entry>?>> @native
fn nativeNullableNext(): Result<Channel<Entry?>> @native
`
	for _, sample := range []struct {
		name, source, diagnostic string
	}{
		{"ordinary forwarded to native", `fn mixed(ch: Channel<Entry>): Int { return nativeRead(ch)? }`, "incompatible Go model payload representation"},
		{"nested ordinary forwarded to native", `fn mixed(ch: Channel<Channel<Entry>>): Int { return nativeNested(ch)? }`, "incompatible Go model payload representation"},
		{"mixed branches", `fn mixed(flag: Boolean, ch: Channel<Entry>): Int {
   val native = nativeNext()?
   val selected = when { flag -> ch else -> native }
   selected.close()
   return 1
  }`, "when branches use incompatible Go model channel"},
		{"mixed select value", `fn mixed(ready: Channel<Int>, ch: Channel<Entry>): Int {
   val selected = when { <-ready -> { ch } else -> nativeNext()? }
   selected.close()
   return 1
  }`, "when branches use incompatible Go model channel"},
		{"discarded when preserves logical type check", `fn mixed(flag: Boolean, ch: Channel<Int>) {
   when { flag -> ch else -> nativeNext()? }
  }`, "when branches must return compatible types"},
		{"discarded when recognizes the same logical channel type", `fn mixed(flag: Boolean, ch: Channel<Channel<Entry>>) {
   when { flag -> nativeNestedNext()? else -> ch }
  }`, ""},
		{"discarded when preserves nested element nullability", `fn mixed(flag: Boolean, ch: Channel<Channel<Entry>>) {
   when { flag -> ch else -> nativeNullableNestedNext()? }
  }`, "when branches must return compatible types"},
		{"discarded select preserves logical type check", `fn mixed(ready: Channel<Int>) {
   when { <-ready -> { ready } else -> nativeNext()? }
  }`, "when branches must return compatible types"},
		{"discarded select recognizes the same logical channel type", `fn mixed(ready: Channel<Int>, ch: Channel<Entry>) {
   when { <-ready -> { ch } else -> nativeNext()? }
  }`, ""},
		{"discarded nested when recognizes the same logical channel type", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> when { nested -> ch else -> nativeNext()? } else -> ch }
  }`, ""},
		{"discarded nested return recognizes the same logical channel type", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> { return when { nested -> ch else -> nativeNext()? } } else -> ch }
  }`, ""},
		{"discarded nested block recognizes the same logical channel type", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> when { nested -> { if flag { return nativeNext()? } ch } else -> ch } else -> ch }
  }`, ""},
		{"discarded nested block checks the implicit expression", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> when { nested -> { when { flag -> nativeNext()? else -> ch } } else -> ch } else -> ch }
  }`, ""},
		{"discarded nested when preserves the DSL branch value requirement", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> when { nested -> {} else -> ch } else -> ch }
  }`, "when branch must produce a value"},
		{"discarded nested block preserves the DSL return type check", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> when { nested -> { if flag { return 1 } ch } else -> ch } else -> ch }
  }`, "return expects 'Channel<Entry>', got 'Int'"},
		{"assignment in discarded block still checks the model channel representation", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>) {
   when { flag -> { val selected = when { nested -> ch else -> nativeNext()? } selected.close() } else -> ch }
  }`, "when branches use incompatible Go model channel"},
		{"nested valued return still checks Go representation", `fn mixed(flag: Boolean, nested: Boolean, ch: Channel<Entry>): Channel<Entry> {
   return when { flag -> { return when { nested -> ch else -> nativeNext()? } } else -> ch }
  }`, "when branches use incompatible Go model channel"},
		{"mixed channel equality", `fn mixed(ch: Channel<Entry>): Boolean {
   return ch == nativeNext()?
  }`, "comparison uses an incompatible Go model channel payload representation"},
		{"mixed nested channel inequality", `fn mixed(ch: Channel<Channel<Entry>>): Boolean {
   return ch != nativeNestedNext()?
  }`, "comparison uses an incompatible Go model channel payload representation"},
		{"same nullable payload comparison", `fn compatible(ch: Channel<Entry?>): Boolean {
   return ch == nativeNullableNext()?
  }`, ""},
		{"legacy payload comparison", `fn compatible(): Boolean {
   val ch = nativeNext()?
   return ch == ch
  }`, ""},
		{"legacy payload null comparison", `fn compatible(): Boolean {
   return nativeNext()? == null
  }`, ""},
		{"native returned from ordinary", `fn mixed(): Channel<Entry> { return nativeNext()? }`, "return uses an incompatible Go model channel"},
		{"native assigned to ordinary binding", `fn mixed(ordinary: Channel<Entry>) {
 val native = nativeNext()?
 var selected = ordinary
 selected = native
 selected.close()
}`, "assignment uses an incompatible Go model channel"},
		{"mixed typed binding", `fn mixed() {
 val selected: Channel<Entry> = nativeNext()?
 selected.close()
}`, "incompatible Go model channel payload representation"},
		{"mixed nested send", `fn mixed(outer: Channel<Channel<Entry>>) {
 outer <- nativeNext()?
}`, "channel send uses an incompatible Go model channel"},
		{"mixed list literal", `fn mixed(ordinary: Channel<Entry>): Int {
 val channels = [ordinary, nativeNext()?]
 return channels.size
}`, "list elements use incompatible Go model channel"},
		{"mixed nested list literal", `fn mixed(ordinary: Channel<Channel<Entry>>): Int {
 val channels = [ordinary, ordinary, nativeNestedNext()?]
 return channels.size
}`, "list elements use incompatible Go model channel"},
		{"native-only when", `fn legacy(flag: Boolean): Int {
   val one = nativeNext()?
   val two = nativeNext()?
   val selected = when { flag -> one else -> two }
   return nativeRead(selected)?
  }`, ""},
		{"ordinary-only when", `fn local(flag: Boolean, left: Channel<Entry>, right: Channel<Entry>): Channel<Entry> {
    return when { flag -> left else -> right }
  }`, ""},
		{"same nullable payload shape", `fn compatible(ch: Channel<Entry?>): Int { return nativeNullable(ch)? }`, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, declarations+sample.source)
			if sample.diagnostic == "" {
				expectNoErrors(t, result)
				return
			}
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestSameTypeIgnoringModelChannelABI(t *testing.T) {
	model := &ResolvedType{Name: "Entry", Kind: TypeModel}
	channel := &ResolvedType{Name: builtinChannelName, Kind: TypeGeneric, TypeArgs: []*ResolvedType{model}}
	for _, sample := range []struct {
		name string
		left *ResolvedType
		want bool
	}{
		{"different element type", &ResolvedType{Name: builtinChannelName, Kind: TypeGeneric, TypeArgs: []*ResolvedType{{Name: "Int", Kind: TypeInt}}}, false},
		{"unresolved arguments", &ResolvedType{Name: builtinChannelName, Kind: TypeGeneric}, true},
		{"incorrect arity", &ResolvedType{Name: builtinChannelName, Kind: TypeGeneric, TypeArgs: []*ResolvedType{model, model}}, false},
		{"unresolved argument", &ResolvedType{Name: builtinChannelName, Kind: TypeGeneric, TypeArgs: []*ResolvedType{nil}}, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if got := sameTypeIgnoringModelChannelABI(sample.left, channel); got != sample.want {
				t.Fatalf("got %v, want %v", got, sample.want)
			}
		})
	}
}

func TestNativeNullableChannelElementABI(t *testing.T) {
	const declaration = `fn source(): Result<Channel<Channel<Int>?>> @native
fn relay(input: Channel<Channel<Int>?>): Result<Int> @native
`
	expectError(t, analyze(t, declaration+`fn compare(local: Channel<Channel<Int>?>): Boolean {
 return local == source()?
}`), "incompatible Go model channel payload representation")
	expectError(t, analyze(t, declaration+`fn send(local: Channel<Channel<Int>?>): Int {
 return relay(local)?
}`), "incompatible Go model payload representation")
	expectNoErrors(t, analyze(t, declaration+`fn valid(): Boolean {
 val left = source()?
 val right = source()?
 return left == right
}`))
}
