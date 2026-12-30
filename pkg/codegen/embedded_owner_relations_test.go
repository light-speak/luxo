package codegen

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func projectedOwnerPlan(project *semantic.Result, file *ast.File) loaderProjectionPlan {
	reader := *project
	reader.Files = []*ast.File{file}
	g := defaultGenerator().withModelReferences(&reader)
	g.events = BuildEventContext(project.Files, "")
	return g.planExtensionLoads(&reader, g.collectDataLoaderInputs(&reader, nil, nil))
}

func TestEmbeddedOwnerRelationCardinalityPlans(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"directory": "model Person @noTime { id: Int @id }",
		"owner": `
extend Person {}
model Assignment @noTime { id: Int @id personId: Int person: Person? @by(personId -> id) }
model Root @noTime {
  id: Int @id
  bucket: Int
  branch: Branch? @by(id -> id)
  ambiguous: Leaf? @by(id -> rootId)
}
model Branch @noTime { id: Int @id root: Root? @by(id -> id) }
model Cover @noTime { id: Int @id branch: Branch? @by(id -> id) }
model Leaf @noTime { id: Int @id rootId: Int }
model Singles @noTime { id: Int @id leaf: Leaf @by(id -> id) }
model Lists @noTime { id: Int @id leaves: [Leaf] @by(id -> rootId) }
model Implied @noTime { id: Int @id leafId: Int leaf: Leaf? }
`,
		"full": `
extend Person {}
extend Assignment { person: Person? }
extend Root { bucket: Int branch: Branch? ambiguous: Leaf? }
model Ticket @noTime {
  id: Int @id
  bucket: Int
  root: Root? @by(id -> id)
  sameBucket: Root? @by(bucket -> bucket)
  allInBucket: [Root] @by(bucket -> bucket)
}
extend Branch { root: Root? }
extend Cover { branch: Branch? }
extend Leaf {}
extend Singles { leaf: Leaf }
extend Lists { leaves: [Leaf] }
extend Implied { leaf: Leaf? }
`,
		"thin": `
extend Root { branch: Branch? }
extend Branch { root: Root? }
extend Cover { branch: Branch? }
`,
	})
	for _, file := range project.Files {
		module := moduleNameFromFile(file.Name)
		if module == "owner" || module == "directory" {
			continue
		}
		t.Run(module, func(t *testing.T) {
			got := projectedOwnerPlan(project, file).isolated
			var want map[string]bool
			if module == "full" {
				want = map[string]bool{"ExtendAssignment": true, "ExtendRoot": true, "ExtendBranch": true, "ExtendCover": true, "ExtendSingles": true, "ExtendLists": true, "TicketRoot": true}
			}
			if !maps.Equal(got, want) {
				t.Fatalf("selection isolation by slot: got %v, want %v", got, want)
			}
		})
	}
}

func TestEmbeddedOwnerRelationWithLocalResolver(t *testing.T) {
	project := mixedExtensionProject(t)
	for _, file := range project.Files {
		if moduleNameFromFile(file.Name) != "reader" {
			continue
		}
		plan := projectedOwnerPlan(project, file)
		if plan.local["MixedAuthor"] == nil || len(plan.isolated) != 0 {
			t.Fatalf("local adapter must already isolate the owner relation: %+v", plan)
		}
		return
	}
	t.Fatal("missing reader module")
}

