package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== New CRUD Operations ==========

func TestDeleteMany(t *testing.T) {
	result := analyze(t, `
model Order {
  id: Int @id
  status: String @index
}
api cleanup(): Int @auth {
  Order.deleteMany(where: status == "cancelled")
}`)
	expectNoErrors(t, result)
}

func TestUpdateMany(t *testing.T) {
	result := analyze(t, `
model Product {
  id: Int @id
  price: Float
  active: Boolean @index
}
api deactivateAll(): Int @auth {
  Product.updateMany(where: active == true, active: false)
}`)
	expectNoErrors(t, result)
}

func TestCRUDWriteValueUsesOuterScopeType(t *testing.T) {
	result := analyze(t, `
model Note {
  id: Int @id @auto
  detail: String?
}
api createNote(detail: String): Note {
  return Note.create(detail: detail)
}`)
	expectNoErrors(t, result)

	ret, ok := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt)
	if !ok {
		t.Fatalf("statement = %T, want *ast.ReturnStmt", result.Files[0].APIs[0].Body.Stmts[0])
	}
	call, ok := ret.Value.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		t.Fatalf("return value = %#v, want one-argument call", ret.Value)
	}
	if call.Args[0].Value.IsNullable() {
		t.Fatal("create value must keep the non-null API parameter type instead of the nullable model-field type")
	}
}

func TestCreateMany(t *testing.T) {
	const declarations = `model Tag @noTime { id: Int @id name: String records: [String] }`
	for _, call := range []string{
		`Tag.createMany(records)`,
		`createMany(Tag, records)`,
		`Tag.createMany([Tag { id: 1 name: "red" records: [] }])`,
		`createMany(Tag, [])`,
	} {
		t.Run(call, func(t *testing.T) {
			result := analyze(t, declarations+` api batchTags(records: [Tag]): [Tag] { return `+call+` }`)
			expectNoErrors(t, result)
			expression := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
			records := expression.Args[len(expression.Args)-1].Value
			for _, node := range []ast.Expr{expression, records} {
				if node.GetTypeTag() != "Tag" || !node.IsModelType() || !node.IsListType() || node.IsNullable() {
					t.Errorf("%T must be tagged as [Tag]", node)
				}
			}
		})
	}
	expectNoErrors(t, analyze(t, declarations+`
fn createMany(values: [Tag]): [Tag] { return values }
api probe(records: [Tag]): [Tag] { return createMany(records) }
api batch(records: [Tag]): [Tag] { val alias = records return Tag.createMany(alias) }
`))
	expectNoErrors(t, analyze(t, declarations+`
api guarded(records: [Tag]?): [Tag] {
  if records != null { return Tag.createMany(records) }
  return []
}
api guardedRow(row: Tag?): [Tag] {
  if row != null { return createMany(Tag, [row]) }
  return []
}
`))
}

func TestCreateManyRejectsInvalidRecords(t *testing.T) {
	const declarations = `
model Tag @noTime { id: Int @id name: String records: [String] }
model Other : Tag @noTime { extra: Int }
`
	for _, tt := range []struct{ body, diagnostic string }{
		{`Tag.createMany()`, "one positional records argument"},
		{`Tag.createMany(records, records)`, "one positional records argument"},
		{`Tag.createMany(name: "red")`, "one positional records argument"},
		{`createMany(Tag)`, "one positional records argument"},
		{`createMany(Tag, name: "red")`, "one positional records argument"},
		{`createMany(Tag, records, records)`, "one positional records argument"},
		{`Tag.createMany(["red"])`, "expects a non-null [Tag]"},
		{`createMany(Tag, 42)`, "expects a non-null [Tag]"},
		{`Tag.createMany(transaction {})`, "transaction expression must end with a value"},
		{`Tag.createMany(null)`, "expects a non-null [Tag]"},
		{`Tag.createMany(nullable)`, "expects a non-null [Tag]"},
		{`Tag.createMany(child)`, "expects a non-null [Tag]"},
		{`Tag.createMany([null])`, "list elements cannot be null"},
		{`Tag.createMany([Tag])`, "model list elements require model values"},
		{`Tag.createMany([row])`, "model list elements must be non-null"},
		{`val alias = [row] return Tag.createMany(alias)`, "model list elements must be non-null"},
		{`val alias = [records] return Tag.createMany(alias)`, "model list elements must be non-null"},
		{`val alias = for value in records { row } return Tag.createMany(alias)`, "model list elements must be non-null"},
		{`val alias = [] return Tag.createMany(alias)`, "expects a non-null [Tag]"},
		{`Tag.createMany(name)`, "undefined: 'name'"},
	} {
		t.Run(tt.body, func(t *testing.T) {
			result := analyze(t, declarations+` api probe(records: [Tag], nullable: [Tag]?, child: [Other], row: Tag?): [Tag] { `+tt.body+` }`)
			expectError(t, result, tt.diagnostic)
		})
	}
}

