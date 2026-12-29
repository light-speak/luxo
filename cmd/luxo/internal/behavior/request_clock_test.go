package behavior

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestRequestPoliciesReachClock(t *testing.T) {
	g := fixture(t, "policy", `
model Account @noTime @withAuth(stores: [id], default: true) { id: Int @id }
event Changed(value: Int)
api getAccountById(id: Int): Account
api limited(): Int @rateLimit(max: 1, window: 5ms) { return 42 }
api limitedStream: Int @stream(Changed) @rateLimit(max: 1, window: 5ms)
api protected(): Int @auth { return 42 }
api open(): Int { return 42 }
`)
	requireClockEntries(t, g, []string{
		"api:policy/getAccountById",
		"api:policy/limited",
		"api:policy/limitedStream",
		"api:policy/protected",
	})
	if got := g.UnresolvedEntries(); len(got) != 0 {
		t.Fatalf("resolved policies reported unknown behavior: %v", got)
	}
}

func TestTokenOperationsReachClock(t *testing.T) {
	g := fixture(t, "identity", `
model Account @noTime @withAuth(stores: [id]) { id: Int @id }
fn issue(account: Account): String { return account.createToken() }
api access(): String { return issue(Account { id: 1 }) }
api custom(): String { return (Account { id: 1 }).createToken(500ms) }
api issueRefresh(): String { return (Account { id: 1 }).createRefreshToken() }
api refresh(old: String): String { return (Account { id: 1 }).refreshToken(old) }
api open(): Int { return 42 }
`)
	requireClockEntries(t, g, []string{
		"api:identity/access",
		"api:identity/custom",
		"api:identity/issueRefresh",
		"api:identity/refresh",
	})
	if got := g.UnresolvedEntries(); len(got) != 0 {
		t.Fatalf("resolved token operations reported unknown behavior: %v", got)
	}
}

func TestTTLCachePoliciesReachClock(t *testing.T) {
	const path = "origin/stock.luxo"
	const source = `
model Stock @noTime { id: Int @id quantity: Int }
api cached(id: Int): Stock @cache(policy: "inventory") { return Stock.find(id) }
api uncached(id: Int): Stock { return Stock.find(id) }
`
	policies, err := cachepolicy.Parse([]byte(`{"version":1,"policies":{"inventory":{"mode":"ttl","ttl":"1m","scope":"public"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	tokens, lexErrors := lexer.New(source, path).Tokenize()
	file, parseErrors := parser.New(tokens).Parse(path)
	if len(lexErrors)+len(parseErrors) != 0 {
		t.Fatal(lexErrors, parseErrors)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	compiled, err := codegen.CompileWire(result.Files)
	if err != nil {
		t.Fatal(err)
	}
	requireClockEntries(t, Build(result, compiled.Catalog), []string{"api:stock/cached"})
}

func TestIdentityDependentOutputReachesClock(t *testing.T) {
	g := fixture(t, "output", `
model Viewer @noTime @withAuth(stores: [id, showLabels], default: true) { id: Int @id showLabels: Boolean }
model Parcel @noTime @crud(only: [list]) {
 id: Int @id
 label: String? @visible { my.showLabels }
}
api countParcels(): Int { return Parcel.count() }
`)

	requireUse(t, query(t, g, "Viewer.showLabels"), "api:output/listParcels", "visibility-claim")
	requireClockEntries(t, g, []string{"api:output/listParcels"})
}
