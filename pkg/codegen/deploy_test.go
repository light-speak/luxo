package codegen

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
	"gopkg.in/yaml.v3"
)

func TestComposeInheritsJWTEnvironmentForApplicationServices(t *testing.T) {
	files := GenerateDeployFiles(makeHelmResult("user", "post"), "myapp")
	var compose struct {
		Services map[string]struct {
			Environment map[string]*string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(files.DockerCompose, &compose); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gateway", "user", "post"} {
		for _, key := range []string{"JWT_SECRET", "JWT_EXPIRES", "JWT_REFRESH", "JWT_REFRESH_EXPIRES"} {
			value, present := compose.Services[name].Environment[key]
			if !present || value != nil {
				t.Errorf("service %s must inherit %s without a default value", name, key)
			}
		}
	}
	for _, name := range []string{"postgres", "redis"} {
		if _, present := compose.Services[name].Environment["JWT_SECRET"]; present {
			t.Errorf("infrastructure service %s received the JWT secret", name)
		}
	}
}

func TestComposePreservesDatabasePrefix(t *testing.T) {
	for _, project := range []string{"001", "1e3", "null", "true", "my-app"} {
		t.Run(project, func(t *testing.T) {
			files, err := GenerateDeployFilesChecked(makeHelmResult("user", "post"), project, EntryBackends{})
			if err != nil {
				t.Fatal(err)
			}
			var compose struct {
				Services map[string]struct {
					Environment map[string]any `yaml:"environment"`
				} `yaml:"services"`
			}
			if err := yaml.Unmarshal(files.DockerCompose, &compose); err != nil {
				t.Fatal(err)
			}
			for _, service := range []string{"user", "post"} {
				value := compose.Services[service].Environment["DATABASE_PREFIX"]
				if value != project {
					t.Errorf("%s DATABASE_PREFIX = %v (%T), want string %q", service, value, value, project)
				}
			}
		})
	}
}

func TestGeneratedToolchainMatchesCoreModule(t *testing.T) {
	data, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	var version string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "go" {
			version = fields[1]
			break
		}
	}
	if version == "" {
		t.Fatal("core module must declare its Go version")
	}
	project := InitProject("example.com/toolchain")
	if !strings.Contains(string(project.Files["go.mod"]), "\ngo "+version+"\n") {
		t.Fatalf("new projects must use the core Go version %s", version)
	}
	want := "FROM golang:" + version + "-alpine AS builder\n"
	if !strings.Contains(string(generateDockerfile([]moduleInfo{{name: "user"}}, nil, dockerEntryPaths{})), want) {
		t.Fatalf("generated Dockerfile must use the core Go version %s", version)
	}
}

func TestGenerateDockerfileStagesOptionalMigrations(t *testing.T) {
	dockerfile := string(generateDockerfile([]moduleInfo{{name: "user"}, {name: "post"}}, nil, dockerEntryPaths{}))
	mkdir := strings.Index(dockerfile, "mkdir -p /app/migrations")
	projectCopy := strings.Index(dockerfile, "COPY . .\n")
	migrationCopy := "COPY --from=builder /app/migrations/ /app/migrations/\n"
	if mkdir < 0 || projectCopy < mkdir || strings.Count(dockerfile, migrationCopy) != 2 {
		t.Fatalf("builder must stage an empty migrations directory before copying project files:\n%s", dockerfile)
	}
}

