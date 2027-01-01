package codegen

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestGeneratedGatewayMergesValidatedColumns(t *testing.T) {
	var proxy strings.Builder
	writeGatewayProxy(&proxy)
	src := proxy.String()
	for _, step := range []string{
		"frame, err := client.AppendCall(ctx, dst, bearerToken, apiMeta.ID, mask, params, target)",
		"var single [1]luvia.ExtendResult",
		"luvia.ReadResolvedColumn(response[len(dst):], keyCount, ext, s)",
		"luvia.ExtendResult{FieldID: ext.FieldID, Data: data}",
		"luvia.MergeResolvedField(frame, start, end, keys, includeKey, ext.FieldID",
		"luvia.MergeResolved(frame, start, end, columns, keys, includeKey)",
	} {
		if !strings.Contains(src, step) {
			t.Errorf("proxy lacks %s", step)
		}
	}
	if strings.Contains(src, "luvia.ParseGroupedResponse(") {
		t.Error("proxy materializes a per-row slice table")
	}
}

func TestGeneratedGatewayForwardsSparseBareRelations(t *testing.T) {
	for _, tc := range []struct {
		name, sparse string
		id           int
	}{{"sparse", "true", 32768}, {"compact", "false", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			var proxy strings.Builder
			writeGatewayProxy(&proxy)
			runGeneratedFixture(t, `
model WideParent @noTime {
	id: Int @id
	childId: Int
	one: WideChild? @by(childId -> id)
	two: WideChild? @by(childId -> id)
	three: WideChild? @by(childId -> id)
}
model WideChild @noTime { id: Int @id name: String secret: String @hidden }
api readWide(): WideParent @native
`, sparseBareGatewayAssertions+proxy.String()+"\nconst sparseFieldIDs = "+tc.sparse+"\n", StableIDs{
				ModelFields: map[string]map[string]int{
					"WideParent": {"id": 1, "childId": 2, "one": 3, "two": 4, "three": 5},
					"WideChild":  {"id": 1, "name": tc.id, "secret": 2},
				},
			})
		})
	}
}

