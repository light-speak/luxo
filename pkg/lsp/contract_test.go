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