func TestComposeAndDockerModuleNameCollisions(t *testing.T) {
	modules := []moduleInfo{
		{name: "gateway"}, {name: "postgres"}, {name: "builder"},
		{name: "module-gateway"}, {name: "nats"}, {name: "redis", hasCache: true},
		{name: "read", hasLoaders: true, hasExtend: true},
	}
	backends := composeBackends{selection: EntryBackends{Queue: "nats", Cache: "redis"}}
	files := renderDeployFiles(modules, "probe", backends)
	var compose struct {
		Services map[string]struct {
			Build       struct{ Target string }
			Environment map[string]string
			DependsOn   map[string]struct{} `yaml:"depends_on"`
		}
	}
	if err := yaml.Unmarshal(files.DockerCompose, &compose); err != nil {
		t.Fatal(err)
	}
	targets := map[string]string{
		"gateway": "gateway-run", "module-gateway-2": "module-gateway-2-run",
		"module-postgres": "postgres-run", "builder": "module-builder-run",
		"module-gateway": "module-gateway-run", "module-nats": "nats-run",
		"module-redis": "redis-run", "read": "read-run",
	}
	for service, want := range targets {
		if got := compose.Services[service].Build.Target; got != want {
			t.Errorf("%s target = %q, want %q", service, got, want)
		}
		if service != "gateway" {
			if _, exists := compose.Services["gateway"].DependsOn[service]; !exists {
				t.Errorf("gateway has no dependency on %s", service)
			}
		}
	}
	for _, consumer := range []string{"gateway", "read"} {
		env := compose.Services[consumer].Environment
		for module, service := range map[string]string{"GATEWAY": "module-gateway-2", "POSTGRES": "module-postgres", "NATS": "module-nats", "REDIS": "module-redis"} {
			key := module + "_SERVICE_ADDR"
			if want := "${" + key + ":-" + service + ":9000}"; env[key] != want {
				t.Errorf("%s %s = %q, want %q", consumer, key, env[key], want)
			}
		}
	}
	if env := compose.Services["module-redis"].Environment; env["DATABASE_HOST"] != "postgres" ||
		env["NATS_URL"] != "nats://nats:4222" || env["REDIS_URL"] != "redis://redis:6379" {
		t.Errorf("module backend addresses changed: %#v", env)
	}
	docker := string(files.Dockerfile)
	for _, want := range []string{
		"FROM builder AS module-gateway-2\n",
		"go build -o /service ./lucis/modules/gateway/\n",
		"FROM builder AS module-builder\n",
		"COPY --from=module-gateway-2 /service /usr/local/bin/service\n",
		"COPY --from=module-builder /service /usr/local/bin/service\n",
	} {
		if !strings.Contains(docker, want) {
			t.Errorf("missing %q in Dockerfile", want)
		}
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(docker, "\n") {
		if _, stage, declared := strings.Cut(line, " AS "); strings.HasPrefix(line, "FROM ") && declared {
			name := strings.ToLower(stage)
			if seen[name] {
				t.Errorf("duplicate Docker stage %q", stage)
			}
			seen[name] = true
		}
	}
	for service, stage := range targets {
		if !seen[stage] {
			t.Errorf("Compose service %s references missing stage %s", service, stage)
		}
	}
}

func TestGenerateDeployFilesLargeProject(t *testing.T) {
	modules := largeDeployModuleNames()
	const project = "001"
	files, err := GenerateDeployFilesChecked(makeHelmResult(modules...), project, EntryBackends{Queue: "nats"})
	if err != nil {
		t.Fatal(err)
	}
	if files == nil {
		t.Fatal("no deployment files were generated")
	}
	const initialCapacity = 64 << 10
	if len(files.Dockerfile) <= initialCapacity || len(files.DockerCompose) <= initialCapacity {
		t.Fatalf("large fixture must grow both outputs: Dockerfile %d bytes, Compose %d bytes", len(files.Dockerfile), len(files.DockerCompose))
	}
	var compose struct {
		Services map[string]struct {
			Build       struct{ Target string }
			Environment map[string]string
			DependsOn   map[string]struct{ Condition string } `yaml:"depends_on"`
		}
		Volumes map[string]struct{}
	}
	if err := yaml.Unmarshal(files.DockerCompose, &compose); err != nil {
		t.Fatal(err)
	}
	if len(compose.Services) != len(modules)+3 {
		t.Fatalf("services = %d, want %d", len(compose.Services), len(modules)+3)
	}
	if _, ok := compose.Volumes["natsdata"]; !ok {
		t.Error("Compose output omitted final JetStream volume")
	}
	gateway := compose.Services["gateway"]
	if gateway.Environment["GATEWAY_SERVICE_ADDR"] != "${GATEWAY_SERVICE_ADDR:-module-gateway:9000}" {
		t.Error("gateway lost the RPC address for the renamed module")
	}
	docker := string(files.Dockerfile)
	if !strings.HasSuffix(docker, "COPY --from=gateway /service /usr/local/bin/service\nENTRYPOINT [\"service\"]\n") {
		t.Error("Dockerfile omitted the end of the gateway runtime stage")
	}

	for _, module := range modules {
		service, stage, entry := module, module, "lucis/"+module
		switch module {
		case "gateway":
			service, stage, entry = "module-gateway", "module-gateway", "lucis/modules/gateway"
		case "postgres":
			service = "module-postgres"
		case "builder":
			stage = "module-builder"
		}
		if prefix := compose.Services[service].Environment["DATABASE_PREFIX"]; prefix != project {
			t.Errorf("service %s database prefix = %q, want %q", service, prefix, project)
		}
		if target := compose.Services[service].Build.Target; target != stage+"-run" {
			t.Errorf("service %s target = %q, want %s-run", service, target, stage)
		}
		if depended := gateway.DependsOn[service].Condition; depended != "service_started" {
			t.Errorf("gateway dependency %s = %q, want service_started", service, depended)
		}
		if !strings.Contains(docker, "FROM builder AS "+stage+"\nRUN CGO_ENABLED=0 go build -o /service ./"+entry+"/\n") ||
			!strings.Contains(docker, "FROM alpine:3.24 AS "+stage+"-run\nWORKDIR /app\nCOPY --from="+stage+" /service /usr/local/bin/service\n") {
			t.Errorf("Dockerfile omitted the exact build or runtime stage for %s", module)
		}
	}
}

func largeDeployModuleNames() []string {
	modules := make([]string, 300)
	copy(modules, []string{"gateway", "postgres", "builder"})
	for i := 3; i < len(modules); i++ {
		modules[i] = fmt.Sprintf("service_%03d", i)
	}
	return modules
}

func TestComposeOptionalNamesWithoutInfrastructure(t *testing.T) {
	modules := []moduleInfo{{name: "nats"}, {name: "redis", hasCache: true}}
	files := renderDeployFiles(modules, "probe", composeBackends{selection: EntryBackends{Cache: "memory"}})
	dockerCompose := string(files.DockerCompose)
	for _, name := range []string{"nats", "redis"} {
		if strings.Count(dockerCompose, "\n  "+name+":\n") != 1 || strings.Contains(dockerCompose, "\n  module-"+name+":\n") {
			t.Errorf("%s should keep its service name when its infrastructure is absent", name)
		}
	}
}

func TestDeploymentAliasesReserveBothDockerStageNames(t *testing.T) {
	modules := []moduleInfo{
		{name: "worker"}, {name: "worker-run"}, {name: "module-worker-run"},
		{name: "Builder"}, {name: "normal"},
	}
	names := planDeploymentAliases(modules, "-run", "builder", "gateway", "gateway-run")
	for module, want := range map[string]string{
		"worker": "worker", "worker-run": "module-worker-run-2",
		"module-worker-run": "module-worker-run", "Builder": "module-builder", "normal": "normal",
	} {
		if got := names.name(module); got != want {
			t.Errorf("%s assigned %s, want %s", module, got, want)
		}
	}
	normal := []moduleInfo{{name: "user"}, {name: "post"}}
	if names := planDeploymentAliases(normal, "-run", "builder", "gateway", "gateway-run"); names != nil {
		t.Errorf("non-colliding module names should not allocate an alias map: %#v", names)
	}
}

func TestGenerateDeployFiles_Basic(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/user.luxo",
				Models: []*ast.ModelDecl{{
					Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
					Name:       "User",
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
			},
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
					Name:       "Post",
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
			},
		},
	}

	files := GenerateDeployFiles(result, "myapp")
	if files == nil {
		t.Fatal("should generate deploy files")
	}

	// Dockerfile checks
	df := string(files.Dockerfile)
	checks := []string{
		"FROM golang:1.27.4-alpine AS builder",
		"FROM builder AS user",
		"FROM builder AS post",
		"FROM builder AS gateway",
		"FROM alpine:3.24 AS user-run",
		"FROM alpine:3.24 AS post-run",
		"CGO_ENABLED=0 go build",
		"./lucis/user/",
		"./lucis/post/",
		"./lucis/gateway/",
		"ENTRYPOINT",
		"migrations",
	}
	for _, check := range checks {
		if !strings.Contains(df, check) {
			t.Errorf("Dockerfile missing %q", check)
		}
	}

	// docker-compose checks
	dc := string(files.DockerCompose)
	dcChecks := []string{
		"services:",
		"postgres:",
		"image: postgres:17-alpine",
		"redis:",
		"user:",
		"post:",
		"gateway:",
		"DATABASE_DRIVER: pg",
		"POSTGRES_USER: ${DATABASE_USER:-postgres}",
		"POSTGRES_PASSWORD: ${DATABASE_PASSWORD:-postgres}",
		`DATABASE_PREFIX: "myapp"`,
		"APP_PORT:",
		"LUXO_PORT:",
		"GATEWAY_PORT",
		"CORS_ORIGIN",
		`APP_ENV: "production"`,
		`LUXO_API_TRANSPORT: "${LUXO_API_TRANSPORT:-}"`,
		`LRPC_MAX_OPEN: "${LRPC_MAX_OPEN:-}"`,
		`LRPC_UNARY_RESERVE: "${LRPC_UNARY_RESERVE:-}"`,
		"volumes:",
		"pgdata:",
		"depends_on:",
		"service_healthy",
		"service_started",
	}
	for _, check := range dcChecks {
		if !strings.Contains(dc, check) {
			t.Errorf("docker-compose missing %q", check)
		}
	}
	if strings.Contains(dc, ":-luxo}") {
		t.Fatal("generated compose must not use the removed luxo database credentials")
	}
}