func TestGeneratedBareCrossModuleProjection(t *testing.T) {
	project := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/owner/model.luxo", `
model Author @noTime { id: Int @id email: String }
`),
		parseStreamEnumSource(t, "origin/empty/model.luxo", `
extend Author {}
model EmptyPost @noTime { id: Int @id authorId: Int author: Author? @by(authorId -> id) }
api readEmptyPost(): EmptyPost @native
`),
		parseStreamEnumSource(t, "origin/keyonly/model.luxo", `
extend Author { id: Int }
model KeyPost @noTime { id: Int @id authorId: Int author: Author? @by(authorId -> id) }
api readKeyPost(): KeyPost @native
`),
	})
	if len(project.Errors) != 0 {
		t.Fatal(project.Errors)
	}
	runProjectionGatewayFixture(t, compileEntryContracts(t, project), bareCrossModuleProjectionAssertions)
}

func TestGeneratedNestedBareThroughRemoteLoader(t *testing.T) {
	runSparseRemoteProjectionFixture(t, sparseProjectionFixture{}, false)
}

func TestGeneratedNestedBareThroughNarrowRemoteView(t *testing.T) {
	if os.Getenv("LUXO_TEST_DATABASE_URL") == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	runSparseRemoteProjectionFixture(t, sparseProjectionFixture{ownerFields: "ownerOnly: String"}, true)
}

func runSparseRemoteProjectionFixture(t *testing.T, fixture sparseProjectionFixture, narrow bool) {
	t.Helper()
	project := sparseRemoteProjectionProject(t, fixture)
	plan, err := CompileWire(project.Files)
	if err != nil {
		t.Fatal(err)
	}
	lock := lockfile.New()
	if err := lock.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	ids := lock.IDs()
	ids.ModelFields["SparseAuthor"]["name"] = 32768
	g, err := plan.NewGenerator(ids, DriverPG, "")
	if err != nil {
		t.Fatal(err)
	}
	modules := make(map[string]*GenerateResult, len(project.Files))
	for _, file := range project.Files {
		service := *project
		service.Files = []*ast.File{file}
		module, err := g.Generate(&service, "luxo", nil)
		if err != nil {
			t.Fatal(err)
		}
		modules[moduleNameFromFile(file.Name)] = module
	}
	runProjectionGatewayFixture(t, modules, nestedBareRemoteLoaderAssertions+"\nconst narrowSparseView = "+strconv.FormatBool(narrow)+"\n")
}

func TestGeneratedRemoteLoadBatchKeepsBareAndExplicitProjections(t *testing.T) {
	project := sparseRemoteProjectionProject(t, sparseProjectionFixture{readerAPIs: mixedRemoteBatchAPI})
	runProjectionFixture(t, compileEntryContracts(t, project), mixedRemoteBatchAssertions+projectionRPCServiceHelper)
}

const mixedRemoteBatchAPI = `
type SparseBatchReport { summary: SparseAuthor author: SparseAuthor }
api readSparseBatchReport(id: Int): SparseBatchReport {
  val (first, second) = await {
    SparseAuthor.load(id)
    SparseAuthor.load(id)
  }
  val summary = first ?: throw error.NotFound
  val author = second ?: throw error.NotFound
  return SparseBatchReport { summary, author }
}
`

func TestGeneratedEmbeddedNestedProjection(t *testing.T) {
	if os.Getenv("LUXO_TEST_DATABASE_URL") == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	project := sparseRemoteProjectionProject(t, sparseProjectionFixture{
		ownerFields: `
  email: String @email @mask
  label: String @transform { it.uppercase() }
  detail: String? @visible(1 == 2)
  secret: String @hidden
`,
		ownerAPIs: `
api probeSparseAuthor(id: Int): SparseAuthor? { return SparseAuthor.find(id) }
`,
		readerFields: `email: String label: String detail: String? secret: String leadId: Int`,
		readerAPIs: `
model SparseReaderPost @noTime { id: Int @id authorId: Int author: SparseAuthor? @by(authorId -> id) }
api readSparseReaderPost(id: Int): SparseReaderPost? { return SparseReaderPost.find(id) }
api readNamedSparseAuthors(name: String): [SparseAuthor] { return SparseAuthor.load(name: name) }
api readNamedSparseAuthor(id: Int, name: String): [SparseAuthor] { return SparseAuthor.load(id: id, name: name) }

fn lookupLeadName(id: Int): String {
  val author = SparseAuthor.load(id) ?: throw error.NotFound
  return author.one?.name ?: "missing"
}
api readSparseLeadName(id: Int): String { return lookupLeadName(id) }

fn verifySparseFieldsRaw(email: String, label: String, detail: String?) {
  val note = detail ?: throw error.BadRequest
  if email != "person@example.com" || label != "mixed" || note != "private" {
    throw error.BadRequest
  }
}
fn verifySparseAuthorRaw(author: SparseAuthor) {
  verifySparseFieldsRaw(author.email, author.label, author.detail)
}
api readOnlySparseRaw(id: Int): Boolean {
  val author = SparseAuthor.load(id) ?: throw error.NotFound
  verifySparseFieldsRaw(author.email, author.label, author.detail)
  return true
}
api readMixedSparseReport(id: Int): SparseReport {
  val author = SparseAuthor.load(id) ?: throw error.NotFound
  verifySparseAuthorRaw(author)
  return SparseReport { author }
}
api readBatchedSparseReport(id: Int): SparseReport {
  val (raw, output) = await {
    SparseAuthor.load(id)
    SparseAuthor.load(id)
  }
  val business = raw ?: throw error.NotFound
  verifySparseFieldsRaw(business.email, business.label, business.detail)
  val author = output ?: throw error.NotFound
  return SparseReport { author }
}
` + mixedRemoteBatchAPI,
	})
	modules := compileEntryContracts(t, project)
	entry, err := GenerateEntryFileChecked(project, "example.com/projection", EntryBackends{}.WithRPCModules(modules))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(entry), "bindEmbeddedLoaders(dlCfg, ownerApp, readerApp)") {
		t.Fatal("embedded deployment does not install the projected loaders")
	}
	_, binding, found := strings.Cut(string(entry), "\nfunc bindEmbeddedLoaders(")
	if !found {
		t.Fatal("embedded loader bindings were not generated")
	}
	binding = strings.NewReplacer("owner_luxo.", "owner.", "reader_luxo.", "reader.").Replace(binding)
	runProjectionFixture(t, modules, embeddedNestedProjectionAssertions+"\nfunc bindEmbeddedLoaders("+binding)
}

type sparseProjectionFixture struct{ ownerFields, ownerAPIs, readerFields, readerAPIs string }

func sparseRemoteProjectionProject(t *testing.T, extra sparseProjectionFixture) *semantic.Result {
	t.Helper()
	project := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/owner/model.luxo", `
model SparseAuthor @noTime {
  id: Int @id
  name: String
  leadId: Int @internal
  one: SparseAuthor? @by(leadId -> id)
  two: SparseAuthor? @by(id -> id)
  three: SparseAuthor? @by(id -> id)
`+extra.ownerFields+`
}
`+extra.ownerAPIs),
		parseStreamEnumSource(t, "origin/reader/model.luxo", `
extend SparseAuthor {
  id: Int
  name: String
  one: SparseAuthor? @by(leadId -> id)
  two: SparseAuthor? @by(id -> id)
  three: SparseAuthor? @by(id -> id)
`+extra.readerFields+`
}
type SparseReport { author: SparseAuthor }
api readSparseReport(id: Int): SparseReport {
  val author = SparseAuthor.load(id) ?: throw error.NotFound
  return SparseReport { author }
}
`+extra.readerAPIs),
	})
	if len(project.Errors) != 0 {
		t.Fatal(project.Errors)
	}
	return project
}

func runProjectionGatewayFixture(t *testing.T, modules map[string]*GenerateResult, source string) {
	t.Helper()
	var assertions strings.Builder
	assertions.WriteString(source)
	assertions.WriteString(projectionRPCServiceHelper)
	writeGatewayProxy(&assertions)
	runProjectionFixture(t, modules, assertions.String())
}

func runProjectionFixture(t *testing.T, modules map[string]*GenerateResult, assertions string) {
	t.Helper()
	dir := newGeneratedFixtureDir(t)
	for module, output := range modules {
		for name, source := range output.Files {
			writeStatelessFixtureFile(t, dir, filepath.Join(module, name), source)
		}
	}
	modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
	writeProtocolFixtureFiles(t, dir, "package generated\n", strings.ReplaceAll(assertions, "FIXTURE_PATH", modulePath))
	command := generatedCompilationCommand(dir, []string{"."}, false)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated projection failed: %v\n%s", err, output)
	} else if testing.Verbose() {
		t.Logf("%s", output)
	}
}

const bareCrossModuleProjectionAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	empty "FIXTURE_PATH/empty"
	key "FIXTURE_PATH/keyonly"
	owner "FIXTURE_PATH/owner"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

type projectionResolver struct{}

func (projectionResolver) ReadEmptyPost(context.Context) (empty.EmptyPost, error) {
	return empty.EmptyPost{Id: 1, AuthorId: 7, Author: &empty.Author{Id: 7}}, nil
}

func (projectionResolver) ReadKeyPost(context.Context) (key.KeyPost, error) {
	return key.KeyPost{Id: 1, AuthorId: 7, Author: &key.Author{Id: 7}}, nil
}

func TestBareCrossModuleProjection(t *testing.T) {
	for _, sample := range []struct {
		name, endpoint string
		registerSchema func(*schema.Schema) error
		registerHandlers func(*api.Router) error
	}{
		{"empty", "readEmptyPost", empty.RegisterSchema, func(router *api.Router) error {
			return empty.RegisterHandlers(router, &empty.App{Resolver: projectionResolver{}})
		}},
		{"key", "readKeyPost", key.RegisterSchema, func(router *api.Router) error {
			return key.RegisterHandlers(router, &key.App{Resolver: projectionResolver{}})
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			service := api.NewRouter()
			if err := sample.registerSchema(service.Schema); err != nil { t.Fatal(err) }
			if err := sample.registerHandlers(service); err != nil { t.Fatal(err) }
			if err := service.Prepare(); err != nil { t.Fatal(err) }
			client := startProjectionService(t, service)
			gateway := api.NewRouter()
			if err := owner.RegisterSchema(gateway.Schema); err != nil { t.Fatal(err) }
			if err := sample.registerSchema(gateway.Schema); err != nil { t.Fatal(err) }
			if gateway.Schema.Models["Author"].FieldByName("email") == nil {
				t.Fatal("test requires email in the owning schema")
			}
			if err := gateway.Registry.RegisterSchemaAPIs(gateway.Schema); err != nil { t.Fatal(err) }
			gateway.HandleForward(sample.endpoint, proxyHandler(client, gateway.Schema, sample.endpoint, nil))
			if err := gateway.Prepare(); err != nil { t.Fatal(err) }
			for _, target := range []struct { name string; router *api.Router }{{"direct", service}, {"gateway", gateway}} {
				for _, binary := range []bool{false, true} {
					for _, fields := range []string{"author", "author{id}"} {
						t.Run(fmt.Sprintf("%s/binary=%t/%s", target.name, binary, fields), func(t *testing.T) {
							assertBareProjectedAuthor(t, target.router, sample.endpoint, fields, binary)
						})
					}
				}
			}
		})
	}
}

func assertBareProjectedAuthor(t *testing.T, router *api.Router, endpoint, fields string, binary bool) {
	t.Helper()
	definition := router.Schema.APIs[endpoint]
	model := router.Schema.Models[definition.ReturnType]
	body := []byte(fmt.Sprintf("{\"$api\":%q,\"$select\":%q}", endpoint, fields))
	if binary {
		selected, err := selection.Parse(fields)
		if err != nil { t.Fatal(err) }
		mask, err := schema.SelectToFieldMask(selected, model, router.Schema)
		if err != nil { t.Fatal(err) }
		body, err = api.EncodeBinaryRequest(definition.ID, mask, nil, nil)
		if err != nil { t.Fatal(err) }
	}
	request := httptest.NewRequest(http.MethodPost, "/luvia", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if binary {
		request.Header.Set("Content-Type", "application/x-luxo")
		request.Header.Set("X-Luxo-Mode", "binary")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes())
	}
	var data []byte
	var err error
	if binary {
		data, err = schema.BinaryToJSON(nil, response.Body.Bytes(), model, router.Schema)
	} else {
		var envelope struct { Data json.RawMessage }
		err = json.Unmarshal(response.Body.Bytes(), &envelope)
		data = envelope.Data
	}
	if err != nil || string(data) != "{\"author\":{\"id\":7}}" {
		t.Fatalf("expected only the projected author key, got %s (%v)", data, err)
	}
}
`

const nestedBareRemoteLoaderAssertions = `package generated

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	owner "FIXTURE_PATH/owner"
	reader "FIXTURE_PATH/reader"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/selection"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestNestedBareThroughRemoteLoader(t *testing.T) {
	if narrowSparseView { t.Skip("uses the matching owner view") }
	provider := api.NewRouter()
	if err := owner.RegisterSchema(provider.Schema); err != nil { t.Fatal(err) }
	provider.HandleInternal("svc:batchLoad:SparseAuthor", sparseAuthorBatch)
	prepareProjectionRouter(t, provider)
	service, gateway := setupSparseRemoteProjection(t, provider)

	assertSparseRemoteProjections(t, service, gateway, []sparseRemoteProjectionCase{
		{"author{one{id},two{id},three{id}}", "{\"one\":{\"id\":7},\"two\":{\"id\":7},\"three\":{\"id\":7}}"},
		{"author{one,two,three}", "{\"one\":{\"id\":7,\"name\":\"public\"},\"two\":{\"id\":7,\"name\":\"public\"},\"three\":{\"id\":7,\"name\":\"public\"}}"},
	})
}

func setupSparseRemoteProjection(t *testing.T, provider *api.Router) (*api.Router, *api.Router) {
	t.Helper()
	providerClient := startProjectionService(t, provider)

	service := api.NewRouter()
	if err := reader.RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
	app := &reader.App{}
	app.SetLoaders(reader.NewRemoteLoaders(app, map[string]*rpc.Client{"owner": providerClient}, service.Schema, dataloader.DefaultConfig()))
	if err := reader.RegisterHandlers(service, app); err != nil { t.Fatal(err) }
	prepareProjectionRouter(t, service)
	serviceClient := startProjectionService(t, service)

	gateway := api.NewRouter()
	if err := owner.RegisterSchema(gateway.Schema); err != nil { t.Fatal(err) }
	if err := reader.RegisterSchema(gateway.Schema); err != nil { t.Fatal(err) }
	gateway.HandleForward("readSparseReport", proxyHandler(serviceClient, gateway.Schema, "readSparseReport", nil))
	prepareProjectionRouter(t, gateway)

	return service, gateway
}

type sparseRemoteProjectionCase struct { fields, author string }

func assertSparseRemoteProjections(t *testing.T, service, gateway *api.Router, cases []sparseRemoteProjectionCase) {
	t.Helper()
	for _, sample := range cases {
		for _, target := range []struct{ name string; router *api.Router }{{"direct", service}, {"gateway", gateway}} {
			for _, binary := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/binary=%t/%s", target.name, binary, sample.fields), func(t *testing.T) {
					got := readProjectionAuthor(t, target.router, "readSparseReport", sample.fields, binary)
					if got != sample.author { t.Fatalf("author = %s, want %s", got, sample.author) }
				})
			}
		}
	}
}

func sparseAuthorBatch(_ context.Context, req *api.Request) error {
	keys, err := req.ParamIntArray("keys")
	if err != nil || len(keys) != 1 || keys[0] != 7 { return fmt.Errorf("unexpected sparse author keys: %v (%v)", keys, err) }
	if len(req.WireFieldMask()) >= 64 {
		return fmt.Errorf("second hop lost its compact wire mask: %d bytes", len(req.WireFieldMask()))
	}
	child := &owner.SparseAuthor{Id: 7, Name: "public"}
	row := &owner.SparseAuthor{Id: 7, Name: "public", One: child, Two: child, Three: child}
	req.Buf.B, err = codec.AppendArrayHeader(req.Buf.B, 1)
	if err != nil { return err }
	return row.WriteLuxo(req.Buf, req.FieldMask)
}

func TestNarrowSparseProjection(t *testing.T) {
	if !narrowSparseView { t.Skip("requires a narrower consumer view") }
	db := projectionFixtureDB(t)
	const seed = "CREATE TABLE sparse_authors(id bigint PRIMARY KEY, name text NOT NULL, lead_id bigint NOT NULL, owner_only text NOT NULL);" +
		"INSERT INTO sparse_authors VALUES (7,'public',7,'owner-only')"
	if _, err := pg.Exec(t.Context(), db, seed); err != nil { t.Fatal(err) }

	provider := api.NewRouter()
	if err := owner.RegisterSchema(provider.Schema); err != nil { t.Fatal(err) }
	ownerApp := owner.NewFromDB(db)
	ownerApp.SetLoaders(owner.NewDefaultLoaders(ownerApp, dataloader.DefaultConfig()))
	if err := owner.RegisterBatchLoaders(provider, ownerApp); err != nil { t.Fatal(err) }
	const internalRoute = "svc:batchLoad:SparseAuthor"
	ownerBatch := provider.ExportHandlers()[internalRoute]
	if ownerBatch == nil { t.Fatal("missing generated owner batch handler") }
	provider.HandleInternal(internalRoute, func(ctx context.Context, req *api.Request) error {
		t.Logf("owner received %d selection bytes, %s", len(req.WireFieldMask()), selection.Format(req.Select))
		trace := &narrowProjectionTrace{}
		err := ownerBatch(lux.WithDatabaseTraceSink(ctx, trace), req)
		if err == nil && trace.selected.Load() == 0 {
			t.Error("owner batch issued no SQL SELECT")
		}
		if trace.readOwnerOnly.Load() {
			t.Error("owner batch selected the owner-only column outside the consumer view")
		}
		return err
	})
	prepareProjectionRouter(t, provider)
	service, gateway := setupSparseRemoteProjection(t, provider)
	if gateway.Schema.Models["SparseAuthor"].FieldByName("ownerOnly") == nil || service.Schema.Models["SparseAuthor"].FieldByName("ownerOnly") != nil {
		t.Fatal("test requires a strictly narrower consumer view")
	}
	assertSparseRemoteProjections(t, service, gateway, []sparseRemoteProjectionCase{
		{"author{one,two{id},three{id}}", "{\"one\":{\"id\":7,\"name\":\"public\"},\"two\":{\"id\":7},\"three\":{\"id\":7}}"},
		{"author{one,two,three}", "{\"one\":{\"id\":7,\"name\":\"public\"},\"two\":{\"id\":7,\"name\":\"public\"},\"three\":{\"id\":7,\"name\":\"public\"}}"},
	})
}

` + projectionSelectTrace + projectionEndpointFixture

const projectionSelectTrace = `
type narrowProjectionTrace struct {
	selected atomic.Int64
	readOwnerOnly atomic.Bool
}

func (*narrowProjectionTrace) DatabaseTraceDetails() bool { return true }

func (trace *narrowProjectionTrace) StartDatabaseQuery(ctx context.Context, meta lux.DatabaseTraceMeta) context.Context {
	if meta.Operation == "SELECT" {
		trace.selected.Add(1)
		if strings.Contains(meta.Statement, "owner_only") {
			trace.readOwnerOnly.Store(true)
		}
	}
	return ctx
}

func (*narrowProjectionTrace) FinishDatabaseQuery(context.Context, lux.DatabaseTraceResult) {}
func (*narrowProjectionTrace) StartDatabaseAcquire(ctx context.Context, _ lux.DatabasePoolTraceMeta) context.Context { return ctx }
func (*narrowProjectionTrace) FinishDatabaseAcquire(context.Context, error) {}

`

const projectionEndpointFixture = `
func projectionFixtureDB(t *testing.T) *pg.DB {
	t.Helper()
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	parsed, err := url.Parse(connection)
	if err != nil { t.Fatal(err) }

	admin, err := pg.NewDB(t.Context(), connection)
	if err != nil { t.Fatal(err) }
	t.Cleanup(admin.Close)

	var random [12]byte
	rand.Read(random[:])
	const prefix = "luxo_projection_fixture_"
	name := prefix + hex.EncodeToString(random[:])
	if _, err := pg.Exec(t.Context(), admin, "CREATE SCHEMA "+name); err != nil { t.Fatal(err) }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := pg.Exec(ctx, admin, "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Errorf("drop projection schema: %v", err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", name)
	parsed.RawQuery = query.Encode()
	db, err := pg.NewDB(t.Context(), parsed.String())
	if err != nil { t.Fatal(err) }
	t.Cleanup(db.Close)
	return db
}

func readProjectionAuthor(t *testing.T, router *api.Router, endpoint, fields string, binary bool) string {
	t.Helper()
	definition:=router.Schema.APIs[endpoint]
	model:=router.Schema.SelectionModel(definition.ReturnType)
	body:=[]byte(fmt.Sprintf("{\"$api\":%q,\"$select\":%q,\"id\":7}", endpoint, fields))
	if binary {
		selected,err:=selection.Parse(fields)
		if err!=nil { t.Fatal(err) }
		mask, err:=schema.SelectToFieldMask(selected,model,router.Schema)
		if err!=nil {t.Fatal(err)}
		if len(mask) >= 32 { t.Fatalf("initial binary request mask is %d bytes", len(mask)) }
		id:=definition.Params[0]
		body,err=api.EncodeBinaryRequest(definition.ID,mask,map[string]any{"id":int64(7)},[]api.ParamMeta{{Name:id.Name,Type:"Int",FieldID:id.ID}})
		if err!=nil {t.Fatal(err)}
	}
	request:=httptest.NewRequest(http.MethodPost,"/luvia",bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if binary {
		request.Header.Set("Content-Type","application/x-luxo")
		request.Header.Set("X-Luxo-Mode","binary")
	}
	response:=httptest.NewRecorder()
	router.ServeHTTP(response,request)
	if response.Code!=http.StatusOK {
		if binary {
			failure, err := api.DecodeBinaryError(response.Body.Bytes(), 0)
			t.Fatalf("HTTP %d, %v, decode error %v", response.Code, failure, err)
		}
		t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes())
	}
	var data []byte
	if binary {
		var err error
		payload := response.Body.Bytes()
		if definition.ReturnNullable {
			present, n := codec.ReadNullable(payload, 0)
			if !present || n <= 0 { t.Fatalf("expected a present %s in %s", model.Name, endpoint) }
			payload = payload[n:]
		}
		data, err = schema.BinaryToJSON(nil, payload, model, router.Schema)
		if err!=nil {t.Fatal(err)}
	}else{
		var envelope struct{Data json.RawMessage}
		if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil {t.Fatal(err)}
		data=envelope.Data
	}
	var report struct{Author json.RawMessage}
	if err:=json.Unmarshal(data,&report);err!=nil {t.Fatal(err)}
	return string(report.Author)
}

func prepareProjectionRouter(t *testing.T, router *api.Router) {
	t.Helper()
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }
}

`

const projectionRPCServiceHelper = `
func startProjectionService(t *testing.T, router *api.Router) *rpc.Client {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	server := rpc.NewServer(router)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	client := rpc.NewClient(listener.Addr().String(), router.Schema)
	t.Cleanup(func() {
		client.Close()
		server.Close()
		if err := <-done; err != nil { t.Error(err) }
	})
	return client
}
`

const mixedRemoteBatchAssertions = `package generated

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	owner "FIXTURE_PATH/owner"
	reader "FIXTURE_PATH/reader"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/rpc"
)

func TestMixedRemoteBatch(t *testing.T) {
	provider := api.NewRouter()
	if err := owner.RegisterSchema(provider.Schema); err != nil { t.Fatal(err) }
	if err := provider.Registry.RegisterSchemaAPIs(provider.Schema); err != nil { t.Fatal(err) }
	var calls atomic.Int64
	provider.HandleInternal("svc:batchLoad:SparseAuthor", func(_ context.Context, req *api.Request) error {
		calls.Add(1)
		keys, err := req.ParamIntArray("keys")
		if err != nil || len(keys) != 1 || keys[0] != 7 { return fmt.Errorf("unexpected keys %v: %v", keys, err) }
		req.Buf.B, err = codec.AppendArrayHeader(req.Buf.B, 1)
		if err != nil { return err }
		row := &owner.SparseAuthor{Id: 7, Name: "public", One: &owner.SparseAuthor{Id: 9, Name: "child"}}
		return row.WriteLuxo(req.Buf, req.FieldMask)
	})
	if err := provider.Prepare(); err != nil { t.Fatal(err) }
	client := startProjectionService(t, provider)

	service := api.NewRouter()
	if err := owner.RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
	if err := reader.RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
	app := &reader.App{}
	cfg := dataloader.DefaultConfig()
	cfg.Wait = 30 * time.Millisecond
	app.SetLoaders(reader.NewRemoteLoaders(app, map[string]*rpc.Client{"owner": client}, service.Schema, cfg))
	if err := reader.RegisterHandlers(service, app); err != nil { t.Fatal(err) }
	if err := service.Prepare(); err != nil { t.Fatal(err) }

	request := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader("{\"$api\":\"readSparseBatchReport\",\"$select\":\"summary,author{one{id}}\",\"id\":7}"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeHTTP(response, request)
	if response.Code != http.StatusOK { t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes()) }
	var envelope struct { Data json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
	want := "{\"summary\":{\"id\":7,\"name\":\"public\"},\"author\":{\"one\":{\"id\":9}}}"
	if got := string(envelope.Data); got != want || calls.Load() != 1 {
		t.Fatalf("want %s from one batch, got %s from %d", want, got, calls.Load())
	}
}
`

const embeddedNestedProjectionAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	owner "FIXTURE_PATH/owner"
	reader "FIXTURE_PATH/reader"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestEmbeddedNestedProjection(t *testing.T) {
	db, err := pg.NewDB(t.Context(), os.Getenv("LUXO_TEST_DATABASE_URL"))
	if err != nil { t.Fatal(err) }
	t.Cleanup(db.Close)
	const seed = "CREATE TABLE sparse_authors(id bigint PRIMARY KEY, name text NOT NULL, lead_id bigint NOT NULL, email text NOT NULL DEFAULT 'person@example.com', label text NOT NULL DEFAULT 'mixed', detail text DEFAULT 'private', secret text NOT NULL DEFAULT 'owner-only');" +
		"CREATE TABLE sparse_reader_posts(id bigint PRIMARY KEY, author_id bigint NOT NULL);" +
		"INSERT INTO sparse_authors(id,name,lead_id) VALUES (7, 'public',7), (9, 'public',9); INSERT INTO sparse_reader_posts VALUES (1,7)"
	if _, err := pg.Exec(t.Context(), db, seed); err != nil {
		t.Fatal(err)
	}
	ownerApp, readerApp := owner.NewFromDB(db), reader.NewFromDB(db)
	loaderConfig := dataloader.DefaultConfig()
	loaderConfig.Wait = 30 * time.Millisecond
	if err := bindEmbeddedLoaders(loaderConfig, ownerApp, readerApp); err != nil { t.Fatal(err) }
	router := embeddedProjectionRouter(t, ownerApp, readerApp)
	for _, sample := range []struct { name, endpoint, fields, data string; id int }{
		{"owner", "probeSparseAuthor", "one{id}", "{\"one\":{\"id\":7}}", 7},
		{"owner output policies", "probeSparseAuthor", "email,label,detail", "{\"email\":\"p*****@example.com\",\"label\":\"MIXED\"}", 7},
		{"projected scalars", "readSparseReport", "author{id,name}", "{\"author\":{\"id\":7,\"name\":\"public\"}}", 7},
		{"projected explicit relation", "readSparseReport", "author{one{id}}", "{\"author\":{\"one\":{\"id\":7}}}", 7},
		{"projected bare relation", "readSparseReport", "author{one}", "{\"author\":{\"one\":{\"id\":7,\"name\":\"public\",\"email\":\"p*****@example.com\",\"label\":\"MIXED\"}}}", 7},
		{"scalar business read", "readMixedSparseReport", "author{id,email,label,detail}", "{\"author\":{\"id\":7,\"email\":\"p*****@example.com\",\"label\":\"MIXED\"}}", 7},
		{"mixed business read", "readMixedSparseReport", "author{one,email,label,detail}", "{\"author\":{\"one\":{\"id\":7,\"name\":\"public\",\"email\":\"p*****@example.com\",\"label\":\"MIXED\"},\"email\":\"p*****@example.com\",\"label\":\"MIXED\"}}", 7},
		{"projected relation loader", "readSparseReaderPost", "author{one{id}}", "{\"author\":{\"one\":{\"id\":7}}}", 1},
	} {
		t.Run(sample.name, func(t *testing.T) {
			assertEmbeddedProjection(t, router, sample.endpoint, sample.fields, sample.data, sample.id)
		})
	}
	t.Run("local helper keeps its own relation selection", func(t *testing.T) {
		response := embeddedProjectionRequest(t.Context(), router, "{\"$api\":\"readSparseLeadName\",\"id\":7}")
		assertEmbeddedData(t, response, "\"public\"")
	})
	t.Run("private declarations stay outside the response", func(t *testing.T) {
		for _, field := range []string{"leadId", "secret"} {
			response := embeddedProjectionResponse(router, "readSparseReport", "author{one{"+field+"}}", 7)
			if response.Code != http.StatusBadRequest { t.Fatalf("%s was selectable: HTTP %d %s", field, response.Code, response.Body.Bytes()) }
		}
	})
	t.Run("scalar reader uses one query and sees original values", func(t *testing.T) {
		trace := &embeddedProjectionTrace{}
		response := embeddedProjectionRequest(lux.WithDatabaseTraceSink(t.Context(), trace), router, "{\"$api\":\"readOnlySparseRaw\",\"id\":7}")
		assertEmbeddedData(t, response, "true")
		if got := trace.selects.Load(); got != 1 { t.Fatalf("expected a single direct scalar query, got %d", got) }
	})
	t.Run("binary row and column output", func(t *testing.T) {
		row := embeddedProjectionBinary(t, router, "readMixedSparseReport", "author{one{id},email,label,detail}", map[string]any{"id": int64(7)})
		dec := codec.NewDecoder(row)
		var result reader.SparseReport
		result.ReadLuxo(dec)
		if err := dec.Finish(); err != nil { t.Fatal(err) }
		if result.Author == nil || result.Author.One == nil || result.Author.One.Id != 7 ||
			result.Author.Email != "p*****@example.com" || result.Author.Label != "MIXED" || result.Author.Detail != nil {
			t.Fatalf("row output violated owner policy: %+v", result.Author)
		}
		columns := embeddedProjectionBinary(t, router, "readNamedSparseAuthors", "one{id},email,label,detail", map[string]any{"name": "public"})
		items, err := reader.ReadColumnarSparseAuthor(columns)
		if err != nil || len(items) != 2 { t.Fatalf("column rows %v: %v", items, err) }
		for _, item := range items {
			if item.One == nil || item.Email != "p*****@example.com" || item.Label != "MIXED" || item.Detail != nil {
				t.Fatalf("column output violated owner policy: %+v", item)
			}
		}
	})
	t.Run("same key in mixed batch", func(t *testing.T) {
		trace := &embeddedProjectionTrace{}
		response := embeddedProjectionRequest(lux.WithDatabaseTraceSink(t.Context(), trace), router, "{\"$api\":\"readBatchedSparseReport\",\"$select\":\"author{one{id},email,label,detail}\",\"id\":7}")
		assertEmbeddedData(t, response, "{\"author\":{\"one\":{\"id\":7},\"email\":\"p*****@example.com\",\"label\":\"MIXED\"}}")
		if got := trace.selects.Load(); got != 2 { t.Fatalf("same key must use two queries, one per selected model level, got %d", got) }
	})
	t.Run("same key with a bare and an explicit projection", func(t *testing.T) {
		trace := &embeddedProjectionTrace{}
		response := embeddedProjectionRequest(lux.WithDatabaseTraceSink(t.Context(), trace), router, "{\"$api\":\"readSparseBatchReport\",\"$select\":\"summary,author{one{id}}\",\"id\":7}")
		assertEmbeddedData(t, response, "{\"summary\":{\"id\":7,\"name\":\"public\",\"email\":\"p*****@example.com\",\"label\":\"MIXED\"},\"author\":{\"one\":{\"id\":7}}}")
		if got := trace.selects.Load(); got != 2 { t.Fatalf("expected one batch and one relation query, got %d", got) }
	})

	t.Run("named loader", func(t *testing.T) {
		trace := &embeddedProjectionTrace{}
		response := embeddedProjectionRequest(lux.WithDatabaseTraceSink(t.Context(), trace), router, "{\"$api\":\"readNamedSparseAuthors\",\"$select\":\"one{id},email,label,detail\",\"name\":\"public\"}")
		if response.Code != http.StatusOK { t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes()) }
		var envelope struct { Data []struct {
			One *struct{ Id int }
			Email string
			Label string
			Detail json.RawMessage
		} }
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
		seen := make(map[int]bool)
		for _, row := range envelope.Data {
			if row.One != nil { seen[row.One.Id] = true }
			if row.Email != "p*****@example.com" || row.Label != "MIXED" || len(row.Detail) != 0 {
				t.Fatalf("column output violated owner policy: %+v", row)
			}
		}
		if len(envelope.Data) != 2 || !seen[7] || !seen[9] || trace.selects.Load() != 2 {
			t.Fatalf("expected two rows in two queries, got %s with %d queries", response.Body.Bytes(), trace.selects.Load())
		}
	})
	t.Run("composite named loader", func(t *testing.T) {
		response := embeddedProjectionRequest(t.Context(), router, "{\"$api\":\"readNamedSparseAuthor\",\"$select\":\"one{id}\",\"id\":7,\"name\":\"public\"}")
		assertEmbeddedData(t, response, "[{\"one\":{\"id\":7}}]")
	})
	t.Run("owner relation depth limit", func(t *testing.T) {
		fields := "author{" + strings.Repeat("one{", 5) + "one" + strings.Repeat("}", 6)
		response := embeddedProjectionResponse(router, "readSparseReport", fields, 7)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "RelationDepthExceeded") {
			t.Fatalf("expected the owner depth error, got HTTP %d %s", response.Code, response.Body.Bytes())
		}
	})
	t.Run("reader transaction", func(t *testing.T) {
		rollback := errors.New("fixture rollback")
		err := readerApp.Tx(t.Context(), func(tx *reader.App) error {
			if _, err := pg.Exec(t.Context(), tx.DB, "INSERT INTO sparse_authors(id,name,lead_id) VALUES (8, 'uncommitted',8)"); err != nil { return err }
			assertEmbeddedProjection(t, embeddedProjectionRouter(t, ownerApp, tx), "readSparseReport", "author{one{id,name}}", "{\"author\":{\"one\":{\"id\":8,\"name\":\"uncommitted\"}}}", 8)
			return rollback
		})
		if err != rollback { t.Fatalf("expected rollback, got %v", err) }
		response := embeddedProjectionResponse(router, "probeSparseAuthor", "name", 8)
		if response.Code != http.StatusNotFound { t.Fatalf("rolled-back row: HTTP %d %s", response.Code, response.Body.Bytes()) }
	})
}

