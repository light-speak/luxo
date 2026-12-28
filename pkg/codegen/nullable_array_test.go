package codegen

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

// Execute generated readers and both model/type writers, not only source assertions.
func TestGeneratedNullableArrayProtocol(t *testing.T) {
	for _, declaration := range []string{"model", "type"} {
		t.Run(declaration, func(t *testing.T) {
			model := &ast.ModelDecl{Name: "Payload", Fields: []*ast.FieldDecl{
				{Name: "values", Type: &ast.TypeRef{Name: "Int", IsList: true, Nullable: true}},
			}}
			generator := generatorWithModelFieldIDs(map[string]map[string]int{"Payload": {"values": 1}, "PlainPayload": {"values": 1}})
			var source strings.Builder
			source.WriteString("package generated\nimport (\"github.com/light-speak/luxo/pkg/lux/api\"; \"github.com/light-speak/luxo/pkg/lux/codec\")\n")
			writeArrayFixtureDeclaration(&source, generator, model, nil, declaration)
			plain := &ast.ModelDecl{Name: "PlainPayload", Fields: []*ast.FieldDecl{
				{Name: "values", Type: &ast.TypeRef{Name: "Int", IsList: true}},
			}}
			writeArrayFixtureDeclaration(&source, generator, plain, nil, declaration)
			runGeneratedProtocolPackage(t, source.String(), nullableArrayAssertions)
		})
	}
}

func TestGeneratedJSONListPayloadPreflight(t *testing.T) {
	model := &ast.ModelDecl{Name: "Payload", Fields: []*ast.FieldDecl{
		{Name: "values", Type: &ast.TypeRef{Name: "JSON", IsList: true}},
	}}
	g := generatorWithModelFieldIDs(map[string]map[string]int{"Payload": {"values": 1}})
	var source strings.Builder
	source.WriteString("package generated\nimport (\"encoding/json\"; \"github.com/light-speak/luxo/pkg/lux/codec\")\n")
	generateModel(&source, model, nil)
	g.generateReadLuxo(&source, model, nil)
	source.WriteString(jsonListPayloadBaseline)
	runGeneratedProtocolPackage(t, source.String(), jsonListPayloadAssertions)
}

const jsonListPayloadBaseline = `
// Frozen generated JSON reader before payload preflight.
func (p *Payload) readBeforePayload(dec *codec.Decoder) {
    dec.SkipArenaHeader()
    for dec.NextField() {
        switch dec.FieldID() {
        case 1:
            n := dec.ReadArrayLength()
            p.Values = make([]json.RawMessage, n)
            for i := range p.Values { p.Values[i] = dec.ReadBytes() }
        default: dec.SkipField()
        }
    }
}
`

const jsonListPayloadAssertions = `package generated
import ("fmt"; "testing"; "github.com/light-speak/luxo/pkg/lux/codec")
func TestJSONListPayload(t *testing.T) {
    for _, input := range []bool{false, true} {
        raw := codec.AppendVarint([]byte{0, 1}, uint64(32))
        raw = append(raw, 0)
        dec := codec.NewDecoder(raw)
        var value Payload
        if input { value.ReadLuxoInput(dec) } else { value.ReadLuxo(dec) }
        if dec.Err() == nil || value.Values != nil { t.Fatalf("short list allocated: %d, %v", len(value.Values), dec.Err()) }
    }
    raw := codec.AppendBytes([]byte{0, 1, 1}, []byte("9223372036854775807"))
    raw = append(raw, 0)
    dec := codec.NewDecoder(raw)
    var value Payload
    value.ReadLuxo(dec)
    if err := dec.Finish(); err != nil || len(value.Values) != 1 || string(value.Values[0]) != "9223372036854775807" { t.Fatalf("valid JSON changed: %v, %v", value.Values, err) }
}
func BenchmarkPayloadJSONList(b *testing.B) {
    for _, count := range []int{0, 1, 128} {
        data := codec.AppendVarint([]byte{0, 1}, uint64(count))
        for range count { data = codec.AppendBytes(data, []byte("9223372036854775807")) }
        data = append(data, 0)
        for _, before := range []bool{true, false} {
            b.Run(fmt.Sprintf("count=%d/before=%v", count, before), func(b *testing.B) {
                var value Payload
                b.ReportAllocs()
                for b.Loop() {
                    dec := codec.NewDecoder(data)
                    if before { value.readBeforePayload(dec) } else { value.ReadLuxo(dec) }
                    if err := dec.Finish(); err != nil || len(value.Values) != count { b.Fatal("invalid benchmark result") }
                }
            })
        }
    }
}
`

