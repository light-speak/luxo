package codegen

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func rateLimitDeployResult() *semantic.Result {
	return &semantic.Result{Files: []*ast.File{
		{Name: "origin/live.luxo", APIs: []*ast.ApiDecl{{Name: "subscribe", Directives: []*ast.Directive{{Name: "stream"}, {Name: "rateLimit"}}}}},
		{Name: "origin/mixed.luxo", APIs: []*ast.ApiDecl{{Name: "read", Directives: []*ast.Directive{{Name: "cache"}, {Name: "rateLimit"}}}}},
		{Name: "origin/cached.luxo", APIs: []*ast.ApiDecl{{Name: "lookup", Directives: []*ast.Directive{{Name: "cache"}}}}},
		{Name: "origin/plain.luxo", APIs: []*ast.ApiDecl{{Name: "check"}}},
	}}
}

func rateLimitDeployFiles(t *testing.T, result *semantic.Result, selection EntryBackends) (*DeployFiles, *HelmFiles) {
	t.Helper()
	compose, err := GenerateDeployFilesChecked(result, "demo", selection)
	if err != nil {
		t.Fatal(err)
	}
	helm, err := GenerateHelmFilesChecked(result, "demo", selection)
	if err != nil {
		t.Fatal(err)
	}
	return compose, helm
}

func TestDeploySharedRateLimit(t *testing.T) {
	result := rateLimitDeployResult()
	for _, selection := range []EntryBackends{
		{Events: "nats", Cache: "memory"},
		{Events: "nats", Cache: "redis", RateLimit: "memory"},
		{Events: "nats", Cache: "memory", RateLimit: "redis"},
		{Events: "nats", Cache: "redis", RateLimit: "redis"},
	} {
		t.Run(selection.Cache+"/"+selection.RateLimit, func(t *testing.T) {
			compose, chart := rateLimitDeployFiles(t, result, selection)
			config := readComposeManifest(t, compose.DockerCompose)
			values := string(chart.Files["values.yaml"])
			usesRedis := selection.Cache == "redis" || selection.RateLimit == "redis"
			if (len(config.Services["redis"].Healthcheck.Test) > 0) != usesRedis ||
				strings.Contains(values, "  url: redis://redis:6379") != usesRedis ||
				strings.Contains(values, "\nrateLimit:\n") != (selection.RateLimit == "redis") {
				t.Fatal("Redis infrastructure or rate limit values mismatch")
			}
			for _, name := range []string{"gateway", "live", "mixed", "cached", "plain"} {
				checkRateLimitDeployment(t, name, selection, config, chart)
			}
		})
	}
}

func checkRateLimitDeployment(t *testing.T, name string, selection EntryBackends, config composeManifest, chart *HelmFiles) {
	t.Helper()
	cache := name == "cached" || name == "mixed"
	shared := selection.RateLimit == "redis" && (name == "gateway" || name == "live" || name == "mixed")
	redis := shared || cache && selection.Cache == "redis"
	service := config.Services[name]
	env := service.Environment
	checkComposeServiceConnection(t, name, "REDIS_URL", "redis://redis:6379", env, service.DependsOn["redis"].Condition, redis)
	wantBackend, wantNamespace := "", ""
	if shared {
		wantBackend = "redis"
		wantNamespace = "${LUXO_RATE_LIMIT_NAMESPACE:-${COMPOSE_PROJECT_NAME:?set COMPOSE_PROJECT_NAME}}"
	}
	if env["LUXO_RATE_LIMIT_BACKEND"] != wantBackend || env["LUXO_RATE_LIMIT_NAMESPACE"] != wantNamespace ||
		(env["LUXO_CACHE_PROJECT"] != "") != cache {
		t.Errorf("unexpected settings for %s: %v", name, env)
	}
	file := name
	if name != "gateway" {
		file = "module-" + name
	}
	source := string(chart.Files["templates/"+file+"-deployment.yaml"])
	for key, want := range map[string]bool{
		"REDIS_URL": redis, "LUXO_RATE_LIMIT_BACKEND": shared, "LUXO_RATE_LIMIT_NAMESPACE": shared,
		"LUXO_CACHE_PROJECT": cache, "NATS_URL": selection.Events == "nats" && (name == "gateway" || name == "live"),
	} {
		if count := strings.Count(source, "- name: "+key+"\n"); count > 1 || (count == 1) != want {
			t.Errorf("%s: found %d declarations of %s, required = %v", file, count, key, want)
		}
	}
}

func TestDeployUnusedRateLimitDoesNotRequireRedis(t *testing.T) {
	result := makeHelmResult("user")
	local, chart := rateLimitDeployFiles(t, result, EntryBackends{})
	remote, shared := rateLimitDeployFiles(t, result, EntryBackends{RateLimit: "redis"})
	if !bytes.Equal(local.DockerCompose, remote.DockerCompose) || !maps.EqualFunc(chart.Files, shared.Files, bytes.Equal) {
		t.Fatal("an unused rate limit backend changed the deployment")
	}
}

func TestDeployRateLimitWithoutCache(t *testing.T) {
	result := rateLimitDeployResult()
	result.Files = result.Files[:1]
	for _, backend := range []string{"", "memory", "redis"} {
		selection := EntryBackends{Events: "memory", RateLimit: backend}
		compose, chart := rateLimitDeployFiles(t, result, selection)
		config := readComposeManifest(t, compose.DockerCompose)
		_, hasRedis := config.Services["redis"]
		if hasRedis != (backend == "redis") || bytes.Contains(chart.Files["values.yaml"], []byte("responseCache:")) {
			t.Fatalf("incorrect infrastructure for rate limiter %q", backend)
		}
		for _, name := range []string{"gateway", "live"} {
			checkRateLimitDeployment(t, name, selection, config, chart)
		}
	}
}

func TestHelmRateLimitRendering(t *testing.T) {
	result := rateLimitDeployResult()
	result.Files = result.Files[:1]
	chart, err := GenerateHelmFilesChecked(result, "demo", EntryBackends{Events: "nats", RateLimit: "redis"})
	if err != nil {
		t.Fatal(err)
	}
	render := renderHelmDeployment(t, chart)
	for _, file := range []string{"gateway", "module-live"} {
		data, err := render(file, "--namespace", "prod")
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, data)
		}
		c, _ := helmRenderedContainer(t, data)
		c.checkEnv(t, "REDIS_URL", "redis://redis:6379")
		c.checkEnv(t, "LUXO_RATE_LIMIT_BACKEND", "redis")
		c.checkEnv(t, "LUXO_RATE_LIMIT_NAMESPACE", "prod/demo")
		data, err = render(file, "--set-string", "redis.existingSecret=quota-redis,redis.url=rediss://unused:unused@example.invalid,rateLimit.namespace=001")
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, data)
		}
		c, _ = helmRenderedContainer(t, data)
		c.checkEnv(t, "LUXO_RATE_LIMIT_NAMESPACE", "001")
		if bytes.Contains(data, []byte("unused")) || !bytes.Contains(data, []byte("name: \"quota-redis\"")) || !bytes.Contains(data, []byte("key: REDIS_URL")) {
			t.Errorf("Redis Secret reference not used by %s", file)
		}
	}
}