func embeddedProjectionRouter(t *testing.T, ownerApp *owner.App, readerApp *reader.App) *api.Router {
	t.Helper()
	router := api.NewRouter()
	if err := owner.RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := reader.RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := owner.RegisterHandlers(router, ownerApp); err != nil { t.Fatal(err) }
	if err := reader.RegisterHandlers(router, readerApp); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }
	return router
}

func assertEmbeddedProjection(t *testing.T, router *api.Router, endpoint, fields, data string, id int) {
	t.Helper()
	assertEmbeddedData(t, embeddedProjectionResponse(router, endpoint, fields, id), data)
}

func assertEmbeddedData(t *testing.T, response *httptest.ResponseRecorder, data string) {
	t.Helper()
	if response.Code != http.StatusOK { t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes()) }
	var envelope struct { Data json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
	if got := string(envelope.Data); got != data { t.Fatalf("HTTP 200 data = %s, want %s", got, data) }
}

func embeddedProjectionResponse(router *api.Router, endpoint, fields string, id int) *httptest.ResponseRecorder {
	body := fmt.Sprintf("{\"$api\":%q,\"$select\":%q,\"id\":%d}", endpoint, fields, id)
	return embeddedProjectionRequest(context.Background(), router, body)
}

func embeddedProjectionBinary(t *testing.T, router *api.Router, endpoint, fields string, args map[string]any) []byte {
	t.Helper()
	definition := router.Schema.APIs[endpoint]
	model := router.Schema.SelectionModel(definition.ReturnType)
	selected, err := selection.Parse(fields)
	if err != nil { t.Fatal(err) }
	mask, err := schema.SelectToFieldMask(selected, model, router.Schema)
	if err != nil { t.Fatal(err) }
	body, err := api.EncodeBinaryRequest(definition.ID, mask, args, router.Registry.ParamOrder(endpoint))
	if err != nil { t.Fatal(err) }
	request := httptest.NewRequest(http.MethodPost, "/luvia", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/x-luxo")
	request.Header.Set("X-Luxo-Mode", "binary")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK { t.Fatalf("HTTP %d: %s", response.Code, response.Body.Bytes()) }
	return response.Body.Bytes()
}

func embeddedProjectionRequest(ctx context.Context, router *api.Router, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

type embeddedProjectionTrace struct { selects atomic.Int64 }
func (*embeddedProjectionTrace) DatabaseTraceDetails() bool { return false }
func (trace *embeddedProjectionTrace) StartDatabaseQuery(ctx context.Context, query lux.DatabaseTraceMeta) context.Context {
	if query.Operation == "SELECT" { trace.selects.Add(1) }
	return ctx
}
func (*embeddedProjectionTrace) FinishDatabaseQuery(context.Context, lux.DatabaseTraceResult) {}
func (*embeddedProjectionTrace) StartDatabaseAcquire(ctx context.Context, _ lux.DatabasePoolTraceMeta) context.Context { return ctx }
func (*embeddedProjectionTrace) FinishDatabaseAcquire(context.Context, error) {}
`

const sparseBareGatewayAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func newSparseBareRouter(t *testing.T, handler api.HandlerFunc) *api.Router {
	t.Helper()
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	registerSparseBareAddon(t, router)
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil { t.Fatal(err) }
	router.Handle("readWide", handler)
	router.HandleInternal(sparseBareAddon, sparseBareAddonHandler)
	if err := router.Prepare(); err != nil { t.Fatal(err) }
	return router
}

const sparseBareAddon = "svc:resolve:WideChild:parentId"

func registerSparseBareAddon(t *testing.T, router *api.Router) {
	t.Helper()
	err := router.Schema.RegisterAPI(&schema.API{
		ID: 99, Name: sparseBareAddon, Module: "addon", Internal: true, ReturnType: "WideChild", ReturnList: true,
		RPCSignature: "0123456789abcdef0123456789abcdef",
		Params: []schema.Param{{ID: 1, Name: "keys", Type: schema.FieldInt, IsList: true}, {ID: 2, Name: "shape", Type: schema.FieldInt}},
	})
	if err != nil { t.Fatal(err) }
}

func sparseBareAddonHandler(_ context.Context, req *api.Request) error {
	keys, err := req.ParamIntArray("keys")
	if err != nil || len(keys) != 1 || keys[0] != 1 { return fmt.Errorf("unexpected addon keys: %v, %v", keys, err) }
	shape, err := req.ParamInt("shape")
	if err != nil || shape != 2 { return fmt.Errorf("unexpected addon shape: %d, %v", shape, err) }
	selectionText, wireSize := selection.Format(req.Select), len(req.WireFieldMask())
	if selectionText == "id" {
		if wireSize != 2 { return fmt.Errorf("addon explicit projection was expanded to %d bytes", wireSize) }
	} else if selectionText != "id,name" || sparseFieldIDs && (wireSize <= 4096 || wireSize > 8192) || !sparseFieldIDs && wireSize != 2 {
		return fmt.Errorf("addon got the wrong standalone projection: %s, %d bytes", selectionText, wireSize)
	}
	child := api.GetBuf()
	defer api.PutBuf(child)
	if err := (&WideChild{Id: 8, Name: "addon", Secret: "private"}).WriteLuxo(child, req.FieldMask); err != nil { return err }
	req.Buf.B, err = codec.AppendArrayHeader(req.Buf.B, 1)
	if err != nil { return err }
	req.Buf.B = codec.AppendBytes(codec.AppendPresent(req.Buf.B), child.B)
	return nil
}

func TestSparseBareRelationsThroughGateway(t *testing.T) {
	backend := newSparseBareRouter(t, func(_ context.Context, req *api.Request) error {
		if !sparseFieldIDs && selection.Format(req.Select) == "id" {
			return (&WideParent{Id: 1}).WriteLuxo(req.Buf, req.FieldMask)
		}
		if len(req.WireFieldMask()) != 2 {
			return fmt.Errorf("expected the two-byte wire selection, got %d bytes", len(req.WireFieldMask()))
		}
		if len(req.FieldMask) <= 10*1024 || (len(req.Select) != 3 && len(req.Select) != 4) {
			return fmt.Errorf("missing effective selection: %d bytes, %s", len(req.FieldMask), selection.Format(req.Select))
		}
		for _, field := range req.Select {
			if field.Name == "id" { continue }
			if selection.Format(field.Children) != "id,name" {
				return fmt.Errorf("unexpected projection on %s: %s", field.Name, selection.Format(field.Children))
			}
		}
		child := &WideChild{Id: 7, Name: "public", Secret: "private"}
		return (&WideParent{Id: 1, ChildId: 7, One: child, Two: child, Three: child}).WriteLuxo(req.Buf, req.FieldMask)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	server := rpc.NewServer(backend)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	client := rpc.NewClient(listener.Addr().String(), backend.Schema)
	t.Cleanup(func() { client.Close(); server.Close(); if err := <-done; err != nil { t.Error(err) } })
	gateway := api.NewRouter()
	if err := RegisterSchema(gateway.Schema); err != nil { t.Fatal(err) }
	registerSparseBareAddon(t, gateway)
	if err := gateway.Schema.RegisterModelExtension(&schema.Model{Name:"WideParent", Fields: []schema.Field{
		{ID:6, Name:"addon", Type:schema.FieldModel, TypeName:"WideChild", Relation:true, Nullable:true, Module:"addon", ForeignKey:"parentId"},
	}}); err != nil { t.Fatal(err) }
	if err := gateway.Registry.RegisterSchemaAPIs(gateway.Schema); err != nil { t.Fatal(err) }
	gateway.HandleForward("readWide", proxyHandler(client, gateway.Schema, "readWide", map[string]*rpc.Client{"addon":client}))
	if err := gateway.Prepare(); err != nil { t.Fatal(err) }
	if !sparseFieldIDs {
		// A longer encoding of the root bitmap length can equal or exceed
		// the new child node's size. The add-on must still get both fields.
		for _, mask := range [][]byte{{1,33}, {129,128,128,128,0,33}, {129,128,128,128,128,0,33}} {
			body, err := api.EncodeBinaryRequest(gateway.Schema.APIs["readWide"].ID, mask, nil, nil)
			if err != nil { t.Fatal(err) }
			req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/x-luxo")
			req.Header.Set("X-Luxo-Mode", "binary")
			res := httptest.NewRecorder()
			gateway.ServeHTTP(res, req)
			if res.Code != 200 { t.Fatalf("compact extension mask %x: HTTP %d: %s", mask, res.Code, res.Body.Bytes()) }
			decoded, err := schema.BinaryToJSON(nil, res.Body.Bytes(), gateway.Schema.Models["WideParent"], gateway.Schema)
			if err != nil || string(decoded) != "{\"id\":1,\"addon\":{\"id\":8,\"name\":\"addon\"}}" {
				t.Fatalf("compact extension mask %x: %s, %v", mask, decoded, err)
			}
		}
		return
	}

	for _, binaryMode := range []bool{false, true} {
		for _, target := range []struct{name string; router *api.Router; addon string}{
			{"direct",backend,""},{"gateway",gateway,""},{"gateway/addon",gateway,"addon"},{"gateway/explicitAddon",gateway,"addon{id}"},
		} {
			t.Run(fmt.Sprintf("%s/binary=%t", target.name, binaryMode), func(t *testing.T) {
				fields := "one,two,three"
				if target.addon != "" { fields += ","+target.addon }
				model := target.router.Schema.Models["WideParent"]
				selected, err := selection.Parse(fields)
				if err != nil { t.Fatal(err) }
				mask, err := schema.SelectToFieldMask(selected, model, target.router.Schema)
				if err != nil || len(mask) >= 16 { t.Fatalf("original mask: %x, %v", mask, err) }
				binary, err := api.EncodeBinaryRequest(target.router.Schema.APIs["readWide"].ID, mask, nil, nil)
				if err != nil { t.Fatal(err) }
				payload := []byte("{\"$api\":\"readWide\",\"$select\":\""+fields+"\"}")
				if binaryMode { payload = binary }
				req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				if binaryMode { req.Header.Set("Content-Type", "application/x-luxo"); req.Header.Set("X-Luxo-Mode", "binary") }
				res := httptest.NewRecorder()
				target.router.ServeHTTP(res, req)
				if res.Code != 200 { t.Fatalf("HTTP %d: %s", res.Code, res.Body.Bytes()) }
				var result []byte
				if binaryMode {
					result, err = schema.BinaryToJSON(nil, res.Body.Bytes(), model, target.router.Schema)
				} else {
					var envelope struct{ Data json.RawMessage }
					err = json.Unmarshal(res.Body.Bytes(), &envelope)
					result = envelope.Data
				}
				want := "{\"one\":{\"id\":7,\"name\":\"public\"},\"two\":{\"id\":7,\"name\":\"public\"},\"three\":{\"id\":7,\"name\":\"public\"}"
				if target.addon == "addon" { want += ",\"addon\":{\"id\":8,\"name\":\"addon\"}" }
				if target.addon == "addon{id}" { want += ",\"addon\":{\"id\":8}" }
				want += "}"
				if err != nil || string(result) != want { t.Fatalf("response %s, err %v", result, err) }
			})
		}
	}
}
`

func TestGeneratedResolverRegistrationUsesStableParameters(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"svc:resolve:Post:userId": 42},
		APIParams: map[string]map[string]int{"svc:resolve:Post:userId": {"keys": 7, "shape": 11}},
	}})
	var source strings.Builder
	source.WriteString(`package generated
import("context";"github.com/light-speak/luxo/pkg/lux/api")
type App struct{}
func handleResolvePostByUserId(*App)api.HandlerFunc{return func(context.Context,*api.Request)error{return nil}}
`)
	g.registerResolveEndpoints(&source, []resolveEndpoint{{modelName: "Post", fkField: "userId", svcName: "svc:resolve:Post:userId", keyType: "Int"}})
	runGeneratedProtocolPackage(t, source.String(), `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/schema")
func TestResolverRegistration(t *testing.T){
 router:=api.NewRouter()
 if err:=router.Schema.RegisterModel(&schema.Model{Name:"Post",Fields:[]schema.Field{{ID:1,Name:"id",Type:schema.FieldInt,PrimaryKey:true}}});err!=nil{t.Fatal(err)}
 if err:=router.Schema.RegisterAPI(&schema.API{ID:42,Name:"svc:resolve:Post:userId",Module:"post",Internal:true,ReturnType:"Post",ReturnList:true,Params:[]schema.Param{{ID:7,Name:"keys",Type:schema.FieldInt,IsList:true},{ID:11,Name:"shape",Type:schema.FieldInt}}});err!=nil{t.Fatal(err)}
 if err:=router.Registry.RegisterSchemaAPIs(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterFederationResolvers(router,&App{});err!=nil{t.Fatal("resolver registration contradicts stable schema",err)}
 params:=router.Registry.ParamOrder("svc:resolve:Post:userId")
 if len(params)!=2||params[0].FieldID!=7||params[1].FieldID!=11{t.Fatal("stable resolver parameters changed",params)}
}
`)
}