func TestGenerateDeployFiles_Empty(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{}}
	files := GenerateDeployFiles(result, "myapp")
	if files != nil {
		t.Error("should return nil for empty project")
	}
}

func TestGenerateDeployFiles_WithEvents(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/order.luxo",
				Models: []*ast.ModelDecl{{
					Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
					Name:       "Order",
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
				Events: []*ast.EventDecl{
					{Name: "OrderCreated"},
				},
			},
		},
	}

	files := GenerateDeployFiles(result, "shop")
	dc := string(files.DockerCompose)

	// Should include NATS for event bus
	if !strings.Contains(dc, "nats:") {
		t.Error("should include NATS when events exist")
	}
	if !strings.Contains(dc, "NATS_URL") {
		t.Error("should set NATS_URL for event-aware modules")
	}
}

func TestGenerateDeployFiles_NoEvents(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/user.luxo",
				Models: []*ast.ModelDecl{{
					Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
					Name:       "User",
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
			},
		},
	}

	files := GenerateDeployFiles(result, "myapp")
	dc := string(files.DockerCompose)

	if strings.Contains(dc, "nats:") {
		t.Error("should NOT include NATS when no events")
	}
}

func TestGenerateDeployFilesCheckedBackends(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{
		{Name: "origin/watch.luxo", APIs: []*ast.ApiDecl{{Name: "watchValue", Directives: []*ast.Directive{{Name: "stream"}}}}},
		{Name: "origin/order.luxo", Events: []*ast.EventDecl{{Name: "OrderCreated"}}},
		{Name: "origin/read.luxo", APIs: []*ast.ApiDecl{{Name: "readValue", Directives: []*ast.Directive{{Name: "cache"}}}}},
	}}
	for _, sample := range []struct {
		name             string
		selection        EntryBackends
		natsConsumers    []string
		jetstream, redis bool
	}{
		{"memory", EntryBackends{Events: "memory", Queue: "memory", Cache: "memory"}, nil, false, false},
		{"event", EntryBackends{Events: "nats", Cache: "memory"}, []string{"watch", "order", "gateway"}, false, false},
		{"queue", EntryBackends{Events: "memory", Queue: "nats", Cache: "memory"}, []string{"watch", "order", "read"}, true, false},
		{"remote", EntryBackends{Events: "nats", Queue: "nats", Cache: "redis"}, []string{"watch", "order", "read", "gateway"}, true, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			files, err := GenerateDeployFilesChecked(result, "shop", sample.selection)
			if err != nil {
				t.Fatal(err)
			}
			checkComposeBackends(t, files.DockerCompose, sample.natsConsumers, sample.jetstream, sample.redis)
		})
	}
}

