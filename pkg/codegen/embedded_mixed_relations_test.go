package codegen

import (
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

func mixedExtensionProject(t testing.TB) *semantic.Result {
	t.Helper()
	project := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/owner/model.luxo", `
model MixedAuthor @noTime {
  id: Int @id
  friendId: Int
  friend: MixedAuthor? @by(friendId -> id)
  followers: [MixedAuthor] @by(id -> friendId)
}
`),
		parseStreamEnumSource(t, "origin/reader/model.luxo", `
model MixedNote @noTime { id: Int @id authorId: Int }
model MixedArticle @noTime {
  id: Int @id
  authorId: Int
  author: MixedAuthor? @by(authorId -> id)
}
api readMixedArticle(id: Int): MixedArticle? { return MixedArticle.find(id) }
extend MixedAuthor {
  id: Int
  friendId: Int
  friend: MixedAuthor? @by(friendId -> id)
  followers: [MixedAuthor] @by(id -> friendId)
  notes: [MixedNote] @by(id -> authorId)
  featured: MixedNote? @by(id -> authorId)
  primaryNote: MixedNote @by(id -> authorId)
}
type MixedReport { author: MixedAuthor }
api readMixedAuthor(id: Int): MixedReport {
  val author = MixedAuthor.load(id) ?: throw error.NotFound
  return MixedReport { author }
}
type MixedListReport { author: [MixedAuthor] }
api readMixedNamed(id: Int): MixedListReport {
  val author = MixedAuthor.load(friendId: id)
  return MixedListReport { author }
}
`),
	})
	if len(project.Errors) != 0 {
		t.Fatal(project.Errors)
	}
	return project
}

// Measure generation for both modules. The reader needs a mixed relation
// adapter. The owner should incur no extra runtime or projection work.
func BenchmarkGenerateMixedExtension(b *testing.B) {
	project := mixedExtensionProject(b)
	lock := lockfile.New()
	if err := lock.Update(mustWireCatalog(b, project.Files)); err != nil {
		b.Fatal(err)
	}
	generator := mustNewGenerator(b, GeneratorConfig{
		IDs: lock.IDs(), Events: BuildEventContext(project.Files, "example.com/projection"),
	})
	for _, file := range project.Files {
		input := *project
		input.Files = []*ast.File{file}
		b.Run(moduleNameFromFile(file.Name), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := generator.Generate(&input, "luxo", nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestGeneratedEmbeddedMixedOwnedAndExtendedProjection(t *testing.T) {
	if os.Getenv("LUXO_TEST_DATABASE_URL") == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	project := mixedExtensionProject(t)
	modules := compileEntryContracts(t, project)
	entry, err := GenerateEntryFileChecked(project, "example.com/projection", EntryBackends{}.WithRPCModules(modules))
	if err != nil {
		t.Fatal(err)
	}
	_, binding, found := strings.Cut(string(entry), "\nfunc bindEmbeddedLoaders(")
	if !found {
		t.Fatal("embedded loader bindings were not generated")
	}
	binding = strings.NewReplacer("owner_luxo.", "owner.", "reader_luxo.", "reader.").Replace(binding)
	// Exercise the exact loaders rebound by App.Tx, including their private slots.
	modules["reader"].Files["probe.go"] = []byte(`package luxo
import ("context"; "github.com/light-speak/luxo/pkg/lux/selection")
func LoadProbe(ctx context.Context, app *App, key int64, selected []*selection.Field) (*MixedAuthor,error) {
	return app.loaders.ExtendMixedAuthor.Load(ctx, key, selected)
}
`)
	runProjectionGatewayFixture(t, modules, embeddedMixedOwnedAndExtendedAssertions+"\nfunc bindEmbeddedLoaders("+binding)
}

const embeddedMixedOwnedAndExtendedAssertions = `package generated

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestMixedOwnedAndExtendedProjection(t *testing.T) {
	db := projectionFixtureDB(t)
	const seed = "CREATE TABLE mixed_authors(id bigint PRIMARY KEY, friend_id bigint NOT NULL);" +
		"CREATE TABLE mixed_articles(id bigint PRIMARY KEY, author_id bigint NOT NULL); INSERT INTO mixed_articles VALUES (7,7);" +
		"CREATE TABLE mixed_notes(id bigint PRIMARY KEY, author_id bigint NOT NULL);" +
		"INSERT INTO mixed_authors VALUES (7,8),(8,8),(11,7),(20,8),(21,8); INSERT INTO mixed_notes VALUES (9,7),(12,11),(10,8),(13,21),(14,21)"
	if _, err := pg.Exec(t.Context(), db, seed); err != nil {
		t.Fatal(err)
	}

	ownerApp, readerApp := owner.NewFromDB(db), reader.NewFromDB(db)
	if err := bindEmbeddedLoaders(dataloader.DefaultConfig(), ownerApp, readerApp); err != nil {
		t.Fatal(err)
	}
	router := api.NewRouter()
	if err := owner.RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := reader.RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := owner.RegisterHandlers(router, ownerApp); err != nil {
		t.Fatal(err)
	}
	if err := reader.RegisterHandlers(router, readerApp); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}

	service, gateway := setupMixedServices(t, db, ownerApp)
	checkLocalTransaction(t, readerApp)
	checkMixedSelections(t, router, service, gateway)
	t.Run("embedded per-key selections", func(t *testing.T) {
		batchOwner, batchReader := owner.NewFromDB(db), reader.NewFromDB(db)
		if err := bindEmbeddedLoaders(mixedSelectionBatchConfig, batchOwner, batchReader); err != nil {
			t.Fatal(err)
		}
		checkMixedSelectionBatch(t, readerApp, batchReader)
	})
}

func setupMixedServices(t *testing.T, db *pg.DB, ownerApp *owner.App) (*api.Router, *api.Router) {
	t.Helper()
	provider := api.NewRouter()
	if err := owner.RegisterSchema(provider.Schema); err != nil {
		t.Fatal(err)
	}
	if err := owner.RegisterBatchLoaders(provider, ownerApp); err != nil {
		t.Fatal(err)
	}
	if err := owner.RegisterRemoteLoaders(provider, ownerApp); err != nil {
		t.Fatal(err)
	}
	prepareProjectionRouter(t, provider)
	client := startProjectionService(t, provider)
	service := api.NewRouter()
	if err := reader.RegisterSchema(service.Schema); err != nil {
		t.Fatal(err)
	}
	remote := reader.NewFromDB(db)
	loaders := reader.NewRemoteLoaders(remote, map[string]*rpc.Client{"owner": client}, service.Schema, dataloader.DefaultConfig())
	remote.SetLoaders(loaders)
	if err := reader.RegisterHandlers(service, remote); err != nil {
		t.Fatal(err)
	}
	if err := reader.RegisterFederationResolvers(service, remote); err != nil {
		t.Fatal(err)
	}
	prepareProjectionRouter(t, service)
	readerClient := startProjectionService(t, service)
	gateway := api.NewRouter()
	if err := owner.RegisterSchema(gateway.Schema); err != nil {
		t.Fatal(err)
	}
	if err := reader.RegisterSchema(gateway.Schema); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"readMixedAuthor", "readMixedNamed", "readMixedArticle"} {
		gateway.HandleForward(name, proxyHandler(readerClient, gateway.Schema, name, nil))
	}
	prepareProjectionRouter(t, gateway)

	checkLocalExtensionBatch(t, loaders)
	checkLocalTransaction(t, remote)
	t.Run("RPC per-key selections", func(t *testing.T) {
		batchReader := reader.NewFromDB(db)
		batchReader.SetLoaders(reader.NewRemoteLoaders(batchReader, map[string]*rpc.Client{"owner": client}, service.Schema, mixedSelectionBatchConfig))
		checkMixedSelectionBatch(t, remote, batchReader)
	})
	return service, gateway
}