func runGeneratedProtocolPackage(t *testing.T, source, assertions string, legacyReference ...bool) {
	t.Helper()
	dir := writeProtocolFixture(t, source, assertions)
	args, benchmark := protocolTestArgs()
	natsAdapter := strings.Contains(assertions, "github.com/light-speak/luxo/pkg/lux/nats/event")
	if natsAdapter {
		writeAdapterFixtureModule(t, dir, "pkg/lux/nats")
		args = append(args[:1], append([]string{"-mod=mod"}, args[1:]...)...)
	}
	if len(legacyReference) > 0 && legacyReference[0] {
		args = append([]string{"test", "-overlay=" + legacyRequestBenchmarkOverlay(t, dir)}, args[1:]...)
	}
	command := exec.Command("go", args...)
	command.Dir = dir
	if natsAdapter {
		command.Env = append(os.Environ(), "GOWORK=off")
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("generated protocol execution: %v\n%s", err, output)
	}
	if benchmark {
		t.Logf("%s", output)
	}
}

// Keep explicitly selected database images and generated benchmarks on a dedicated server.
func preserveDedicatedPostgresFixture(t *testing.T) {
	t.Helper()
	if os.Getenv("LUXO_TEST_POSTGRES_IMAGE") != "" || os.Getenv("LUXO_GENERATED_BENCHMARK") != "" {
		t.Setenv("LUXO_TEST_DATABASE_URL", "")
	}
}

func TestDedicatedGeneratedPostgresFixture(t *testing.T) {
	const configured = "postgres://fixture.invalid/luxo_test"
	for _, sample := range []struct{ name, image, benchmark, wantURL string }{
		{"configured", "", "", configured},
		{"explicit_image", "postgres:17-alpine", "", ""},
		{"benchmark", "", "BenchmarkTypedGroupHTTP", ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Setenv("LUXO_TEST_DATABASE_URL", configured)
			t.Setenv("LUXO_TEST_POSTGRES_IMAGE", sample.image)
			t.Setenv("LUXO_GENERATED_BENCHMARK", sample.benchmark)
			preserveDedicatedPostgresFixture(t)
			if got := os.Getenv("LUXO_TEST_DATABASE_URL"); got != sample.wantURL {
				t.Fatalf("fixture URL = %q, want %q", got, sample.wantURL)
			}
		})
	}
}

func writeProtocolFixture(t *testing.T, source, assertions string) string {
	t.Helper()
	dir := newGeneratedFixtureDir(t)
	writeProtocolFixtureFiles(t, dir, source, assertions)
	return dir
}

func newGeneratedFixtureDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../.tmp")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "generated-protocol-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func writeProtocolFixtureFiles(t *testing.T, dir, source, assertions string) {
	t.Helper()
	files := map[string]string{"model.gen.go": source, "wire_test.go": assertions, "helpers_test.go": protocolJSONAssertions}
	usesPostgresContainerFallback := strings.Contains(assertions, "fixturePostgresConnection(")
	if strings.Contains(assertions, "LUXO_TEST_DATABASE_URL") || usesPostgresContainerFallback {
		files["postgres_fixture_test.go"] = protocolPostgresFixture
	}
	if usesPostgresContainerFallback {
		files["postgres_container_test.go"] = protocolPostgresContainer
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGeneratedPostgresFixtureIsolation(t *testing.T) {
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("requires an isolated LUXO_TEST_DATABASE_URL")
	}
	dir := newGeneratedFixtureDir(t)
	writeGeneratedCompilation(t, dir, &GenerateResult{}, postgresIsolationWriter, []string{postgresIsolationInspector})
	binary := filepath.Join(dir, "isolation.test.exe")
	build := generatedCompilationCommand(dir, []string{"-c", "-o", binary, "."}, false)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build isolation fixture: %v\n%s", err, output)
	}
	var schemas []string
	for _, mode := range []string{"first", "second", "panic", "exit"} {
		record := filepath.Join(dir, mode)
		t.Setenv("LUXO_FIXTURE_SCHEMA_RECORD", record)
		t.Setenv("LUXO_FIXTURE_END", mode)
		command := exec.Command(binary, "-test.run=^TestOwnSchema$", "-test.timeout=90s")
		command.Dir = dir
		output, err := command.CombinedOutput()
		wantFailure := mode == "panic" || mode == "exit"
		if (err != nil) != wantFailure || (wantFailure && !strings.Contains(string(output), "fixture "+mode)) {
			t.Fatalf("schema writer %s: %v\n%s", mode, err, output)
		}
		if mode == "exit" && command.ProcessState.ExitCode() != 3 {
			t.Fatalf("lost test process exit status: %v", err)
		}
		name, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(schemas, string(name)) {
			t.Fatal("independent consumers reused a schema")
		}
		schemas = append(schemas, string(name))
	}
	t.Setenv("LUXO_FIXTURE_AUDIT_URL", connection)
	t.Setenv("LUXO_FIXTURE_SCHEMAS", strings.Join(schemas, ","))
	inspect := exec.Command(binary, "-test.v", "-test.run=^TestSchemasWereRemoved$", "-test.timeout=90s")
	inspect.Dir = dir
	if output, err := inspect.CombinedOutput(); err != nil || !strings.Contains(string(output), "--- PASS: TestSchemasWereRemoved") {
		t.Fatalf("schema inspector: %v\n%s", err, output)
	}
}

