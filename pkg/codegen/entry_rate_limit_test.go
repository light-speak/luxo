package codegen

import (
	"bytes"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestRateLimitBackendSelection(t *testing.T) {
	input := &semantic.Result{Files: []*ast.File{
		{Name: "origin/orders.luxo", APIs: []*ast.ApiDecl{{Name: "list"}}},
		{Name: "origin/mail.luxo", APIs: []*ast.ApiDecl{{Name: "watch", Directives: []*ast.Directive{{Name: "stream"}, {Name: "native"}, {Name: "rateLimit"}}}}},
	}}
	for _, backend := range []string{"none", "memory ", "remote"} {
		err := (EntryBackends{Events: "memory", RateLimit: backend}).Validate(input)
		if err == nil || !strings.Contains(err.Error(), "rate limit") {
			t.Fatalf("invalid rate limit backend %q: %v", backend, err)
		}
	}
	for _, backend := range []string{"", "memory", "redis"} {
		choice := EntryBackends{Events: "memory", RateLimit: backend}
		modules, err := choice.validatedModules(input)
		if err != nil || len(modules) != 2 || !modulesNeedRateLimit(modules) {
			t.Fatalf("selection %q: %+v, %v", backend, modules, err)
		}
		for _, m := range modules {
			if m.hasRateLimit != (m.name == "mail") {
				t.Fatalf("wrong module for rate limit: %+v", m)
			}
		}
		inputOnly := &semantic.Result{Files: input.Files[:1]}
		generated, err := GenerateEntryFileChecked(inputOnly, "demo", choice)
		if err != nil || modulesNeedRateLimit(collectModules(inputOnly)) || bytes.Contains(generated, []byte("redis")) || bytes.Contains(generated, []byte("LUXO_RATE_LIMIT")) {
			t.Fatalf("unused selection %q introduced a dependency: %v\n%s", backend, err, generated)
		}
	}
}

func TestRateLimitEntryWiring(t *testing.T) {
	fixture := analyzePermissionFixture(t, `api lookup(): Int @rateLimit(max: 2, window: 1m) { return 3 }`)
	if len(fixture.Errors) > 0 {
		t.Fatal(fixture.Errors)
	}
	fixture.Files[0].Name = "origin/catalog.luxo"
	fixture.Files = append(fixture.Files, &ast.File{Name: "origin/auxiliary.luxo", APIs: []*ast.ApiDecl{{Name: "open"}}})
	for _, backend := range []string{"", "memory", "redis"} {
		choice := EntryBackends{RateLimit: backend}
		entries := generateModuleEntryFiles(fixture, "example.com/demo", choice)
		entries["embedded"] = generateEntryFile(fixture, "example.com/demo", choice)
		entries["gateway"] = generateGatewayEntry(fixture, "example.com/demo", choice)
		for _, name := range []string{"embedded", "catalog", "gateway", "auxiliary"} {
			code := string(entries[name])
			if code == "" {
				t.Fatalf("missing %s", name)
			}
			if strings.Count(code, entryStartupImport) != 1 || !strings.Contains(code, "entrypoint.ExitOnError(") {
				t.Fatalf("%s should share one startup failure handler", name)
			}
			if name == "auxiliary" {
				if strings.Contains(code, "LUXO_RATE_LIMIT") || strings.Contains(code, "redis") {
					t.Fatalf("unlimited entry depends on backend:\n%s", code)
				}
				continue
			}
			compiled := backend
			if compiled == "" {
				compiled = "memory"
			}
			if !strings.Contains(code, `entrypoint.ExitOnError("fatal: register backend selection:", env.CheckBackend("LUXO_RATE_LIMIT_BACKEND", "`+compiled+`"))`) {
				t.Errorf("%s lacks guard for %q", name, compiled)
			}
			for _, want := range []string{`"github.com/light-speak/luxo/pkg/lux/cache/redis"`, "redis.OpenRateLimit(", "options.RateLimitBackend = rateLimitStore", "rateLimitStore.Close()", "rateLimitStore.CheckReady"} {
				if strings.Contains(code, want) != (backend == "redis") {
					t.Errorf("%s/%s unexpected wiring for %q", name, backend, want)
				}
			}
		}
	}
}

func TestRateLimitCoexistsWithCache(t *testing.T) {
	for _, cache := range []string{"memory", "redis"} {
		for _, limits := range []string{"memory", "redis"} {
			modules := []moduleInfo{{name: "user", hasCache: true, hasRateLimit: true, hasUnaryAPIs: true}}
			code := string(emitEntryFile(modules, "example.com/demo", EntryBackends{Cache: cache, RateLimit: limits}))
			redis := 0
			if cache == "redis" || limits == "redis" {
				redis = 1
			}
			if strings.Count(code, `"github.com/light-speak/luxo/pkg/lux/cache/redis"`) != redis || strings.Count(code, "luvia.NewWithOptions(options)") != 1 ||
				!strings.Contains(code, "options.ResponseCache = responseCache") || strings.Contains(code, "options.RateLimitBackend") != (limits == "redis") ||
				strings.Contains(code, "cache.OpenMemory") != (cache == "memory") {
				t.Fatalf("cache=%s rate limit=%s\n%s", cache, limits, code)
			}
		}
	}
}

func TestRateLimitForStreamsRegisteredOnce(t *testing.T) {
	for _, extra := range []string{"", "\napi plain(): Int { return 1 }"} {
		fixture := analyzePermissionFixture(t, `api changes(): Int @stream @native @rateLimit(max: 3, window: 2s)`+extra)
		if len(fixture.Errors) > 0 {
			t.Fatal(fixture.Errors)
		}
		fixture.Files[0].Name = "origin/catalog.luxo"
		stream := string(generateStreamFile(fixture, "generated"))
		if !strings.Contains(stream, `router.RequireRateLimit("changes", 3, 2 * time.Second)`) || !strings.Contains(stream, `"time"`) {
			t.Fatalf("missing stream rate limit:\n%s", stream)
		}
		gateway := string(generateGatewayEntry(fixture, "demo", EntryBackends{RateLimit: "redis", Events: "memory"}))
		if !strings.Contains(gateway, ".RegisterStreams(") || !strings.Contains(gateway, "redis.OpenRateLimit(") || strings.Contains(gateway, "RequireRateLimit(") || strings.Contains(gateway, `"time"`) {
			t.Fatalf("gateway must use stream registration for the limit:\n%s", gateway)
		}
	}
}

func TestRateLimitedCRUDPreservesBodylessWrites(t *testing.T) {
	fixture := analyzePermissionFixture(t, `model Task @crud {
  id: Int @id @auto
  name: String
}
api createTask(name: String): Task @rateLimit(max: 3, window: 2s)
api updateTask(id: Int, name: String): Task @rateLimit(max: 5, window: 1m)
api getTask(): Int @stream @native @rateLimit(max: 1, window: 1h)`)
	if len(fixture.Errors) != 0 {
		t.Fatal(fixture.Errors)
	}
	fixture.Files[0].Name = "origin/catalog.luxo"
	handler := string(generateHandlerFile(fixture, "generated", nil))
	for _, method := range []struct{ api, handler, policy string }{
		{"createTask", "handleCreateTask", "3, 2 * time.Second"},
		{"updateTask", "handleUpdateTask", "5, time.Minute"},
	} {
		policy := `router.RequireRateLimit("` + method.api + `", ` + method.policy + ")"
		local := `router.HandleLocal("` + method.api + `", ` + method.handler + "(app))"
		for _, part := range []string{"func " + method.handler + "(", policy, local} {
			if n := strings.Count(handler, part); n != 1 {
				t.Errorf("found %d instances of %q, want one", n, part)
			}
		}
		if strings.Index(handler, policy) > strings.Index(handler, local) {
			t.Errorf("registered %s before its quota", method.api)
		}
	}
	if strings.Contains(handler, `"getTask"`) {
		t.Error("the stream must still replace the getTask CRUD handler")
	}
}

func TestRateLimitedStreamOverridesCRUD(t *testing.T) {
	for _, limit := range []string{"", " @rateLimit(max: 3, window: 2s)"} {
		fixture := analyzePermissionFixture(t, `model Task @crud { id: Int @id }
api getTask(): Int @stream @native`+limit)
		if len(fixture.Errors) > 0 {
			t.Fatal(fixture.Errors)
		}
		fixture.Files[0].Name = "origin/catalog.luxo"
		handler := string(generateHandlerFile(fixture, "generated", nil))
		if strings.Contains(handler, "func handleGetTask(") || strings.Contains(handler, `"getTask"`) {
			t.Fatal("the overridden CRUD handler must not be emitted or registered")
		}
		if !strings.Contains(handler, `router.HandleLocal("listTasks",`) {
			t.Fatal("an unrelated CRUD handler was removed")
		}
		stream := string(generateStreamFile(fixture, "generated"))
		if !strings.Contains(stream, `"getTask"`) || strings.Count(stream, `router.RequireRateLimit("getTask",`) != strings.Count(limit, "@rateLimit") {
			t.Fatalf("mismatched stream quota:\n%s", stream)
		}
	}
}

func TestRateLimitSelectionPreservesOtherBackends(t *testing.T) {
	old := EntryBackends{Events: "nats", Queue: "memory", Cache: "memory"}
	for _, option := range []string{"", "memory", "redis"} {
		got, err := old.WithRateLimit(option)
		want := old
		want.RateLimit = option
		if err != nil || got != want || old.RateLimit != "" {
			t.Fatalf("selection=%+v, err=%v", got, err)
		}
	}
	if _, err := old.WithRateLimit("none"); err == nil {
		t.Fatal("disabled rate limit accepted")
	}
}

func TestRateLimitStartupBeforeMigration(t *testing.T) {
	fixture := analyzePermissionFixture(t, `model Task @crud { id: Int @id }
api lookup(): Int @rateLimit(max: 2, window: 1m) { return 3 }`)
	if len(fixture.Errors) > 0 {
		t.Fatal(fixture.Errors)
	}
	fixture.Files[0].Name = "origin/catalog.luxo"
	for _, backend := range []string{"memory", "redis"} {
		choice := EntryBackends{RateLimit: backend}
		entries := generateModuleEntryFiles(fixture, "example.com/demo", choice)
		entries["embedded"] = generateEntryFile(fixture, "example.com/demo", choice)
		for _, name := range []string{"embedded", "catalog"} {
			code := string(entries[name])
			migration := strings.Index(code, "migrate.EnsureDatabase(")
			guard := strings.Index(code, "LUXO_RATE_LIMIT_BACKEND")
			connect := strings.Index(code, "redis.OpenRateLimit(")
			if guard < 0 || guard >= migration || backend == "redis" && (connect < guard || connect >= migration) {
				t.Errorf("%s/%s: guard=%d redis=%d migration=%d", name, backend, guard, connect, migration)
			}
		}
	}
}

func TestRateLimitReadinessWithoutRPCListener(t *testing.T) {
	fixture := analyzePermissionFixture(t, `api lookup(): Int @rateLimit(max: 2, window: 1m) { return 3 }`)
	fixture.Files[0].Name = "origin/catalog.luxo"
	app, err := GenerateEntryFileChecked(fixture, "example.com/demo", EntryBackends{RateLimit: "redis"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(app, []byte("gw.ServeWithReadiness(Version, rateLimitStore.CheckReady)")) || bytes.Contains(app, []byte("gw.Serve(Version)")) {
		t.Fatal("cluster mode must check the same Redis store even without an RPC listener")
	}
}

func TestRateLimitGenerationRejectsIncompletePolicy(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		fixture := analyzePermissionFixture(t, `api lookup(): Int @rateLimit(max: 2, window: 1m) { return 3 }`)
		api := fixture.Files[0].APIs[0]
		if duplicate {
			api.Directives = append(api.Directives, api.Directives[0])
		} else {
			api.Directives[0].Args = nil
		}
		if _, err := GenerateGatewayEntryChecked(fixture, "demo"); err == nil || !strings.Contains(err.Error(), "@rateLimit") {
			t.Fatalf("policy was silently lost: %v", err)
		}
	}
}