func TestGeneratedEmbeddedAndRemoteOwnerRelationSelectionBatches(t *testing.T) {
	if os.Getenv("LUXO_TEST_DATABASE_URL") == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	project := analyzeEmbeddedModules(t, map[string]string{
		"owner": `
model Parent @noTime {
  id: Int @id
  label: String @transform { it + "-shown" }
  detail: String? @visible(1 == 2)
  bucket: Int
  profile: Profile? @by(id -> parentId)
}
model Profile @noTime { id: Int @id parentId: Int }
model Badge @noTime { id: Int @id label: String }
`,
		"reader": `
type NewEmbeddedLoaders { flag: Boolean }
type BindEmbeddedOutputPolicies { flag: Boolean }
type storedBatchProjectionParent { flag: Boolean }
type storedBatchProjections { flag: Boolean }
type luxoRemoteDefaults { flag: Boolean }
extend Parent { label: String bucket: Int detail: String? profile: Profile? @by(id -> parentId) }
extend Profile { parentId: Int }
extend Badge { label: String }
model Article @noTime { id: Int @id parentId: Int parent: Parent? @by(parentId -> id) }
api readArticle(id: Int): Article? { return Article.find(id) }
type Report { summary: Parent detail: Parent }
api readParentPair(firstId: Int, secondId: Int): Report {
  val (first, second) = await { Parent.load(firstId) Parent.load(secondId) }
  val summary = first ?: throw error.NotFound
  val detail = second ?: throw error.NotFound
  return Report { summary, detail }
}
type NamedReport { summary: [Parent] detail: [Parent] }
api readParentBuckets(firstId: Int, secondId: Int): NamedReport {
  val (summary, detail) = await { Parent.load(bucket: firstId) Parent.load(bucket: secondId) }
  return NamedReport { summary, detail }
}
`,
	})
	modules := compileEntryContracts(t, project)
	entry, err := GenerateEntryFileChecked(project, "example.com/projection", EntryBackends{}.WithRPCModules(modules))
	if err != nil {
		t.Fatal(err)
	}
	_, binding, found := strings.Cut(string(entry), "\nfunc bindEmbeddedLoaders(")
	if !found {
		t.Fatal("missing embedded bindings")
	}
	binding = strings.NewReplacer("owner_luxo.", "owner.", "reader_luxo.", "reader.").Replace(binding)
	modules["reader"].Files["probe.go"] = []byte("package luxo\nfunc SelectionProbe(app *App) Loaders { return app.loaders }\n")
	runProjectionFixture(t, modules, ownerRelationSelectionAssertions+remoteOwnerRelationAssertions+projectionRPCServiceHelper+"\nfunc bindEmbeddedLoaders("+binding)
}

const ownerRelationSelectionAssertions = `package generated

import (
	"context"
	"errors"
	"fmt"
	"net"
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
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestOwnerRelationSelectionBatches(t *testing.T) {
	db, err := pg.NewDB(t.Context(), os.Getenv("LUXO_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	const seed = "CREATE TABLE parents(id bigint PRIMARY KEY, label text NOT NULL, bucket bigint NOT NULL, detail text);" +
		"CREATE TABLE profiles(id bigint PRIMARY KEY, parent_id bigint NOT NULL);" +
		"CREATE TABLE badges(id bigint PRIMARY KEY, label text NOT NULL);" +
		"INSERT INTO parents VALUES (1,'one',1,'private-1'),(2,'two',2,'private-2');" +
		"INSERT INTO profiles VALUES (10,1),(11,1),(20,2);" +
		"INSERT INTO badges VALUES (1,'one'),(2,'two')"
	if _, err := pg.Exec(t.Context(), db, seed); err != nil {
		t.Fatal(err)
	}

	cfg := dataloader.Config{Wait: time.Minute, MaxBatch: 2}
	t.Run("rpc", func(t *testing.T) { checkRemoteOwnerBatches(t, db, cfg) })
	t.Run("embedded", func(t *testing.T) { checkEmbeddedOwnerBatches(t, db, cfg) })
	t.Run("rpc alongside embedded", func(t *testing.T) { checkRemoteOwnerBatches(t, db, cfg) })
}

func checkEmbeddedOwnerBatches(t *testing.T, db *pg.DB, cfg dataloader.Config) {
	ownerApp, readerApp := owner.NewFromDB(db), reader.NewFromDB(db)
	if err := bindEmbeddedLoaders(cfg, ownerApp, readerApp); err != nil {
		t.Fatal(err)
	}
	loaders := reader.SelectionProbe(readerApp)
	label := parseOwnerFields(t, "label")
	profile := parseOwnerFields(t, "profile{id}")
	for _, sample := range []struct {
		name string
		load func(context.Context, int64, []*selection.Field) (*reader.Parent, error)
	}{
		{"primary key", loaders.ExtendParent.Load},
		{"belongs to", loaders.ArticleParent.Load},
		{"named", func(ctx context.Context, key int64, fields []*selection.Field) (*reader.Parent, error) {
			rows, err := loaders.ParentByBucket.Load(ctx, key, fields)
			if err != nil || len(rows) == 0 {
				return nil, err
			}
			return rows[0], nil
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			first, second := loadOwnerPair(t, t.Context(), sample.load, label, profile, 2, nil)
			if first == nil || first.Label != "one" || first.Profile != nil ||
				second == nil || second.Profile == nil || second.Profile.Id != 20 {
				t.Fatalf("unexpected projected rows: first=%#v second=%#v", first, second)
			}

			trace := &narrowProjectionTrace{}
			first, second = loadOwnerPair(t, lux.WithDatabaseTraceSink(t.Context(), trace), sample.load, label, label, 2, nil)
			if first == nil || first.Label != "one" || second == nil || second.Label != "two" || trace.selected.Load() != 1 {
				t.Fatalf("equal projections did not share a batch: first=%#v second=%#v queries=%d", first, second, trace.selected.Load())
			}
		})
	}
	if _, err := loaders.ExtendParent.LoadAll(t.Context(), []int64{1}, profile); !errors.Is(err, dataloader.ErrNonUniqueRelation) {
		t.Fatalf("selected ambiguous relation error = %v", err)
	}

	t.Run("same key different projections", func(t *testing.T) {
		first, second := loadOwnerPair(t, t.Context(), loaders.ExtendParent.Load, label, profile, 1, dataloader.ErrNonUniqueRelation)
		if first == nil || first.Label != "one" || first.Profile != nil || second != nil {
			t.Fatalf("same key spread the relation error: first=%#v second=%#v", first, second)
		}
	})

	t.Run("unbound fallback resolves scalars in one read", func(t *testing.T) {
		unbound := reader.NewDefaultLoaders(readerApp, cfg)
		id := parseOwnerFields(t, "id")
		trace := &narrowProjectionTrace{}
		first, second := loadOwnerPair(t, lux.WithDatabaseTraceSink(t.Context(), trace), unbound.ExtendParent.Load, label, id, 2, nil)
		if first == nil || first.Label != "one" || second == nil || second.Id != 2 || trace.selected.Load() != 1 {
			t.Fatalf("unbound slot split projections: first=%#v second=%#v queries=%d", first, second, trace.selected.Load())
		}
	})

	t.Run("unrelated model", func(t *testing.T) {
		id := parseOwnerFields(t, "id")
		trace := &narrowProjectionTrace{}
		first, second := loadOwnerPair(t, lux.WithDatabaseTraceSink(t.Context(), trace), loaders.ExtendBadge.Load, label, id, 2, nil)
		if first == nil || first.Label != "one" || second == nil || second.Id != 2 || trace.selected.Load() != 1 {
			t.Fatalf("scalar-only model did not merge selections: first=%#v second=%#v queries=%d", first, second, trace.selected.Load())
		}
	})
}

func parseOwnerFields(t *testing.T, text string) []*selection.Field {
	t.Helper()
	fields, err := selection.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return fields
}

func loadOwnerPair[V any](t *testing.T, ctx context.Context, load func(context.Context, int64, []*selection.Field) (V, error), first, second []*selection.Field, secondKey int64, wantSecond error) (V, V) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx, err := dataloader.NewScope(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		value V
		err error
	}
	result := make(chan outcome, 1)
	go func() {
		value, err := load(ctx, 1, first)
		result <- outcome{value, err}
	}()
	secondValue, secondErr := load(ctx, secondKey, second)
	firstOutcome := <-result
	if firstOutcome.err != nil || !errors.Is(secondErr, wantSecond) {
		t.Fatalf("batch errors: first = %v, second = %v, want only second = %v", firstOutcome.err, secondErr, wantSecond)
	}
	return firstOutcome.value, secondValue
}
` + projectionSelectTrace