func TestGeneratedPostgresFixtureWithoutDatabase(t *testing.T) {
	t.Setenv("LUXO_TEST_DATABASE_URL", "")
	runGeneratedCompilation(t, &GenerateResult{Files: map[string][]byte{"model.gen.go": []byte("package generated\n")}}, `package generated
import("os";"testing")
func TestNoDatabase(t *testing.T){if os.Getenv("LUXO_TEST_DATABASE_URL")!=""{t.Fatal("empty database environment changed")}}
`)
}

const postgresIsolationWriter = `package generated
import("fmt";"os";"strings";"testing";"github.com/light-speak/luxo/pkg/lux/pg")
func TestOwnSchema(t *testing.T){
 db,err:=pg.NewDB(t.Context(),fixturePostgresConnection(t));if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 name,err:=db.QueryScalar[string](t.Context(),"SELECT current_schema()");if err!=nil||!strings.HasPrefix(name,"luxo_fixture_"){t.Fatal("consumer did not get a private schema",name,err)}
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE users(id bigint PRIMARY KEY)");err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(os.Getenv("LUXO_FIXTURE_SCHEMA_RECORD"),[]byte(name),0600);err!=nil{t.Fatal(err)}
 switch os.Getenv("LUXO_FIXTURE_END"){
 case "panic": panic("fixture panic")
 case "exit": fmt.Fprintln(os.Stderr,"fixture exit");os.Exit(3)
 }
}
`

const postgresIsolationInspector = `package generated
import("os";"strings";"testing";"github.com/light-speak/luxo/pkg/lux/pg")
func TestSchemasWereRemoved(t *testing.T){
 db,err:=pg.NewDB(t.Context(),os.Getenv("LUXO_FIXTURE_AUDIT_URL"));if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 for _,name:=range strings.Split(os.Getenv("LUXO_FIXTURE_SCHEMAS"),","){
  present,err:=db.QueryScalar[bool](t.Context(),"SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1)",name)
  if err!=nil||present{t.Error("consumer schema survived cleanup",name,err)}
 }
}
`

