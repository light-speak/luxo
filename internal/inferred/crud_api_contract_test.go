package inferred

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
)

const generatedCRUDModel = `
enum ParcelState { READY SENT }
model Depot @noTime { id: Int @id }
model ParcelByDepot @crud {
  key: UUID @id
  label: String
  state: ParcelState
  note: String?
  timeout: Duration = 1d
  offset: Float = -0.0
  priority: Int = 1 @immutable
  secret: String? @internal
  depotId: Int?
  depot: Depot? @by(depotId -> id)
}
`

func TestGeneratedCRUDContractAcceptsHandlerSignatures(t *testing.T) {
	for _, sample := range []struct{ operation, declaration string }{
		{"get", `api getParcelByDepot(id: UUID): ParcelByDepot`},
		{"list", `api listParcelByDepots(): [ParcelByDepot] @paginate(defaultPageSize: 7)`},
		{"create", `api createParcelByDepot(state: ParcelState, key: UUID, label: String): ParcelByDepot`},
		{"create", `api createParcelByDepot(key: UUID, label: String, state: ParcelState, note: String?, timeout: Duration = 24h, offset: Float = -0.0, priority: Int = 1): ParcelByDepot`},
		{"update", `api updateParcelByDepot(id: UUID, note: String?, state: ParcelState): ParcelByDepot @rateLimit(max: 3, window: 1m)`},
		{"delete", `api deleteParcelByDepot(id: UUID): Int`},
		{"deleteMany", `api deleteParcelByDepots(ids: [UUID]): Int`},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			api, route := loadCRUDContract(t, sample.declaration)
			if route.Operation != sample.operation {
				t.Fatalf("operation = %q, want %q", route.Operation, sample.operation)
			}
			if issue := CheckCRUDContract(api, route, isParcelState); issue != nil {
				t.Fatalf("valid generated CRUD declaration rejected: %+v", issue)
			}
		})
	}
}

func TestGeneratedCRUDContractDiagnosesIgnoredDeclarations(t *testing.T) {
	for _, sample := range []struct{ declaration, reason, at string }{
		{`api updateParcelByDepot(id: UUID): ParcelByDepot @scope(active)`, "@scope has no inferred query", "api"},
		{`api listParcelByDepots(): [ParcelByDepot] @cache(policy: "preview") @paginate`, "explicit read implementation for @cache", "directive"},
		{`api updateParcelByDepot(id: UUID): ParcelByDepot @auth(role: "editor")`, "Declare @auth on model ParcelByDepot", "directive"},
		{`api listParcelByDepots(): [ParcelByDepot]`, "pagination must match", "api"},
		{`api updateParcelByDepot(id: UUID): ParcelByDepot @paginate`, "pagination must match", "api"},
		{`api updateParcelByDepot(id: UUID)`, "return type must match", "api"},
		{`api deleteParcelByDepot(id: UUID): Boolean`, "return type must match", "result"},
		{`api createParcelByDepot(depot: Depot?): ParcelByDepot`, "parameter 'depot' is not read", "parameter"},
		{`api createParcelByDepot(createdAt: DateTime): ParcelByDepot`, "parameter 'createdAt' is not read", "parameter"},
		{`api updateParcelByDepot(priority: Int): ParcelByDepot`, "parameter 'priority' is not read", "parameter"},
		{`api deleteParcelByDepot(id: Int): Int`, "type of 'id' must match", "parameter"},
		{`api deleteParcelByDepots(...ids: [UUID]): Int`, "type of 'ids' must match", "parameter"},
		{`api updateParcelByDepot(id: UUID, note: String): ParcelByDepot`, "type of 'note' must match", "last parameter"},
		{`api updateParcelByDepot(id: UUID, timeout: Duration = 24h): ParcelByDepot`, "default for 'timeout' is not applied", "last parameter"},
		{`api createParcelByDepot(offset: Float = 0.0): ParcelByDepot`, "default for 'offset' is not applied", "parameter"},
		{`api createParcelByDepot(key: UUID, label: String): ParcelByDepot`, "required parameter 'state' is missing", "api"},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			api, route := loadCRUDContract(t, sample.declaration)
			at := api.Pos
			switch sample.at {
			case "directive":
				at = api.Directives[0].Pos
			case "result":
				at = api.ReturnType.Pos
			case "parameter":
				at = api.Params[0].Pos
			case "last parameter":
				at = api.Params[len(api.Params)-1].Pos
			}
			issue := CheckCRUDContract(api, route, isParcelState)
			if issue == nil || issue.At != at || !strings.Contains(issue.Message, sample.reason) {
				t.Fatalf("issue = %+v, want %q at %v", issue, sample.reason, at)
			}
		})
	}
}

func isParcelState(name string) bool { return name == "ParcelState" }

func loadCRUDContract(t *testing.T, declaration string) (*ast.ApiDecl, CRUDRoute) {
	t.Helper()
	file := parseQueryCatalog(t, generatedCRUDModel+declaration)
	api := file.APIs[0]
	models := Models([]*ast.File{file})
	route := CRUDRouteInModels(api.Name, models)
	if route.Model != models["ParcelByDepot"] {
		t.Fatalf("route %q resolved to %+v", api.Name, route)
	}
	return api, route
}

func parseQueryCatalog(t *testing.T, source string) *ast.File {
	t.Helper()
	const name = "catalog.luxo"
	tokens, lexErrors := lexer.New(source, name).Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse(name)
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	return file
}
