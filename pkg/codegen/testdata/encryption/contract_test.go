package generated

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/auth"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxocrypto "github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestEncryptedWrites(t *testing.T) {
	ctx := t.Context()
	connection := fixturePostgresConnection(t)
	db, err := pg.NewDB(ctx, connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if os.Getenv("LUXO_FIXTURE_NO_KEY") == "1" {
		assertEncryptedMissingKey(t, db)
		return
	}
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32)))
	if _, err := pg.Exec(ctx, db, encryptedSQL); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, app); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, value string }{
		{"create", "{\"$api\":\"createSecret\",\"$select\":\"id\",\"id\":30,\"avatar\":\"sample.txt\",\"ssn\":\"probe-30\"}", "probe-30"},
		{"update", "{\"$api\":\"updateSecret\",\"$select\":\"id\",\"id\":30,\"ssn\":\"probe-31\"}", "probe-31"},
	} {
		req := httptest.NewRequest("POST", "/luvia", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != 200 || strings.Contains(res.Body.String(), tc.value) {
			t.Fatalf("%s: status=%d or leaked omitted field", tc.name, res.Code)
		}
		raw, err := pg.QueryScalar[string](ctx, db, "SELECT ssn FROM secrets WHERE id=30")
		if err != nil {
			t.Fatal(err)
		}
		if raw == "" || strings.Contains(raw, tc.value) {
			t.Errorf("%s: PostgreSQL stored plaintext or lost the value", tc.name)
		}
		row, err := app.Secret.Find(ctx, 30)
		if err != nil || row == nil || row.Ssn != tc.value || row.Avatar != "sample.txt" {
			t.Errorf("%s: round trip failed: %v", tc.name, err)
		}
	}
	t.Run("permissions", func(t *testing.T) { assertEncryptedHTTP(t, db, router) })
	t.Run("typedOnly", func(t *testing.T) {
		for _, v := range []any{app.Secret.Create(), newSecretUpdateBuilder(db, "secrets", 30)} {
			typ := reflect.TypeOf(v)
			if _, ok := typ.MethodByName("Set"); ok {
				t.Errorf("%v exposes an unprotected Set", typ)
			}
			for _, name := range []string{"CreateBase", "UpdateBase", "Sets", "Vals"} {
				if f, ok := typ.Elem().FieldByName(name); ok && f.IsExported() {
					t.Errorf("%s is public", name)
				}
			}
		}
	})
	t.Run("builders", func(t *testing.T) { assertEncryptedBuilders(t, app, db) })
	t.Run("compiled", func(t *testing.T) { assertEncryptedDSL(t, app, db) })
	t.Run("compiledBatch", func(t *testing.T) { assertEncryptedBatch(t, app, db) })
	t.Run("failure", func(t *testing.T) { assertEncryptedFailures(t, app, db) })
	t.Run("privateDefault", func(t *testing.T) { assertPrivateDefault(t, app, db) })
	t.Run("missingKey", func(t *testing.T) {
		// Start a fresh process because a running service keeps its validated key.
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestEncryptedWrites$")
		cmd.Env = append(os.Environ(), "LUXO_FIXTURE_NO_KEY=1", "LUXO_TEST_DATABASE_URL="+connection,
			"LUXO_FIELD_ENCRYPTION_KEY=", "LUXO_FIELD_ENCRYPTION_KEY_FILE=")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("no-key process failed: %v\n%s", err, output)
		}
	})
}