// This source is compiled only by consumers that already require the PG adapter.
const protocolPostgresFixture = `package generated

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestMain(m *testing.M) { os.Exit(runIsolatedPostgresFixture(m)) }
func runIsolatedPostgresFixture(m *testing.M) int {
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		return m.Run()
	}
	parsed, err := url.Parse(connection)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		fmt.Fprintln(os.Stderr, "postgres fixture: invalid database URL")
		return 1
	}
	// The test process can terminate on panic or timeout. Its parent owns
	// the schema and stays alive to remove it even if m.Run never returns.
	const child = "-luxo-fixture-schema="
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], child) {
		name := strings.TrimPrefix(os.Args[1], child)
		if !strings.HasPrefix(name, "luxo_fixture_") || parsed.Query().Get("search_path") != name {
			fmt.Fprintln(os.Stderr, "postgres fixture: mismatched private schema")
			return 1
		}
		os.Args = append(os.Args[:1], os.Args[2:]...)
		return m.Run()
	}
	binary, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "postgres fixture:", err)
		return 1
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		fmt.Fprintln(os.Stderr, "postgres fixture:", err)
		return 1
	}
	name := "luxo_fixture_" + hex.EncodeToString(random[:])
	setup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	admin, err := pg.NewDB(setup, connection)
	if err != nil {
		cancel()
		fmt.Fprintln(os.Stderr, "postgres fixture:", err)
		return 1
	}
	defer admin.Close()
	_, err = pg.Exec(setup, admin, "CREATE SCHEMA "+name)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "postgres fixture:", err)
		return 1
	}
	query := parsed.Query()
	query.Set("search_path", name)
	parsed.RawQuery = query.Encode()
	code := runFixtureProcess(binary, child+name, parsed.String())
	cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pg.Exec(cleanup, admin, "DROP SCHEMA "+name+" CASCADE"); err != nil {
		fmt.Fprintln(os.Stderr, "postgres fixture cleanup:", err)
		return 1
	}
	return code
}

func runFixtureProcess(binary, child, connection string) int {
	cmd := exec.Command(binary, append([]string{child}, os.Args[1:]...)...)
	cmd.Env = append(os.Environ(), "LUXO_TEST_DATABASE_URL="+connection)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "postgres fixture:", err)
		return 1
	}
	return 0
}
`

const protocolPostgresContainer = `package generated

import (
 "os"
 "testing"

 "github.com/light-speak/luxo/internal/testutil"
 "github.com/testcontainers/testcontainers-go"
 "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func fixturePostgresConnection(t testing.TB) string {
 t.Helper()
 if connection := os.Getenv("LUXO_TEST_DATABASE_URL"); connection != "" {
  return connection
 }
 ctx := t.Context()
 container, err := postgres.Run(ctx, testutil.PostgresImage(), postgres.WithDatabase("luxo_test"),
  postgres.WithUsername("test"), postgres.WithPassword("test"), postgres.BasicWaitStrategies())
 testcontainers.CleanupContainer(t, container)
 if err != nil { t.Fatal(err) }
 connection, err := container.ConnectionString(ctx, "sslmode=disable")
 if err != nil { t.Fatal(err) }
 return connection
}
`

func protocolTestArgs() ([]string, bool) {
	args := []string{"test", "-count=1", "-timeout=30s", "."}
	benchmark := false
	for _, option := range []struct{ env, name, duration, count string }{
		{"LUXO_ARRAY_BENCHMARK", "BenchmarkArray", "200ms", "3"},
		{"LUXO_SCAN_VALIDATION_BENCHMARK", "BenchmarkScanValidation", "200ms", "1"},
		{"LUXO_SCANNER_BENCHMARK", "BenchmarkScannerDiscard", "200ms", "1"},
		{"LUXO_NESTED_BENCHMARK", "BenchmarkNested", "200ms", "3"},
		{"LUXO_FLOAT_BENCHMARK", "BenchmarkGeneratedFloat", "500ms", "1"},
		{"LUXO_PAYLOAD_BENCHMARK", "BenchmarkPayload", "300ms", "1"},
		{"LUXO_STRUCTURED_PARAM_BENCHMARK", "BenchmarkStructuredTransport", "200ms", "1"},
		{"LUXO_ENUM_BENCHMARK", "BenchmarkEnum", "200ms", "1"},
		{"LUXO_ERROR_MODEL_LIST_BENCHMARK", "BenchmarkErrorModelList", "200ms", "1"},
		{"LUXO_CACHE_BENCHMARK", "BenchmarkCacheBoundary", "500ms", "1"},
		{"LUXO_LOADER_BINDING_BENCHMARK", "BenchmarkLoaderBinding", "300ms", "1"},
		{"LUXO_RELATION_CARDINALITY_BENCHMARK", "BenchmarkRelationCardinality", "300ms", "1"},
		{"LUXO_EVENT_BENCHMARK", "BenchmarkEventNullable", "300ms", "1"},
		{"LUXO_EVENT_SNAPSHOT_BENCHMARK", "BenchmarkEventSnapshot", "300ms", "1"},
		{"LUXO_JSON_INPUT_BENCHMARK", "BenchmarkJSONInput", "200ms", "1"},
		{"LUXO_JSON_LOCAL_BENCHMARK", "BenchmarkLocalJSONTransport", "200ms", "1"},
		{"LUXO_CRUD_INPUT_BENCHMARK", "BenchmarkMutationInput", "200ms", "1"},
		{"LUXO_STREAM_PREPARE_BENCHMARK", "BenchmarkStreamPreparationLifecycle", "300ms", "1"},
	} {
		if os.Getenv(option.env) == "1" {
			args = []string{"test", "-run=^$", "-bench=" + option.name, "-benchtime=" + option.duration, "-benchmem", "-count=" + option.count, "."}
			benchmark = true
		}
	}
	return args, benchmark
}

