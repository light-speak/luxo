package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

const editorContractBaseline = `api quantity(value: Int = 9): Int { return value }`
const editorContractBreaking = `api quantity(value: Int): Int { return value }`

func TestEditorContractUsesCurrentProjectOnOpenSaveAndWatch(t *testing.T) {
	root := cacheEditorProject(t)
	file := filepath.Join(root, "origin", "shop.luxo")
	uri := PathToURI(file)
	writeEditorContractBaseline(t, root, file, editorContractBaseline)
	server, output := newTestServer()
	openDoc(server, output, uri, editorContractBreaking)
	current := editorContractDiagnostic(t, server.docs.Get(uri), "contract.default_changed")
	if current.Source != "luxo/contract" || current.Range != (Range{Start: Position{Character: 13}, End: Position{Character: 18}}) || !strings.Contains(current.Message, "quantity.value") {
		t.Fatalf("contract diagnostic = %+v", current)
	}
	server.docs.Update(uri, 1, editorContractBaseline)
	server.docs.analyzeAll()
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
	server.docs.Update(uri, 2, editorContractBreaking)
	server.docs.analyzeAll()
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
	codeActionMessage(t, server, output, "textDocument/didSave", DidSaveParams{TextDocument: TextDocumentID{URI: uri}}, false)
	server.docs.analyzeAll()
	editorContractDiagnostic(t, server.docs.Get(uri), "contract.default_changed")
	if err := os.Remove(filepath.Join(root, "luxo.lock")); err != nil {
		t.Fatal(err)
	}
	watchEditorContractLock(t, server, output, root)
	server.docs.analyzeAll()
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
	if err := os.WriteFile(filepath.Join(root, "luxo.lock"), []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	watchEditorContractLock(t, server, output, root)
	server.docs.analyzeAll()
	editorContractDiagnostic(t, server.docs.Get(uri), "contract.baseline_unavailable")
}

func TestEditorContractFollowsProjectMarkerOwnership(t *testing.T) {
	for _, marker := range []string{contractLockFilename, "go.mod", "luxo.cache.json"} {
		t.Run(marker, func(t *testing.T) {
			outer := cacheEditorProject(t)
			inner := filepath.Join(outer, "origin")
			file := filepath.Join(inner, "origin", "api.luxo")
			uri := PathToURI(file)
			writeEditorContractBaseline(t, outer, file, editorContractBaseline)
			server, output := newTestServer()
			openDoc(server, output, uri, editorContractBreaking)
			editorContractDiagnostic(t, server.docs.Get(uri), "contract.default_changed")

			switch marker {
			case contractLockFilename:
				writeEditorContractBaseline(t, inner, file, editorContractBreaking)
			case "go.mod":
				if err := os.WriteFile(filepath.Join(inner, marker), []byte("module example.com/nested\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "luxo.cache.json":
				writeEditorPolicy(t, inner, "1s")
			}
			path := filepath.Join(inner, marker)
			watchEditorProjectMarker(t, server, output, path, 1)
			doc := server.docs.Get(uri)
			if doc.contractRoot != inner {
				t.Fatalf("new marker left the document in %q, want %q", doc.contractRoot, inner)
			}
			assertNoEditorContractDiagnostics(t, doc)

			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			watchEditorProjectMarker(t, server, output, path, 3)
			doc = server.docs.Get(uri)
			if doc.contractRoot != outer {
				t.Fatalf("removed marker left the document in %q, want %q", doc.contractRoot, outer)
			}
			editorContractDiagnostic(t, doc, "contract.default_changed")
		})
	}
}

func TestEditorContractChecksNewNestedLockAndRediscoversSiblings(t *testing.T) {
	outer := cacheEditorProject(t)
	inner := filepath.Join(outer, "origin")
	file := filepath.Join(inner, "origin", "api.luxo")
	uri := PathToURI(file)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	server, output := newTestServer()
	openDoc(server, output, uri, editorContractBreaking)
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
	sibling := filepath.Join(filepath.Dir(file), "helper.luxo")
	if err := os.WriteFile(sibling, []byte("type Helper { value: Int }"), 0600); err != nil {
		t.Fatal(err)
	}
	writeEditorContractBaseline(t, inner, file, editorContractBaseline)
	lock := filepath.Join(inner, contractLockFilename)
	watchEditorProjectMarker(t, server, output, lock, 1)
	doc := server.docs.Get(uri)
	editorContractDiagnostic(t, doc, "contract.default_changed")
	if doc.Result.Types["Helper"] == nil {
		t.Fatal("switching project roots retained the old sibling cache")
	}

	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	watchEditorProjectMarker(t, server, output, lock, 3)
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
}

func TestContractSourcesOnlyIncludesCompilerInputs(t *testing.T) {
	root := t.TempDir()
	inputs := make(map[string]string)
	for _, name := range []string{"origin/post.luxo", "origin/post/author.luxo", "origin/post/internal/notes.luxo", "scratch.luxo"} {
		addContractSource(inputs, root, filepath.Join(root, name), name)
	}
	if len(inputs) != 2 || inputs["origin/post.luxo"] == "" || inputs["origin/post/author.luxo"] == "" {
		t.Fatalf("contract sources differ from CLI discovery: %v", inputs)
	}
}

func TestEditorContractRejoinsUnopenedSourcesAfterMarkerDeletion(t *testing.T) {
	outer := cacheEditorProject(t)
	inner := filepath.Join(outer, "origin")
	sibling := filepath.Join(inner, "origin", "api.luxo")
	writeEditorContractBaseline(t, outer, sibling, editorContractBaseline)
	if err := os.WriteFile(sibling, []byte(editorContractBaseline), 0600); err != nil {
		t.Fatal(err)
	}
	server, output := newTestServer()
	uri := PathToURI(filepath.Join(inner, "main.luxo"))
	openDoc(server, output, uri, "api other(): Int { return 1 }")
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))

	marker := filepath.Join(inner, "go.mod")
	if err := os.WriteFile(marker, []byte("module example.com/nested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	watchEditorProjectMarker(t, server, output, marker, 1)
	editorContractDiagnostic(t, server.docs.Get(uri), "contract.removed")

	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	watchEditorProjectMarker(t, server, output, marker, 3)
	doc := server.docs.Get(uri)
	assertNoEditorContractDiagnostics(t, doc)
	if len(doc.Result.Files) != 2 {
		t.Fatalf("the unopened source did not rejoin the original project: %+v", doc.Result.Files)
	}
}

func watchEditorProjectMarker(t *testing.T, server *Server, output *synchronizedBuffer, path string, event int) {
	t.Helper()
	server.docs.debounceMu.Lock()
	before := server.docs.debounceTimer
	server.docs.debounceMu.Unlock()
	codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
		Changes: []FileEvent{{URI: PathToURI(path), Type: event}},
	}, false)
	server.docs.debounceMu.Lock()
	after := server.docs.debounceTimer
	server.docs.debounceMu.Unlock()
	if after == nil || after == before {
		t.Fatalf("project marker change did not schedule analysis: %s", path)
	}
	server.docs.analyzeAll()
}

func TestEditorContractSeparatesProjectsAndUnfinishedSources(t *testing.T) {
	first, second := cacheEditorProject(t), cacheEditorProject(t)
	firstFile := filepath.Join(first, "origin", "app.luxo")
	secondFile := filepath.Join(second, "origin", "app.luxo")
	firstURI, secondURI := PathToURI(firstFile), PathToURI(secondFile)
	writeEditorContractBaseline(t, first, firstFile, editorContractBaseline)
	writeEditorContractBaseline(t, second, secondFile, editorContractBaseline)
	server, output := newTestServer()
	openDoc(server, output, firstURI, editorContractBreaking)
	openDoc(server, output, secondURI, editorContractBreaking)
	server.docs.Update(firstURI, 1, `api quantity(value: Int): MissingType { return value }`)
	codeActionMessage(t, server, output, "textDocument/didSave", DidSaveParams{TextDocument: TextDocumentID{URI: firstURI}}, false)
	server.docs.analyzeAll()
	assertNoEditorContractDiagnostics(t, server.docs.Get(firstURI))
	editorContractDiagnostic(t, server.docs.Get(secondURI), "contract.default_changed")
	server.docs.Update(firstURI, 2, `api`)
	codeActionMessage(t, server, output, "textDocument/didSave", DidSaveParams{TextDocument: TextDocumentID{URI: firstURI}}, false)
	server.docs.analyzeAll()
	assertNoEditorContractDiagnostics(t, server.docs.Get(firstURI))
}

func TestContractDirectoryTracksNestedOwnership(t *testing.T) {
	root := cacheEditorProject(t)
	origin := filepath.Join(root, "origin")
	nested := filepath.Join(origin, "origin")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if !contractDirectory(origin, origin) || !contractDirectory(origin, nested) ||
		contractDirectory(origin, filepath.Join(nested, "tools")) {
		t.Fatal("unexpected unmarked module depth")
	}
	if err := os.WriteFile(filepath.Join(origin, "go.mod"), []byte("module example.org/inner"), 0600); err != nil {
		t.Fatal(err)
	}
	if contractDirectory(origin, nested) || !contractDirectory(origin, filepath.Join(origin, "app")) {
		t.Fatal("a nested project must not affect its sibling module")
	}
}

func TestContractIgnoresUnreadableNonCompilerInputs(t *testing.T) {
	root := cacheEditorProject(t)
	file := filepath.Join(root, "origin", "app", "main.luxo")
	writeEditorContractBaseline(t, root, file, editorContractBaseline)
	deep := filepath.Join(filepath.Dir(file), "internal")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "absent"), filepath.Join(deep, "broken.luxo")); err != nil {
		t.Skipf("cannot create unreadable source: %v", err)
	}
	server, output := newTestServer()
	uri := PathToURI(file)
	openDoc(server, output, uri, editorContractBreaking)
	editorContractDiagnostic(t, server.docs.Get(uri), "contract.default_changed")
}