func httpEncrypted(t *testing.T, router *api.Router, endpoint http.Handler, method string, args map[string]any, binary bool, token string) *httptest.ResponseRecorder {
	t.Helper()
	var body []byte
	if binary {
		mask, err := codec.AppendSelectionMask(nil, []byte{3}, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err = api.EncodeBinaryRequest(router.Schema.APIs[method].ID, mask, args, router.Registry.ParamOrder(method))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		body = []byte("{\"$api\":\"" + method + "\",\"$select\":\"id,ssn\",\"id\":" + strconv.FormatInt(args["id"].(int64), 10) + "}")
	}
	req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if binary {
		req.Header.Set("Content-Type", "application/x-luxo")
		req.Header.Set("X-Luxo-Mode", "binary")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	endpoint.ServeHTTP(w, req)
	return w
}

func assertEncryptedHTTP(t *testing.T, db *pg.DB, router *api.Router) {
	t.Setenv("JWT_SECRET", "test-only-key-for-encryption-auth")
	t.Setenv("JWT_EXPIRES", "1h")
	auth.ResetConfig()
	t.Cleanup(auth.ResetConfig)
	auth.ResetVerifyCache()
	t.Cleanup(auth.ResetVerifyCache)
	cfg, err := auth.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	protected := luvia.AuthMiddleware(cfg, router)
	for _, role := range []string{"member", "admin"} {
		signed, err := auth.Sign(cfg, func(dst []byte) ([]byte, error) {
			return append(dst, []byte("{\"id\":1,\"role\":\""+role+"\"}")...), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, binary := range []bool{false, true} {
			out := httpEncrypted(t, router, protected, "readProtected", map[string]any{"id": int64(30)}, binary, signed)
			want := 403
			if role == "admin" {
				want = 200
			}
			if out.Code != want || strings.Contains(out.Body.String(), "probe-31") != (want == 200) || strings.Contains(out.Body.String(), "luxo:enc:") {
				t.Errorf("role=%s binary=%t got %d, want %d with matching field visibility", role, binary, out.Code, want)
			}
		}
	}
	for _, method := range []string{"createSecret", "updateSecret"} {
		args := map[string]any{"id": int64(31), "ssn": "binary-" + method}
		if method == "createSecret" {
			args["avatar"] = "photo.png"
		}
		out := httpEncrypted(t, router, router, method, args, true, "")
		if out.Code != 200 || !strings.Contains(out.Body.String(), "binary-"+method) {
			t.Errorf("binary %s failed: %d", method, out.Code)
			continue
		}
		raw, err := pg.QueryScalar[string](t.Context(), db, "SELECT ssn FROM secrets WHERE id=31")
		if err != nil {
			t.Fatal(err)
		}
		assertEncryptedColumn(t, "secrets.ssn", raw, "binary-"+method)
	}
}

func assertEncryptedColumn(t *testing.T, column, raw, want string) {
	t.Helper()
	c, err := luxocrypto.LoadFieldCipher()
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Open(column, raw)
	if err != nil || got != want || raw == want {
		t.Errorf("unauthenticated or unexpected value in %s: %v", column, err)
	}
}

func rawVault(t *testing.T, db *pg.DB, id int64) string {
	t.Helper()
	v, err := pg.QueryScalar[string](t.Context(), db, "SELECT token FROM vaults WHERE id=$1", id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func assertEncryptedBuilders(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	row, err := app.Vault.Create().SetId(1).Exec(ctx)
	if err != nil || row == nil || row.Token != "example-default!" || row.Note == nil || *row.Note != "default-note" {
		t.Fatal("prepared defaults", err)
	}
	assertEncryptedColumn(t, "vaults.token", rawVault(t, db, 1), "example-default!")
	empty := ""
	row, err = app.Vault.Create().SetId(2).SetToken("first").SetToken("").SetNote(&empty).Exec(ctx)
	if err != nil || row == nil || row.Token != "!" || row.Note == nil || *row.Note != "" {
		t.Fatal("empty", err)
	}
	note, err := pg.QueryScalar[string](ctx, db, "SELECT note FROM vaults WHERE id=2")
	if err != nil {
		t.Fatal(err)
	}
	assertEncryptedColumn(t, "vaults.note", note, "")
	value := "sample"
	batch := app.Vault.CreateMany().Add(VaultCreateInput{Id: 3, Token: "x", Note: &value}).Add(VaultCreateInput{Id: 4, Token: "x"})
	value = "changed"
	rows, err := batch.Exec(ctx)
	if err != nil || len(rows) != 2 || rows[0].Token != "x!" || rows[1].Token != "x!" || rows[0].Note == nil || *rows[0].Note != "sample" || rows[1].Note != nil {
		t.Fatal("batch or input snapshot", err)
	}
	a, b := rawVault(t, db, 3), rawVault(t, db, 4)
	if a == b {
		t.Error("identical batch inputs shared ciphertext")
	}
	assertEncryptedColumn(t, "vaults.token", a, "x!")
	assertEncryptedColumn(t, "vaults.token", b, "x!")
	if count, err := app.Vault.Where(VaultWhere.Id.Gte(3)).Update().SetToken("updated").SetNote(nil).Exec(ctx); err != nil || count != 2 {
		t.Fatal("bulk update", count, err)
	}
	for _, id := range []int64{3, 4} {
		assertEncryptedColumn(t, "vaults.token", rawVault(t, db, id), "updated!")
		row, err := app.Vault.Find(ctx, id)
		if err != nil || row == nil || row.Note != nil || row.Token != "updated!" {
			t.Error("updated value", err)
		}
	}
}
func assertEncryptedDSL(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	first := "first"
	row, err := app.vaultCreate(ctx, 5, &first, "abc")
	if err != nil || row == nil || row.Token != "abc!" || row.Note == nil || *row.Note != "first" {
		t.Fatal("create", err)
	}
	assertEncryptedColumn(t, "vaults.token", rawVault(t, db, 5), "abc!")
	if count, err := app.vaultUpdate(ctx, 5, nil); err != nil || count != 1 {
		t.Fatal("nullable query update", err)
	}
	if count, err := app.vaultPatch(ctx, row, "next"); err != nil || count != 1 {
		t.Fatal("instance update", err)
	}
	row, err = app.Vault.Find(ctx, 5)
	if err != nil || row == nil || row.Token != "next!" || row.Note != nil {
		t.Fatal("updated row", err)
	}
	row.Token = "saved"
	if _, err := app.vaultSave(ctx, row); err != nil || row.Token != "saved!" {
		t.Fatal("save", err)
	}
	prior := rawVault(t, db, 5)
	assertEncryptedColumn(t, "vaults.token", prior, "saved!")
	if _, err := app.vaultSave(ctx, row); err != nil || rawVault(t, db, 5) != prior {
		t.Fatal("clean save wrote again", err)
	}
	partial, err := app.Vault.Where(VaultWhere.Id.Eq(5)).Select("id", "memo").First(ctx)
	if err != nil || partial == nil || partial.Token != "" || partial.Note != nil {
		t.Fatal("projection", err)
	}
	partial.Memo = &first
	if _, err := app.vaultSave(ctx, partial); err != nil || rawVault(t, db, 5) != prior {
		t.Fatal("partial save wrote an unselected field", err)
	}
}

func assertEncryptedBatch(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	empty := ""
	input := []*Vault{{Id: 6, Token: "batch", Note: &empty}, {Id: 7, Token: "batch"}}
	rows, err := app.vaultBatch(ctx, input)
	if err != nil || len(rows) != 2 || rows[0].Token != "batch!" || rows[1].Token != "batch!" ||
		rows[0].Note == nil || *rows[0].Note != "" || rows[1].Note != nil ||
		input[0].Token != "batch" || input[1].Token != "batch" || empty != "" {
		t.Fatal("compiled batch preparation or input isolation", err)
	}
	a, b := rawVault(t, db, 6), rawVault(t, db, 7)
	if a == b {
		t.Error("compiled batch reused a ciphertext")
	}
	assertEncryptedColumn(t, "vaults.token", a, "batch!")
	assertEncryptedColumn(t, "vaults.token", b, "batch!")
	note, err := pg.QueryScalar[string](ctx, db, "SELECT note FROM vaults WHERE id=6")
	if err != nil {
		t.Fatal(err)
	}
	assertEncryptedColumn(t, "vaults.note", note, "")
	if got, err := app.validatedBatch(ctx, []*Validated{{Id: 11, Content: "ok"}, {Id: 12, Content: "blocked"}}); err == nil || len(got) != 0 {
		t.Error("invalid row allowed a compiled batch to proceed")
	}
	if n, err := app.Validated.Count(ctx); err != nil || n != 0 {
		t.Fatal("failed compiled batch stored rows", n, err)
	}
}

func assertEncryptedFailures(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	if got, err := app.Validated.CreateMany().Add(ValidatedCreateInput{Id: 41, Content: "ok"}).Add(ValidatedCreateInput{Id: 42, Content: "blocked"}).Exec(ctx); err == nil || len(got) > 0 {
		t.Error("failed hook executed a batch")
	}
	if n, err := app.Validated.Count(ctx); n != 0 || err != nil {
		t.Fatal("partial batch", err)
	}
	if _, err := pg.Exec(ctx, db, "INSERT INTO vaults(id,token) VALUES (52,'legacy-plain')"); err != nil {
		t.Fatal(err)
	}
	full, err := app.Vault.Find(ctx, 52)
	if err == nil || full != nil || strings.Contains(err.Error(), "legacy-plain") {
		t.Error("legacy read accepted or disclosed")
	}
	projected, err := app.Vault.Where(VaultWhere.Id.Eq(52)).Select("id").First(ctx)
	if err != nil || projected == nil || projected.Id != 52 {
		t.Fatal("read unrelated column", err)
	}
	if got, err := newVaultUpdateBuilder(db, "vaults", 52).SetNote(nil).SetMemo(new("reject")).Exec(ctx); err == nil || got != nil {
		t.Error("RETURNING accepted an invalid encrypted column")
	}
	if n, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM vaults WHERE id=52 AND memo IS NOT NULL"); err != nil || n != 0 {
		t.Error("scanner error committed an update", err)
	}
	assertEncryptedScanRollback(t, app, db)
}

func assertEncryptedScanRollback(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	if _, err := pg.Exec(ctx, db, "CREATE FUNCTION damage_note() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.id=63 THEN NEW.note='legacy-invalid';END IF; RETURN NEW;END; $$;CREATE TRIGGER damage BEFORE INSERT ON vaults FOR EACH ROW EXECUTE FUNCTION damage_note()"); err != nil {
		t.Fatal(err)
	}
	if row, err := app.Vault.Create().SetId(63).Exec(ctx); row != nil || err == nil {
		t.Error("failed create scanner returned success")
	}
	if n, err := app.Vault.Where(VaultWhere.Id.Eq(63)).Count(ctx); err != nil || n != 0 {
		t.Error("scanner error committed a create", err)
	}
	if rows, err := app.Vault.CreateMany().Add(VaultCreateInput{Id: 62}).Add(VaultCreateInput{Id: 63}).Exec(ctx); len(rows) != 0 || err == nil {
		t.Error("failed batch scanner returned success")
	}
	if rows, err := app.vaultBatch(ctx, []*Vault{{Id: 62}, {Id: 63}}); len(rows) != 0 || err == nil {
		t.Error("compiled batch returned success after a failed scan")
	}
	if n, err := app.Vault.Where(VaultWhere.Id.Gte(62)).Count(ctx); err != nil || n != 0 {
		t.Error("scanner error committed a batch", err)
	}
	if _, err := pg.Exec(ctx, db, "UPDATE vaults SET note=token WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if got, err := app.Vault.Find(ctx, 3); err == nil || got != nil {
		t.Fatal("cross-column replay was accepted")
	}
}

func assertPrivateDefault(t *testing.T, app *App, db *pg.DB) {
	if got, err := app.PrivateRecord.Create().SetId(1).Exec(t.Context()); err != nil || got == nil || got.Pin != "server-default" {
		t.Fatal("private default", err)
	}
	rows, err := app.PrivateRecord.CreateMany().Add(PrivateRecordCreateInput{Id: 2}).Add(PrivateRecordCreateInput{Id: 3}).Exec(t.Context())
	if err != nil || len(rows) != 2 || rows[0].Pin != "server-default" || rows[1].Pin != "server-default" {
		t.Fatal("batch private default", err)
	}
}

func assertEncryptedMissingKey(t *testing.T, db *pg.DB) {
	ctx := t.Context()
	if got, err := New(ctx); err == nil || got != nil || !strings.Contains(err.Error(), luxocrypto.FieldKeyEnv) {
		t.Fatal("New must reject an absent key before connecting")
	}
	// The generated fixture opens a separate PostgreSQL schema for each process.
	if _, err := pg.Exec(ctx, db, encryptedSQL); err != nil {
		t.Fatal(err)
	}
	cipher, err := luxocrypto.NewFieldCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	prior, err := cipher.Seal("vaults.token", "prior")
	if err != nil {
		t.Fatal(err)
	}
	note, err := cipher.Seal("vaults.note", "keep")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(ctx, db, "INSERT INTO vaults(id,token,note) VALUES (1,$1,$2)", prior, note); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	assertNoKeyRejectsMutations(t, app, db)
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, app); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/luvia", strings.NewReader("{\"$api\":\"createSecret\",\"$select\":\"id\",\"id\":93,\"avatar\":\"file\",\"ssn\":\"forbidden\"}"))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code < 400 || strings.Contains(res.Body.String(), "forbidden") {
		t.Errorf("missing key: unexpected HTTP response %d", res.Code)
	}
	if n, err := app.Secret.Where(SecretWhere.Id.Eq(93)).Count(ctx); err != nil || n != 0 {
		t.Fatal("unauthorized insert", err)
	}
	if n, err := app.Vault.Where(VaultWhere.Id.Gte(90)).Count(ctx); err != nil || n != 0 || rawVault(t, db, 1) != prior {
		t.Fatal("a failed write reached persistent storage", err)
	}
	if got, err := pg.QueryScalar[string](ctx, db, "SELECT note FROM vaults WHERE id=1"); err != nil || got != note {
		t.Fatal("a failed update changed the stored nullable field", err)
	}
}

func assertNoKeyRejectsMutations(t *testing.T, app *App, db *pg.DB) {
	ctx := t.Context()
	if row, err := app.Vault.Create().SetId(90).Exec(ctx); err == nil || row != nil {
		t.Error("missing key accepted defaults")
	}
	if rows, err := app.Vault.CreateMany().Add(VaultCreateInput{Id: 91, Token: "forbidden"}).Exec(ctx); err == nil || len(rows) > 0 {
		t.Error("missing key accepted create-many")
	}
	if rows, err := app.vaultBatch(ctx, []*Vault{{Id: 93, Token: "forbidden"}}); err == nil || len(rows) != 0 {
		t.Error("missing key accepted compiled create-many")
	}
	if row, err := app.vaultCreate(ctx, 92, nil, "forbidden"); err == nil || row != nil {
		t.Error("missing key accepted DSL create")
	}
	if n, err := app.vaultUpdate(ctx, 1, nil); err == nil || n != 0 {
		t.Error("missing key cleared a protected column")
	}
	if n, err := app.Vault.Where(VaultWhere.Id.Eq(1)).Update().SetToken("forbidden").Exec(ctx); err == nil || n != 0 {
		t.Error("missing key accepted a bulk update")
	}
	if row, err := app.Vault.Find(ctx, 1); err == nil || row != nil {
		t.Error("missing key read a row")
	}
	if row, err := newVaultUpdateBuilder(db, "vaults", 1).SetNote(nil).Exec(ctx); err == nil || row != nil {
		t.Error("missing key accepted a nullable update")
	}
}
