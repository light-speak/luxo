package codegen

import (
	"fmt"
	"testing"
)

func TestDeployRenderAllocations(t *testing.T) {
	for _, count := range []int{1, 8} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			modules := makeDeployRenderModules(count, false)
			for _, backends := range []struct {
				name string
				mode composeBackends
			}{
				{name: "local"},
				{name: "services", mode: composeBackends{selection: EntryBackends{Cache: "redis", Queue: "nats", Events: "nats"}}},
				{name: "shared", mode: composeBackends{selection: EntryBackends{Cache: "redis", Queue: "nats", Events: "nats", RateLimit: "redis"}}},
			} {
				t.Run(backends.name, func(t *testing.T) {
					for i := range modules {
						modules[i].hasCache = backends.mode.selection.Cache == "redis"
						modules[i].hasRateLimit = backends.mode.selection.RateLimit == "redis"
					}
					docker := testing.AllocsPerRun(100, func() {
						if len(generateDockerfile(modules, nil, dockerEntryPaths{})) == 0 {
							t.Fatal("empty Dockerfile")
						}
					})
					compose := testing.AllocsPerRun(100, func() {
						if len(generateDockerCompose(modules, "sample", backends.mode, nil)) == 0 {
							t.Fatal("empty Compose output")
						}
					})
					t.Logf("allocations per render: Dockerfile %.0f, Compose %.0f", docker, compose)
					if docker > float64(len(modules)+1) || compose > 1 {
						t.Errorf("expected one output buffer per file, plus Dockerfile module entry paths")
					}
				})
			}
		})
	}
}

func makeDeployRenderModules(count int, streams bool) []moduleInfo {
	modules := make([]moduleInfo, count)
	for i := range modules {
		modules[i] = moduleInfo{name: fmt.Sprintf("sample%d", i), hasStreams: streams}
	}
	return modules
}

func TestSharedRateLimitRenderSizes(t *testing.T) {
	modules := []moduleInfo{
		{name: "redis", hasRateLimit: true, hasExtend: true, hasLoaders: true},
		{name: "gateway", hasRateLimit: true, hasCache: true, hasFieldEncryption: true},
		{name: "watch", hasStreams: true},
	}
	selection := EntryBackends{RateLimit: "redis", Cache: "redis", Queue: "nats", Events: "nats"}
	manifest := renderDeployFiles(modules, "shop", composeBackends{selection: selection}).DockerCompose
	if len(manifest) != cap(manifest) {
		t.Errorf("Compose reserved %d bytes for %d bytes of output", cap(manifest), len(manifest))
	}
	for _, mode := range []helmBackends{
		{}, {legacyEvents: true}, {redis: true, rateLimit: true},
		{redis: true, cache: true, nats: true},
		{fieldEncryption: true},
		{selection: selection, nats: true, redis: true, rateLimit: true, cache: true},
	} {
		for _, transport := range []string{"", "binary-only"} {
			// Existing values should fit in the first buffer even with all optional services.
			values := generateValuesYAML(modules, "shop", mode, transport)
			if expected := helmValuesSize(modules, "shop", mode, transport); expected != len(values) {
				t.Errorf("Helm values reserved %d bytes for %d bytes of output", expected, len(values))
			}
		}
	}
	if got := helmValuesSize(makeDeployRenderModules(256, false), "shop", helmBackends{}, ""); got != deployBufferHintLimit {
		t.Fatalf("unbounded Helm values capacity %d", got)
	}
}
