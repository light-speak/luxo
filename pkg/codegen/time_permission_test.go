package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestGeneratedDateTimePermission(t *testing.T) {
	runGeneratedFixture(t, `model Account @noTime @withAuth(stores: [id, expiresAt]) {
 id: Int @id
 expiresAt: DateTime
}
api active(): Int @auth(permission: { time.now().before(my.expiresAt) }) { return 7 }
api activeAlias(): Int @auth(permission: { now().before(my.expiresAt) }) { return 7 }
api afterMidnight(): Int @auth(permission: { my.expiresAt > today() }) { return 7 }
api renewalWindow(): Int @auth(permission: { time.now().add(30m).before(my.expiresAt) }) { return 7 }
api expiresSoon(): Int @auth(permission: { time.until(my.expiresAt) < 30m }) { return 7 }
api unitWindow(): Int @auth(permission: { time.until(my.expiresAt) < 30.minutes }) { return 7 }
api unitClaim(): Int @auth(permission: { time.now().add(my.id.minutes).before(my.expiresAt) }) { return 7 }
api negated(): Int @auth(permission: { !(my.expiresAt < time.now()) }) { return 7 }
api shortCircuit(): Int @auth(permission: { true || time.parse("bad", "2006").before(my.expiresAt) }) { return 7 }
api invalidDate(): Int @auth(permission: { !(time.parse("bad", "2006").before(my.expiresAt)) }) { return 7 }
api later(): Int @auth(permission: { my.expiresAt.after(time.parse("2026-01-02T03:04:05.123456789Z", "2006-01-02T15:04:05.999999999Z07:00")) }) { return 7 }
api equalInstant(): Int @auth(permission: { my.expiresAt == time.parse("2026-01-02T04:04:05.123456789+01:00", "2006-01-02T15:04:05.999999999Z07:00") }) { return 7 }
api calendarYear(): Int @auth(permission: { my.expiresAt.year == 2026 }) { return 7 }
event Tick(id: Int)
api watch(): Int @auth(permission: { time.now().before(my.expiresAt) }) @stream(Tick) { true }
`, dateTimePermissionAssertions, StableIDs{
		ModelFields: map[string]map[string]int{"Account": {"id": 1, "expiresAt": 2}},
		EventFields: map[string]map[string]int{"Tick": {"id": 1}},
	})
}