func legacyRequestBenchmarkOverlay(t *testing.T, dir string) string {
	t.Helper()
	if strings.Contains(os.Getenv("GOFLAGS"), "-overlay") {
		t.Fatal("historical request benchmark overlay cannot replace another GOFLAGS overlay")
	}
	apiDir, err := filepath.Abs("../lux/api")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(apiDir, "request_legacy_benchmark.go")
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("benchmark overlay target must not exist: %s (%v)", target, err)
	}
	snapshot := filepath.Join(apiDir, "request_legacy_reference_test.go")
	data, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{target: snapshot}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "legacy-overlay.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func structuredParamBenchmarkEnabled() bool {
	return os.Getenv("LUXO_STRUCTURED_PARAM_BENCHMARK") == "1"
}

const protocolJSONAssertions = `package generated
import "testing"
func checkedJSON(t testing.TB) func([]byte, error) []byte {
    t.Helper()
    return func(data []byte, err error) []byte {
        t.Helper()
        if err != nil { t.Fatal(err) }
        return data
    }
}
`

func writeArrayFixtureDeclaration(source *strings.Builder, g *GeneratorContext, model *ast.ModelDecl, enums map[string]bool, declaration string) {
	generateModel(source, model, enums)
	if declaration == "model" {
		g.generateWriteLuxo(source, model, enums)
		g.generateModelWriteColumnar(source, model, enums, "WriteColumnar"+model.Name, "[]"+model.Name)
	} else {
		g.generateTypeWriteLuxo(source, model, enums)
		g.generateTypeWriteColumnar(source, model, enums)
	}
	g.generateReadLuxo(source, model, enums)
	g.generateReadColumnar(source, model, enums)
}

func TestGeneratedNullableScalarArrays(t *testing.T) {
	for _, declaration := range []string{"model", "type"} {
		t.Run(declaration, func(t *testing.T) {
			source, assertions := nullableScalarSources(declaration)
			runGeneratedProtocolPackage(t, source, assertions)
		})
	}
}

