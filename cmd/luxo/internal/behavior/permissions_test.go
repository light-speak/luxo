package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

const permissionClaims = `
enum Role { SENIOR MEMBER }
model User @noTime @withAuth(stores: [id, enabled], default: true) {
	id: Int @id
	enabled: Boolean
	role: String
}
model Admin @noTime @withAuth(stores: [id, enabled, role]) {
	id: Int @id
	enabled: Boolean
	role: Role
}
`

func TestExplicitPermissionUsesDeclaredClaimFields(t *testing.T) {
	g := fixture(t, "access", permissionClaims+`
api restricted(): Int @auth(subject: Admin, permission: {
	my.enabled && my.id == 9007199254740993 && my.role == Role.SENIOR
}) { return 1 }
fn backend(): Int @service @auth(permission: { my.enabled }) { return 1 }
`)
	report := query(t, g, "restricted")
	if report.Incomplete {
		t.Fatal(report)
	}
	node := g.nodes["api:access/restricted"]
	i := slices.IndexFunc(node.Steps, func(step Step) bool { return step.Kind == "permission" })
	if i < 0 {
		t.Fatal(node.Steps)
	}
	step := node.Steps[i]
	if !strings.Contains(step.Value, "my.enabled") || !strings.Contains(step.Value, "&&") ||
		!strings.Contains(step.Value, "my.id ==") || !strings.Contains(step.Value, "my.role ==") ||
		step.At.File != "origin/access.luxo" || step.At.Line != 15 || step.At.Column <= 0 ||
		step.Within == 0 || node.Steps[step.Within-1].Kind != "policy" {
		t.Fatalf("permission condition lost expression or location: %+v", step)
	}
	if len(node.Steps) <= i+1 || node.Steps[i+1].Kind != "permission-claim" ||
		node.Steps[i+1].Within != i+1 || node.Steps[i+1].At.Line != 15 {
		t.Fatalf("claim is not located within permission: %+v", node.Steps)
	}
	for _, field := range []string{"Admin.enabled", "Admin.id", "Admin.role"} {
		reverse := query(t, g, field)
		requireUse(t, reverse, "api:access/restricted", "permission-claim")
		if len(reverse.Entries) != 1 || slices.Contains(reverse.Entries[0].Uses, "read") {
			t.Fatal(reverse.Entries)
		}
	}
	user := query(t, g, "User.enabled")
	requireUse(t, user, "service:access/backend", "permission-claim")
	if len(user.Entries) != 1 {
		t.Fatal(user.Entries)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "9007199254740993") || strings.Contains(string(data), "SENIOR") {
		t.Fatalf("permission value leaked: %s (%v)", data, err)
	}
}

func TestInferredQueryTracesEffectiveWithAuthSource(t *testing.T) {
	g := fixture(t, "access", `model Account @noTime @withAuth(stores: [id], default: true) { id: Int @id }
model Admin @noTime @withAuth(stores: [id]) { id: Int @id }
model Registry @noTime @withAuth(stores: [id]) @auth(subject: Admin) { id: Int @id }
api getAccountById(id: Int): Account
api existsAccountById(id: Int): Boolean @auth(subject: Admin)
api countRegistries(): Int`)
	for _, sample := range []struct {
		entry, policy, target string
		line                  int
	}{
		{"getAccountById", "@withAuth", "model:access/Account", 1},
		{"existsAccountById", "@auth(subject: Admin)", "", 5},
		{"countRegistries", "@auth(subject: Admin)", "", 3},
	} {
		t.Run(sample.entry, func(t *testing.T) {
			report := query(t, g, sample.entry)
			n := g.nodes["api:access/"+sample.entry]
			var policies []Step
			for _, step := range n.Steps {
				if step.Kind == "policy" {
					policies = append(policies, step)
				}
			}
			if report.Incomplete || len(policies) != 1 {
				t.Fatalf("expected one effective policy: incomplete=%v, policies=%+v", report.Incomplete, policies)
			}
			policy := policies[0]
			if !strings.HasPrefix(policy.Value, sample.policy) || policy.Target != sample.target ||
				policy.At.File != "origin/access.luxo" || policy.At.Line != sample.line || policy.At.Column <= 0 {
				t.Fatalf("wrong policy or source: %+v", policy)
			}
		})
	}
	requireUse(t, query(t, g, "model:access/Account"), "api:access/getAccountById", "policy")
}