func TestResolverAliasesShareOneEndpoint(t *testing.T) {
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
	}}
	result := &semantic.Result{Files: []*ast.File{{Name: "origin/post.luxo", Models: []*ast.ModelDecl{post}, Extends: []*ast.ExtendDecl{
		{Name: "User", Fields: []*ast.FieldDecl{{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}}}},
		{Name: "User", Fields: []*ast.FieldDecl{{Name: "primaryPost", Type: &ast.TypeRef{Name: "Post", Nullable: true}}}},
	}}}}
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"svc:resolve:Post:userId": 17}, ModelFields: map[string]map[string]int{"User": {"posts": 2, "primaryPost": 3}}}})
	var source strings.Builder
	g.generateFederationResolvers(&source, result, []*ast.ModelDecl{post}, nil)
	if count := strings.Count(source.String(), "func handleResolvePostByUserId("); count != 1 {
		t.Fatalf("duplicate resolver definitions: %d", count)
	}
	if !strings.Contains(source.String(), `req.ParamInt("shape")`) {
		t.Fatal("missing explicit result shape")
	}
	apis := g.collectSchemaAPIs(result, nil)
	count := 0
	for _, api := range apis {
		if api.name != "svc:resolve:Post:userId" {
			continue
		}
		count++
		if len(api.params) != 2 || api.params[1].Name != "shape" {
			t.Fatal("schema omitted resolver shape parameter")
		}
	}
	if count != 1 {
		t.Fatalf("duplicate resolver schema APIs: %d", count)
	}
	registered := string(g.generateSchemaFile(result, "generated", nil))
	for _, name := range []string{"posts", "primaryPost"} {
		if !strings.Contains(registered, `Name: "`+name+`"`) {
			t.Fatalf("schema lost resolver alias %s", name)
		}
	}
	if strings.Count(registered, `ForeignKey: "userId"`) != 2 {
		t.Fatal("schema alias points at a different resolver endpoint")
	}
}