type composeManifest struct {
	Services map[string]struct {
		Environment map[string]string
		DependsOn   map[string]struct{ Condition string } `yaml:"depends_on"`
		Command     []string
		Volumes     []string
		Healthcheck struct{ Test []string }
	}
	Volumes map[string]struct{}
}

func readComposeManifest(t *testing.T, manifest []byte) composeManifest {
	t.Helper()
	var config composeManifest
	if err := yaml.Unmarshal(manifest, &config); err != nil {
		t.Fatal(err)
	}
	return config
}

func checkComposeBackends(t *testing.T, manifest []byte, natsConsumers []string, jetstream, redis bool) {
	t.Helper()
	config := readComposeManifest(t, manifest)
	nats, hasNATS := config.Services["nats"]
	redisService, hasRedis := config.Services["redis"]
	if hasNATS != (len(natsConsumers) > 0) || hasRedis != redis {
		t.Fatalf("infrastructure: NATS = %v, Redis = %v", hasNATS, hasRedis)
	}
	_, hasNATSVolume := config.Volumes["natsdata"]
	if hasNATSVolume != jetstream || (len(nats.Volumes) > 0) != jetstream || (len(nats.Command) > 0 && nats.Command[0] == "-js") != jetstream {
		t.Fatalf("JetStream command or storage mismatch: %+v, %v", nats, config.Volumes)
	}
	if hasNATS && len(nats.Healthcheck.Test) == 0 || redis && len(redisService.Healthcheck.Test) == 0 {
		t.Fatal("infrastructure needs a health check")
	}
	checkComposeCacheSettings(t, config.Services["read"].Environment)
	for _, name := range []string{"watch", "order", "read", "gateway"} {
		service := config.Services[name]
		checkComposeServiceConnection(t, name, "NATS_URL", "nats://nats:4222", service.Environment, service.DependsOn["nats"].Condition, slices.Contains(natsConsumers, name))
		const natsQueueProbe = "LUXO_NATS_JETSTREAM_READINESS"
		strict, hasStrict := service.Environment[natsQueueProbe]
		if hasStrict != (jetstream && name != "gateway") || hasStrict && strict != "${LUXO_NATS_JETSTREAM_READINESS:-true}" {
			t.Errorf("%s JetStream readiness = %q, present=%t", name, strict, hasStrict)
		}
		checkComposeServiceConnection(t, name, "REDIS_URL", "redis://redis:6379", service.Environment, service.DependsOn["redis"].Condition, redis && name == "read")
		if name != "read" && service.Environment["LUXO_CACHE_PROJECT"] != "" {
			t.Fatalf("service %s got cache settings", name)
		}
	}
}

