package codegen

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestConditionTracksIdentityReadsInsideExpressions(t *testing.T) {
	condition := &ast.BinaryExpr{
		Op:    "==",
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"},
		Right: &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "id"},
	}
	if conditionUsesIdentity(condition.Left) || !conditionUsesIdentity(condition) {
		t.Fatal("identity access was confused with ordinary field access")
	}
}

func TestGeneratedNullWhenResult(t *testing.T) {
	runGeneratedFixture(t, `
fn nothing(flag: Boolean): String? {
  val answer: String? = when { flag -> null else -> null }
  return answer
}
fn allNull(n: Int): Int { return (when { n + 1 > 0 -> null else -> null }) ?: 7 }
fn constant(flag: Boolean): Boolean { return null == flag || flag == null }
fn literal(n: Int): Boolean { return n + 1 != null }
fn pattern(n: Int): Int { return when(n) { null -> 0 else -> n } }
`, `package generated
import ("math"; "testing")
func TestNull(t *testing.T) {
  app,ctx := &App{},t.Context()
  if got,err:=app.nothing(ctx,true);err!=nil||got!=nil {t.Fatal(got,err)}
  if got,err:=app.allNull(ctx,1);err!=nil||got!=7 {t.Fatal(got,err)}
  if _,err:=app.allNull(ctx,math.MaxInt64);err==nil {t.Fatal("condition must execute before fallback")}
  if got,err:=app.constant(ctx,true);err!=nil||got {t.Fatal(got,err)}
  if got,err:=app.literal(ctx,1);err!=nil||!got {t.Fatal(got,err)}
  if _,err:=app.literal(ctx,math.MaxInt64);err==nil {t.Fatal("known comparison discarded overflow")}
  if got,err:=app.pattern(ctx,5);err!=nil||got!=5 {t.Fatal(got,err)}
}
`, StableIDs{})
}

func TestGeneratedCheckedWhenConditions(t *testing.T) {
	runGeneratedFixture(t, `
fn firstBranch(n: Int): Int { return when { n + 1 > 0 -> 1 else -> 0 } }
fn nullGuard(n: Int?): Int { return when { n == null -> 1 else -> 2 } }
fn inRange(n: Int): Int {
  var result = 0
  when(n + 1) {
    in 2..4 -> { result = 1 }
    else -> { result = 2 }
  }
  return result
}
fn pickRange(values: [Int]): Int? {
  val found = for value in values {
    when(value + 1) {
      in 2..4 -> yield value
      else -> null
    }
  }
  return found
}
fn nextBranch(skip: Boolean, n: Int): Int { return when { skip -> 1 n + 1 > 0 -> 2 else -> 3 } }
fn requireNumber(skip: Boolean, n: Int?): Int {
  return when {
    skip -> 1
    (n ?: throw error.NotFound) > 0 -> 2
    else -> 3
  }
}
`, `package generated
import ("math"; "testing")
func TestGuards(t *testing.T) {
  app,ctx:=&App{},t.Context()
  if got,err:=app.firstBranch(ctx,0);err!=nil||got!=1 {t.Fatal(got,err)}
  if got,err:=app.nullGuard(ctx,nil);err!=nil||got!=1 {t.Fatal(got,err)}
  if got,err:=app.inRange(ctx,1);err!=nil||got!=1 {t.Fatal(got,err)}
  if got,err:=app.inRange(ctx,4);err!=nil||got!=2 {t.Fatal(got,err)}
  if got,err:=app.pickRange(ctx,[]int64{5,3});err!=nil||got==nil||*got!=3 {t.Fatal(got,err)}
  if _,err:=app.pickRange(ctx,[]int64{math.MaxInt64});err==nil {t.Fatal("lost overflow in yield condition")}
  if got,err:=app.nextBranch(ctx,true,math.MaxInt64);err!=nil||got!=1 {t.Fatal(got,err)}
  if _,err:=app.nextBranch(ctx,false,math.MaxInt64);err==nil {t.Fatal("overflow ignored")}
  if got,err:=app.nextBranch(ctx,false,-1);err!=nil||got!=3 {t.Fatal(got,err)}
  if got,err:=app.requireNumber(ctx,true,nil);err!=nil||got!=1 {t.Fatal(got,err)}
  if _,err:=app.requireNumber(ctx,false,nil);err==nil {t.Fatal("nil guard ignored")}
}
`, StableIDs{})
}

func TestGeneratedWhenIdentityReadEvaluation(t *testing.T) {
	runGeneratedFixture(t, `
enum Role { MEMBER ADMIN }
model User @noTime @withAuth(stores: [id, role]) { id: Int @id role: Role }
api whenGuard(): Int @auth {
 return when { my.role == Role.ADMIN -> 22 else -> 33 }
}
api whenSkipped(): Int @auth {
 return when {
  my.id == 42 -> 11
  my.role == Role.ADMIN -> 22
  else -> 33
 }
}
api whenPattern(): Int @auth {
 return when(Role.ADMIN) { my.role -> 22 else -> 33 }
}
`, `package generated

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/auth"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/luvia"
)

func TestWhenRead(t *testing.T) {
	t.Setenv("JWT_SECRET", "when-identity-test")
	t.Setenv("JWT_EXPIRES", "1h")
	auth.ResetConfig()
	t.Cleanup(auth.ResetConfig)
	cfg, err := auth.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, &App{}); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	endpoint := luvia.AuthMiddleware(cfg, router)
	for _, sample := range []struct {
		raw              string
		skipped, checked int64
	}{
		{"{\"id\":42}", 11, 0},
		{"{\"id\":42,\"role\":\"UNKNOWN\"}", 11, 0},
		{"{\"id\":41,\"role\":null}", 0, 0},
		{"{\"id\":41,\"role\":\"ADMIN\"}", 22, 22},
		{"{\"id\":41,\"role\":\"MEMBER\"}", 33, 33},
	} {
		signed, err := auth.SignForSubject(cfg, "User", func(dst []byte) ([]byte, error) { return append(dst, sample.raw...), nil })
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]int64{"whenGuard": sample.checked, "whenSkipped": sample.skipped, "whenPattern": sample.checked} {
			body, err := api.EncodeBinaryRequest(router.Schema.APIs[name].ID, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/x-luxo")
			req.Header.Set("X-Luxo-Mode", "binary")
			req.Header.Set("Authorization", "Bearer "+signed)
			out := httptest.NewRecorder()
			endpoint.ServeHTTP(out, req)
			if want == 0 {
				if out.Code != 401 {
					t.Errorf("%s %s: expected unauthorized, got %d", name, sample.raw, out.Code)
				}
				continue
			}
			if out.Code != 200 || !bytes.Equal(out.Body.Bytes(), codec.AppendSvarint(nil, want)) {
				t.Errorf("%s %s: got %d %v, want %d", name, sample.raw, out.Code, out.Body.Bytes(), want)
			}
		}
	}
}
`, StableIDs{ModelFields: map[string]map[string]int{"User": {"id": 1, "role": 2}}})
}
