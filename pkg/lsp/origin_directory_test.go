package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOriginDirectoryReusesTheResolvedProjectPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shop")
	want := filepath.Join(root, "origin")
	source := filepath.Join(want, "origin", "nested", "post.luxo")
	var got string
	allocs := testing.AllocsPerRun(100, func() {
		got = projectOriginPath(root, source)
	})
	if got != want || allocs != 0 {
		t.Fatalf("origin = %q, want %q with no allocations, got %g", got, want, allocs)
	}
	if got := projectOriginPath(".", filepath.FromSlash("origin/name.luxo")); got != "origin" {
		t.Fatalf("relative origin = %q", got)
	}
}

func TestEditorKeepsOriginModuleTogetherAtEveryDepth(t *testing.T) {
	project := cacheEditorProject(t)
	module := filepath.Join(project, "origin", "origin")
	if err := os.MkdirAll(filepath.Join(module, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	flat := filepath.Join(module, "models.luxo")
	nested := filepath.Join(module, "sub", "links.luxo")
	if err := os.WriteFile(flat, []byte("fn answer(): Int { return 42 }"), 0600); err != nil {
		t.Fatal(err)
	}
	doc := NewDocumentStore().Open(PathToURI(nested), 1, "api readValue(): Int { return answer() }")
	if got := editorDiagnostics(doc); got != "" {
		t.Fatalf("nested source lost its sibling: %s", got)
	}
	for _, path := range []string{flat, nested} {
		if got := documentProjectRoot(path); got != project {
			t.Fatalf("root for %q: got %q, want %q", path, got, project)
		}
		if got := doc.Result.ModuleForFile(path); got.Name != "origin" {
			t.Fatalf("module for %q: %+v", path, got)
		}
	}
}

func TestEditorOriginMarkersChooseNearestSourceRoot(t *testing.T) {
	outer := filepath.Join(cacheEditorProject(t), "origin")
	inner := filepath.Join(outer, "origin")
	source := filepath.Join(inner, "origin")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{outer, inner} {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"models.luxo", "sub/links.luxo"} {
			path := filepath.Join(source, suffix)
			if got := documentProjectRoot(path); got != root {
				t.Errorf("root for %q: got %q, want %q", path, got, root)
			}
		}
	}
}

func TestUnrelatedMarkerKeepsOpenDocuments(t *testing.T) {
	root := cacheEditorProject(t)
	server, output := newTestServer()
	scratch := PathToURI(filepath.Join(root, "scratch.luxo"))
	source := PathToURI(filepath.Join(root, "origin", "reader.luxo"))
	openDoc(server, output, scratch, "fn version(): Int { return 1 }")
	openDoc(server, output, source, "api readValue(): Int { return 42 }")
	beforeScratch := server.docs.Get(scratch)
	beforeSource := server.docs.Get(source)
	unrelated := filepath.Join(cacheEditorProject(t), "go.mod")
	// Only adjacent origin directories make the project root ambiguous.
	module := filepath.Join(root, "origin", "products")
	if err := os.MkdirAll(module, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(module, "go.mod")
	if err := os.WriteFile(marker, []byte("module example.com/products\n"), 0600); err != nil {
		t.Fatal(err)
	}
	codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
		Changes: []FileEvent{{URI: PathToURI(unrelated), Type: 1}, {URI: PathToURI(marker), Type: 1}},
	}, false)
	if server.docs.Get(scratch) != beforeScratch || server.docs.Get(source) != beforeSource {
		t.Fatal("an unrelated module invalidated the current documents")
	}
}

func TestEditorNestedMarkerPendingCompletion(t *testing.T) {
	root := cacheEditorProject(t)
	inner := filepath.Join(root, "origin")
	dir := filepath.Join(inner, "origin")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested.luxo"), []byte("type NestedOnly { value: Int }"), 0600); err != nil {
		t.Fatal(err)
	}
	server, output := newTestServer()
	uri := PathToURI(filepath.Join(inner, "reader.luxo"))
	openDoc(server, output, uri, "api readValue(): Int { return 42 }")
	hasNestedSymbol := func() bool {
		return slices.ContainsFunc(server.getCompletions(server.docs.Get(uri), Position{}), func(item CompletionItem) bool {
			return item.Label == "NestedOnly"
		})
	}
	if !hasNestedSymbol() {
		t.Fatal("fixture did not see the nested declaration before marking")
	}
	path := filepath.Join(inner, "go.mod")
	if err := os.WriteFile(path, []byte("module example.com/nested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pending := func() bool {
		server.docs.analyzeMu.Lock()
		defer server.docs.analyzeMu.Unlock()
		codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
			Changes: []FileEvent{{URI: PathToURI(path), Type: 1}},
		}, false)
		server.docs.debounceMu.Lock()
		if timer := server.docs.debounceTimer; timer != nil {
			timer.Stop()
		}
		server.docs.debounceMu.Unlock()
		return hasNestedSymbol()
	}()
	server.docs.analyzeAll()
	if hasNestedSymbol() {
		t.Fatal("fresh analysis still saw the symbol from the new project")
	}
	if pending {
		t.Error("completion still recommends a now-unrelated symbol after the watcher event and before reanalysis")
	}
}

func TestEditorNestedMarkerContentChangeKeepsSiblingsCached(t *testing.T) {
	root := cacheEditorProject(t)
	inner := filepath.Join(root, "origin")
	nested := filepath.Join(inner, "origin")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(inner, "go.mod")
	if err := os.WriteFile(path, []byte("module example.com/nested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server, output := newTestServer()
	openDoc(server, output, PathToURI(filepath.Join(inner, "outer.luxo")), "api outerRead(): Int { return 1 }")
	openDoc(server, output, PathToURI(filepath.Join(nested, "inner.luxo")), "api innerRead(): Int { return 2 }")
	if err := os.WriteFile(path, []byte("module example.com/nested\n\ngo 1.27.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server.docs.analyzeMu.Lock()
	defer server.docs.analyzeMu.Unlock()
	codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
		Changes: []FileEvent{{URI: PathToURI(path), Type: 2}},
	}, false)
	server.docs.mu.RLock()
	dirty := server.docs.siblingDirty
	server.docs.mu.RUnlock()
	server.docs.debounceMu.Lock()
	if timer := server.docs.debounceTimer; timer != nil {
		timer.Stop()
	}
	server.docs.debounceMu.Unlock()
	if dirty {
		t.Error("in-place go.mod change invalidated discovery for both open projects despite unchanged ownership")
	}
}