func TestEditorContractRequiresReadableSiblingSnapshot(t *testing.T) {
	root := cacheEditorProject(t)
	file := filepath.Join(root, "origin", "app", "main.luxo")
	helper := filepath.Join(filepath.Dir(file), "helper.luxo")
	writeEditorContractBaseline(t, root, file, editorContractBaseline)
	if err := os.WriteFile(helper, []byte(`fn answer(): Int { return 2 }`), 0600); err != nil {
		t.Fatal(err)
	}
	server, output := newTestServer()
	uri := PathToURI(file)
	openDoc(server, output, uri, editorContractBaseline)
	assertNoEditorContractDiagnostics(t, server.docs.Get(uri))
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "absent"), helper); err != nil {
		t.Skipf("cannot create the unreadable-source fixture: %v", err)
	}
	codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
		Changes: []FileEvent{{URI: PathToURI(helper), Type: 2}},
	}, false)
	server.docs.analyzeAll()
	issue := editorContractDiagnostic(t, server.docs.Get(uri), "contract.baseline_unavailable")
	if !strings.Contains(issue.Message, "unreadable") {
		t.Fatalf("wrong warning for incomplete sources: %+v", issue)
	}
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	writeEditorPolicy(t, root, "invalid")
	codeActionMessage(t, server, output, "textDocument/didSave", DidSaveParams{TextDocument: TextDocumentID{URI: uri}}, false)
	server.docs.analyzeAll()
	doc := server.docs.Get(uri)
	assertNoEditorContractDiagnostics(t, doc)
	if !strings.Contains(editorDiagnostics(doc), "parse cache policies") {
		t.Fatalf("missing policy diagnostic: %+v", doc.Diagnostics())
	}
}

