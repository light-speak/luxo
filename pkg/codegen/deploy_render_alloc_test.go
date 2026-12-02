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
			} {
				t.Run(backends.name, func(t *testing.T) {
					for i := range modules {
						modules[i].hasCache = backends.name == "services"
					}
					docker := testing.AllocsPerRun(100, func() {
						if len(generateDockerfile(modules, nil)) == 0 {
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