func TestGeneratedResolverCanonicalGroups(t *testing.T) {
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "amount", Type: &ast.TypeRef{Name: "Float"}},
	}}
	g := generatorWithModelFieldIDs(map[string]map[string]int{"Post": {"id": 1, "userId": 2, "amount": 3}})
	var source strings.Builder
	source.WriteString("package generated\nimport (\"fmt\"; \"github.com/light-speak/luxo/pkg/lux/api\"; \"github.com/light-speak/luxo/pkg/lux/codec\")\n")
	generateModel(&source, post, nil)
	g.generateWriteLuxo(&source, post, nil)
	g.generateWriteColumnar(&source, post, nil)
	g.generateReadLuxo(&source, post, nil)
	g.generateReadColumnar(&source, post, nil)
	generateResolveGroupWriter(&source, resolveEndpoint{modelName: "Post", fkField: "userId", keyGoType: "int64"})
	runGeneratedProtocolPackage(t, source.String(), resolverGroupAssertions)
}

func TestResolverEndpointCollectionScope(t *testing.T) {
	g := defaultGenerator()
	if got := g.collectResolveEndpoints(&semantic.Result{}, nil, nil); len(got) != 0 {
		t.Fatal("empty module generated endpoints")
	}
	post := &ast.ModelDecl{Name: "Post"}
	result := &semantic.Result{Files: []*ast.File{
		{Name: "post.luxo", Extends: []*ast.ExtendDecl{{Name: "Post"}}},
		{Name: "user.luxo", Extends: []*ast.ExtendDecl{{Name: "User", Fields: []*ast.FieldDecl{{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}}}}}},
	}}
	if got := g.collectResolveEndpoints(result, []*ast.ModelDecl{post}, nil); len(got) != 0 {
		t.Fatal("included owned extension or another service")
	}
}