func checkMixedSelections(t *testing.T, router, service, gateway *api.Router) {
	t.Helper()
	for _, sample := range []struct{ endpoint, fields, want string }{
		{"readMixedArticle", "friend{id},notes{id}", "{\"friend\":{\"id\":8},\"notes\":[{\"id\":9}]}"},
		{"readMixedArticle", "notes{id}", "{\"notes\":[{\"id\":9}]}"},
		{"readMixedAuthor", "featured{id}", "{\"featured\":{\"id\":9}}"},
		{"readMixedAuthor", "primaryNote{id}", "{\"primaryNote\":{\"id\":9}}"},
		{"readMixedAuthor", "followers{notes{id}}", "{\"followers\":[{\"notes\":[{\"id\":12}]}]}"},
		{"readMixedAuthor", "friend{id}", "{\"friend\":{\"id\":8}}"},
		{"readMixedAuthor", "notes{id}", "{\"notes\":[{\"id\":9}]}"},
		{"readMixedAuthor", "friend{id},notes{id}", "{\"friend\":{\"id\":8},\"notes\":[{\"id\":9}]}"},
		{"readMixedAuthor", "friend{notes{id}}", "{\"friend\":{\"notes\":[{\"id\":10}]}}"},
		{"readMixedNamed", "friend{id},notes{id}", "[{\"friend\":{\"id\":7},\"notes\":[{\"id\":12}]}]"},
	} {
		for _, target := range []struct {
			name   string
			router *api.Router
		}{{"embedded", router}, {"remote", service}, {"gateway", gateway}} {
			for _, binary := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/binary=%t/%s", sample.endpoint, target.name, binary, sample.fields), func(t *testing.T) {
					got := readProjectionAuthor(t, target.router, sample.endpoint, "author{"+sample.fields+"}", binary)
					if got != sample.want {
						t.Fatalf("got %s, want %s", got, sample.want)
					}
				})
			}
		}
	}
}

