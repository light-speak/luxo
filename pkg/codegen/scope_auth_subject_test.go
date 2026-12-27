package codegen

import (
	"strings"
	"testing"
)

func TestGeneratedScopeUsesDeclaringAPIAuthSubject(t *testing.T) {
	const declarations = `
model TextAccount @noTime @withAuth(stores: [id]) { id: String @id }
model NumberAccount @noTime @withAuth(stores: [id]) { id: Int @id }
val localOwner = "local"
model Record @noTime {
 id: Int @id
 owner: String
 scope shared = where(owner: "id:${my.id}")
 scope exact = where(owner: my.id)
 scope active = where(id > 0)
 scope local = where(owner: localOwner)
}
`
	const textAPI = `
api byText(): Int @auth(subject: TextAccount) @scope(shared) { return Record.first()?.id ?: 0 }
api exactText(): Int @auth(subject: TextAccount) @scope(exact) { return Record.first()?.id ?: 0 }
api countRecords @auth(subject: TextAccount) @scope(exact)
`
	const numberAPI = `
api byNumber(): Int @auth(subject: NumberAccount) @scope(shared) { return Record.first()?.id ?: 0 }
`
	const localAPI = `
api byLocal(localOwner: String): Int @scope(local) {
 return Record.where(owner != localOwner).first()?.id ?: 0
}
`
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"TextAccount": {"id": 1}, "NumberAccount": {"id": 1},
		"Record": {"id": 1, "owner": 2}, "ClaimKey": {"value": 1},
	}}
	const generic = `
type ClaimKey<T> { value: T }
fn claimKey(value: String): ClaimKey<String> { return ClaimKey<String>(value: value) }
`
	for _, sample := range []struct{ name, models, endpoints string }{
		{"text first", declarations, textAPI + numberAPI},
		{"inherited subject",
			strings.Replace(declarations, "model Record @noTime", "model Record @noTime @auth(subject: TextAccount)", 1),
			strings.Replace(textAPI, "countRecords @auth(subject: TextAccount)", "countRecords @scope(active)", 1) + numberAPI},
		{"number first with generics",
			strings.Replace(declarations, `"id:${my.id}"`, `claimKey("id:${my.id}").value`, 1) + generic,
			numberAPI + textAPI},
	} {
		t.Run(sample.name, func(t *testing.T) {
			runGeneratedFixture(t, sample.models+sample.endpoints+localAPI, scopeAuthSubjectAssertions, ids)
		})
	}
}

const scopeAuthSubjectAssertions = `package generated

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/auth"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestScopeUsesCallerSubject(t *testing.T) {
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("requires an isolated LUXO_TEST_DATABASE_URL")
	}
	t.Setenv("JWT_SECRET", "scope-auth-subject")
	t.Setenv("JWT_EXPIRES", "1h")
	auth.ResetConfig()
	t.Cleanup(auth.ResetConfig)
	config, err := auth.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	textToken, err := (&TextAccount{Id: "alice"}).CreateToken()
	if err != nil {
		t.Fatal(err)
	}
	numberToken, err := (&NumberAccount{Id: 42}).CreateToken()
	if err != nil {
		t.Fatal(err)
	}
	db, err := pg.NewDB(t.Context(), connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db, "CREATE TABLE records(id bigint PRIMARY KEY, owner text NOT NULL); INSERT INTO records VALUES (1,'id:alice'),(2,'id:42'),(3,'alice'),(4,'local')"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pg.Exec(context.Background(), db, "DROP TABLE records"); err != nil {
			t.Error(err)
		}
	})
	router := luvia.New().Router
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, NewFromDB(db)); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	handler := luvia.AuthMiddleware(config, router)
	for _, token := range []string{"", numberToken} {
		request := httptest.NewRequest("POST", "/", strings.NewReader("{\"$api\":\"countRecords\"}"))
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != 401 {
			t.Fatalf("missing or mismatched subject: got HTTP %d", response.Code)
		}
	}
	for _, sample := range []struct {
		name, token, params string
		want int64
	}{
		{"byText", textToken, "", 1},
		{"byNumber", numberToken, "", 2},
		{"exactText", textToken, "", 3},
		{"countRecords", textToken, "", 1},
		{"byLocal", "", ",\"localOwner\":\"decoy\"", 4},
	} {
		t.Run(sample.name, func(t *testing.T) {
			request := httptest.NewRequest("POST", "/", strings.NewReader(fmt.Sprintf("{\"$api\":%q%s}", sample.name, sample.params)))
			request.Header.Set("Content-Type", "application/json")
			if sample.token != "" {
				request.Header.Set("Authorization", "Bearer "+sample.token)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
			}
			var result struct{ Data int64 }
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Data != sample.want {
				t.Fatalf("row = %d, error = %v, want %d", result.Data, err, sample.want)
			}
		})
	}
}
`