func checkComposeServiceConnection(t *testing.T, service, key, url string, env map[string]string, condition string, required bool) {
	t.Helper()
	wantURL, wantCondition := "", ""
	if required {
		wantURL, wantCondition = url, "service_healthy"
	}
	if env[key] != wantURL || condition != wantCondition {
		t.Fatalf("service %s: %s = %q, dependency = %q, want %q and %q", service, key, env[key], condition, wantURL, wantCondition)
	}
}

func checkComposeCacheSettings(t *testing.T, env map[string]string) {
	t.Helper()
	for _, name := range []string{
		"LUXO_CACHE_PROJECT", "LUXO_CACHE_ENVIRONMENT", "LUXO_CACHE_REVISION",
		"LUXO_CACHE_ORIGIN_CONCURRENCY", "LUXO_CACHE_ORIGIN_MAX_WAITERS", "LUXO_CACHE_ORIGIN_WAIT_TIMEOUT",
	} {
		if env[name] != "${"+name+":?set "+name+"}" {
			t.Fatalf("cache requires explicit %s, got %q", name, env[name])
		}
	}
}

func TestGenerateDeployFilesCheckedRejectsInvalidResult(t *testing.T) {
	invalid := analyzePermissionFixture(t, "type Detail { level: Int }\nmodel Record { id: Int @id detail: Detail }")
	for _, sample := range []struct {
		result     *semantic.Result
		diagnostic string
	}{
		{nil, "requires a semantic result"},
		{invalid, "has no database mapping"},
	} {
		files, err := GenerateDeployFilesChecked(sample.result, "shop", EntryBackends{})
		if files != nil || err == nil || !strings.Contains(err.Error(), sample.diagnostic) {
			t.Fatalf("invalid result: generated=%v error=%v", files != nil, err)
		}
	}
}