func TestCreateManyRequiresModelDeclaration(t *testing.T) {
	const declarations = `
model Tag @noTime { id: Int @id createMany: String }
type TagInput { id: Int }
`
	for _, body := range []string{
		`createMany()`,
		`createMany(target: Tag, records)`,
		`createMany(TagInput, records)`,
		`createMany(row, records)`,
		`createMany(records, records)`,
		`val Tag = row return createMany(Tag, records)`,
		`val Tag = row return Tag.createMany(records)`,
		`val alias = Tag return alias.createMany(records)`,
		`row.createMany(records)`,
		`records.createMany(records)`,
		`Tag.where(id: 1).createMany(records)`,
		`val query = Tag.where(id: 1) return query.createMany(records)`,
		`Tag?.createMany(records)`,
	} {
		t.Run(body, func(t *testing.T) {
			result := analyze(t, declarations+` api probe(records: [Tag], row: Tag): [Tag] { `+body+` }`)
			expectError(t, result, "createMany requires a model declaration")
		})
	}
	expectNoErrors(t, analyze(t, declarations+` api probe(row: Tag): String { return row.createMany }`))
	expectNoErrors(t, analyze(t, declarations+` api probe(records: [Tag]): [Tag] { return Tag.createMany(records) }`))
	expectError(t, analyze(t, declarations+` api probe(): [Tag] { return Tag.createMany }`), "createMany requires an invocation")
}

func TestCreateManyRespectsModuleAndLambdaRestrictions(t *testing.T) {
	const model = `model Tag @noTime { id: Int @id }`
	for _, call := range []string{`Tag.createMany([])`, `createMany(Tag, [])`} {
		t.Run(call, func(t *testing.T) {
			owner := parseFileWithName(t, model, "origin/owner/tag.luxo")
			reader := parseFileWithName(t, `extend Tag { id: Int } api batch(): Boolean { `+call+` return true }`, "origin/reader/tag.luxo")
			expectError(t, analyzeModules(t, []*ast.File{owner, reader}), "can only use 'load', not 'createMany'")
			expectError(t, analyze(t, model+` api batch(ids: [Int]): [Int] { return ids.filter { `+call+` it > 0 } }`), "database query inside collection lambda is forbidden")
		})
	}
}

func TestDiscardModelListsInForStatements(t *testing.T) {
	const model = `model Tag @noTime { id: Int @id }`
	expectNoErrors(t, analyze(t, model+`
api write(ids: [Int]): Boolean {
  for id in ids { Tag.createMany([Tag { id: id }]) }
  return true
}
api read(ids: [Int]): Boolean {
  for id in ids { Tag.where(id: id).all() }
  return true
}
api batchRecords(records: [Tag]): [Tag] {
  return Tag.createMany(for record in records { record })
}
`))
	expectError(t, analyze(t, model+`
api write(ids: [Int]): Boolean {
  for id in ids { Tag.createMany([id]) }
  return true
}
`), "createMany expects a non-null [Tag]")
	expectError(t, analyze(t, model+`
api invalid(ids: [Int]): [Tag] {
  return for id in ids { Tag.where(id: id).all() }
}
`), "model list elements must be non-null model values")
	expectError(t, analyze(t, `
api invalidYield(ids: [Int]): Boolean {
  for id in ids {
    if id > 0 { yield id }
    if id < 0 { yield "invalid" }
  }
  return true
}
`), "yield type mismatch")
}

func TestCount(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  role: String @index
}
api countAdmins(): Int {
  User.count(where: role == "admin")
}`)
	expectNoErrors(t, result)
}

func TestExists(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  email: String @unique
}
api emailTaken(email: String): Boolean {
  User.exists(where: it.email == email)
}`)
	expectNoErrors(t, result)
}

func TestUpsert(t *testing.T) {
	result := analyze(t, `
model Setting {
  id: Int @id
  key: String @unique
  value: String
}
api setSetting(key: String, value: String): Setting {
  Setting.upsert(where: it.key == key, key: key, value: value)
}`)
	expectError(t, result, "upsert is unsupported")
}