func TestGeneratedResolverNullableForeignKey(t *testing.T) {
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int", Nullable: true}},
	}}
	g := generatorWithModelFieldIDs(map[string]map[string]int{"Post": {"id": 1, "userId": 2}})
	var source strings.Builder
	source.WriteString("package generated\nimport (\"fmt\"; \"github.com/light-speak/luxo/pkg/lux/api\"; \"github.com/light-speak/luxo/pkg/lux/codec\")\n")
	generateModel(&source, post, nil)
	g.generateWriteLuxo(&source, post, nil)
	g.generateWriteColumnar(&source, post, nil)
	g.generateReadLuxo(&source, post, nil)
	g.generateReadColumnar(&source, post, nil)
	generateResolveGroupWriter(&source, resolveEndpoint{modelName: "Post", fkField: "userId", keyGoType: "int64", fkNullable: true})
	runGeneratedProtocolPackage(t, source.String(), `package generated
import (
"github.com/light-speak/luxo/internal/testutil"
"testing"; "github.com/light-speak/luxo/pkg/lux/api"; "github.com/light-speak/luxo/pkg/lux/codec"; "github.com/light-speak/luxo/pkg/lux/luvia")
func TestNullableForeignKey(t *testing.T) {
	key:=int64(9)
	req:=&api.Request{Buf:&api.ResponseBuf{},FieldMask:testutil.Bytes(t)(codec.AppendSelectionMask(nil,testutil.Bytes(t)(codec.FieldMaskSet(nil,1)),nil))}
	rows:=[]*Post{{Id:1},{Id:2,UserId:&key}}
	if err:=writeResolvePostByUserIdGroups(req,[]int64{9,0},rows,1); err!=nil { t.Fatal(err) }
	groups:=luvia.ParseGroupedResponse(req.Buf.B,false)
	if len(groups)!=2 { t.Fatal("invalid groups") }
	for i,group:=range groups {
		body,n:=codec.ReadBytes(group,0)
		if n!=len(group) { t.Fatal("invalid length") }
		items,err:=ReadColumnarPost(body)
		if err!=nil || len(items)!=1-i { t.Fatalf("null foreign key became a zero key: %v",err) }
		if i==0 && (items[0].Id!=2 || items[0].UserId!=nil) { t.Fatal("projection or row changed") }
	}
}
`)
}