func nullableScalarSources(declaration string) (string, string) {
	fixtures := []struct{ name, values, wire, json string }{
		{"Int", "[]int64{-1, 1}", "[]byte{2, 1, 2}", "[-1,1]"},
		{"Float", "[]float64{1.5}", "[]byte{1, 0, 0, 0, 0, 0, 0, 248, 63}", "[1.5]"},
		{"String", `[]string{"hello", "世界"}`, `[]byte("\x02\x05hello\x06世界")`, `["hello","世界"]`},
		{"Boolean", "[]bool{true, false}", "[]byte{2, 1, 0}", "[true,false]"},
		{"DateTime", "[]time.Time{time.Unix(0, 1).UTC(), time.Unix(-1, 999999999).UTC()}", "[]byte{2, 0, 1, 1, 255, 147, 235, 220, 3}", `["1970-01-01T00:00:00.000000001Z","1969-12-31T23:59:59.999999999Z"]`},
		{"Duration", "[]time.Duration{-1, 1}", "[]byte{2, 1, 2}", "[-1,1]"},
		{"UUID", "[]uuid.UUID{{}}", "make([]byte, 17)", `["00000000-0000-0000-0000-000000000000"]`},
		{"Decimal", `[]decimal.Decimal{decimal.RequireFromString("1.25")}`, `[]byte("\x01\x041.25")`, `["1.25"]`},
		{"Bytes", "[][]byte{{0, 255}, {}}", "[]byte{2, 2, 0, 255, 0}", `["AP8=",""]`},
		{"JSON", `[]json.RawMessage{json.RawMessage("{\"id\":9223372036854775807}"), json.RawMessage("null")}`, `[]byte("\x02\x1a{\"id\":9223372036854775807}\x04null")`, `[{"id":9223372036854775807},null]`},
		{"ArrayState", `[]ArrayState{"open", "closed"}`, `[]byte("\x02\x04open\x06closed")`, `["open","closed"]`},
	}
	enums := map[string]bool{"ArrayState": true}
	ids := make(map[string]map[string]int)
	var models []*ast.ModelDecl
	for _, fixture := range fixtures {
		name := "Array" + fixture.name
		ids[name] = map[string]int{"values": 1, "tail": 2}
		models = append(models, &ast.ModelDecl{Name: name, Fields: []*ast.FieldDecl{
			{Name: "values", Type: &ast.TypeRef{Name: fixture.name, IsList: true, Nullable: true}},
			{Name: "tail", Type: &ast.TypeRef{Name: "Int"}},
		}})
	}
	g := generatorWithModelFieldIDs(ids)
	var source, assertions strings.Builder
	source.WriteString("package generated\n")
	writeWriteJSONImports(&source, models, 0)
	generateEnum(&source, &ast.EnumDecl{Name: "ArrayState", Values: []string{"open", "closed"}})
	assertions.WriteString(nullableScalarTestImports)
	for i, model := range models {
		writeArrayFixtureDeclaration(&source, g, model, enums, declaration)
		f := fixtures[i]
		fieldType := strings.NewReplacer("Boolean", "Bool", "ArrayState", "Enum").Replace(f.name)
		assertions.WriteString(strings.NewReplacer("$MODEL", model.Name, "$VALUES", f.values, "$WIRE", f.wire,
			"$JSON", fmt.Sprintf("%q", f.json), "$FIELD", fieldType).Replace(nullableScalarTestBody))
	}
	return source.String(), assertions.String()
}

const nullableScalarTestImports = `package generated
import (
    "bytes"
    "encoding/json"
    "testing"
    "time"
    "github.com/google/uuid"
    "github.com/shopspring/decimal"
    "github.com/light-speak/luxo/pkg/lux/api"
    "github.com/light-speak/luxo/pkg/lux/codec"
    "github.com/light-speak/luxo/pkg/lux/schema"
)
`

const nullableScalarTestBody = `
func Test$MODEL(t *testing.T) {
    values := $VALUES
    populated := $WIRE
    populated[0] = byte(len(values))
    metadata := schema.New()
    model := &schema.Model{Name: "$MODEL", Fields: []schema.Field{
        {ID: 1, Name: "values", Type: schema.Field$FIELD, IsList: true, Nullable: true},
        {ID: 2, Name: "tail", Type: schema.FieldInt},
    }}
    metadata.RegisterModel(model)
    for _, state := range []string{"null", "empty", "populated", "unselected"} {
        t.Run(state, func(t *testing.T) {
            payload := $MODEL{Values: values, Tail: 42}
            cell, valueJSON := populated, $JSON
            switch state {
            case "null": payload.Values, cell, valueJSON = nil, nil, "null"
            case "empty": payload.Values, cell, valueJSON = values[:0], []byte{0}, "[]"
            }
            row, column := []byte{0, 1}, []byte{1, 0, 1}
            flag := byte(1)
            if payload.Values == nil { flag = 0 }
            row = append(append(row, flag), cell...)
            column = append(column, flag)
            if flag != 0 { column = append(append(column, byte(len(cell))), cell...) }
            mask := []byte{1, 3}
            wantJSON := "{\"values\":" + valueJSON + ",\"tail\":42}"
            if state == "unselected" { row, column, mask, wantJSON = []byte{0}, []byte{1,0}, []byte{1,2}, "{\"tail\":42}" }
            row, column = append(row, 2, 84, 0), append(column, 2, 84, 0)
            var encoded api.ResponseBuf
            payload.WriteLuxo(&encoded, mask)
            if !bytes.Equal(encoded.B, row) { t.Fatalf("row=%x want=%x", encoded.B, row) }
            encoded.B = encoded.B[:0]
            WriteColumnar$MODEL(&encoded, []$MODEL{payload}, mask)
            if !bytes.Equal(encoded.B, column) { t.Fatalf("column=%x want=%x", encoded.B, column) }
            columnRows, columnErr := ReadColumnar$MODEL(column)
            if columnErr != nil || len(columnRows) != 1 { t.Fatalf("column read: %v rows=%d", columnErr, len(columnRows)) }
            encoded.B = encoded.B[:0]
            columnRows[0].WriteLuxo(&encoded, mask)
            if !bytes.Equal(encoded.B, row) { t.Fatalf("column read row=%x want=%x", encoded.B, row) }
            decoded := $MODEL{Values: values}
            reader := codec.NewDecoder(row)
            decoded.ReadLuxo(reader)
            if reader.Err() != nil || decoded.Tail != 42 { t.Fatalf("reader error=%v tail=%d", reader.Err(), decoded.Tail) }
            if state == "null" && decoded.Values != nil { t.Fatal("null did not reset reused field") }
            if state == "empty" && decoded.Values == nil { t.Fatal("empty became null") }
            if state == "unselected" && len(decoded.Values) != len(values) { t.Fatal("unselected field was modified") }
            encoded.B = encoded.B[:0]
            decoded.WriteLuxo(&encoded, mask)
            if !bytes.Equal(encoded.B, row) { t.Fatalf("decoded row=%x want=%x", encoded.B, row) }
            if got := string(checkedJSON(t)(schema.BinaryToJSON(nil, row, model, metadata))); got != wantJSON { t.Errorf("JSON=%s want=%s", got, wantJSON) }
            if got := string(checkedJSON(t)(schema.BinaryListToJSON(nil, column, model, metadata))); got != "["+wantJSON+"]" { t.Errorf("column JSON=%s want=[%s]", got, wantJSON) }
        })
    }
}
`