func TestFindFirst(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  title: String @index
}
api getFirst(): String {
  val post = Post.findFirst(where: title == "hello")
  post?.title ?: "none"
}`)
	expectNoErrors(t, result)
}

func TestFindMany(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  status: String @index
}
api listPublished(): [Post] {
  Post.findMany(where: status == "published")
}`)
	expectNoErrors(t, result)
}

// ========== Query Optimization Warnings ==========

func TestQueryNoIndexWarning(t *testing.T) {
	result := analyze(t, `
model Order {
  id: Int @id
  total: Float
}
api expensive(): [Order] {
  Order.find(where: total > 100)
}`)
	expectWarning(t, result, "without index")
}

func TestQueryWithIndexNoWarning(t *testing.T) {
	result := analyze(t, `
model Order {
  id: Int @id
  status: String @index
}
api byStatus(): [Order] {
  Order.find(where: status == "paid")
}`)
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "status") && strings.Contains(w.Message, "without index") {
			t.Errorf("unexpected index warning for indexed field: %s", w.Message)
		}
	}
}

func TestQueryUniqueFieldNoWarning(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  email: String @unique
}
api byEmail(): [User] {
  User.find(where: email == "test@test.com")
}`)
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "email") && strings.Contains(w.Message, "without index") {
			t.Errorf("unexpected index warning for @unique field: %s", w.Message)
		}
	}
}

func TestOrderWithoutIndexWarning(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  likes: Int
}
api sorted(): [Post] {
  Post.findMany(order: likes.desc)
}`)
	expectWarning(t, result, "sorting by")
}

func TestN1QueryWarning(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  name: String
}
model Post {
  id: Int @id
  userId: Int @index
}
api bad(users: [User]): Int {
  var count = 0
  for user in users {
    val posts = Post.find(where: userId == user.id)
    count += posts.size
  }
  count
}`)
	expectWarning(t, result, "N+1 query")
}

func TestN1QueryNoWarningOutsideLoop(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  status: String @index
}
api ok(): [Post] {
  Post.find(where: status == "published")
}`)
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "N+1") {
			t.Errorf("unexpected N+1 warning outside loop: %s", w.Message)
		}
	}
}

// ========== Helper Function Tests ==========

func TestExtractWhereFields(t *testing.T) {
	fields := extractWhereFields(&ast.BinaryExpr{
		Left:  &ast.Ident{Name: "status"},
		Right: &ast.Literal{Kind: token.String, Value: "active"},
		Op:    "==",
	})
	if len(fields) != 1 || fields[0] != "status" {
		t.Errorf("expected [status], got %v", fields)
	}
}

func TestExtractWhereFieldsCompound(t *testing.T) {
	expr := &ast.BinaryExpr{
		Left: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "status"},
			Right: &ast.Literal{Kind: token.String, Value: "active"},
			Op:    "==",
		},
		Right: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "role"},
			Right: &ast.Literal{Kind: token.String, Value: "admin"},
			Op:    "==",
		},
		Op: "&&",
	}
	fields := extractWhereFields(expr)
	if len(fields) != 2 {
		t.Errorf("expected 2 fields, got %v", fields)
	}
}

func TestExtractWhereFieldsItDot(t *testing.T) {
	fields := extractWhereFields(&ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
		Right: &ast.Literal{Kind: token.String, Value: "test"},
		Op:    "==",
	})
	if len(fields) != 1 || fields[0] != "email" {
		t.Errorf("expected [email], got %v", fields)
	}
}

func TestExtractOrderField(t *testing.T) {
	f := extractOrderField(&ast.MemberExpr{
		Object: &ast.Ident{Name: "createdAt"},
		Field:  "desc",
	})
	if f != "createdAt" {
		t.Errorf("expected 'createdAt', got %q", f)
	}
}

func TestExtractOrderFieldBare(t *testing.T) {
	f := extractOrderField(&ast.Ident{Name: "name"})
	if f != "name" {
		t.Errorf("expected 'name', got %q", f)
	}
}

func TestIsQueryOp(t *testing.T) {
	ops := []string{"find", "findFirst", "findMany", "count", "exists",
		"update", "updateMany", "delete", "deleteMany"}
	for _, op := range ops {
		if !isQueryOp(op) {
			t.Errorf("expected %q to be a query op", op)
		}
	}
	notOps := []string{"create", "createMany", "upsert", "transaction"}
	for _, op := range notOps {
		if isQueryOp(op) {
			t.Errorf("expected %q NOT to be a query op", op)
		}
	}
}