func checkLocalExtensionBatch(t *testing.T, loaders reader.Loaders) {
	t.Helper()
	fields, err := selection.Parse("notes{id}")
	if err != nil {
		t.Fatal(err)
	}
	trace := &narrowProjectionTrace{}
	ctx, err := dataloader.NewScope(lux.WithDatabaseTraceSink(t.Context(), trace))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := loaders.ExtendMixedAuthor.LoadAll(ctx, []int64{7, 11, 20, 41}, fields)
	if err != nil {
		t.Fatal(err)
	}
	if trace.selected.Load() != 1 {
		t.Fatalf("got %d local queries for one relation batch", trace.selected.Load())
	}
	for key, want := range map[int64]int64{7: 9, 11: 12} {
		row := rows[key]
		if row == nil || len(row.Notes) != 1 || row.Notes[0].Id != want {
			t.Fatalf("unexpected batch group %d: %#v", key, row)
		}
	}
	if len(rows) != 3 || rows[20] == nil || len(rows[20].Notes) != 0 || rows[41] != nil {
		t.Fatalf("unexpected missing rows: %#v", rows)
	}
	optional, err := selection.Parse("featured{id}")
	if err != nil {
		t.Fatal(err)
	}
	row, err := loaders.ExtendMixedAuthor.Load(ctx, 20, optional)
	if err != nil || row == nil || row.Featured != nil {
		t.Fatalf("missing optional row: %#v, %v", row, err)
	}
	if _, err := loaders.ExtendMixedAuthor.Load(ctx, 21, optional); err == nil {
		t.Fatal("single result silently chose one of two rows")
	}
	required, err := selection.Parse("primaryNote{id}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loaders.ExtendMixedAuthor.Load(ctx, 20, required); err == nil {
		t.Fatal("missing required row accepted")
	}
}

// The two same-scope requests trigger dispatch themselves. The timer cannot
// split them into separate batches before the shared context expires.
var mixedSelectionBatchConfig = dataloader.Config{Wait: time.Minute, MaxBatch: 2}

func checkMixedSelectionBatch(t *testing.T, separate, batched *reader.App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx, err := dataloader.NewScope(ctx)
	if err != nil {
		t.Fatal(err)
	}

	mixed, err := selection.Parse("friend{id},primaryNote{id}")
	if err != nil {
		t.Fatal(err)
	}
	id, err := selection.Parse("id")
	if err != nil {
		t.Fatal(err)
	}
	calls := []struct {
		key    int64
		fields []*selection.Field
		valid  func(*reader.MixedAuthor) bool
	}{
		{7, mixed, func(row *reader.MixedAuthor) bool {
			return row != nil && row.Friend != nil && row.Friend.Id == 8 &&
				row.PrimaryNote != nil && row.PrimaryNote.Id == 9
		}},
		{20, id, func(row *reader.MixedAuthor) bool { return row != nil && row.Id == 20 }},
	}

	for _, call := range calls {
		row, err := reader.LoadProbe(ctx, separate, call.key, call.fields)
		if err != nil || !call.valid(row) {
			t.Fatalf("separate lookup %d failed: %#v, %v", call.key, row, err)
		}
	}

	type outcome struct {
		row *reader.MixedAuthor
		err error
	}
	results := make([]chan outcome, len(calls))
	start := make(chan struct{})
	for i, call := range calls {
		results[i] = make(chan outcome, 1)
		go func() {
			<-start
			row, err := reader.LoadProbe(ctx, batched, call.key, call.fields)
			results[i] <- outcome{row, err}
		}()
	}
	close(start)
	for i, call := range calls {
		got := <-results[i]
		if got.err != nil || !call.valid(got.row) {
			t.Errorf("batched lookup %d failed: %#v, %v", call.key, got.row, got.err)
		}
	}
}