func TestExplicitPermissionDoesNotGuessUndeclaredClaimSource(t *testing.T) {
	g := fixture(t, "access", permissionClaims+`
api externalRole(): Int @auth(permission: { my.role != "sensitive-role-value" }) { return 1 }
`)
	report := query(t, g, "externalRole")
	unknown := false
	for _, node := range report.Nodes {
		for _, step := range node.Steps {
			if step.Kind == "unknown" && strings.Contains(step.Value, "my.role") && step.At.Line > 0 {
				unknown = true
			}
		}
	}
	if !report.Incomplete || !unknown || len(query(t, g, "User.role").Entries) != 0 {
		t.Fatal(report, g.nodes["api:access/externalRole"])
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "sensitive-role-value") {
		t.Fatalf("permission value leaked: %s (%v)", data, err)
	}
}

const permissionCRUD = `model User @noTime @withAuth(stores: [id, inherited, listed, updated, fetched]) {
  id: Int @id
  inherited: Boolean
  listed: Boolean
  updated: Boolean
  fetched: Boolean
}
model Task @noTime @crud(only: [get, list, create, update]) @auth(permission: { my.inherited }) {
  id: Int @id @auto
  title: String
}
api listTasks(): [Task] @auth(permission: { my.listed })
api updateTask(id: Int, title: String): Task
api countTasks(): Int
override api getTask(id: Int): Int @auth(permission: { my.fetched }) { return id }
`

func TestExplicitPermissionDistinguishesCRUDRouteKinds(t *testing.T) {
	g := fixture(t, "access", permissionCRUD)
	for _, checks := range []struct{ permission, api string }{
		{"listed", "listTasks"},
		{"fetched", "getTask"},
	} {
		reverse := query(t, g, "User."+checks.permission)
		requireUse(t, reverse, "api:access/"+checks.api, "permission-claim")
		if reverse.Incomplete || len(reverse.Entries) != 1 {
			t.Fatal(reverse)
		}
	}
	if report := query(t, g, "User.updated"); len(report.Entries) != 0 {
		t.Fatal(report.Entries)
	}
	inherited := query(t, g, "User.inherited")
	for _, api := range []string{"updateTask", "createTask", "countTasks"} {
		requireUse(t, inherited, "api:access/"+api, "permission-claim")
	}
	if inherited.Incomplete || len(inherited.Entries) != 3 || len(g.PermissionUnknowns()) != 0 {
		t.Fatal(inherited.Entries, g.PermissionUnknowns())
	}
}

func TestExplicitPermissionMarksUnsupportedExpression(t *testing.T) {
	g := fixture(t, "access", `
fn local(): Boolean { return true }
api restricted(): Int @auth(permission: { local() }) { return 1 }
api division(): Int @auth(permission: { my.id / 2 > 0 }) { return 1 }
`)
	for _, subject := range []string{"restricted", "division"} {
		report := query(t, g, subject)
		if !report.Incomplete || !slices.ContainsFunc(report.Nodes[0].Steps, func(step Step) bool {
			return step.Kind == "unknown" && step.At.Line > 0 && step.At.Column > 0
		}) {
			t.Fatal(report)
		}
		for _, node := range report.Nodes {
			if node.ID == "fn:access/local" {
				t.Fatal("unresolved permission was reported as a confirmed call")
			}
		}
	}
}

func TestExplicitPermissionTracesTypedOperatorsWithoutValues(t *testing.T) {
	g := fixture(t, "access", `
model User @noTime @withAuth(stores: [id, measure]) {
  id: Int @id
  measure: Float
}
api restricted(): Int @auth(permission: { !(my.measure < -1.25) || false }) { return 1 }
api syntax(): Int @auth(permission: { x, y -> my.measure > 1.25 }) { return 1 }
`)
	for _, subject := range []string{"restricted", "syntax"} {
		report := query(t, g, subject)
		if report.Incomplete {
			t.Fatal(report)
		}
	}
	reverse := query(t, g, "User.measure")
	requireUse(t, reverse, "api:access/restricted", "permission-claim")
	requireUse(t, reverse, "api:access/syntax", "permission-claim")
	steps := query(t, g, "restricted").Nodes[0].Steps
	if len(steps) < 3 || steps[0].Kind != "policy" || steps[1].Kind != "clock" || steps[1].Within != 1 {
		t.Fatalf("permission check must follow Bearer expiry verification: %+v", steps)
	}
	step := steps[2]
	if step.Kind != "permission" || step.Within != 1 || step.Value != "(!((my.measure < -(<float>))) || <boolean>)" {
		t.Fatal(step)
	}
}

