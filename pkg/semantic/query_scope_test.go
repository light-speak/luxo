package semantic

import (
	"fmt"
	"testing"
)

func TestQueryBuilderSiblingBoundaries(t *testing.T) {
	for _, first := range []string{"transaction", "async"} {
		for _, second := range []string{"transaction", "async"} {
			t.Run(first+"_"+second, func(t *testing.T) {
				outer := queryBuilderBoundaryModels + "fn read(id: Int) { val q = Entry.where(id: id)\n"
				local := " { val q = Entry.where(id: 1) q.all() }\n"
				expectNoErrors(t, analyze(t, outer+first+local+second+local+" q.all() }"))
				expectError(t, analyze(t, outer+first+local+second+" { q.all() } }"), second+" cannot capture a query builder")
				expectError(t, analyze(t, outer+first+" { "+second+local+" q.all() } }"), first+" cannot capture a query builder")
			})
		}
	}
}

func TestWarmedQueryScopeStillRejectsExternalWrite(t *testing.T) {
	expectError(t, analyze(t, `
model Item @noTime { id: Int @id label: String }
api rollback(id: Int): Int {
  val q = Item.where(id: id)
  async { val q = Item.where(id: 1) q.all() }
  transaction {
    q.update(label: "changed")
    throw error.NotFound
  }
  return 1
}`), "transaction cannot capture a query builder")
}

func TestQueryScopeReleasesOnlyInactiveBindings(t *testing.T) {
	a := New()
	root := NewScope()
	outer := a.takeQueryScope(root)
	saved := &Symbol{Name: "q", Kind: SymVariable}
	outer.Define(saved)
	outer.Narrow("amount", &ResolvedType{Name: "Int"})
	inner := a.takeQueryScope(outer)
	if inner == outer || inner.LookupReadOnly("q") != saved {
		t.Fatal("active outer binding was not preserved")
	}
	inner.Define(&Symbol{Name: "q"})
	a.releaseQueryScope(inner)
	if outer.LookupReadOnly("q") != saved || outer.LookupNarrowed("amount") == nil {
		t.Fatal("outer binding was lost")
	}
	a.releaseQueryScope(outer)
	if outer.parent != nil || len(outer.narrowed) != 0 || len(outer.symbols) != 0 {
		t.Fatal("kept inactive bindings")
	}
	siblingRoot := NewScope()
	sibling := a.takeQueryScope(siblingRoot)
	if sibling != outer || sibling.parent != siblingRoot || sibling.LookupReadOnly("q") != nil || sibling.LookupNarrowed("amount") != nil {
		t.Fatal("stale state in a sibling")
	}
	other := New()
	if other.takeQueryScope(root) == sibling {
		t.Fatal("shared scope across analyzers")
	}
	for i := range 9 {
		sibling.Define(&Symbol{Name: fmt.Sprintf("v%d", i)})
	}
	a.releaseQueryScope(sibling)
	if a.takeQueryScope(root) == sibling {
		t.Fatal("retained an oversized map")
	}
}

func TestReusedQueryScopeInheritsSealedProof(t *testing.T) {
	for _, next := range []string{"async", "transaction"} {
		t.Run(next, func(t *testing.T) {
			result := analyze(t, sealedConstructorDeclaration+`
fn probe(input: Outcome): Int {
 var current = input
 return when(current) {
  is Success -> {
   async { current = Outcome.Pending() }
   `+next+` { val payload = current.value }
   current.value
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