const nullableArrayAssertions = `package generated
import (
    "bytes"
    "fmt"
    "math"
    "slices"
    "testing"
    "github.com/light-speak/luxo/pkg/lux/api"
    "github.com/light-speak/luxo/pkg/lux/codec"
    "github.com/light-speak/luxo/pkg/lux/schema"
)

func TestNullableArrayWire(t *testing.T) {
    integers := append([]byte{2}, bytes.Repeat([]byte{0xff}, 9)...)
    integers = append(integers, 1, 0xfe)
    integers = append(integers, bytes.Repeat([]byte{0xff}, 8)...)
    integers = append(integers, 1)
    cases := []struct { name string; values []int64; cell []byte; json string }{
        {"null", nil, nil, "null"},
        {"empty", []int64{}, []byte{0}, "[]"},
        {"full-width", []int64{math.MinInt64, math.MaxInt64}, integers, "[-9223372036854775808,9223372036854775807]"},
    }
    metadata := schema.New()
    model := &schema.Model{Name: "Payload", Fields: []schema.Field{{ID: 1, Name: "values", Type: schema.FieldInt, IsList: true, Nullable: true}}}
    metadata.RegisterModel(model)
    var items []Payload
    column := []byte{3, 0, 1}
    for _, test := range cases {
        payload := Payload{Values: test.values}
        items = append(items, payload)
        flag := byte(1)
        if test.values == nil { flag = 0 }
        row := append([]byte{0, 1, flag}, test.cell...)
        row = append(row, 0)
        column = append(column, flag)
        if flag == 1 { column = append(column, byte(len(test.cell))); column = append(column, test.cell...) }
        t.Run(test.name, func(t *testing.T) {
            var output api.ResponseBuf
            payload.WriteLuxo(&output, []byte{1,1})
            if !bytes.Equal(output.B, row) { t.Errorf("row=%x want=%x", output.B, row) }
            for _, initial := range [][]int64{nil, {42}} {
                decoded := Payload{Values: initial}
                reader := codec.NewDecoder(row)
                decoded.ReadLuxo(reader)
                if reader.Err() != nil || (decoded.Values == nil) != (test.values == nil) || !slices.Equal(decoded.Values, test.values) {
                    t.Errorf("decoded=%v nil=%v error=%v", decoded.Values, decoded.Values == nil, reader.Err())
                }
            }
            wantJSON := "{\"values\":" + test.json + "}"
            if got := string(checkedJSON(t)(schema.BinaryToJSON(nil, row, model, metadata))); got != wantJSON { t.Errorf("JSON=%s want=%s", got, wantJSON) }
            canonical, err := metadata.JSONToBinary("Payload", []byte(wantJSON))
            if err != nil || !bytes.Equal(canonical, row) { t.Errorf("JSON input=%x error=%v want=%x", canonical, err, row) }
        })
    }
    column = append(column, 0)
    var output api.ResponseBuf
    WriteColumnarPayload(&output, items, []byte{1,1})
    if !bytes.Equal(output.B, column) { t.Errorf("column=%x want=%x", output.B, column) }
    output.B = output.B[:0]
    if err := writePointerArrayColumn(&output, items, []byte{1,1}); err != nil { t.Fatal(err) }
    if !bytes.Equal(output.B, column) { t.Errorf("pointer baseline=%x want=%x", output.B, column) }
    wantJSON := "[{\"values\":null},{\"values\":[]},{\"values\":[-9223372036854775808,9223372036854775807]}]"
    if got := string(checkedJSON(t)(schema.BinaryListToJSON(nil, column, model, metadata))); got != wantJSON { t.Errorf("column JSON=%s want=%s", got, wantJSON) }
    if got := string(checkedJSON(t)(schema.BinaryToJSON(nil, []byte{0,0}, model, metadata))); got != "{}" { t.Errorf("unselected field=%s", got) }
}

// This compares two valid schema shapes, not an old broken nullable encoding.
func BenchmarkArray(b *testing.B) {
    for _, count := range []int{0, 16} {
        values := make([]int64, count)
        for i := range values { values[i] = int64(i) }
        plain, nullable := PlainPayload{Values: values}, Payload{Values: values}
        mask := []byte{1,1}
        b.Run(fmt.Sprintf("%d/required/row", count), func(b *testing.B) {
            buf := api.ResponseBuf{B: make([]byte, 0, 256)}
            b.ReportAllocs()
            for b.Loop() { buf.B = buf.B[:0]; plain.WriteLuxo(&buf, mask) }
        })
        b.Run(fmt.Sprintf("%d/nullable/row", count), func(b *testing.B) {
            buf := api.ResponseBuf{B: make([]byte, 0, 256)}
            b.ReportAllocs()
            for b.Loop() { buf.B = buf.B[:0]; nullable.WriteLuxo(&buf, mask) }
        })
        b.Run(fmt.Sprintf("%d/required/column32", count), func(b *testing.B) {
            buf := api.ResponseBuf{B: make([]byte, 0, 4096)}
            items := make([]PlainPayload, 32)
            for i := range items { items[i] = plain }
            b.ReportAllocs()
            for b.Loop() { buf.B = buf.B[:0]; WriteColumnarPlainPayload(&buf, items, mask) }
        })
        b.Run(fmt.Sprintf("%d/nullable/column32", count), func(b *testing.B) {
            buf := api.ResponseBuf{B: make([]byte, 0, 4096)}
            items := make([]Payload, 32)
            for i := range items { items[i] = nullable }
            b.ReportAllocs()
            for b.Loop() { buf.B = buf.B[:0]; WriteColumnarPayload(&buf, items, mask) }
        })
        b.Run(fmt.Sprintf("%d/pointer-baseline/column32", count), func(b *testing.B) {
            buf := api.ResponseBuf{B: make([]byte, 0, 4096)}
            items := make([]Payload, 32)
            for i := range items { items[i] = nullable }
            b.ReportAllocs()
            for b.Loop() {
                buf.B = buf.B[:0]
                if err := writePointerArrayColumn(&buf, items, mask); err != nil { b.Fatal(err) }
            }
        })
    }
}

// Frozen first-correct implementation, not a released-version regression baseline.
// It produces the same nullable wire but materializes a second pointer slice.
func writePointerArrayColumn(buf *api.ResponseBuf, items []Payload, mask []byte) error {
    mask = codec.SelectionMaskFields(mask)
    w := &codec.ColumnarWriter{}
    w.SetCount(len(items))
    if len(mask) == 0 || codec.FieldMaskHas(mask, 1) {
        cells := make([][]byte, len(items))
        vals := make([]*[]byte, len(items))
        for i, item := range items {
            values := item.Values
            if values == nil { continue }
            var cb []byte
            cb = codec.AppendVarint(cb, uint64(len(values)))
            for _, v := range values { cb = codec.AppendSvarint(cb, v) }
            cells[i] = cb
            vals[i] = &cells[i]
        }
        w.WriteColumnBytesPtr(1, vals)
    }
    data, err := w.Bytes()
    if err != nil { return err }
    buf.B = append(buf.B, data...)
    return nil
}
`