const dateTimePermissionAssertions = `package generated

import (
 "bytes"
 "net/http"
 "net/http/httptest"
 "strconv"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/auth"
 "github.com/light-speak/luxo/pkg/lux/luvia"
)

func TestDateTimePermission(t *testing.T) {
 cfg := &auth.Config{Secret: "datetime-permission-fixture", Expires: time.Hour}
 router := luvia.New().Router
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, &App{}); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 endpoint := luvia.AuthMiddleware(cfg, router)
 status := func(name, subject, raw string, binary bool) int {
  t.Helper()
  body := []byte("{\"$api\":\"" + name + "\"}")
  if binary {
   encoded, err := api.EncodeBinaryRequest(router.Schema.APIs[name].ID, nil, nil, nil)
   if err != nil { t.Fatal(err) }
   body = encoded
  }
  req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
  req.Header.Set("Content-Type", "application/json")
  if binary { req.Header.Set("Content-Type", "application/x-luxo"); req.Header.Set("X-Luxo-Mode", "binary") }
  if subject != "" {
   jwt, err := auth.SignForSubject(cfg, subject, func(dst []byte) ([]byte, error) {
    return append(dst, raw...), nil
   })
   if err != nil { t.Fatal(err) }
   req.Header.Set("Authorization", "Bearer " + jwt)
  }
  out := httptest.NewRecorder()
  endpoint.ServeHTTP(out, req)
  return out.Code
 }
 at := func(value time.Time) string {
  return "{\"id\":1,\"expiresAt\":" + strconv.Quote(value.Format(time.RFC3339Nano)) + "}"
 }
 now := time.Now()
 cutoff := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
 for _, test := range []struct{name, subject, claims string; want int}{
  {"active", "Account", at(now.Add(time.Hour)), http.StatusOK},
  {"active", "Account", at(now.Add(-time.Hour)), http.StatusForbidden},
  {"activeAlias", "Account", at(now.Add(time.Hour)), http.StatusOK},
  {"activeAlias", "Account", at(now.Add(-time.Hour)), http.StatusForbidden},
  {"activeAlias", "Account", "{\"id\":1}", http.StatusForbidden},
  {"afterMidnight", "Account", at(now.Add(48*time.Hour)), http.StatusOK},
  {"afterMidnight", "Account", at(now.Add(-48*time.Hour)), http.StatusForbidden},
  {"active", "Guest", at(now.Add(time.Hour)), http.StatusUnauthorized},
  {"active", "", "", http.StatusUnauthorized},
  {"renewalWindow", "Account", at(now.Add(time.Hour)), http.StatusOK},
  {"renewalWindow", "Account", at(now.Add(time.Minute)), http.StatusForbidden},
  {"expiresSoon", "Account", at(now.Add(time.Minute)), http.StatusOK},
  {"expiresSoon", "Account", at(now.Add(time.Hour)), http.StatusForbidden},
  {"unitWindow", "Account", at(now.Add(time.Minute)), http.StatusOK},
  {"unitWindow", "Account", at(now.Add(time.Hour)), http.StatusForbidden},
  {"unitClaim", "Account", at(now.Add(time.Hour)), http.StatusOK},
  {"unitClaim", "Account", at(now.Add(-time.Minute)), http.StatusForbidden},
  {"negated", "Account", at(now.Add(time.Hour)), http.StatusOK},
  {"negated", "Account", "{\"id\":1}", http.StatusForbidden},
  {"negated", "Account", "{\"id\":1,\"expiresAt\":null}", http.StatusForbidden},
  {"negated", "Account", "{\"id\":1,\"expiresAt\":42}", http.StatusForbidden},
  {"negated", "Account", "{\"id\":1,\"expiresAt\":\"invalid\"}", http.StatusForbidden},
  {"shortCircuit", "Account", "{\"id\":1}", http.StatusOK},
  {"invalidDate", "Account", at(now.Add(time.Hour)), http.StatusForbidden},
  {"later", "Account", at(cutoff.Add(time.Nanosecond)), http.StatusOK},
  {"later", "Account", at(cutoff), http.StatusForbidden},
  {"equalInstant", "Account", at(cutoff), http.StatusOK},
  {"calendarYear", "Account", at(cutoff), http.StatusOK},
 } {
  for _, binary := range []bool{false, true} {
   if got := status(test.name, test.subject, test.claims, binary); got != test.want {
    t.Errorf("%s with %s binary=%v: got %d, want %d", test.name, test.claims, binary, got, test.want)
   }
  }
 }
}
`

func TestDateTimePermissionStillRejectsOtherCalls(t *testing.T) {
	const function = `fn deadline(): DateTime { return time.now() }
fn period(): Int { return 5 }
fn now(): DateTime { return time.now() }
fn today(): DateTime { return time.now() }
`
	for _, condition := range []string{
		`now().before(time.now())`,
		`today().before(time.now())`,
		`time.now().before(deadline())`,
		`time.until(time.now()) < period().minutes`,
		`deadline().before(time.now())`,
		`time.now().before(time.parse("2026".trim(), "2006"))`,
	} {
		t.Run(condition, func(t *testing.T) {
			source := function + `api restricted(): Int @auth(permission: { ` + condition + ` }) { return 7 }`
			input := analyzePermissionFixture(t, source)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			generated, err := Generate(input, "generated", GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"restricted": 1}}})
			if generated != nil || err == nil || !strings.Contains(err.Error(), "unsupported @auth permission") {
				t.Fatalf("unsupported permission produced output or lost its diagnostic: %v", err)
			}
		})
	}
}

func TestDateTimePermissionRejectsUnboundExpressions(t *testing.T) {
	for _, expression := range []ast.Expr{
		&ast.CallExpr{Func: &ast.Ident{Name: "today"}},
		&ast.CallExpr{Func: &ast.Ident{Name: "now"}, Args: []*ast.NamedArg{nil}},
		&ast.CallExpr{Func: &ast.MemberExpr{Field: "now"}},
		&ast.MemberExpr{Field: "year"},
		&ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "expiresAt"},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "time"}, Field: "unknown"}},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "time"}, Field: "parse"}, Args: []*ast.NamedArg{nil}},
	} {
		if got := compileTypedPermissionCondition(expression); got != "" {
			t.Errorf("unbound time expression %#v generated a permission: %s", expression, got)
		}
	}
}