const resolverGroupAssertions = `package generated
import (
"github.com/light-speak/luxo/internal/testutil"

    "bytes"
    "math"
    "testing"
    "github.com/light-speak/luxo/pkg/lux/api"
    "github.com/light-speak/luxo/pkg/lux/codec"
    "github.com/light-speak/luxo/pkg/lux/luvia"
)
func TestCanonicalGroups(t *testing.T) {
    for shape := int64(0); shape < 4; shape++ {
        for _, count := range []int{0,1,2} {
            rows := make([]*Post,count)
            for i := range rows { rows[i] = &Post{Id: math.MaxInt64-int64(i), UserId: math.MinInt64, Amount: -0.5} }
            req := &api.Request{Buf: &api.ResponseBuf{B: []byte{0x77}}, FieldMask: testutil.Bytes(t)(codec.AppendSelectionMask(nil, testutil.Bytes(t)(codec.FieldMaskSet(nil, 1)), nil))}
            err := writeResolvePostByUserIdGroups(req, []int64{math.MinInt64,math.MinInt64}, rows, shape)
            invalid := shape&1 == 0 && (count > 1 || count == 0 && shape&2 == 0)
            if invalid {
                if err == nil || !bytes.Equal(req.Buf.B, []byte{0x77}) { t.Fatal("invalid single relation published bytes") }
                continue
            }
            if err != nil { t.Fatal(err) }
            values := luvia.ParseGroupedResponse(req.Buf.B[1:], shape&2 != 0)
            if len(values) != 2 { t.Fatal("request key order/count changed") }
            for _, value := range values {
                dec := codec.NewDecoder(value)
                if shape&2 != 0 && !dec.ReadBool() {
                    if count != 0 || shape&1 != 0 || dec.Finish()!=nil { t.Fatal("unexpected null") }
                    continue
                }
                body := dec.ReadBytes()
                if dec.Finish()!=nil { t.Fatal("bad field envelope") }
                if shape&1 != 0 {
                    result, err := ReadColumnarPost(body)
                    if err != nil || len(result)!=count { t.Fatalf("bad columnar: %v",err) }
                    for i, post := range result { if post.Id != rows[i].Id || post.UserId != 0 { t.Fatal("precision or projection changed") } }
                } else {
                    var post Post
                    inner := codec.NewDecoder(body)
                    post.ReadLuxo(inner)
                    if err := inner.Finish(); err!=nil || post.Id != math.MaxInt64 || post.UserId != 0 { t.Fatalf("bad single object: shape=%d body=%x id=%d fk=%d error=%v", shape,body,post.Id,post.UserId,err) }
                }
            }
        }
    }
}
func TestGroupWriterDiscardsEncodingErrors(t *testing.T) {
    for _, shape := range []int64{0,1,2,3} {
        req := &api.Request{Buf:&api.ResponseBuf{B:[]byte{0x77}}}
        rows := []*Post{{Id:1,UserId:1,Amount:math.Inf(1)}}
        if err := writeResolvePostByUserIdGroups(req, []int64{1}, rows, shape); err == nil || !bytes.Equal(req.Buf.B,[]byte{0x77}) { t.Fatal("non-finite Float published partial group") }
    }
}
`

func TestGeneratedResolverPreservesVisibilityIdentity(t *testing.T) {
	visible := &ast.Directive{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.BinaryExpr{
		Left: &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"}, Op: "!=", Right: &ast.Literal{Kind: token.String, Value: "blocked"},
	}}}}}
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "secret", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{visible}},
	}}
	g := generatorWithModelFieldIDs(map[string]map[string]int{"Post": {"id": 1, "userId": 2, "secret": 3}})
	var source strings.Builder
	source.WriteString("package generated\nimport (\"fmt\"; \"github.com/light-speak/luxo/pkg/lux/api\"; \"github.com/light-speak/luxo/pkg/lux/codec\")\n")
	generateModel(&source, post, nil)
	g.generateWriteLuxo(&source, post, nil)
	g.generateWriteColumnar(&source, post, nil)
	g.generateReadLuxo(&source, post, nil)
	g.generateReadColumnar(&source, post, nil)
	generateResolveGroupWriter(&source, resolveEndpoint{modelName: "Post", fkField: "userId", keyGoType: "int64"})
	runGeneratedProtocolPackage(t, source.String(), resolverVisibilityAssertions)
}

const resolverVisibilityAssertions = `package generated
import("testing"; "context"; "net"; "fmt"; "github.com/light-speak/luxo/pkg/lux/auth"; "github.com/light-speak/luxo/pkg/lux/rpc"; "github.com/light-speak/luxo/internal/testutil"; "github.com/light-speak/luxo/pkg/lux/api"; "github.com/light-speak/luxo/pkg/lux/codec"; "github.com/light-speak/luxo/pkg/lux/luvia")
type identity struct{ role string }
func(i identity) ID()int64{return 1}
func(i identity) Int(string)int64{return 0}
func(i identity) String(key string)string{if key=="role" {return i.role};return ""}
func TestVisibilityForEveryGroup(t *testing.T){
 auth.ResetConfig();auth.ResetVerifyCache();t.Cleanup(auth.ResetConfig);t.Cleanup(auth.ResetVerifyCache)
 t.Setenv("JWT_SECRET","resolver-visibility-regression")
 cfg,err:=auth.LoadConfig();if err!=nil{t.Fatal(err)}
 for _,role:=range []string{"blocked","admin"}{
  token,err:=auth.Sign(cfg,func(dst []byte)([]byte,error){return fmt.Appendf(dst,"{\"id\":42,\"role\":%q}",role),nil});if err!=nil{t.Fatal(err)}
  claims,err:=auth.Verify(cfg,token);if err!=nil{t.Fatal(err)}
  for _,subject:=range []struct{value any;expectedRole string}{{claims,role},{identity{role},"blocked"}}{
  for shape:=int64(0);shape<4;shape++{
   mask:=testutil.Bytes(t)(codec.FieldMaskSet(nil,1))
   mask=testutil.Bytes(t)(codec.FieldMaskSet(mask,3))
   req:=&api.Request{Buf:&api.ResponseBuf{Identity:subject.value},FieldMask:testutil.Bytes(t)(codec.AppendSelectionMask(nil,mask,nil))}
   rows:=[]*Post{{Id:1,UserId:10,Secret:71},{Id:2,UserId:20,Secret:72}}
   if err:=writeResolvePostByUserIdGroups(req,[]int64{10,20},rows,shape);err!=nil{t.Fatal(err)}
   groups:=luvia.ParseGroupedResponse(req.Buf.B,shape&2!=0)
   if len(groups)!=2{t.Fatal("missing groups")}
   for i,group:=range groups{assertVisibleRPCGroup(t,group,shape,subject.expectedRole,rows[i].Secret)}
  }
  }
 }
}
func TestResolverVisibilityOverAuthenticatedRPC(t *testing.T){
 auth.ResetConfig();auth.ResetVerifyCache()
 t.Cleanup(auth.ResetConfig);t.Cleanup(auth.ResetVerifyCache)
 t.Setenv("JWT_SECRET","resolver-visibility-regression")
 cfg,err:=auth.LoadConfig();if err!=nil{t.Fatal(err)}
 gateway:=luvia.New()
 rows:=[]*Post{{Id:1,UserId:10,Secret:71},{Id:2,UserId:20,Secret:72}}
 for shape:=int64(0);shape<4;shape++{
  name:=fmt.Sprintf("resolve%d",shape)
  gateway.Router.HandleInternal(name,func(ctx context.Context,req *api.Request)error{
   return writeResolvePostByUserIdGroups(req,[]int64{10,20},rows,shape)
  })
  if err:=gateway.Router.Registry.Register(name,int(shape+1));err!=nil{t.Fatal(err)}
 }
 server:=rpc.NewServer(gateway.Router)
 listener,err:=net.Listen("tcp","127.0.0.1:0");if err!=nil{t.Fatal(err)}
 done:=make(chan error,1);go func(){done<-server.Serve(listener)}()
 defer func(){server.Close();if err:=<-done;err!=nil{t.Error(err)}}()
 client:=rpc.NewClient(listener.Addr().String());defer client.Close()
 mask:=testutil.Bytes(t)(codec.FieldMaskSet(nil,1))
 mask=testutil.Bytes(t)(codec.FieldMaskSet(mask,3))
 mask=testutil.Bytes(t)(codec.AppendSelectionMask(nil,mask,nil))
 for _,role:=range []string{"admin","blocked","admin","blocked"}{
  token,err:=auth.Sign(cfg,func(dst []byte)([]byte,error){return fmt.Appendf(dst,"{\"id\":42,\"role\":%q}",role),nil});if err!=nil{t.Fatal(err)}
  for shape:=int64(0);shape<4;shape++{
   body,err:=client.CallWithMaskContext(t.Context(),token,int(shape+1),mask,nil);if err!=nil{t.Fatal(err)}
   groups:=luvia.ParseGroupedResponse(body,shape&2!=0);if len(groups)!=2{t.Fatal("missing groups")}
   for i,group:=range groups{assertVisibleRPCGroup(t,group,shape,role,rows[i].Secret)}
  }
 }
}
func assertVisibleRPCGroup(t *testing.T,group []byte,shape int64,role string,secret int64){
 t.Helper();dec:=codec.NewDecoder(group)
 if shape&2!=0&&!dec.ReadBool(){t.Fatal("unexpected null")}
 body:=dec.ReadBytes();if err:=dec.Finish();err!=nil{t.Fatal(err)}
 var post Post
 if shape&1!=0{items,err:=ReadColumnarPost(body);if err!=nil||len(items)!=1{t.Fatalf("bad list: %v",err)};post=items[0]
 }else{inner:=codec.NewDecoder(body);post.ReadLuxo(inner);if err:=inner.Finish();err!=nil{t.Fatal(err)}}
 if role=="blocked"{secret=0}
 if post.Secret!=secret{t.Fatalf("RPC role=%s shape=%d secret=%d want=%d",role,shape,post.Secret,secret)}
}

`