func TestEditorContractReportsPathlessImpact(t *testing.T) {
	root := cacheEditorProject(t)
	file := filepath.Join(root, "origin", "shop.luxo")
	uri := PathToURI(file)
	writeEditorContractBaseline(t, root, file, editorContractBaseline)
	server, output := newTestServer()
	openDoc(server, output, uri, `api another(): Int { return 1 }`)
	issue := editorContractDiagnostic(t, server.docs.Get(uri), "contract.removed")
	if issue.Range != (Range{}) || !strings.Contains(issue.Message, "Impact could not be fully determined") {
		t.Fatalf("unexpected pathless contract diagnostic: %+v", issue)
	}
}

func TestEditorContractRechecksDiskSourceAfterClose(t *testing.T) {
	root := cacheEditorProject(t)
	file := filepath.Join(root, "origin", "shop", "main.luxo")
	helper := filepath.Join(root, "origin", "shop", "helper.luxo")
	writeEditorContractBaseline(t, root, helper, editorContractBaseline)
	if err := os.WriteFile(helper, []byte(editorContractBreaking), 0600); err != nil {
		t.Fatal(err)
	}
	store := NewDocumentStore()
	uri, helperURI := PathToURI(file), PathToURI(helper)
	store.Open(uri, 1, `api another(): Int { return 1 }`)
	assertNoEditorContractDiagnostics(t, store.Open(helperURI, 1, editorContractBaseline))
	store.Close(helperURI)
	store.analyzeAll()
	store.mu.RLock()
	diagnostics := store.contracts[root][helper]
	store.mu.RUnlock()
	if len(diagnostics) != 1 {
		t.Fatalf("contract did not use disk source after close: %+v", diagnostics)
	}
}

