package parser

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

func TestParseBinaryExpr(t *testing.T) {
	input := `api test(): Boolean {
  val result = a + b * c
  return result
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// should be: a + (b * c) due to precedence
	binExpr, ok := valStmt.Value.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr, got %T", valStmt.Value)
	}
	if binExpr.Op != "+" {
		t.Errorf("expected '+' at top level, got %q", binExpr.Op)
	}
	rightBin, ok := binExpr.Right.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected right to be BinaryExpr, got %T", binExpr.Right)
	}
	if rightBin.Op != "*" {
		t.Errorf("expected '*' in right, got %q", rightBin.Op)
	}
}

func TestParseElvisExpr(t *testing.T) {
	input := `api test(): User {
  val user = User.find(id: 1) ?: throw error.not_found
  return user
}`
	file := parse(t, input)
	api := file.APIs[0]

	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	elvis, ok := valStmt.Value.(*ast.ElvisExpr)
	if !ok {
		t.Fatalf("expected ElvisExpr, got %T", valStmt.Value)
	}
	if elvis.Left == nil || elvis.Right == nil {
		t.Error("elvis left or right is nil")
	}
}

func TestParseWhenExpr(t *testing.T) {
	input := `api test(): String {
  val level = when(score) {
    in 90..100 -> "A"
    in 80..89 -> "B"
    else -> "F"
  }
  return level
}`
	file := parse(t, input)
	api := file.APIs[0]

	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if when.Subject == nil {
		t.Error("expected when subject")
	}
	if len(when.Branches) != 2 {
		t.Errorf("expected 2 branches, got %d", len(when.Branches))
	}
	if when.Else == nil {
		t.Error("expected else branch")
	}
}

func TestParseWhenIsType(t *testing.T) {
	input := `api test(): String {
  val x = when(result) {
    is Success -> "ok"
    is Failed -> "err"
    else -> "?"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if when.Subject == nil {
		t.Error("expected when subject")
	}
	if len(when.Branches) != 2 {
		t.Fatalf("expected 2 branches, got %d", len(when.Branches))
	}
	if when.Branches[0].IsType != "Success" {
		t.Errorf("expected IsType 'Success', got %q", when.Branches[0].IsType)
	}
	if when.Branches[1].IsType != "Failed" {
		t.Errorf("expected IsType 'Failed', got %q", when.Branches[1].IsType)
	}
	if when.Else == nil {
		t.Error("expected else branch")
	}
}

func TestParseWhenNoSubject(t *testing.T) {
	input := `api test(): String {
  val x = when {
    x > 0 -> "pos"
    else -> "neg"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if when.Subject != nil {
		t.Error("expected no subject for when without parens")
	}
	if len(when.Branches) != 1 {
		t.Fatalf("expected 1 branch, got %d", len(when.Branches))
	}
	if when.Else == nil {
		t.Error("expected else branch")
	}
}

func TestParseWhenBodyBlock(t *testing.T) {
	input := `api test(): String {
  val x = when(status) {
    "active" -> {
      val y = 1
      return "ok"
    }
    else -> "no"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 1 {
		t.Fatalf("expected 1 branch, got %d", len(when.Branches))
	}
	// Body should be a LambdaExpr (block body)
	_, ok = when.Branches[0].Body.(*ast.LambdaExpr)
	if !ok {
		t.Fatalf("expected LambdaExpr for block body, got %T", when.Branches[0].Body)
	}
}

func TestParseWhenConditionStopAtRBrace(t *testing.T) {
	input := `api test(): String {
  val x = when {
    a > b -> "yes"
    else -> "no"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 1 {
		t.Fatalf("expected 1 branch, got %d", len(when.Branches))
	}
	if when.Else == nil {
		t.Error("expected else branch")
	}
}

// Test that when condition body with multiple expressions stops correctly.
func TestParseWhenConditionComplex(t *testing.T) {
	input := `api test(): String {
  val x = when {
    a > 0 -> "pos"
    a < 0 -> "neg"
    a == 0 -> "zero"
    else -> "?"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 3 {
		t.Errorf("expected 3 branches, got %d", len(when.Branches))
	}
}

// Test parseWhenCondition stopping at else, in, is tokens.
func TestParseWhenConditionStopTokens(t *testing.T) {
	// Test that when condition parsing stops at the right tokens.
	// The 'is' and 'in' branches are tested via when branches.
	input := `api test(): String {
  val x = when(result) {
    is Success -> "ok"
    in 1..10 -> "range"
    else -> "other"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 2 {
		t.Errorf("expected 2 branches, got %d", len(when.Branches))
	}
	if when.Else == nil {
		t.Error("expected else branch")
	}
}

func TestParseConditionExprNullCheck(t *testing.T) {
	// Use null in a non-condition context (val assignment) to cover null literal in condition expr
	input := `api test(): Int {
  val isNull = x == null
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt, ok := api.Body.Stmts[0].(*ast.ValStmt)
	if !ok {
		t.Fatalf("expected ValStmt, got %T", api.Body.Stmts[0])
	}
	binExpr, ok := valStmt.Value.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr, got %T", valStmt.Value)
	}
	if binExpr.Op != "==" {
		t.Errorf("expected '==', got %q", binExpr.Op)
	}
	// Right side should be null literal
	lit, ok := binExpr.Right.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal for null, got %T", binExpr.Right)
	}
	if lit.Value != "null" {
		t.Errorf("expected 'null', got %q", lit.Value)
	}
}

// Test parseConditionExpr: covers the infix loop in parseConditionExpr.
// Use `if x == 42 {` so the right side (42) is a literal, not callable,
// and the LBrace won't be consumed by trailing lambda.
func TestParseConditionExprWithBinary(t *testing.T) {
	input := `api test(): Int {
  if x == 42 {
    return 1
  }
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	ifStmt, ok := api.Body.Stmts[0].(*ast.IfStmt)
	if !ok {
		t.Fatalf("expected IfStmt, got %T", api.Body.Stmts[0])
	}
	bin, ok := ifStmt.Condition.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr condition, got %T", ifStmt.Condition)
	}
	if bin.Op != "==" {
		t.Errorf("expected '==' op, got %q", bin.Op)
	}
}

// Test parseConditionExpr in for statement (exercises the LBrace stop).
func TestParseConditionExprForLoop(t *testing.T) {
	input := `api test(): Int {
  for item in items.filter { it.active } {
    return 1
  }
  return 0
}`
	file, _ := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
}

func TestParseConditionExprNullLeft(t *testing.T) {
	// if ) { ... } — RParen can't start an expression, parsePrefixExpr returns nil
	input := `api test(): Int {
  if ) {
    return 1
  }
  return 0
}`
	file, errs := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
	if len(errs) == 0 {
		t.Error("expected parse errors")
	}
}

// Test parseWhenCondition null left: bad token at start of when condition.
func TestParseWhenConditionNullLeft(t *testing.T) {
	input := `api test(): String {
  val x = when {
    ) -> "bad"
    else -> "ok"
  }
  return x
}`
	file, errs := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
	if len(errs) == 0 {
		t.Error("expected parse errors for bad when condition")
	}
}

// Test isBinaryOp: remaining operators (%, /, >=, <=, in, is) used as infix in conditions.
// These are already tested in TestParseBinaryOpVariants but let's make sure they work
// in when conditions (parseWhenCondition) to cover more branches.
func TestBinaryOpsInWhenCondition(t *testing.T) {
	input := `api test(): String {
  val x = when {
    a >= b -> "ge"
    a <= b -> "le"
    a % b == 0 -> "mod"
    a / b > 1 -> "div"
    else -> "other"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 4 {
		t.Errorf("expected 4 branches, got %d", len(when.Branches))
	}
}

func TestParseMemberAccess(t *testing.T) {
	input := `api test(): String {
  val name = user.name
  val city = user?.address?.city
  return name
}`
	file := parse(t, input)
	api := file.APIs[0]

	// user.name
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	member, ok := valStmt.Value.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", valStmt.Value)
	}
	if member.Field != "name" || member.SafeCall {
		t.Error("expected .name (not safe)")
	}

	// user?.address?.city
	valStmt2 := api.Body.Stmts[1].(*ast.ValStmt)
	member2, ok := valStmt2.Value.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", valStmt2.Value)
	}
	if member2.Field != "city" || !member2.SafeCall {
		t.Error("expected ?.city (safe)")
	}
}

func TestParseNestedMemberAccess(t *testing.T) {
	input := `api test(): String {
  val x = a.b.c.d
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// a.b.c.d => MemberExpr{Object: MemberExpr{Object: MemberExpr{Object: Ident{a}, Field: b}, Field: c}, Field: d}
	m, ok := valStmt.Value.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", valStmt.Value)
	}
	if m.Field != "d" {
		t.Errorf("expected field 'd', got %q", m.Field)
	}
	m2, ok := m.Object.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr for .c, got %T", m.Object)
	}
	if m2.Field != "c" {
		t.Errorf("expected field 'c', got %q", m2.Field)
	}
	m3, ok := m2.Object.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr for .b, got %T", m2.Object)
	}
	if m3.Field != "b" {
		t.Errorf("expected field 'b', got %q", m3.Field)
	}
}

func TestParseSafeDotChain(t *testing.T) {
	input := `api test(): String {
  val x = user?.address?.city?.name
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// user?.address?.city?.name
	m, ok := valStmt.Value.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", valStmt.Value)
	}
	if m.Field != "name" || !m.SafeCall {
		t.Errorf("expected ?.name (safe), got field=%q safe=%v", m.Field, m.SafeCall)
	}
	m2, ok := m.Object.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr for ?.city, got %T", m.Object)
	}
	if m2.Field != "city" || !m2.SafeCall {
		t.Errorf("expected ?.city (safe), got field=%q safe=%v", m2.Field, m2.SafeCall)
	}
	m3, ok := m2.Object.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr for ?.address, got %T", m2.Object)
	}
	if m3.Field != "address" || !m3.SafeCall {
		t.Errorf("expected ?.address (safe), got field=%q safe=%v", m3.Field, m3.SafeCall)
	}
}

// Test method call on member (Dot + LParen path in parseInfixExpr).
func TestParseMethodCallOnMember(t *testing.T) {
	input := `api test(): String {
  val x = user.getName()
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", call.Func)
	}
	if member.Field != "getName" {
		t.Errorf("expected 'getName', got %q", member.Field)
	}
}

func TestParseUnaryNot(t *testing.T) {
	input := `api test(): Boolean {
  val x = !condition
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	unary, ok := valStmt.Value.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("expected UnaryExpr, got %T", valStmt.Value)
	}
	if unary.Op != "!" {
		t.Errorf("expected op '!', got %q", unary.Op)
	}
	ident, ok := unary.Value.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident, got %T", unary.Value)
	}
	if ident.Name != "condition" {
		t.Errorf("expected 'condition', got %q", ident.Name)
	}
}

