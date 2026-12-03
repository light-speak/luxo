package main

import (
	"runtime"
	"testing"
)

func TestGenerationParentObservationLeavesShallowPathsUntouched(t *testing.T) {
	for _, path := range []string{"compose.yml", "service/model.gen.go", "service/user/model.gen.go"} {
		t.Run(path, func(t *testing.T) {
			allocations := testing.AllocsPerRun(10, func() {
				observed, err := observeDeepGenerationParents(nil, path)
				if observed || err != nil {
					t.Fatalf("shallow path started a directory observation: %v, %v", observed, err)
				}
			})
			if allocations != 0 {
				t.Fatalf("shallow observation allocated %g objects", allocations)
			}
		})
	}
}

func TestGenerationParentObservationKeepsFlatColdPath(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		if err := checkGenerationParents(nil, "docker-compose.yml"); err != nil {
			t.Fatal(err)
		}
	})
	if allocations != 0 {
		t.Fatalf("flat parent check allocated %g objects", allocations)
	}
}

func TestGenerationParentObservationLeavesNoncanonicalPathsUntouched(t *testing.T) {
	for _, path := range []string{
		"service/user/\x00/model.gen.go", "service//user/luxo/model.gen.go",
		"./service/user/luxo/model.gen.go", "../service/user/luxo/model.gen.go",
		"/service/user/luxo/model.gen.go",
	} {
		observed, err := observeDeepGenerationParents(nil, path)
		if observed || err != nil {
			t.Fatalf("noncanonical path %q started an observation: %v, %v", path, observed, err)
		}
	}
}

func TestGenerationLeafObservationWithoutStackSyscalls(t *testing.T) {
	if runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") {
		t.Skip("this platform has native stack-based syscall paths")
	}
	if observed, err := observeGenerationLeaf(nil, "service/user/luxo/model.gen.go"); observed != generationLeafUnobserved || err != nil {
		t.Fatalf("unsupported platform selected a leaf observation: %v, %v", observed, err)
	}
}