func TestEditorContractReportsWirePlanningFailure(t *testing.T) {
	root := cacheEditorProject(t)
	first := filepath.Join(root, "origin", "shop", "main.luxo")
	second := filepath.Join(root, "origin", "warehouse", "main.luxo")
	writeEditorContractBaseline(t, root, first, editorContractBaseline)
	if err := os.MkdirAll(filepath.Dir(second), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte(editorContractBaseline), 0600); err != nil {
		t.Fatal(err)
	}
	store := NewDocumentStore()
	doc := store.Open(PathToURI(first), 1, editorContractBaseline)
	issue := editorContractDiagnostic(t, doc, "contract.baseline_unavailable")
	if !strings.Contains(issue.Message, "duplicate wire method") {
		t.Fatalf("wrong warning for wire planning failure: %+v", issue)
	}
}

func watchEditorContractLock(t *testing.T, server *Server, output *synchronizedBuffer, root string) {
	t.Helper()
	codeActionMessage(t, server, output, "workspace/didChangeWatchedFiles", DidChangeWatchedFilesParams{
		Changes: []FileEvent{{URI: PathToURI(filepath.Join(root, "luxo.lock")), Type: 2}},
	}, false)
}

func writeEditorContractBaseline(t testing.TB, root, file, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		t.Fatal(err)
	}
	parsed := parseDocument(source, filepath.ToSlash(rel))
	result := semantic.AnalyzeWithOptions([]*ast.File{parsed.file}, semantic.Options{ModuleIsolation: true})
	view, err := semantic.CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	baseline := lockfile.New()
	if err := baseline.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(filepath.Join(root, "luxo.lock")); err != nil {
		t.Fatal(err)
	}
}

func editorContractDiagnostic(t *testing.T, doc *Document, code string) Diagnostic {
	t.Helper()
	for _, diagnostic := range doc.Diagnostics() {
		if diagnostic.Code == code {
			if code == "contract.default_changed" {
				var metadata struct{ Affected []string }
				if err := json.Unmarshal(diagnostic.Data, &metadata); err != nil || len(metadata.Affected) != 1 {
					t.Fatalf("missing contract metadata: %s (%v)", diagnostic.Data, err)
				}
			}
			return diagnostic
		}
	}
	t.Fatalf("missing %s: %+v", code, doc.Diagnostics())
	return Diagnostic{}
}

func assertNoEditorContractDiagnostics(t *testing.T, doc *Document) {
	t.Helper()
	for _, diagnostic := range doc.Diagnostics() {
		if diagnostic.Source == "luxo/contract" {
			t.Fatalf("unexpected stale contract diagnostic: %+v", diagnostic)
		}
	}
}