func TestIsComparisonOp(t *testing.T) {
	for _, op := range []string{"==", "!=", ">", "<", ">=", "<=", "in"} {
		if !isComparisonOp(op) {
			t.Errorf("expected %q to be comparison", op)
		}
	}
	if isComparisonOp("&&") {
		t.Error("&& should not be comparison")
	}
}

func TestIsBuiltinIdent(t *testing.T) {
	for _, name := range []string{"true", "false", "null", "my", "it", "request"} {
		if !isBuiltinIdent(name) {
			t.Errorf("expected %q to be builtin", name)
		}
	}
	if isBuiltinIdent("userId") {
		t.Error("userId should not be builtin")
	}
}

func TestBatchAlternative(t *testing.T) {
	tests := map[string]string{
		"find":      "find",
		"findFirst": "find",
		"delete":    "delete",
		"update":    "update",
		"count":     "count",
	}
	for op, want := range tests {
		got := batchAlternative(op)
		if got != want {
			t.Errorf("batchAlternative(%q) = %q, want %q", op, got, want)
		}
	}
}

func TestExtractWhereFieldsNil(t *testing.T) {
	fields := extractWhereFields(nil)
	if len(fields) != 0 {
		t.Errorf("expected empty, got %v", fields)
	}
}

func TestExtractOrderFieldNonMatch(t *testing.T) {
	f := extractOrderField(&ast.MemberExpr{
		Object: &ast.Ident{Name: "user"},
		Field:  "name",
	})
	if f != "" {
		t.Errorf("expected empty, got %q", f)
	}
}

func TestExtractWhereFieldsUnary(t *testing.T) {
	fields := extractWhereFields(&ast.UnaryExpr{
		Op:    "!",
		Value: &ast.BinaryExpr{Left: &ast.Ident{Name: "active"}, Right: &ast.Literal{Kind: token.True}, Op: "=="},
	})
	if len(fields) != 1 || fields[0] != "active" {
		t.Errorf("expected [active], got %v", fields)
	}
}

func TestAsListType(t *testing.T) {
	base := &ResolvedType{Kind: TypeModel, Name: "User"}
	list := base.AsList()
	if !list.IsList {
		t.Error("expected IsList to be true")
	}
	if list.Name != "User" {
		t.Errorf("expected name 'User', got %q", list.Name)
	}
}

// ========== N+1 Detection — chain-style in for loop ==========

func TestN1ChainStyleFindFirstInLoop(t *testing.T) {
	result := analyze(t, `
model User { name: String }
model Post { userId: Int  title: String }
api test(ids: [Int]): Int {
  var count = 0
  for id in ids {
    val p = Post.findFirst(where: userId == id)
    count += 1
  }
  count
}
`)
	expectWarning(t, result, "N+1 query")
}

func TestN1FunctionStyleInLoop(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(ids: [Int]): Int {
  var count = 0
  for id in ids {
    val u = find(User, id: id)
    count += 1
  }
  count
}
`)
	expectWarning(t, result, "N+1 query")
}

func TestN1ForLoopNilBody(t *testing.T) {
	// for loop with nil body — exercises analyzeForN1 nil body path
	a := New()
	file := &ast.File{
		Models: []*ast.ModelDecl{
			{Name: "User", Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}}},
		},
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ForStmt{
							VarName:    "i",
							Collection: &ast.Ident{Name: "items"},
							Body:       nil,
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestDetectN1InExprNonCallExpr(t *testing.T) {
	// non-CallExpr in for loop — should NOT trigger N+1 warning
	result := analyze(t, `
api test(items: [Int]): Int {
  var sum = 0
  for item in items {
    sum += item
  }
  sum
}
`)
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "N+1") {
			t.Errorf("unexpected N+1 warning for non-CRUD expression: %s", w.Message)
		}
	}
}

func TestDetectN1NilExpr(t *testing.T) {
	// directly test detectN1InExpr with nil expression
	a := New()
	// should not panic
	a.detectN1InExpr(nil, token.Position{})
}

// ========== analyzeCallExpr — chain-style with order arg ==========

func TestAnalyzeCallExprChainStyleOrder(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  title: String
  likes: Int
}
api test(): [Post] {
  Post.findMany(order: likes.desc)
}
`)
	expectWarning(t, result, "sorting by")
}

// ========== analyzeCallExpr — function-style query op ==========

func TestAnalyzeCallExprFunctionStyleQueryOp(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  title: String
}
api test(): [Post] {
  find(Post, where: title == "hello")
}
`)
	// title has no @index, should warn
	expectWarning(t, result, "without index")
}