func TestGenerateDeployFilesCheckedRejectsInvalidBackends(t *testing.T) {
	result := analyzePermissionFixture(t, `
event OrderCreated(id: Int)
on OrderCreated @native
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	for _, sample := range []struct {
		name       string
		selection  EntryBackends
		diagnostic string
	}{
		{"missing events backend", EntryBackends{}, "events/streams require an explicit memory or nats build backend"},
		{"unsupported queue backend", EntryBackends{Events: "memory", Queue: "invalid"}, `unsupported queue backend "invalid"`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			files, err := GenerateDeployFilesChecked(result, "shop", sample.selection)
			if files != nil || err == nil || !strings.Contains(err.Error(), sample.diagnostic) {
				t.Fatalf("generated=%v error=%v", files != nil, err)
			}
		})
	}
}

func TestGenerateDeployFiles_ProjectNameInContainerNames(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name:       "User",
				Directives: []*ast.Directive{{Name: "crud"}},
			}},
		}},
	}

	files := GenerateDeployFiles(result, "acme")
	dc := string(files.DockerCompose)

	if !strings.Contains(dc, "container_name: acme-pg") {
		t.Error("postgres container should use project name")
	}
	if !strings.Contains(dc, "container_name: acme-redis") {
		t.Error("redis container should use project name")
	}
}

func TestGenerateDockerfile_MultiModuleBuildStages(t *testing.T) {
	modules := []moduleInfo{
		{name: "auth"},
		{name: "payment"},
		{name: "order"},
	}
	df := string(generateDockerfile(modules, nil, dockerEntryPaths{}))

	// Each module should have a build stage + runtime stage
	for _, m := range modules {
		if !strings.Contains(df, "FROM builder AS "+m.name) {
			t.Errorf("missing build stage for %s", m.name)
		}
		if !strings.Contains(df, "FROM alpine:3.24 AS "+m.name+"-run") {
			t.Errorf("missing runtime stage for %s", m.name)
		}
	}

	// Gateway always included
	if !strings.Contains(df, "FROM builder AS gateway") {
		t.Error("missing gateway build stage")
	}
	if !strings.Contains(df, "FROM alpine:3.24 AS gateway-run") {
		t.Error("missing gateway runtime stage")
	}
}

func TestComposeEntrySpellingAndImageNames(t *testing.T) {
	result := makeHelmResult("Post", "Gateway", "Builder", "Order_Items")
	files, err := GenerateDeployFilesChecked(result, "shop", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	dockerfile, manifest := string(files.Dockerfile), string(files.DockerCompose)
	for _, tc := range []struct{ service, stage, directory string }{
		{"post", "post", "lucis/Post"},
		{"module-gateway", "module-gateway", "lucis/modules/Gateway"},
		{"builder", "module-builder", "lucis/Builder"},
		{"order_items", "order_items", "lucis/Order_Items"},
	} {
		if !strings.Contains(dockerfile, "FROM builder AS "+tc.stage+"\nRUN CGO_ENABLED=0 go build -o /service ./"+tc.directory+"/\n") ||
			!strings.Contains(dockerfile, " AS "+tc.stage+"-run\n") ||
			!strings.Contains(dockerfile, "COPY --from="+tc.stage+" /service") {
			t.Errorf("wrong Docker path or stage for %+v", tc)
		}
		if !strings.Contains(manifest, "\n  "+tc.service+":\n    build: { context: ., target: "+tc.stage+"-run }") ||
			!strings.Contains(manifest, "\n      "+tc.service+": { condition: service_started }") {
			t.Errorf("incorrect service mapping for %+v", tc)
		}
	}
	if !strings.Contains(manifest, "POST_SERVICE_ADDR: \"${POST_SERVICE_ADDR:-post:9000}\"") {
		t.Error("the RPC client must address the emitted service")
	}
}

func TestComposeResolvesOnlySpellingOfEntryDirectories(t *testing.T) {
	result := makeHelmResult("Post", "App")
	files, err := GenerateDeployFilesWithOptions(result, "example", ComposeOptions{
		EntryDirectory: func(dir string) (string, error) { return strings.ToUpper(dir), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, physical := range []string{"LUCIS/POST", "LUCIS/MODULES/APP", "LUCIS/GATEWAY"} {
		if !strings.Contains(string(files.Dockerfile), "go build -o /service ./"+physical+"/\n") {
			t.Errorf("Docker build omitted %s", physical)
		}
	}
	for _, dir := range []string{"lucis/Post", "lucis/gateway"} {
		for _, fail := range []bool{true, false} {
			resolve := func(s string) (string, error) {
				if s != dir {
					return s, nil
				}
				if fail {
					return "", fmt.Errorf("failed to inspect %s", dir)
				}
				return "lucis/other", nil
			}
			files, err = GenerateDeployFilesWithOptions(result, "example", ComposeOptions{EntryDirectory: resolve})
			if files != nil || err == nil || !strings.Contains(err.Error(), dir) {
				t.Errorf("unexpected resolution result for %q, fail %v: %v", dir, fail, err)
			}
		}
	}
}

func TestUnusableDockerSeparatorsKeepModuleIdentity(t *testing.T) {
	modules := []string{"_Shop", "Shop_", "Shop___Parts", "shop", "shop__parts", "shop_parts", "___", "_Gateway", "_1worker", "__0", "_3" + strings.Repeat("a", 64)}
	for _, names := range [][]string{modules, {"_worker"}, {"worker_"}, {"worker___parts"}} {
		checkExternalImageNames(t, names)
	}
}

func checkExternalImageNames(t *testing.T, modules []string) {
	t.Helper()
	result := makeHelmResult(modules...)
	built, err := GenerateDeployFilesChecked(result, "probe", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	chart, err := GenerateHelmFilesChecked(result, "probe", EntryBackends{})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Services map[string]struct {
			Build       struct{ Target string }
			Environment map[string]string
			DependsOn   map[string]struct{} `yaml:"depends_on"`
		}
	}
	if err := yaml.Unmarshal(built.DockerCompose, &config); err != nil {
		t.Fatal(err)
	}
	gateway := config.Services["gateway"]
	known := map[string]string{"gateway": "gateway"}
	// This repository component is also a Dockerfile build stage.
	valid := regexp.MustCompile(`^[a-z][a-z0-9]*((_|__|-+)[a-z0-9]+)*$`)
	for _, module := range modules {
		tmpl := string(chart.Files["templates/module-"+module+"-deployment.yaml"])
		_, tail, found := strings.Cut(tmpl, "{{ .Values.image.repository }}/")
		image, _, tag := strings.Cut(tail, ":{{ .Values.image.tag }}")
		if !found || !tag || !valid.MatchString(image) || known[image] != "" {
			t.Errorf("module %q has invalid or shared image %q", module, image)
			continue
		}
		known[image] = module
		if got := config.Services[image].Build.Target; got != image+"-run" {
			t.Errorf("%s build target %q does not match %q", module, got, image)
		}
		if _, ok := gateway.DependsOn[image]; !ok {
			t.Errorf("gateway missing dependency %q", image)
		}
		if !strings.Contains(string(built.Dockerfile), "FROM builder AS "+image+"\nRUN CGO_ENABLED=0 go build -o /service ./lucis/"+module+"/\n") {
			t.Errorf("missing build for %s as %s", module, image)
		}
		if image != module {
			key := strings.ToUpper(module) + "_SERVICE_ADDR"
			if got := gateway.Environment[key]; got != "${"+key+":-"+image+":9000}" {
				t.Errorf("%s maps to %q", key, got)
			}
		}
		if !strings.Contains(tmpl, ".Values.modules."+module+".port") {
			t.Errorf("lost original values key for %q", module)
		}
		if one := GenerateHelmFiles(makeHelmResult(module), "probe"); !strings.Contains(string(one.Files["templates/module-"+module+"-deployment.yaml"]), "{{ .Values.image.repository }}/"+image+":") {
			t.Errorf("adding a sibling retargeted image for %q", module)
		}
	}
}

func TestDockerAliasesStayWithinOneDNSLabel(t *testing.T) {
	lower := "worker___" + strings.Repeat("archive", 11)
	for _, spelling := range []string{lower, "_" + strings.Repeat("_", 128), "_1worker", "123", "_3" + strings.Repeat("a", 64), "_worker", "worker_", "worker___archive"} {
		name := dockerModuleName(spelling)
		if !isHelmModuleLabel(name) || name == spelling {
			t.Errorf("invalid DNS label %q for module %q", name, spelling)
		}
	}
	if dockerModuleName(lower) == dockerModuleName(lower+"b") {
		t.Fatal("truncation reused the image for a different module")
	}
}