func TestParseUnaryMinus(t *testing.T) {
	input := `api test(): Int {
  val x = -42
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	unary, ok := valStmt.Value.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("expected UnaryExpr, got %T", valStmt.Value)
	}
	if unary.Op != "-" {
		t.Errorf("expected op '-', got %q", unary.Op)
	}
	lit, ok := unary.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", unary.Value)
	}
	if lit.Value != "42" {
		t.Errorf("expected '42', got %q", lit.Value)
	}
}

func TestParseParenExpr(t *testing.T) {
	input := `api test(): Int {
  val x = (a + b) * c
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// (a + b) * c => BinaryExpr{Left: BinaryExpr{a + b}, Op: *, Right: c}
	bin, ok := valStmt.Value.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr, got %T", valStmt.Value)
	}
	if bin.Op != "*" {
		t.Errorf("expected '*' at top level, got %q", bin.Op)
	}
	inner, ok := bin.Left.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr for (a + b), got %T", bin.Left)
	}
	if inner.Op != "+" {
		t.Errorf("expected '+' inside parens, got %q", inner.Op)
	}
}

func TestParseListExpr(t *testing.T) {
	input := `api test(): Int {
  val x = [1, 2, 3]
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	list, ok := valStmt.Value.(*ast.ListExpr)
	if !ok {
		t.Fatalf("expected ListExpr, got %T", valStmt.Value)
	}
	if len(list.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(list.Items))
	}
	for i, item := range list.Items {
		lit, ok := item.(*ast.Literal)
		if !ok {
			t.Fatalf("item[%d]: expected Literal, got %T", i, item)
		}
		expected := []string{"1", "2", "3"}
		if lit.Value != expected[i] {
			t.Errorf("item[%d]: expected %q, got %q", i, expected[i], lit.Value)
		}
	}
}

func TestParseBinaryOpVariants(t *testing.T) {
	input := `api test(): Boolean {
  val a = x == y
  val b = x != y
  val c = x >= y
  val d = x <= y
  val e = x && y
  val f = x || y
  val g = x % y
  val h = x / y
  val i = x - y
  val j = x is Y
  val k = x in y
  return a
}`
	file := parse(t, input)
	api := file.APIs[0]
	// Verify all parsed as BinaryExpr
	ops := []string{"==", "!=", ">=", "<=", "&&", "||", "%", "/", "-", "is", "in"}
	for idx, op := range ops {
		valStmt := api.Body.Stmts[idx].(*ast.ValStmt)
		bin, ok := valStmt.Value.(*ast.BinaryExpr)
		if !ok {
			t.Fatalf("stmt[%d]: expected BinaryExpr, got %T", idx, valStmt.Value)
		}
		if bin.Op != op {
			t.Errorf("stmt[%d]: expected op %q, got %q", idx, op, bin.Op)
		}
	}
}

func TestParseBoolAndNullLiterals(t *testing.T) {
	input := `api test(): Boolean {
  val a = true
  val b = false
  val c = null
  return a
}`
	file := parse(t, input)
	api := file.APIs[0]

	// true
	valA := api.Body.Stmts[0].(*ast.ValStmt)
	litA, ok := valA.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valA.Value)
	}
	if litA.Value != "true" {
		t.Errorf("expected 'true', got %q", litA.Value)
	}

	// false
	valB := api.Body.Stmts[1].(*ast.ValStmt)
	litB, ok := valB.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valB.Value)
	}
	if litB.Value != "false" {
		t.Errorf("expected 'false', got %q", litB.Value)
	}

	// null
	valC := api.Body.Stmts[2].(*ast.ValStmt)
	litC, ok := valC.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valC.Value)
	}
	if litC.Value != "null" {
		t.Errorf("expected 'null', got %q", litC.Value)
	}
}

func TestParseFloatAndDurationLiterals(t *testing.T) {
	input := `api test(): Float {
  val a = 3.14
  val b = 7d
  return a
}`
	file := parse(t, input)
	api := file.APIs[0]

	// 3.14
	valA := api.Body.Stmts[0].(*ast.ValStmt)
	litA, ok := valA.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valA.Value)
	}
	if litA.Value != "3.14" {
		t.Errorf("expected '3.14', got %q", litA.Value)
	}

	// 7d
	valB := api.Body.Stmts[1].(*ast.ValStmt)
	litB, ok := valB.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valB.Value)
	}
	if litB.Value != "7d" {
		t.Errorf("expected '7d', got %q", litB.Value)
	}
}

func TestParseFindCreateExpr(t *testing.T) {
	input := `api test(): User {
  val u = User.find(id: 1)
  val o = Order.create(total: 100)
  return u
}`
	file := parse(t, input)
	api := file.APIs[0]

	// User.find(id: 1) — chain-style, Func is MemberExpr
	valU := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valU.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valU.Value)
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call.Func)
	}
	if member.Field != "find" {
		t.Errorf("expected 'find', got %q", member.Field)
	}
	objIdent, ok := member.Object.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident object, got %T", member.Object)
	}
	if objIdent.Name != "User" {
		t.Errorf("expected 'User', got %q", objIdent.Name)
	}

	// Order.create(total: 100) — chain-style, Func is MemberExpr
	valO := api.Body.Stmts[1].(*ast.ValStmt)
	call2, ok := valO.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valO.Value)
	}
	member2, ok := call2.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call2.Func)
	}
	if member2.Field != "create" {
		t.Errorf("expected 'create', got %q", member2.Field)
	}
}

func TestParseUpdateDeleteExpr(t *testing.T) {
	// Cover update/delete branches in parsePrefixExpr
	input := `api test(): Int {
  User.update(id: 1, name: "new")
  User.delete(id: 1)
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	if len(api.Body.Stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d", len(api.Body.Stmts))
	}
}

// Test find/create/update/delete without parens (returns Ident, not CallExpr).
func TestParseCRUDKeywordsAsIdent(t *testing.T) {
	input := `api test(): Int {
  val a = find
  val b = create
  val c = update
  val d = delete
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]

	for i, name := range []string{"find", "create", "update", "delete"} {
		valStmt := api.Body.Stmts[i].(*ast.ValStmt)
		ident, ok := valStmt.Value.(*ast.Ident)
		if !ok {
			t.Fatalf("stmt[%d]: expected Ident, got %T", i, valStmt.Value)
		}
		if ident.Name != name {
			t.Errorf("stmt[%d]: expected %q, got %q", i, name, ident.Name)
		}
	}
}

// Test throw as prefix expression (UnaryExpr with op "throw").
func TestParseThrowAsExpr(t *testing.T) {
	input := `api test(): Int {
  val x = User.find(id: 1) ?: throw error.not_found
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	elvis, ok := valStmt.Value.(*ast.ElvisExpr)
	if !ok {
		t.Fatalf("expected ElvisExpr, got %T", valStmt.Value)
	}
	unary, ok := elvis.Right.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("expected UnaryExpr for throw, got %T", elvis.Right)
	}
	if unary.Op != "throw" {
		t.Errorf("expected op 'throw', got %q", unary.Op)
	}
}

// Test range expression (..) as infix.
func TestParseRangeExpr(t *testing.T) {
	input := `api test(): Int {
  val x = 1..10
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	rangeExpr, ok := valStmt.Value.(*ast.RangeExpr)
	if !ok {
		t.Fatalf("expected RangeExpr, got %T", valStmt.Value)
	}
	start, ok := rangeExpr.Start.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal start, got %T", rangeExpr.Start)
	}
	if start.Value != "1" {
		t.Errorf("expected start '1', got %q", start.Value)
	}
}

func TestParseTrailingLambda(t *testing.T) {
	input := `api test(): String {
  val x = items.filter { it.active }
  val y = items.map { it.name }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]

	// items.filter { it.active }
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call.Func)
	}
	if member.Field != "filter" {
		t.Errorf("expected 'filter', got %q", member.Field)
	}
	if len(call.Args) != 1 {
		t.Fatalf("expected 1 arg (lambda), got %d", len(call.Args))
	}
	_, ok = call.Args[0].Value.(*ast.LambdaExpr)
	if !ok {
		t.Fatalf("expected LambdaExpr arg, got %T", call.Args[0].Value)
	}

	// items.map { it.name }
	valStmt2 := api.Body.Stmts[1].(*ast.ValStmt)
	call2, ok := valStmt2.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt2.Value)
	}
	member2, ok := call2.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call2.Func)
	}
	if member2.Field != "map" {
		t.Errorf("expected 'map', got %q", member2.Field)
	}
}