const remoteOwnerRelationAssertions = `
func checkRemoteOwnerBatches(t *testing.T, db *pg.DB, cfg dataloader.Config) {
	provider := api.NewRouter()
	if err := owner.RegisterSchema(provider.Schema); err != nil { t.Fatal(err) }
	app := owner.NewFromDB(db)
	app.SetLoaders(owner.NewDefaultLoaders(app, cfg))
	if err := owner.RegisterBatchLoaders(provider, app); err != nil { t.Fatal(err) }
	if err := owner.RegisterRemoteLoaders(provider, app); err != nil { t.Fatal(err) }
	primary := observeRemoteOwnerBatch(t, provider, "svc:batchLoad:Parent")
	named := observeRemoteOwnerBatch(t, provider, "svc:load:Parent:bucket")
	if err := provider.Registry.RegisterSchemaAPIs(provider.Schema); err != nil { t.Fatal(err) }
	if err := provider.Prepare(); err != nil { t.Fatal(err) }
	client := startProjectionService(t, provider)

	service := api.NewRouter()
	if err := owner.RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
	if err := reader.RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
	consumer := &reader.App{}
	loaders := reader.NewRemoteLoaders(consumer, map[string]*rpc.Client{"owner": client}, service.Schema, cfg)
	consumer.SetLoaders(loaders)
	if err := reader.RegisterHandlers(service, consumer); err != nil { t.Fatal(err) }
	if err := service.Prepare(); err != nil { t.Fatal(err) }

	t.Run("primary key", func(t *testing.T) {
		assertRemoteOwnerHTTPPairs(t, service, primary, "readParentPair",
			` + "`" + `{"summary":{"label":"one-shown"},"detail":{"label":"two-shown"}}` + "`" + `,
			` + "`" + `{"summary":{"label":"one-shown"},"detail":{"profile":{"id":20}}}` + "`" + `)
	})
	t.Run("named", func(t *testing.T) {
		assertRemoteOwnerHTTPPairs(t, service, named, "readParentBuckets",
			` + "`" + `{"summary":[{"label":"one-shown"}],"detail":[{"label":"two-shown"}]}` + "`" + `,
			` + "`" + `{"summary":[{"label":"one-shown"}],"detail":[{"profile":{"id":20}}]}` + "`" + `)
	})
	t.Run("belongs to", func(t *testing.T) {
		assertRemoteOwnerRelationPairs(t, primary, loaders.ArticleParent)
	})
}

type remoteOwnerBatchStats struct {
	calls atomic.Int64
	ambiguous atomic.Int64
}

func observeRemoteOwnerBatch(t *testing.T, provider *api.Router, route string) *remoteOwnerBatchStats {
	t.Helper()
	handler := provider.ExportHandlers()[route]
	if handler == nil { t.Fatal("missing generated owner handler") }
	stats := &remoteOwnerBatchStats{}
	provider.HandleInternal(route, func(ctx context.Context, req *api.Request) error {
		stats.calls.Add(1)
		err := handler(ctx, req)
		if errors.Is(err, dataloader.ErrNonUniqueRelation) { stats.ambiguous.Add(1) }
		return err
	})
	return stats
}

func assertRemoteOwnerHTTPPairs(t *testing.T, service *api.Router, stats *remoteOwnerBatchStats, endpoint, same, mixed string) {
	t.Helper()
	request := func(t *testing.T, second int, fields string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		body := fmt.Sprintf("{\"$api\":%q,\"firstId\":1,\"secondId\":%d,\"$select\":%q}", endpoint, second, fields)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		service.ServeHTTP(out, req)
		return out
	}
	t.Run("matching selections share one call", func(t *testing.T) {
		before := stats.calls.Load()
		out := request(t, 2, "summary{label,detail},detail{label,detail}")
		if got := stats.calls.Load()-before; out.Code != http.StatusOK || got != 1 ||
			!strings.Contains(out.Body.String(), ` + "`" + `"data":` + "`" + `+same) {
			t.Fatalf("owner calls %d, HTTP %d: %s", got, out.Code, out.Body)
		}
	})
	t.Run("different selections leave the unselected relation alone", func(t *testing.T) {
		before, calls := stats.ambiguous.Load(), stats.calls.Load()
		out := request(t, 2, "summary{label},detail{profile{id}}")
		if stats.calls.Load()-calls != 2 || out.Code != http.StatusOK || !strings.Contains(out.Body.String(), ` + "`" + `"data":` + "`" + `+mixed) {
			t.Fatalf("HTTP %d: %s (owner rejected %d ambiguous batches)", out.Code, out.Body, stats.ambiguous.Load()-before)
		}
	})
	t.Run("selected non-unique relation still fails", func(t *testing.T) {
		before := stats.ambiguous.Load()
		out := request(t, 1, "summary{label},detail{profile{id}}")
		if out.Code == http.StatusOK || stats.ambiguous.Load() != before+1 {
			t.Fatalf("HTTP %d: %s (owner rejected %d ambiguous batches)", out.Code, out.Body, stats.ambiguous.Load()-before)
		}
	})
}

// Generated relation resolvers use LoadAll because the keys are known up front.
// Exercise the belongs-to slot directly to cover its automatic batching constructor.
func assertRemoteOwnerRelationPairs(t *testing.T, stats *remoteOwnerBatchStats, loader *dataloader.Loader[int64, *reader.Parent]) {
	t.Helper()
	label := parseOwnerFields(t, "label")
	profile := parseOwnerFields(t, "profile{id}")
	for _, sample := range []struct {
		name string
		second []*selection.Field
		check func(*reader.Parent) bool
		calls int64
	}{
		{"matching selections share one call", label, func(row *reader.Parent) bool { return row.Label == "two-shown" }, 1},
		{"different selections leave the unselected relation alone", profile, func(row *reader.Parent) bool { return row.Profile != nil && row.Profile.Id == 20 }, 2},
	} {
		t.Run(sample.name, func(t *testing.T) {
			before := stats.calls.Load()
			first, second := loadOwnerPair(t, t.Context(), loader.Load, label, sample.second, 2, nil)
			if got := stats.calls.Load()-before; first == nil || second == nil || first.Label != "one-shown" || first.Profile != nil || !sample.check(second) || got != sample.calls {
				t.Fatalf("owner calls %d, rows %#v %#v", got, first, second)
			}
		})
	}
}

`