func checkLocalTransaction(t *testing.T, app *reader.App) {
	t.Helper()
	ctx, err := dataloader.NewScope(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fields, err := selection.Parse("notes{id}")
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("undo local note")
	load := func(bound *reader.App) (*reader.MixedAuthor, error) {
		return reader.LoadProbe(ctx, bound, 20, fields)
	}
	err = app.Tx(ctx, func(tx *reader.App) error {
		if _, err := pg.Exec(ctx, tx.DB, "INSERT INTO mixed_notes VALUES (19,20)"); err != nil {
			return err
		}
		row, err := load(tx)
		if err != nil {
			return err
		}
		if row == nil || len(row.Notes) != 1 || row.Notes[0].Id != 19 {
			return fmt.Errorf("transaction did not see the pending note: %#v", row)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	row, err := load(app)
	if err != nil || row == nil || len(row.Notes) != 0 {
		t.Fatalf("note remained visible after rollback: %#v, %v", row, err)
	}
}
` + projectionSelectTrace + projectionEndpointFixture

func TestMixedExtensionPaths(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/reader/view.luxo", `
model Note @noTime { id: Int @id authorKey: String? }
extend Note { caption: String? }
extend Post {
  author: Author?
  contributors: [Author]
}
extend Author {
  key: String
  post: Post?
  remarks: [Note] @by(key -> authorKey)
}
extend Topic { title: String extra: Other? }
`)
	// An incomplete projection cannot introduce a loader or a dependency.
	file.Extends[1].Fields = append(file.Extends[1].Fields, &ast.FieldDecl{Name: "incomplete"})
	view := &semantic.Result{Files: []*ast.File{file}}
	g := defaultGenerator()
	if plan := g.planExtensionLoads(view, dataLoaderInputs{}).local; len(plan) != 0 {
		t.Fatal("an isolated module must not install a projection adapter")
	}
	g.modelDeclarations = map[string]*ast.ModelDecl{"Note": file.Models[0]}
	g.events = &EventContext{
		ModelFields: map[string]map[string]bool{
			"Author": {"key": true, "post": true},
			"Post":   {"author": true, "contributors": true},
			"Topic":  {"title": true},
		},
		ModelIDField: map[string]string{"Author": "key"},
		ModelIDType:  map[string]string{"Author": "String"},
	}
	plan := g.planExtensionLoads(view, dataLoaderInputs{}).local
	if len(plan) != 2 || plan["Author"] == nil || plan["Post"] == nil {
		t.Fatalf("expected only Author and Post to be reachable, got %v", plan)
	}
	parent, child := plan["Post"], plan["Author"]
	if len(parent.nested) != 2 || len(child.nested) != 1 || len(parent.local) != 0 || len(child.local) != 1 {
		t.Fatalf("cycle or an alias was missed: %#v, %#v", parent, child)
	}
	endpoint := child.local[0].endpoint
	if child.primary != "key" || endpoint.fkField != "authorKey" || endpoint.keyGoType != "string" || !endpoint.fkNullable {
		t.Fatalf("lost the declared keys: %#v", child)
	}
	var out strings.Builder
	loaderProjectionPlan{local: plan}.writeLoader(&out, "Topic", "Topic", false)
	if strings.TrimSpace(out.String()) != "Topic: dataloader.New(topicFn, cfg)," {
		t.Fatalf("wrapped an unrelated loader: %q", out.String())
	}
}