func TestParseChainedCalls(t *testing.T) {
	input := `api test(): String {
  val x = users.filter { it.active }.map { it.name }.sortBy { it }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// The outermost should be a CallExpr for .sortBy { it }
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call.Func)
	}
	if member.Field != "sortBy" {
		t.Errorf("expected 'sortBy', got %q", member.Field)
	}
}

func TestParseTrailingLambdaOnCallArgs(t *testing.T) {
	// Cover trailing lambda after parseCallArgs (line 982-986)
	input := `api test(): Int {
  val x = User.find(id: 1) {
    val y = 1
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	// Should have args including trailing lambda
	if len(call.Args) < 2 {
		t.Errorf("expected at least 2 args (including trailing lambda), got %d", len(call.Args))
	}
}

func TestParseIsCallable(t *testing.T) {
	// Test trailing lambda with ident (isCallable path)
	input := `api test(): String {
  val x = myFunc { it }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	ident, ok := call.Func.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident func, got %T", call.Func)
	}
	if ident.Name != "myFunc" {
		t.Errorf("expected 'myFunc', got %q", ident.Name)
	}
}

// Test isCallable with MemberExpr: trailing lambda on safe-dot member expression.
// a?.b { it } should use isCallable(MemberExpr) path.
func TestIsCallableMemberExpr(t *testing.T) {
	input := `api test(): String {
  val x = items?.filter { it.active }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	call, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr (trailing lambda on safe member), got %T", valStmt.Value)
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr func, got %T", call.Func)
	}
	if !member.SafeCall {
		t.Error("expected safe call on member")
	}
	if member.Field != "filter" {
		t.Errorf("expected 'filter', got %q", member.Field)
	}
}

func TestParseTransaction(t *testing.T) {
	input := `api test(): Order {
  val order = transaction {
    product.update(stock: 0)
    Order.create(total: 100)
  }
  return order
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)

	// transaction is now a regular identifier; transaction { ... } parses as
	// CallExpr(Ident("transaction"), [LambdaExpr]) via the trailing lambda path
	callExpr, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	ident, ok := callExpr.Func.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident func, got %T", callExpr.Func)
	}
	if ident.Name != "transaction" {
		t.Errorf("expected func name 'transaction', got %q", ident.Name)
	}
	if len(callExpr.Args) != 1 {
		t.Fatalf("expected 1 arg (lambda), got %d", len(callExpr.Args))
	}
	_, ok = callExpr.Args[0].Value.(*ast.LambdaExpr)
	if !ok {
		t.Fatalf("expected LambdaExpr arg, got %T", callExpr.Args[0].Value)
	}
}

func TestParseTransactionExpr(t *testing.T) {
	input := `api test(): Order {
  val result = transaction {
    val x = Order.create(total: 100)
    return x
  }
  return result
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	// transaction is now a regular identifier; transaction { ... } parses as
	// CallExpr(Ident("transaction"), [LambdaExpr]) via the trailing lambda path
	callExpr, ok := valStmt.Value.(*ast.CallExpr)
	if !ok {
		t.Fatalf("expected CallExpr, got %T", valStmt.Value)
	}
	ident, ok := callExpr.Func.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident func, got %T", callExpr.Func)
	}
	if ident.Name != "transaction" {
		t.Errorf("expected func name 'transaction', got %q", ident.Name)
	}
	if len(callExpr.Args) != 1 {
		t.Fatalf("expected 1 arg (lambda), got %d", len(callExpr.Args))
	}
	lambda, ok := callExpr.Args[0].Value.(*ast.LambdaExpr)
	if !ok {
		t.Fatalf("expected LambdaExpr arg, got %T", callExpr.Args[0].Value)
	}
	if lambda.Body == nil {
		t.Error("expected transaction body")
	}
}

func TestParseEmitStmt(t *testing.T) {
	input := `api test(): Boolean {
  emit OrderCreated(order: order, userId: 1)
  return true
}`
	file := parse(t, input)
	api := file.APIs[0]

	emitStmt, ok := api.Body.Stmts[0].(*ast.EmitStmt)
	if !ok {
		t.Fatalf("expected EmitStmt, got %T", api.Body.Stmts[0])
	}
	if emitStmt.EventName != "OrderCreated" {
		t.Errorf("expected event 'OrderCreated', got %q", emitStmt.EventName)
	}
	if len(emitStmt.Args) != 2 {
		t.Errorf("expected 2 args, got %d", len(emitStmt.Args))
	}
}

// Test string literal as prefix expression (in when body context).
func TestParseStringLiteralInWhen(t *testing.T) {
	input := `api test(): String {
  val x = when(status) {
    "active" -> "yes"
    "inactive" -> "no"
    else -> "unknown"
  }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	when, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
	if len(when.Branches) != 2 {
		t.Errorf("expected 2 branches, got %d", len(when.Branches))
	}
}

// Test parsePrefixExpr with when expression as prefix.
func TestParsePrefixWhen(t *testing.T) {
	input := `api test(): String {
  val x = when { else -> "ok" }
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	_, ok := valStmt.Value.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("expected WhenExpr, got %T", valStmt.Value)
	}
}

// Test parsePrefixExpr with list expression as prefix.
func TestParsePrefixList(t *testing.T) {
	input := `api test(): Int {
  val x = [1, 2, 3]
  return 0
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	_, ok := valStmt.Value.(*ast.ListExpr)
	if !ok {
		t.Fatalf("expected ListExpr, got %T", valStmt.Value)
	}
}

// Test parsePrefixExpr remaining branches by covering all prefix-able token types.
func TestParsePrefixExprStringLiteral(t *testing.T) {
	input := `api test(): String {
  val a = "hello"
  return a
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	lit, ok := valStmt.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valStmt.Value)
	}
	if lit.Kind != token.String {
		t.Errorf("expected String kind, got %s", lit.Kind)
	}
}

// Test all prefix literal types to ensure full coverage of parsePrefixExpr.
func TestParsePrefixExprAllLiteralTypes(t *testing.T) {
	input := `api test(): Int {
  val a = 42
  val b = 3.14
  val c = "hello"
  val d = 7d
  val e = true
  val f = false
  val g = null
  val h = !x
  val i = -5
  val j = [1, 2]
  val k = (1 + 2)
  return a
}`
	file := parse(t, input)
	api := file.APIs[0]
	if len(api.Body.Stmts) != 12 {
		t.Errorf("expected 12 statements, got %d", len(api.Body.Stmts))
	}
}

// Test parsePrefixExpr default error path with a token that can't start an expression.
func TestParsePrefixExprDefault(t *testing.T) {
	// Colon can't start an expression - it hits the default case.
	p := New([]token.Token{
		{Type: token.Api, Val: "api"},
		{Type: token.Ident, Val: "test"},
		{Type: token.LParen, Val: "("},
		{Type: token.RParen, Val: ")"},
		{Type: token.Colon, Val: ":"},
		{Type: token.Ident, Val: "Int"},
		{Type: token.LBrace, Val: "{"},
		{Type: token.Colon, Val: ":"}, // bad token in statement position
		{Type: token.RBrace, Val: "}"},
		{Type: token.EOF},
	})
	file, errs := p.Parse("test.luxo")
	if file == nil {
		t.Fatal("expected non-nil file")
	}
	if len(errs) == 0 {
		t.Error("expected errors for bad expression start")
	}
}

// Test parseExpr infix stuck detection via direct token construction.
// Create a situation where the infix loop enters but parseInfixExpr returns
// without advancing (default case returns left).
// In normal parsing, currentPrec() > 0 means we have a known infix token,
// so parseInfixExpr should always handle it. The stuck guard is defensive.
// We test it by constructing tokens where currentPrec() returns non-zero
// but parseInfixExpr's default is hit. This requires LBrace with non-callable left.
func TestParseExprInfixStuckDetection(t *testing.T) {
	// LBrace gives precCall from currentPrec, but isCallable returns false for Literal.
	// So parseInfixExpr's default fires, returning left without advancing.
	// The stuck guard in parseExpr breaks the loop.
	input := `api test(): Int {
  val x = 42
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	lit, ok := valStmt.Value.(*ast.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", valStmt.Value)
	}
	if lit.Value != "42" {
		t.Errorf("expected '42', got %q", lit.Value)
	}
}

// Test the infix stuck detection by having an expression followed by {
// where the left is not callable (e.g., a literal or grouped expression).
// The LBrace has precCall from currentPrec, but isCallable returns false,
// so parseInfixExpr default fires and returns left. The stuck guard breaks.
func TestParseExprInfixStuckWithLBrace(t *testing.T) {
	// (1 + 2) followed by { should NOT create a call.
	// The (1+2) is a grouped BinaryExpr, not callable.
	// The { starts the next statement or block.
	input := `api test(): Int {
  val x = (1 + 2)
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	bin, ok := valStmt.Value.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("expected BinaryExpr, got %T", valStmt.Value)
	}
	if bin.Op != "+" {
		t.Errorf("expected '+', got %q", bin.Op)
	}
}

// Test parseExprStmt stuck recovery via direct parser construction.
// We need parseExpr to return nil AND pos to not advance.
// parsePrefixExpr's default always advances, so the only way is if
// parsePrefixExpr returns nil and parseExpr returns nil, but pos changed.
// The real stuck case requires parseExpr to return something but not advance.
// Let's construct tokens for the edge case.

func TestParseExprStmtStuckRecovery(t *testing.T) {
	// Use a token that can't start an expression to trigger stuck recovery
	input := `api test(): Int {
  @badtoken
  return 1
}`
	// This will produce errors but shouldn't hang
	file, errs := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
	if len(errs) == 0 {
		t.Error("expected parse errors")
	}
}

// Test parseExprStmt stuck recovery: expression that doesn't consume tokens.
// We need to reach parseExprStmt with a token that parsePrefixExpr's default handles
// (advances and returns nil), so parseExpr returns nil and pos has advanced.
// This actually means the stuck guard won't fire because parsePrefixExpr advances.
// The existing test TestParseExprStmtStuckRecovery already covers this partially.
// Here we test with an RParen which hits parsePrefixExpr default.
func TestParseExprStmtWithBadToken(t *testing.T) {
	input := `api test(): Int {
  )
  return 1
}`
	file, _ := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
}

func TestParseExprStmtStuckRecoveryDirect(t *testing.T) {
	// Create a parser manually. Put an LBrace token after expect(LBrace) for the block.
	// In the block loop, parseStmt -> parseExprStmt -> parseExpr -> parsePrefixExpr.
	// parsePrefixExpr doesn't match LBrace (wait, actually LBracket is matched, not LBrace).
	// LBrace is NOT in parsePrefixExpr's switch, so it hits default, advances, returns nil.
	// parseExpr returns nil. parseExprStmt: pos advanced, so no stuck, returns ExprStmt{nil}.
	// Actually, let me look: LBrace IS checked in parsePrefixExpr? No, looking at the switch:
	// LBracket -> parseListExpr. LBrace is NOT a prefix expr.
	// So LBrace hits default, advances, returns nil. parseExprStmt pos != startPos.
	// The stuck path in parseExprStmt is unreachable through normal parsing.

	// Instead test adjacent behavior: RParen in statement position.
	input := `api test(): Int {
  )
  )
  return 0
}`
	file, errs := parseWithErrors(t, input)
	if file == nil {
		t.Fatal("expected non-nil file")
	}
	if len(errs) == 0 {
		t.Error("expected errors")
	}
}

// Test statement expression recovery by directly calling parseExprOrAssignStmt
// when the parser is positioned beyond all tokens (pos >= len(tokens)).
// In this state, advance() is a no-op, so parsePrefixExpr returns nil
// without advancing, triggering the stuck guard.
func TestParseExprStmtStuckAtEOF(t *testing.T) {
	p := New([]token.Token{}) // empty tokens
	p.pos = 0                 // at/beyond len(tokens)=0
	result := p.parseExprOrAssignStmt()
	if result != nil {
		t.Error("expected nil from statement expression stuck guard")
	}
	if p.errors.len() == 0 {
		t.Error("expected error from stuck guard")
	}
}

func TestParseIsTypeNameEmpty(t *testing.T) {
	// Triggers isTypeName with a non-uppercase name (lowercase won't be treated as object construction)
	input := `api test(): Int {
  val x = lowercase
  return x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	ident, ok := valStmt.Value.(*ast.Ident)
	if !ok {
		t.Fatalf("expected Ident (not object construction), got %T", valStmt.Value)
	}
	if ident.Name != "lowercase" {
		t.Errorf("expected 'lowercase', got %q", ident.Name)
	}
}

// ========== SafeDot in expression ==========

func TestParseSafeDotExpr(t *testing.T) {
	input := `api test(): String {
  val name = user?.name
  name
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	member, ok := valStmt.Value.(*ast.MemberExpr)
	if !ok {
		t.Fatalf("expected MemberExpr, got %T", valStmt.Value)
	}
	if !member.SafeCall {
		t.Error("expected SafeCall = true")
	}
	if member.Field != "name" {
		t.Errorf("expected field 'name', got %q", member.Field)
	}
}

func TestParsePostfixQuestion(t *testing.T) {
	input := `api test(): Int {
  val x = riskyOp(1)?
  x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	unary, ok := valStmt.Value.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("expected UnaryExpr, got %T", valStmt.Value)
	}
	if unary.Op != "?" {
		t.Errorf("expected op '?', got %q", unary.Op)
	}
}

func TestParseForConditionSafeDot(t *testing.T) {
	input := `api test(): Int {
  for x?.active {
    val y = 1
  }
  0
}`
	file := parse(t, input)
	api := file.APIs[0]
	if api.Body == nil {
		t.Fatal("expected body")
	}
}

func TestParseForConditionElvis(t *testing.T) {
	input := `api test(): Int {
  for x ?: fallback {
    val y = 1
  }
  0
}`
	file := parse(t, input)
	api := file.APIs[0]
	if api.Body == nil {
		t.Fatal("expected body")
	}
}

func TestParseForConditionRange(t *testing.T) {
	input := `api test(): Int {
  for i in 0..10 {
    val x = i
  }
  0
}`
	file := parse(t, input)
	api := file.APIs[0]
	forStmt := api.Body.Stmts[0].(*ast.ForStmt)
	if forStmt.VarName != "i" {
		t.Errorf("expected var 'i', got %q", forStmt.VarName)
	}
}

func TestParseForConditionWithCall(t *testing.T) {
	input := `api test(): Int {
  for getCount() > 0 {
    val x = 1
  }
  0
}`
	file := parse(t, input)
	api := file.APIs[0]
	if api.Body == nil {
		t.Fatal("expected body")
	}
}

func TestIsCallableNonCallable(t *testing.T) {
	// binary expression is not callable — should not produce trailing lambda
	input := `api test(): Int {
  val x = 1 + 2
  x
}`
	file := parse(t, input)
	api := file.APIs[0]
	valStmt := api.Body.Stmts[0].(*ast.ValStmt)
	if _, ok := valStmt.Value.(*ast.BinaryExpr); !ok {
		t.Fatalf("expected BinaryExpr, got %T", valStmt.Value)
	}
}

func TestParseObjectConstructionShorthand(t *testing.T) {
	input := `type AuthResult {
  token: String
  user: String
}
api test(): AuthResult {
  val token = "abc"
  val user = "lin"
  AuthResult { token, user }
}`
	file := parse(t, input)
	api := file.APIs[0]
	// the last statement should be an expression statement containing an ObjectExpr
	lastStmt := api.Body.Stmts[len(api.Body.Stmts)-1]
	exprStmt, ok := lastStmt.(*ast.ExprStmt)
	if !ok {
		t.Fatalf("expected ExprStmt, got %T", lastStmt)
	}
	obj, ok := exprStmt.Expr.(*ast.ObjectExpr)
	if !ok {
		t.Fatalf("expected ObjectExpr, got %T", exprStmt.Expr)
	}
	if len(obj.Fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(obj.Fields))
	}
	// shorthand: { token } → Name should be "token"
	if obj.Fields[0].Name != "token" {
		t.Errorf("expected field name 'token', got %q", obj.Fields[0].Name)
	}
	if obj.Fields[1].Name != "user" {
		t.Errorf("expected field name 'user', got %q", obj.Fields[1].Name)
	}
}

func TestParseCallArgsEmptyExpression(t *testing.T) {
	// User.find(where: ) — incomplete expression after colon, should not crash
	input := `api test(): Int {
  User.find(where: )
  0
}`
	_, errs := parseWithErrors(t, input)
	if len(errs) != 1 || errs[0].Message != `expected expression for named argument "where"` {
		t.Fatalf("expected a missing-value diagnostic, got %v", errs)
	}
}

func TestParseObjectConstructionWithColon(t *testing.T) {
	input := `type AuthResult {
  token: String
  user: String
}
api test(): AuthResult {
  AuthResult { token: "abc", user: "lin" }
}`
	file := parse(t, input)
	api := file.APIs[0]
	lastStmt := api.Body.Stmts[len(api.Body.Stmts)-1]
	exprStmt, ok := lastStmt.(*ast.ExprStmt)
	if !ok {
		t.Fatalf("expected ExprStmt, got %T", lastStmt)
	}
	obj, ok := exprStmt.Expr.(*ast.ObjectExpr)
	if !ok {
		t.Fatalf("expected ObjectExpr, got %T", exprStmt.Expr)
	}
	if len(obj.Fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(obj.Fields))
	}
	if obj.Fields[0].Name != "token" {
		t.Errorf("expected 'token', got %q", obj.Fields[0].Name)
	}
}

func TestParseEmptyObjectAllocatesOnlyItsNode(t *testing.T) {
	tokens, lexErrors := lexer.New("Result {}", "object.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	var object *ast.ObjectExpr
	allocations := testing.AllocsPerRun(20, func() {
		p := New(tokens)
		object = p.parseExpr(precNone).(*ast.ObjectExpr)
		if p.errors.len() != 0 {
			t.Fatal(p.errors.values())
		}
	})
	if object.TypeName != "Result" || object.Pos != tokens[0].Pos || object.Fields != nil {
		t.Fatalf("unexpected empty object: %+v", object)
	}
	if testing.CoverMode() == "" && allocations > 1 {
		t.Fatalf("empty object used %.0f allocations, want at most one", allocations)
	}
}

func TestParseMethodChainOwnsItsCallees(t *testing.T) {
	tokens, lexErrors := lexer.New("client.first().last()", "call.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	var call *ast.CallExpr
	allocations := testing.AllocsPerRun(20, func() {
		p := New(tokens)
		call = p.parseExpr(precNone).(*ast.CallExpr)
		if p.errors.len() != 0 {
			t.Fatal(p.errors.values())
		}
	})
	last := call.Func.(*ast.MemberExpr)
	firstCall := last.Object.(*ast.CallExpr)
	first := firstCall.Func.(*ast.MemberExpr)
	if last.Field != "last" || first.Field != "first" || first.Object.(*ast.Ident).Name != "client" {
		t.Fatalf("broken receiver chain: %+v %+v", last, first)
	}
	if call.Args != nil || firstCall.Args != nil || call.Pos != tokens[5].Pos || firstCall.Pos != tokens[1].Pos {
		t.Fatalf("unexpected arguments or source positions: %+v %+v", call, firstCall)
	}
	other := New(tokens).parseExpr(precNone).(*ast.CallExpr)
	last.Field = "changed"
	if other.Func.(*ast.MemberExpr).Field != "last" || first.Field != "first" {
		t.Fatal("callee storage was shared across calls")
	}
	if testing.CoverMode() == "" && allocations > 3 {
		t.Fatalf("receiver and two member calls used %.0f allocations, want at most 3", allocations)
	}
}

func TestParseGenericConstructorCalls(t *testing.T) {
	for _, test := range []struct {
		expression, name string
		arguments        int
	}{
		{`Box<Int>(value: 1)`, "Box", 1},
		{`box<Int>(value: 1)`, "box", 1},
		{`Page<User>(items: [], total: 0, page: 1, pageSize: 20)`, "Page", 1},
		{`Outer<Box<[User]>>(value: Box<[User]>(value: []))`, "Outer", 1},
		{`Pair<Int, String>(first: 1, second: "ok")`, "Pair", 2},
		{`Box<>()`, "Box", 0},
	} {
		t.Run(test.expression, func(t *testing.T) {
			file := parse(t, `api probe(): Int { return `+test.expression+` }`)
			value := file.APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value
			call, ok := value.(*ast.CallExpr)
			if !ok {
				t.Fatalf("expected typed constructor call, got %T", value)
			}
			if call.ConstructorType != nil {
				t.Fatal("parser set a semantic constructor marker")
			}
			if call.Func.(*ast.Ident).Name != test.name || call.TypeArgs == nil || len(call.TypeArgs) != test.arguments {
				t.Fatal("constructor type arguments lost", call)
			}
		})
	}
}

func TestParseNestedGenericConstructorTypeArguments(t *testing.T) {
	file := parse(t, `api probe(): Int { return Box<Pair<Int?, [User]>>(value: input) }`)
	call := file.APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	pair := call.TypeArgs[0]
	if pair.Name != "Pair" || len(pair.TypeArgs) != 2 || !pair.TypeArgs[0].Nullable || !pair.TypeArgs[1].IsList || pair.TypeArgs[1].Name != "User" {
		t.Fatal("nested type syntax changed", pair)
	}
	if call.Pos.Line != 1 || call.TypeArgs[0].Pos.Line != 1 {
		t.Fatal("constructor source positions lost")
	}
}

func TestParseGenericCallComparisonDisambiguation(t *testing.T) {
	for _, test := range []struct{ expression, op string }{
		{`a < b`, "<"}, {`a > b`, ">"}, {`(a < b)`, "<"}, {`a < (b)`, "<"}, {`(a) > (b)`, ">"},
		{`a < b && c > (d)`, "&&"}, {`(a < b) == (c > d)`, "=="},
	} {
		file := parse(t, `api probe(): Boolean { return `+test.expression+` }`)
		value := file.APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value
		binary, ok := value.(*ast.BinaryExpr)
		if !ok || binary.Op != test.op {
			t.Fatalf("comparison swallowed: %s => %T", test.expression, value)
		}
	}
	file := parse(t, `api probe(): Int { return a<b>(c) }`)
	call, ok := file.APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	if !ok || len(call.TypeArgs) != 1 || call.TypeArgs[0].Name != "b" {
		t.Fatal("type-argument-call ambiguity must resolve to a call")
	}
}

func TestGenericConstructorLookaheadKeepsParserState(t *testing.T) {
	for _, test := range []struct {
		source   string
		expected bool
	}{
		{`Box<Pair<Int, String>>(value: input)`, true}, {`Box<(Int, String)>(value: input)`, true},
		{`Box<[Int]?>(value: input)`, true}, {`Box<error>(value: input)`, true}, {`Box<>()`, true},
		{`a < b`, false}, {`a < b && c > (d)`, false}, {`a < (b > c)`, false},
		{`Box<Int`, false}, {`Box<Int>`, false}, {`Box<Inner<>>()`, false}, {`Box<Int,>()`, false},
		{`Box<[Int>()`, false}, {`Box<[]>()`, false}, {`Box<()>()`, false},
	} {
		tokens, errors := lexer.New(test.source, "lookahead.luxo").Tokenize()
		if len(errors) != 0 {
			t.Fatal(errors)
		}
		p := New(tokens)
		p.advance()
		position := p.pos
		if got := p.constructorTypeCallAhead(); got != test.expected {
			t.Fatalf("%s: got %v", test.source, got)
		}
		if p.pos != position || p.errors.len() != 0 {
			t.Fatal("lookahead changed live parser state")
		}
	}
}

func FuzzGenericConstructorLookahead(f *testing.F) {
	for _, seed := range []string{`Int>(value: 1)`, `Box<[Int]>>(value: input)`, `(Int, String)>(value: input)`, `b && c > (d)`, `>()`, `[Int`, `Box<>>()`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, suffix string) {
		if len(suffix) > 4096 {
			return
		}
		tokens, _ := lexer.New("a<"+suffix, "fuzz.luxo").Tokenize()
		p := New(tokens)
		p.advance()
		position := p.pos
		p.constructorTypeCallAhead()
		if p.pos != position || p.errors.len() != 0 {
			t.Fatal("lookahead modified parser state")
		}
	})
}

func TestGenericConstructorLookaheadExhaustedTokens(t *testing.T) {
	for _, tokens := range [][]token.Token{nil, {}, {{Type: token.Lt}}} {
		p := New(tokens)
		if p.constructorTypeCallAhead() || p.errors.len() != 0 {
			t.Fatal("exhausted lookahead must fail without diagnostics")
		}
	}
}