func TestFederationReadsPreserveSoftDeleteCondition(t *testing.T) {
	for _, soft := range []bool{false, true} {
		model := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		}}
		if soft {
			model.Directives = []*ast.Directive{{Name: "soft"}}
		}
		g := generatorWithModelFieldIDs(map[string]map[string]int{"Post": {"id": 1, "userId": 2}})
		for _, resolver := range []bool{false, true} {
			var source strings.Builder
			if resolver {
				g.generateResolveHandler(&source, resolveEndpoint{model: model, modelName: "Post", fkField: "userId", fkColumn: g.sqlColumn("userId"), keyType: "Int", keyGoType: "int64"}, nil)
			} else {
				g.generateBatchLoadHandlers(&source, []*ast.ModelDecl{model})
			}
			text := source.String()
			predicate := `lux.NewTimeField("\"deleted_at\"").IsNull()`
			count := 0
			if soft {
				count = 1
			}
			if got := strings.Count(text, predicate); got != count {
				t.Errorf("soft=%v resolver=%v: predicate count=%d want=%d", soft, resolver, got, count)
			}
			if soft && !strings.Contains(text, "keys, "+predicate+")") {
				t.Error("batch read must pass the deletion filter to the database method")
			}
		}
	}
}

func TestGeneratedFederationSoftDeletePG(t *testing.T) {
	model := &ast.ModelDecl{Name: "Probe", Directives: []*ast.Directive{{Name: "soft"}}, Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "ownerId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "payload", Type: &ast.TypeRef{Name: "String"}},
	}}
	ids := map[string]map[string]int{"Probe": {"id": 1, "ownerId": 2, "deletedAt": 3, "payload": 4}}
	g := generatorWithModelFieldIDs(ids)
	var source strings.Builder
	source.WriteString("package generated\nimport(\"context\";\"fmt\";\"github.com/light-speak/luxo/pkg/lux\";\"github.com/light-speak/luxo/pkg/lux/api\";\"github.com/light-speak/luxo/pkg/lux/codec\";\"github.com/light-speak/luxo/pkg/lux/selection\")\n")
	ep := resolveEndpoint{model: model, modelName: "Probe", fkField: "ownerId", fkColumn: g.sqlColumn("ownerId"), keyType: "Int", keyGoType: "int64"}
	g.generateResolveHandler(&source, ep, nil)
	generateResolveGroupWriter(&source, ep)
	source.WriteString(`type localProbeLoader struct { load func(context.Context,[]int64,[]*selection.Field)(map[int64]*Probe,error) }
func localProbe(app *App) localProbeLoader { return localProbeLoader{
`)
	g.generateExtendByPKBatchFunc(&source, "Probe", true)
	source.WriteString("}}\n")
	generateEnsureFieldHelper(&source)

	runGeneratedFixture(t, `model Probe @crud @soft @noTime { id: Int @id ownerId: Int payload: String }`, federationSoftDeletePGAssertions,
		StableIDs{ModelFields: ids}, source.String())
}

const federationSoftDeletePGAssertions = `package generated
import("bytes";"encoding/json";"fmt";"net/http/httptest";"strings";"testing"
"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec";"github.com/light-speak/luxo/pkg/lux/pg";"github.com/light-speak/luxo/pkg/lux/selection"
)
func TestFederationSoftDeletePG(t *testing.T){
 connection := fixturePostgresConnection(t)
 db,err:=pg.NewDB(t.Context(),connection);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE probes(id bigint PRIMARY KEY,owner_id bigint NOT NULL,deleted_at timestamptz,payload text NOT NULL); INSERT INTO probes VALUES(1,7,NULL,'live'),(2,7,now(),'deleted'),(3,8,now(),'deleted')");err!=nil{t.Fatal(err)}
 app:=NewFromDB(db)
 for _,keys:=range [][]int64{{1,2,3},{2,3},{99},nil}{
  items,err:=localProbe(app).load(t.Context(),keys,nil);if err!=nil{t.Fatal(err)}
  want:=0;if len(keys)==3{want=1}
  if len(items)!=want||(want==1&&(items[1]==nil||items[1].OwnerId!=7)){t.Fatalf("local extend returned deleted rows: %v",items)}
 }
 request:=softDeleteRequest(t,"{\"keys\":[1,2,3],\"$select\":\"id,ownerId\"}")
 if err:=handleBatchLoadProbe(app)(t.Context(),request);err!=nil{t.Fatal(err)}
 expected:=&api.ResponseBuf{B:codec.AppendVarint(nil,1)}
 if err:=(&Probe{Id:1,OwnerId:7}).WriteLuxo(expected,request.FieldMask);err!=nil{t.Fatal(err)}
 if !bytes.Equal(request.Buf.B,expected.B){t.Fatalf("batch load included deleted rows: %x want %x",request.Buf.B,expected.B)}
 for _,owner:=range []int64{7,8,99}{
  for shape:=int64(0);shape<4;shape++{
   request:=softDeleteRequest(t,fmt.Sprintf("{\"keys\":[%d],\"shape\":%d,\"$select\":\"id,ownerId\"}",owner,shape))
   gotErr:=handleResolveProbeByOwnerId(app)(t.Context(),request)
   expected:=&api.Request{Buf:&api.ResponseBuf{},FieldMask:request.FieldMask}
   var live []*Probe;if owner==7{live=[]*Probe{{Id:1,OwnerId:7}}}
   wantErr:=writeResolveProbeByOwnerIdGroups(expected,[]int64{owner},live,shape)
   if (gotErr==nil)!=(wantErr==nil){t.Fatalf("owner=%d shape=%d: got error=%v want=%v",owner,shape,gotErr,wantErr)}
   if !bytes.Equal(request.Buf.B,expected.Buf.B){t.Fatalf("resolver owner=%d shape=%d included deleted row or partial response",owner,shape)}
  }
 }
 checkFederationKeyBatch(t,app)
}
func checkFederationKeyBatch(t *testing.T,app *App){
 t.Helper()
 keys:=make([]int64,65536)
 for i:=range keys{keys[i]=-1-int64(i)}
 copy(keys,[]int64{7,8,99,7})
 rows,err:=readResolveProbeByOwnerId(t.Context(),app,keys,[]*selection.Field{{Name:"id"}},MaxRelationDepth)
 if err!=nil{t.Fatal(err)}
 if len(rows)!=1{t.Fatalf("large resolver batch returned %d rows, want 1",len(rows))}
 if rows[0].Id!=1||rows[0].OwnerId!=7||rows[0].Payload!=""{t.Fatalf("large resolver batch changed projection: %+v",rows[0])}

 encodedKeys,err:=json.Marshal(keys)
 if err!=nil{t.Fatal(err)}
 request:=softDeleteRequest(t,fmt.Sprintf("{\"keys\":%s,\"shape\":1,\"$select\":\"id\"}",encodedKeys))
 if err:=handleResolveProbeByOwnerId(app)(t.Context(),request);err!=nil{t.Fatal(err)}
 expected:=&api.Request{Buf:&api.ResponseBuf{},FieldMask:request.FieldMask}
 if err:=writeResolveProbeByOwnerIdGroups(expected,keys,rows,1);err!=nil{t.Fatal(err)}
 if !bytes.Equal(request.Buf.B,expected.Buf.B){t.Fatal("resolver batch changed key groups")}
}
func softDeleteRequest(t *testing.T,body string)*api.Request{
 t.Helper();req,err:=api.ParseRequest(httptest.NewRequest("POST","/luvia",strings.NewReader("{\"$api\":\"internal\","+body[1:])));if err!=nil{t.Fatal(err)}
 fields,err:=codec.FieldMaskSet(nil,1);if err!=nil{t.Fatal(err)}
 fields,err=codec.FieldMaskSet(fields,2);if err!=nil{t.Fatal(err)}
 req.FieldMask,err=codec.AppendSelectionMask(nil,fields,nil);if err!=nil{t.Fatal(err)}
 req.Buf=&api.ResponseBuf{};return req
}
`
