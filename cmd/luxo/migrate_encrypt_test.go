package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
)

func writeEncryptionOrigin(t *testing.T, source string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("origin", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("origin/main.luxo", []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DRIVER", "pg")
}

func TestMigrateEncryptDerivesPhysicalColumnsFromOrigin(t *testing.T) {
	writeEncryptionOrigin(t, `model StoredFile @noTime {
		id: Int @id
		oneTimeToken: String @encrypt
		notes: String? @encrypt
		label: String
	}`)
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	writeEncryptionTestFile(t, "migrations/.state.json", `{"models":{"StoredFile":{"table":"stored_files","columns":{"notes":{"type":"TEXT","nullable":true,"encrypted":true}}}}}`)
	columns, err := migrationEncryptionColumns()
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(columns, func(a, b migrate.EncryptionColumn) int { return strings.Compare(a.Column, b.Column) })
	want := []migrate.EncryptionColumn{
		{Table: "stored_files", Column: "notes", Nullable: true},
		{Table: "stored_files", Column: "one_time_token"},
	}
	if !slices.Equal(columns, want) {
		t.Fatalf("physical columns: %+v, want %+v", columns, want)
	}
}

func TestMigrateEncryptReportsNoColumnsWithoutConnecting(t *testing.T) {
	writeEncryptionOrigin(t, `model Probe @noTime { id: Int @id label: String }`)
	t.Setenv(crypto.FieldKeyEnv, "invalid-key")
	command := newMigrateEncryptCmd()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetArgs([]string{})
	if err := command.ExecuteContext(t.Context()); err != nil || !strings.Contains(output.String(), "No @encrypt columns") {
		t.Fatalf("no-op: %s %v", output.String(), err)
	}
}

func TestMigrateEncryptRejectsChangedHistoricalEncryptionBinding(t *testing.T) {
	const state = `{"models":{"Vault":{"table":"vaults","columns":{"secret":{"type":"TEXT","encrypted":true}}}}}`
	for _, test := range []struct{ name, source, state, want string }{
		{"annotation removed", `model Vault @noTime { id: Int @id secret: String }`, state, "protected by @encrypt"},
		{"column moved", `model Vault @noTime { id: Int @id newSecret: String @encrypt }`, state, "protected by @encrypt"},
		{"table moved", `model Locker @noTime { id: Int @id secret: String @encrypt }`, state, "protected by @encrypt"},
		{"state malformed", `model Vault @noTime { id: Int @id secret: String }`, `{`, "migrations/.state.json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeEncryptionOrigin(t, test.source)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			writeEncryptionTestFile(t, "migrations/.state.json", test.state)
			command := newMigrateEncryptCmd()
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetErr(&output)
			command.SetArgs([]string{})
			err := command.ExecuteContext(t.Context())
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(output.String(), "No @encrypt columns") {
				t.Fatalf("historical encryption check did not fail early: %v", err)
			}
		})
	}
}

const protectedSquashState = `{"models":{"Record":{"table":"records","columns":{"ssn":{"type":"TEXT","encrypted":true}}}}}`

func TestMigrationSquashPreservesHistoricalEncryption(t *testing.T) {
	for _, test := range []struct{ name, source string }{
		{"remove annotation", `model Record @noTime { id: Int @id ssn: String }`},
		{"move column", `model Record @noTime { id: Int @id taxpayerID: String @encrypt }`},
		{"move table", `model Archive @noTime { id: Int @id ssn: String @encrypt }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeEncryptionOrigin(t, test.source)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			writeEncryptionTestFile(t, "migrations/.state.json", protectedSquashState)
			writeEncryptionTestFile(t, "migrations/001_existing.sql", "-- preserve previous migration\n")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
			if err == nil || !strings.Contains(err.Error(), "records.ssn is protected by @encrypt") || output != "" {
				t.Errorf("squash accepted a changed encryption binding: %v %q", err, output)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestMigrationSquashPreservesLinkedEncryptedState(t *testing.T) {
	target, _ := prepareMigrationStateSymlink(t, "external")
	writeEncryptionTestFile(t, "origin/main.luxo", `model Record @noTime { id: Int @id ssn: String }`)
	writeEncryptionTestFile(t, target, protectedSquashState)
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if err == nil || !strings.Contains(err.Error(), "records.ssn is protected by @encrypt") || output != "" {
		t.Errorf("squash accepted a changed encryption binding in linked state: %v %q", err, output)
	}
	if state, err := os.ReadFile(target); err != nil || string(state) != protectedSquashState {
		t.Errorf("squash replaced the linked target: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationSquashRejectsChangedEncryptionStateAfterWaiting(t *testing.T) {
	for _, test := range []struct{ name, state, diagnostic string }{
		{"new protection", protectedSquashState, "records.ssn is protected by @encrypt"},
		{"invalid state", "{", "load state:"},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeEncryptionOrigin(t, `model Record @noTime { id: Int @id ssn: String }`)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			const statePath = "migrations/.state.json"
			writeEncryptionTestFile(t, statePath, `{"models":{}}`)
			output, err := captureCLIResponse(t, func() error {
				return runMigrationAfterWaiting(t, runMigrateSquash, func() error {
					return os.WriteFile(statePath, []byte(test.state), 0600)
				})
			})
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) || output != "" {
				t.Errorf("squash did not check the state held by the previous lock owner: %v %q", err, output)
			}
			if state, err := os.ReadFile(statePath); err != nil || string(state) != test.state {
				t.Errorf("squash replaced the previous lock owner's state: %v", err)
			}
			assertMigrationRecheckOutput(t, "", false)
		})
	}
}

func TestMigrationSquashAcceptsFirstAndUnchangedEncryptionBinding(t *testing.T) {
	for _, test := range []struct{ name, previous string }{
		{"first", ""}, {"unchanged binding", protectedSquashState},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeEncryptionOrigin(t, `model Record @noTime { id: Int @id ssn: String @encrypt }`)
			if test.previous != "" {
				if err := os.Mkdir("migrations", 0700); err != nil {
					t.Fatal(err)
				}
				writeEncryptionTestFile(t, "migrations/.state.json", test.previous)
			}
			output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
			if err != nil || !strings.Contains(output, "Migrations squashed") {
				t.Fatalf("squash rejected a valid encryption binding: %v %q", err, output)
			}
			state, err := codegen.LoadState("migrations/.state.json")
			if err != nil || state.Models["Record"] == nil || state.Models["Record"].Columns["ssn"] == nil || !state.Models["Record"].Columns["ssn"].Encrypted {
				t.Fatalf("squash did not persist the encrypted binding: %v %v", state, err)
			}
			paths, err := filepath.Glob("migrations/*_001_initial.sql")
			if err != nil || len(paths) != 1 {
				t.Fatalf("expected exactly one initial migration: %v %v", paths, err)
			}
			sql, err := os.ReadFile(paths[0])
			if err != nil || !bytes.Contains(sql, []byte("CREATE TABLE")) || !bytes.Contains(sql, []byte("ssn")) {
				t.Fatalf("squash did not generate SQL for a fresh database: %v %q", err, sql)
			}
		})
	}
}

func TestMigrateEncryptHidesConnectionCredentials(t *testing.T) {
	writeEncryptionOrigin(t, `model Probe @noTime { id: Int @id label: String @encrypt }`)
	const secret = "fixture-not-for-command-output"
	t.Setenv("DATABASE_PORT", "invalid-port")
	t.Setenv("DATABASE_PASSWORD", secret)
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv(crypto.FieldKeyEnv, key)
	t.Setenv(crypto.FieldKeyFileEnv, "")
	command := newMigrateEncryptCmd()
	output := new(bytes.Buffer)
	command.SetOut(output)
	command.SetErr(output)
	command.SetArgs([]string{"--apply=false"})
	err := command.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "connect") {
		t.Fatalf("expected a safe connection error: %v", err)
	}
	combined := output.String() + err.Error()
	if strings.Contains(combined, secret) || strings.Contains(combined, key) || strings.Contains(combined, "postgres://") {
		t.Fatal("command leaked configuration")
	}
}

func TestMigrateEncryptRejectsInvalidOriginWithoutPrintingLiterals(t *testing.T) {
	const secret = "unpublished-origin-literal"
	for _, source := range []string{
		`model Vault { id: Int @id unexpected "` + secret + `" }`,
		`model Vault { id: Int @id hidden: Missing = "` + secret + `" }`,
	} {
		t.Run("invalid", func(t *testing.T) {
			writeEncryptionOrigin(t, source)
			if _, err := migrationEncryptionColumns(); err == nil ||
				!strings.Contains(err.Error(), "verify origin") || strings.Contains(err.Error(), secret) {
				t.Fatalf("unexpected origin validation: %v", err)
			}
		})
	}
}

func TestMigrateEncryptValidatesOriginAndEnvironmentBeforeConnecting(t *testing.T) {
	for _, name := range []string{"missing origin", "unreadable source", "lexical error", "invalid policies", "unsupported dialect", "physical name", "invalid dotenv", "missing key"} {
		t.Run(name, func(t *testing.T) {
			const source = `model Vault { id: Int @id secret: String @encrypt }`
			writeEncryptionOrigin(t, source)
			t.Setenv(crypto.FieldKeyEnv, "")
			t.Setenv(crypto.FieldKeyFileEnv, "")
			want := prepareEncryptCommandFailure(t, name)
			command := newMigrateEncryptCmd()
			var report bytes.Buffer
			command.SetOut(&report)
			command.SetErr(&report)
			command.SetArgs([]string{})
			if err := command.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func prepareEncryptCommandFailure(t *testing.T, name string) string {
	t.Helper()
	const origin = "origin/main.luxo"
	switch name {
	case "missing origin":
		if err := os.Rename("origin", "moved"); err != nil {
			t.Fatal(err)
		}
	case "unreadable source":
		if err := os.Remove(origin); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("unavailable.luxo", origin); err != nil {
			if errors.Is(err, os.ErrPermission) {
				t.Skip("symlinks unavailable")
			}
			t.Fatal(err)
		}
	case "lexical error":
		writeEncryptionTestFile(t, origin, "model Vault { id: Int @id $ }")
	case "invalid policies":
		writeEncryptionTestFile(t, cachepolicy.Filename, "{")
	case "unsupported dialect":
		t.Setenv("DATABASE_DRIVER", "sqlite")
		return "requires the PostgreSQL dialect"
	case "physical name":
		writeEncryptionTestFile(t, origin, `model Vault { id: Int @id `+strings.Repeat("a", 64)+`: String @encrypt }`)
		return "could not determine physical encrypted columns"
	case "invalid dotenv":
		if err := os.Mkdir(".env", 0700); err != nil {
			t.Fatal(err)
		}
		return "could not load the migration environment"
	case "missing key":
		return crypto.FieldKeyEnv
	}
	return "could not verify origin"
}

func writeEncryptionTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateEncryptRejectsGenericCompilationConflict(t *testing.T) {
	const basic = `type Box<T> { value: T } fn read(value: Box<Int>): Int { return value.value }`
	writeEncryptionOrigin(t, basic)
	view, err := checkedEncryptionOrigin()
	if err != nil {
		t.Fatal(err)
	}
	name := view.Files[0].Functions[0].Params[0].Type.Name
	writeEncryptionTestFile(t, "origin/main.luxo", basic+" type "+name+" { value: String }")
	if _, err := checkedEncryptionOrigin(); err == nil || !strings.Contains(err.Error(), "verify origin") || strings.Contains(err.Error(), name) {
		t.Fatalf("compilation error was lost or printed verbatim: %v", err)
	}
}

type limitedMigrationReport struct{ writes int }

func (w *limitedMigrationReport) Write(data []byte) (int, error) {
	if w.writes == 0 {
		return 0, io.ErrClosedPipe
	}
	w.writes--
	return len(data), nil
}

func TestMigrateEncryptReportsOutputFailures(t *testing.T) {
	counts := []migrate.EncryptionCount{{Column: migrate.EncryptionColumn{Table: "vaults", Column: "token"}}}
	for writes := range 2 {
		if err := printMigrationEncryption(&limitedMigrationReport{writes: writes}, counts, writes == 1); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("writer failed after %d successful writes, got %v", writes, err)
		}
	}
}

func TestMigrateEncryptRejectsPositionalSecrets(t *testing.T) {
	var output bytes.Buffer
	command := newMigrateEncryptCmd()
	command.SetOut(&output)
	command.SetErr(&output)
	const secret = "unintended-positional-key"
	command.SetArgs([]string{secret})
	if err := command.ExecuteContext(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "no positional arguments") || strings.Contains(output.String()+err.Error(), secret) {
		t.Fatal("positional argument was accepted or exposed")
	}
}

func TestMigrateEncryptExecutesPreviewAndApplyOnPostgreSQL(t *testing.T) {
	config := encryptionIntegrationConfig(t)
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal("could not connect to the dedicated conversion test database")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `CREATE TABLE encrypt_cli_probes (id bigint, first_secret text, token text)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE encrypt_cli_probes`) })
	const plaintext = "fixture-encrypt-cli-plaintext"
	if _, err := conn.Exec(t.Context(), `INSERT INTO encrypt_cli_probes VALUES (1, NULL, $1), (2, NULL, NULL), (3, NULL, '')`, plaintext); err != nil {
		t.Fatal(err)
	}
	setupEncryptionCLIEnvironment(t, config)
	writeEncryptionOrigin(t, `model EncryptCliProbe @noTime { id: Int @id firstSecret: String? @encrypt token: String? @encrypt }`)
	preview := encryptionCLIOutput(t)
	if !strings.Contains(preview, "Preview only") || !strings.Contains(preview, "legacy=2 encrypted=0 null=1") || strings.Contains(preview, plaintext) {
		t.Fatalf("unexpected preview: %q", preview)
	}
	assertCLIConversion(t, conn, plaintext, false)
	applied := encryptionCLIOutput(t, "--apply")
	if !strings.Contains(applied, "Conversion committed") || !strings.Contains(applied, "legacy=2 encrypted=0 null=1") || strings.Contains(applied, plaintext) {
		t.Fatalf("unexpected applied report: %q", applied)
	}
	assertCLIConversion(t, conn, plaintext, true)
	assertCLIAuthenticatesBeforeCommit(t, conn, plaintext)
}

func encryptionIntegrationConfig(t *testing.T) *pgx.ConnConfig {
	t.Helper()
	url := os.Getenv("LUXO_ENCRYPT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LUXO_ENCRYPT_TEST_DATABASE_URL is unset")
	}
	config, err := pgx.ParseConfig(url)
	if err != nil || config.Database != "luxo_encrypt_convert" || config.Host != "127.0.0.1" {
		t.Fatal("requires the dedicated conversion test database")
	}
	return config
}

func TestMigrateEncryptRedactsPostgreSQLHandshakeFailures(t *testing.T) {
	config := encryptionIntegrationConfig(t)
	for _, test := range []string{"authentication", "cancelled"} {
		t.Run(test, func(t *testing.T) {
			setupEncryptionCLIEnvironment(t, config)
			writeEncryptionOrigin(t, `model Vault { id: Int @id secret: String @encrypt }`)
			const invalid = "test-password-never-in-cli-diagnostic"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test == "authentication" {
				t.Setenv("DATABASE_PASSWORD", invalid)
			} else {
				cancel()
			}
			command := newMigrateEncryptCmd()
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetErr(&output)
			command.SetArgs([]string{})
			err := command.ExecuteContext(ctx)
			if err == nil || !strings.Contains(err.Error(), "could not connect to PostgreSQL") {
				t.Fatalf("expected a connection failure: %v", err)
			}
			for _, secret := range []string{invalid, config.Password, "postgres://", "SQLSTATE"} {
				if secret != "" && strings.Contains(output.String()+err.Error(), secret) {
					t.Fatal("connection diagnostic exposed DSN or server details")
				}
			}
		})
	}
}

func setupEncryptionCLIEnvironment(t *testing.T, config *pgx.ConnConfig) {
	t.Helper()
	for name, setting := range map[string]string{
		"DATABASE_HOST": config.Host, "DATABASE_PORT": strconv.Itoa(int(config.Port)),
		"DATABASE_USER": config.User, "DATABASE_PASSWORD": config.Password, "DATABASE_PREFIX": config.Database,
		"DATABASE_SSL": "disable", crypto.FieldKeyEnv: base64.StdEncoding.EncodeToString(make([]byte, 32)), crypto.FieldKeyFileEnv: "",
	} {
		t.Setenv(name, setting)
	}
}

func encryptionCLIOutput(t *testing.T, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	command := newMigrateEncryptCmd()
	command.SetArgs(append([]string{}, args...))
	command.SetOut(&output)
	command.SetErr(&output)
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return output.String()
}

func assertCLIConversion(t *testing.T, conn *pgx.Conn, plaintext string, applied bool) {
	t.Helper()
	var stored string
	if err := conn.QueryRow(t.Context(), `SELECT token FROM encrypt_cli_probes WHERE id = 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if applied {
		key, err := crypto.LoadFieldCipher()
		if err != nil {
			t.Fatal(err)
		}
		stored, err = key.Open("encrypt_cli_probes.token", stored)
		if err != nil {
			t.Fatal(err)
		}
	}
	if stored != plaintext {
		t.Fatal("conversion changed the logical value")
	}
}

func assertCLIAuthenticatesBeforeCommit(t *testing.T, conn *pgx.Conn, plaintext string) {
	t.Helper()
	var original, empty string
	var null *string
	if err := conn.QueryRow(t.Context(), `SELECT a.token, b.token, c.token FROM encrypt_cli_probes a, encrypt_cli_probes b, encrypt_cli_probes c WHERE a.id=1 AND b.id=3 AND c.id=2`).Scan(&original, &empty, &null); err != nil {
		t.Fatal(err)
	}
	key, err := crypto.LoadFieldCipher()
	if err != nil {
		t.Fatal(err)
	}
	if value, err := key.Open("encrypt_cli_probes.token", empty); err != nil || value != "" || null != nil {
		t.Fatal("conversion did not preserve empty and NULL")
	}
	if _, err := conn.Exec(t.Context(), `UPDATE encrypt_cli_probes SET first_secret=$1 WHERE id=1`, plaintext); err != nil {
		t.Fatal(err)
	}
	originalKey := os.Getenv(crypto.FieldKeyEnv)
	wrongKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	t.Setenv(crypto.FieldKeyEnv, wrongKey)
	assertCLIAuthenticationFailure(t, plaintext, wrongKey, original)
	t.Setenv(crypto.FieldKeyEnv, originalKey)
	var retained string
	if err := conn.QueryRow(t.Context(), `SELECT first_secret FROM encrypt_cli_probes WHERE id=1`).Scan(&retained); err != nil || retained != plaintext {
		t.Fatal("a failed authentication committed an earlier field")
	}
	const malformed = "luxo:enc:v99:invalid-stored-value"
	if _, err := conn.Exec(t.Context(), `UPDATE encrypt_cli_probes SET token=$1 WHERE id=2`, malformed); err != nil {
		t.Fatal(err)
	}
	assertCLIAuthenticationFailure(t, plaintext, originalKey, malformed)
	if _, err := conn.Exec(t.Context(), `UPDATE encrypt_cli_probes SET token=NULL WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if repeated := encryptionCLIOutput(t, "--apply"); !strings.Contains(repeated, "legacy=0 encrypted=2 null=1") {
		t.Fatalf("unexpected retry: %q", repeated)
	}
	if err := conn.QueryRow(t.Context(), `SELECT token FROM encrypt_cli_probes WHERE id=1`).Scan(&retained); err != nil || retained != original {
		t.Fatal("repeat changed an authenticated value")
	}
}

func assertCLIAuthenticationFailure(t *testing.T, secrets ...string) {
	t.Helper()
	var output bytes.Buffer
	command := newMigrateEncryptCmd()
	command.SetArgs([]string{"--apply"})
	command.SetOut(&output)
	command.SetErr(&output)
	err := command.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "could not authenticate") {
		t.Fatalf("expected an authentication failure: %v", err)
	}
	for _, secret := range secrets {
		if strings.Contains(output.String()+err.Error(), secret) {
			t.Fatal("conversion failure exposed stored data or a key")
		}
	}
}

func BenchmarkMigrateEncryptStoredField(b *testing.B) {
	key, err := crypto.NewFieldCipher(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		b.Fatal(err)
	}
	const binding, value = "vaults.token", "representative legacy text for offline conversion"
	stored, err := key.Seal(binding, value)
	if err != nil {
		b.Fatal(err)
	}
	convert := migrationFieldConverter(key)
	for _, test := range []struct {
		name, input string
		apply       bool
	}{{"preview", value, false}, {"authenticate", stored, false}, {"convert", value, true}} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := convert(binding, test.input, test.apply); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