func TestExplicitPermissionReportsUnresolvedShapes(t *testing.T) {
	pos := token.Position{File: "origin/access.luxo", Line: 1, Col: 1}
	forms := []ast.Expr{
		&ast.Literal{Kind: token.Null, Pos: pos},
		&ast.UnaryExpr{Op: "unsupported", Pos: pos},
		&ast.MemberExpr{Object: &ast.Ident{Name: "other"}, Field: "id", Pos: pos},
		&ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "untagged", Pos: pos},
	}
	for _, expression := range forms {
		node := &Node{}
		w := walker{node: node}
		w.permissionCondition("", &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: expression},
		}}}, pos)
		if len(node.Steps) != 2 || node.Steps[1].Kind != "unknown" || node.Steps[1].At != site(pos) {
			t.Fatalf("unexpected trace for %T: %+v", expression, node.Steps)
		}
	}
	node := &Node{}
	w := walker{node: node}
	w.permissionCondition("", &ast.LambdaExpr{}, pos)
	if len(node.Steps) != 1 || node.Steps[0].Kind != "unknown" || node.Steps[0].At != site(pos) {
		t.Fatal(node.Steps)
	}
}

func TestExplicitPermissionRequiresValidatedClaimMetadata(t *testing.T) {
	const name = "id"
	stores := &ast.NamedArg{Name: "stores", Value: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: name}}}}
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: name}}}
	node := &Node{ID: "api:access/restricted"}
	w := walker{node: node, builder: &builder{models: map[string]*ast.ModelDecl{model.Name: model}}}
	for _, dirs := range [][]*ast.Directive{
		nil,
		{{Name: "withAuth", Args: []*ast.NamedArg{{Name: "default"}}}},
		{{Name: "withAuth", Args: []*ast.NamedArg{stores}}},
	} {
		model.Directives = dirs
		if target := w.claimField(model.Name, name); target != "" {
			t.Fatalf("unvalidated store resolves to %s", target)
		}
	}
	node.ID = "middleware:access/restricted"
	w.explicitPermission(&ast.Directive{Name: "auth", Args: []*ast.NamedArg{{Name: "permission"}}}, 0)
	if len(node.Steps) != 0 {
		t.Fatal(node.Steps)
	}
}

func TestExplicitPermissionReportsUnknownLocationsInOrder(t *testing.T) {
	const source = `api check(): Int @auth(permission: { my.id == 1 && my.role != "hidden-role" }) { return 1 }`
	g := fixture(t, "z", strings.Replace(source, "api check", "api later", 1), "a", source)
	sites := g.PermissionUnknowns()
	if len(sites) != 4 || sites[0].File != "origin/a.luxo" || sites[1].File != "origin/a.luxo" ||
		sites[2].File != "origin/z.luxo" || sites[3].File != "origin/z.luxo" ||
		sites[0].Column >= sites[1].Column || sites[2].Column >= sites[3].Column {
		t.Fatal(sites)
	}
}

func TestExplicitPermissionDiffRetainsOnlyPrivateLiteralChanges(t *testing.T) {
	const source = `api restricted(): Int @auth(permission: { my.role == "first-token" && my.id == 9007199254740993 }) { return 1 }`
	before := fixture(t, "access", source)
	for _, change := range []struct{ from, to string }{
		{"first-token", "second-token"},
		{"9007199254740993", "9007199254740995"},
	} {
		next := fixture(t, "access", strings.Replace(source, change.from, change.to, 1))
		diff := before.Diff(next)
		if len(diff) != 1 || diff[0].ID != "api:access/restricted" || len(diff[0].Before) != 1 ||
			len(diff[0].After) != 1 || diff[0].Before[0].Kind != "permission" ||
			diff[0].Before[0].Value != diff[0].After[0].Value {
			t.Fatalf("private condition value change was lost or exposed: %+v", diff)
		}
	}
	equivalent := fixture(t, "access", strings.Replace(source, " == ", "  ==  ", 1))
	if diff := before.Diff(equivalent); len(diff) != 0 {
		t.Fatalf("formatting changed the condition: %+v", diff)
	}
}

func TestHandlerBodyClaimReverseLookup(t *testing.T) {
	g := fixture(t, "auth", `
model User @noTime @withAuth(stores: [id, name], default: true) { id: Int @id name: String }
model Admin @noTime @withAuth(stores: [id, name]) { id: Int @id name: String }
api currentName(): String @auth { return my.name }
api adminName(): String @auth(subject: Admin) { return my.name }
`)
	for _, sample := range []struct{ field, api string }{
		{"User.name", "api:auth/currentName"},
		{"Admin.name", "api:auth/adminName"},
	} {
		report := query(t, g, sample.field)
		requireUse(t, report, sample.api, "identity-claim")
		if len(report.Entries) != 1 || report.Incomplete {
			t.Errorf("claim %s has unexpected callers or uncertainty: %+v", sample.field, report)
		}
	}
}
