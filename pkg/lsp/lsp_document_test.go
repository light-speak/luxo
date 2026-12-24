package lsp

import (
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Document Tests ==========

func TestDocumentStoreOpenAndGet(t *testing.T) {
	store := NewDocumentStore()
	doc := store.Open("file:///test.luxo", 1, "model User { name: String }")

	if doc == nil {
		t.Fatal("expected document")
	}

	got := store.Get("file:///test.luxo")
	if got == nil {
		t.Fatal("expected to get document back")
	}
	if got.Version != 1 {
		t.Errorf("expected version 1, got %d", got.Version)
	}
}

func TestDocumentStoreUpdate(t *testing.T) {
	store := NewDocumentStore()
	previous := store.Open("file:///test.luxo", 1, "model User { name: String }")
	store.Update("file:///test.luxo", 2, "model User { name: String\nemail: String }")

	doc := store.Get("file:///test.luxo")
	if doc.Version != 2 {
		t.Errorf("expected version 2, got %d", doc.Version)
	}
	if previous.Version != 1 || previous.Content != "model User { name: String }" {
		t.Fatal("an edit changed a document already returned to a reader")
	}
}

func TestDocumentStoreClose(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	store.Close("file:///test.luxo")

	if store.Get("file:///test.luxo") != nil {
		t.Error("expected document to be removed")
	}
}

func TestDocumentStoreCloseRefreshesCrossFileSymbols(t *testing.T) {
	root := t.TempDir()
	store := NewDocumentStore()
	helper := PathToURI(filepath.Join(root, "helper.luxo"))
	api := PathToURI(filepath.Join(root, "api.luxo"))
	store.Open(helper, 1, `fn answer(): Int { return 42 }`)
	previous := store.Open(api, 1, `api value(): Int { return answer() }`)
	if previous.Result.Scope.Lookup("answer") == nil {
		t.Fatal("open helper was not available")
	}
	done := make(chan struct{}, 1)
	store.OnAnalyzed = func() { done <- struct{}{} }
	store.Close(helper)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the helper did not refresh the analysis")
	}
	if store.Get(api).Result.Scope.Lookup("answer") != nil {
		t.Fatal("closed unsaved helper is still in scope")
	}
	if previous.Result.Scope.Lookup("answer") == nil {
		t.Fatal("reanalysis changed a previously published result")
	}
}

func TestDocumentStoreReadersKeepStableSnapshotsDuringEdits(t *testing.T) {
	store := NewDocumentStore()
	uri := PathToURI(filepath.Join(t.TempDir(), "api.luxo"))
	const source = `api value(): Int { return 1 }`
	previous := store.Open(uri, 1, source)
	var worker sync.WaitGroup
	worker.Go(func() {
		for range 96 {
			store.analyzeAll()
		}
	})
	for version := 2; version <= 97; version++ {
		store.Update(uri, version, `api value(): Int { return 2 }`)
		if previous.Version != 1 || previous.Content != source || len(previous.Diagnostics()) != 0 {
			t.Error("an earlier snapshot was modified after publication")
			break
		}
	}
	worker.Wait()
	store.Close(uri)
}

func TestDocumentStoreDiscardsSupersededAnalysis(t *testing.T) {
	store := NewDocumentStore()
	uri := PathToURI(filepath.Join(t.TempDir(), "api.luxo"))
	previous := store.Open(uri, 1, `api value(): Int { return 1 }`)
	revision := store.revision
	const latest = `api value(): Int { return 2 }`
	store.Update(uri, 2, latest)
	store.publishAnalysis(revision, []*Document{previous}, []documentAnalysis{{file: previous.File}}, nil, nil)
	if got := store.Get(uri); got.Version != 2 || got.Content != latest || got.Result == nil {
		t.Fatal("superseded analysis overwrote the current document")
	}
	store.Close(uri)
}

func TestDocumentDiagnostics(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: Stirng }")
	doc := store.Get("file:///test.luxo")

	diags := doc.Diagnostics()
	if len(diags) == 0 {
		t.Fatal("expected diagnostics for typo 'Stirng'")
	}

	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "Stirng") {
			found = true
			if d.Source != "luxo/semantic" {
				t.Errorf("expected source 'luxo/semantic', got %q", d.Source)
			}
			if d.Severity != 1 {
				t.Errorf("expected severity 1 (Error), got %d", d.Severity)
			}
		}
	}
	if !found {
		t.Errorf("expected diagnostic about 'Stirng', got: %v", diags)
	}
}

func TestDocumentDiagnosticsClean(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///test.luxo")

	diags := doc.Diagnostics()
	for _, d := range diags {
		if d.Severity == 1 {
			t.Errorf("unexpected error diagnostic: %s", d.Message)
		}
	}
}

func TestDocumentWordAt(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///test.luxo")

	word := doc.WordAt(Position{Line: 0, Character: 7})
	if word != "User" {
		t.Errorf("expected 'User', got %q", word)
	}

	word = doc.WordAt(Position{Line: 0, Character: 0})
	if word != "model" {
		t.Errorf("expected 'model', got %q", word)
	}
}

func TestDocumentWordAtEmpty(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { }")
	doc := store.Get("file:///test.luxo")

	word := doc.WordAt(Position{Line: 0, Character: 13})
	if word != "" {
		t.Errorf("expected empty word at space, got %q", word)
	}
}

func TestDocumentWordAtOutOfBounds(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User")
	doc := store.Get("file:///test.luxo")

	word := doc.WordAt(Position{Line: 99, Character: 0})
	if word != "" {
		t.Errorf("expected empty for out-of-bounds line, got %q", word)
	}

	word = doc.WordAt(Position{Line: 0, Character: 999})
	if word != "" {
		t.Errorf("expected empty for out-of-bounds col, got %q", word)
	}
}

func TestDocumentCharAt(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User")
	doc := store.Get("file:///test.luxo")

	ch := doc.CharAt(Position{Line: 0, Character: 5})
	if ch != ' ' {
		t.Errorf("expected space, got %c", ch)
	}

	ch = doc.CharAt(Position{Line: 99, Character: 0})
	if ch != 0 {
		t.Errorf("expected 0 for out-of-bounds, got %c", ch)
	}
}

func TestDocumentPrevChar(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "user.name")
	doc := store.Get("file:///test.luxo")

	ch := doc.PrevChar(Position{Line: 0, Character: 5})
	if ch != '.' {
		t.Errorf("expected '.', got %c", ch)
	}

	ch = doc.PrevChar(Position{Line: 0, Character: 0})
	if ch != 0 {
		t.Errorf("expected 0 for position 0, got %c", ch)
	}
}

func TestDocumentCrossFile(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///base.luxo", 1, "model Base { id: Int }")
	store.Open("file:///user.luxo", 1, "model User : Base { name: String }")
	doc := store.Get("file:///user.luxo")

	// cross-file: User inherits from Base
	if doc.Result == nil {
		t.Fatal("expected analysis result")
	}
	typ := doc.Result.Types["User"]
	if typ == nil {
		t.Fatal("expected User type")
	}
	if len(typ.Parents) != 1 || typ.Parents[0].Name != "Base" {
		t.Errorf("expected User to inherit from Base, got parents: %v", typ.Parents)
	}
}

// ========== URI Conversion Tests ==========

func TestURIToPath(t *testing.T) {
	tests := []struct {
		uri  string
		path string
	}{
		{"file:///Users/test/file.luxo", "/Users/test/file.luxo"},
		{"file:///path/with%20space/file.luxo", "/path/with space/file.luxo"},
		{"file:///path/%23%3F%2523+/file.luxo", "/path/#?%23+/file.luxo"},
		{"file:///path/bad%xy.luxo", "/path/bad%xy.luxo"},
		{"/plain/path.luxo", "/plain/path.luxo"},
		{"untitled:draft#name?", "untitled:draft#name?"},
	}
	for _, tt := range tests {
		got := URIToPath(tt.uri)
		if got != tt.path {
			t.Errorf("URIToPath(%q) = %q, want %q", tt.uri, got, tt.path)
		}
	}
}

func TestPathToURI(t *testing.T) {
	tests := []struct {
		path string
		uri  string
	}{
		{"/Users/test/file.luxo", "file:///Users/test/file.luxo"},
		{"/project #name?/helper%23.luxo", "file:///project%20%23name%3F/helper%2523.luxo"},
		{"/café+/file.luxo", "file:///caf%C3%A9+/file.luxo"},
		{"relative#name?.luxo", "relative#name?.luxo"},
	}
	for _, tt := range tests {
		if got := PathToURI(tt.path); got != tt.uri {
			t.Errorf("PathToURI(%q) = %q, want %q", tt.path, got, tt.uri)
		}
		if got := URIToPath(tt.uri); got != tt.path {
			t.Errorf("URIToPath(%q) = %q, want %q", tt.uri, got, tt.path)
		}
	}
}

func TestWindowsDriveFileURIs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive path syntax")
	}
	const path = `C:\work\project #%23\helper.luxo`
	const uri = "file:///C:/work/project%20%23%2523/helper.luxo"
	if got := PathToURI(path); got != uri {
		t.Errorf("PathToURI(%q) = %q, want %q", path, got, uri)
	}
	for _, input := range []string{uri, "file:///C%3A/work/project%20%23%2523/helper.luxo"} {
		if got := URIToPath(input); got != path {
			t.Errorf("URIToPath(%q) = %q, want %q", input, got, path)
		}
	}
	const relative = `C:project#name.luxo`
	if got := PathToURI(relative); got != relative {
		t.Errorf("drive-relative path changed to %q", got)
	}
}

func TestWindowsUNCFileURIs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows network path syntax")
	}
	const path = `\\server\share\Work #1\source.luxo`
	const uri = "file://server/share/Work%20%231/source.luxo"
	if got := URIToPath(uri); got != path {
		t.Errorf("URIToPath(%q) = %q, want %q", uri, got, path)
	}
	if got := PathToURI(path); got != uri {
		t.Errorf("PathToURI(%q) = %q, want %q", path, got, uri)
	}
	if got := URIToPath("file://localhost/C:/Work/source.luxo"); got != `C:\Work\source.luxo` {
		t.Errorf("local drive file URI: %q", got)
	}
	for _, host := range []string{"localhost", "LOCALHOST"} {
		share := `\\` + host + `\share\Work #1\source.luxo`
		want := "file:////" + host + "/share/Work%20%231/source.luxo"
		if got := PathToURI(share); got != want {
			t.Errorf("PathToURI(%q) = %q, want %q", share, got, want)
		}
		if got := URIToPath(want); got != share {
			t.Errorf("URIToPath(%q) = %q, want %q", want, got, share)
		}
	}
}

func TestTokenAt(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///test.luxo")

	tok := doc.TokenAt(Position{Line: 0, Character: 0})
	if tok == nil {
		t.Fatal("expected token at 0:0")
	}
	if tok.Val != "model" {
		t.Errorf("expected 'model', got %q", tok.Val)
	}

	tok = doc.TokenAt(Position{Line: 0, Character: 7})
	if tok == nil {
		t.Fatal("expected token at 0:7")
	}
	if tok.Val != "User" {
		t.Errorf("expected 'User', got %q", tok.Val)
	}

	// out of bounds
	tok = doc.TokenAt(Position{Line: 99, Character: 0})
	if tok != nil {
		t.Error("expected nil for out-of-bounds position")
	}
}

// ========== tokenPosToRange Tests ==========

func TestTokenPosToRange(t *testing.T) {
	r := tokenPosToRange(token.Position{Line: 1, Col: 1}, 5)
	if r.Start.Line != 0 || r.Start.Character != 0 {
		t.Errorf("expected start 0:0, got %d:%d", r.Start.Line, r.Start.Character)
	}
	if r.End.Character != 5 {
		t.Errorf("expected end character 5, got %d", r.End.Character)
	}
}

func TestTokenPosToRangeZero(t *testing.T) {
	r := tokenPosToRange(token.Position{Line: 0, Col: 0}, 0)
	if r.Start.Line != 0 || r.Start.Character != 0 {
		t.Error("expected 0:0 for zero position")
	}
	if r.End.Character != 1 {
		t.Errorf("expected min length 1, got %d", r.End.Character)
	}
}

func TestDocumentDiagnosticsLexerError(t *testing.T) {
	// Directly construct a document with lexer errors to test the Diagnostics() branch
	doc := &Document{
		URI:     "file:///test.luxo",
		Content: "bad",
		lexErrors: []lexer.Error{
			{Pos: token.Position{File: "test.luxo", Line: 1, Col: 1}, Message: "unexpected character '~'"},
		},
	}

	diags := doc.Diagnostics()
	found := false
	for _, d := range diags {
		if d.Source == "luxo/lexer" {
			found = true
		}
	}
	if !found {
		t.Error("expected lexer error diagnostic")
	}
}

func TestDocumentDiagnosticsParserError(t *testing.T) {
	// Directly construct a document with parser errors to test the Diagnostics() branch
	doc := &Document{
		URI:     "file:///test.luxo",
		Content: "bad",
		parseErrors: []parser.Error{
			{Pos: token.Position{File: "test.luxo", Line: 1, Col: 1}, Message: "expected identifier"},
		},
	}

	diags := doc.Diagnostics()
	found := false
	for _, d := range diags {
		if d.Source == "luxo/parser" {
			found = true
		}
	}
	if !found {
		t.Error("expected parser error diagnostic")
	}
}

func TestDocumentDiagnosticsWarning(t *testing.T) {
	store := NewDocumentStore()
	// A model with a field using an unknown type generates a semantic error,
	// but we also want to test the warning path. We construct a doc with Result.Warnings manually.
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///test.luxo")

	// Inject a warning to cover the warning branch in Diagnostics()
	if doc.Result != nil {
		doc.Result.Warnings = append(doc.Result.Warnings, semantic.Warning{
			Pos:     token.Position{File: URIToPath("file:///test.luxo"), Line: 1, Col: 1},
			Message: "test warning",
		})
	}

	diags := doc.Diagnostics()
	found := false
	for _, d := range diags {
		if d.Severity == 2 && strings.Contains(d.Message, "test warning") {
			found = true
		}
	}
	if !found {
		t.Error("expected warning diagnostic")
	}
}

func TestCharAtOutOfBoundsCol(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "abc")
	doc := store.Get("file:///test.luxo")

	ch := doc.CharAt(Position{Line: 0, Character: 100})
	if ch != 0 {
		t.Errorf("expected 0 for out-of-bounds col, got %c", ch)
	}
}

func TestURIToPathParseError(t *testing.T) {
	// Use a URI that url.Parse will fail on — control chars
	got := URIToPath("file://\x7f\x7f\x7f")
	// Should fall through to TrimPrefix fallback or return as-is
	if got == "" {
		t.Error("expected non-empty path for parse-error fallback")
	}
}

func TestDiagnosticsSemanticErrorFiltering(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///a.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///a.luxo")

	if doc.Result != nil {
		// Add an error for a different file — should be filtered out
		doc.Result.Errors = append(doc.Result.Errors, semantic.Error{
			Pos:        token.Position{File: "/other.luxo", Line: 1, Col: 1},
			Message:    "error in other file",
			Suggestion: "fix it",
		})
	}

	diags := doc.Diagnostics()
	for _, d := range diags {
		if strings.Contains(d.Message, "error in other file") {
			t.Error("should not include diagnostics from other files")
		}
	}
}

func TestDiagnosticsSemanticErrorWithSuggestion(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///test.luxo")

	if doc.Result != nil {
		doc.Result.Errors = append(doc.Result.Errors, semantic.Error{
			Pos:        token.Position{File: URIToPath("file:///test.luxo"), Line: 1, Col: 1},
			Message:    "unknown type",
			Suggestion: "did you mean String?",
		})
	}

	diags := doc.Diagnostics()
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "did you mean String?") {
			found = true
		}
	}
	if !found {
		t.Error("expected suggestion in diagnostic message")
	}
}

func TestDiagnosticsFileFiltering(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///main.luxo", 1, "model User { name: String }")
	doc := store.Get("file:///main.luxo")

	if doc.Result == nil {
		t.Fatal("expected analysis result")
	}

	// Add semantic errors: one for this file, one for another file, one with empty file
	doc.Result.Errors = append(doc.Result.Errors,
		semantic.Error{
			Pos:     token.Position{File: URIToPath("file:///main.luxo"), Line: 1, Col: 1},
			Message: "error in main",
		},
		semantic.Error{
			Pos:     token.Position{File: "/other.luxo", Line: 1, Col: 1},
			Message: "error in other",
		},
		semantic.Error{
			Pos:     token.Position{File: "", Line: 1, Col: 1},
			Message: "error with empty file",
		},
	)
	// Add warnings similarly
	doc.Result.Warnings = append(doc.Result.Warnings,
		semantic.Warning{
			Pos:     token.Position{File: "/other.luxo", Line: 1, Col: 1},
			Message: "warning in other",
		},
		semantic.Warning{
			Pos:     token.Position{File: "", Line: 1, Col: 1},
			Message: "warning with empty file",
		},
	)

	diags := doc.Diagnostics()
	for _, d := range diags {
		if strings.Contains(d.Message, "error in other") {
			t.Error("should filter out errors from other files")
		}
		if strings.Contains(d.Message, "warning in other") {
			t.Error("should filter out warnings from other files")
		}
	}
	// "error with empty file" should pass through (empty file matches the continue condition as false)
	foundEmpty := false
	foundMain := false
	for _, d := range diags {
		if strings.Contains(d.Message, "error with empty file") {
			foundEmpty = true
		}
		if strings.Contains(d.Message, "error in main") {
			foundMain = true
		}
	}
	if !foundEmpty {
		t.Error("expected error with empty file to pass through filter")
	}
	if !foundMain {
		t.Error("expected error in main to be included")
	}
}

func TestUpdateNewDoc(t *testing.T) {
	store := NewDocumentStore()
	// Update a document that was never opened — should create it
	doc := store.Update("file:///new.luxo", 1, "model NewModel { }")
	if doc == nil {
		t.Fatal("expected document to be created on update")
	}
	if doc.Content != "model NewModel { }" {
		t.Errorf("unexpected content: %q", doc.Content)
	}
}

func TestFormatTypeHoverDefault(t *testing.T) {
	// Test the default branch (not model, enum, or sealed)
	typ := &semantic.ResolvedType{Kind: semantic.TypeCustom, Name: "MyType"}
	result := formatTypeHover("MyType", typ)
	if !strings.Contains(result, "type MyType") {
		t.Errorf("expected 'type MyType' for custom type hover, got: %s", result)
	}
}

func TestFormatTypeHoverNilFieldType(t *testing.T) {
	typ := &semantic.ResolvedType{
		Kind: semantic.TypeModel,
		Name: "Widget",
		Fields: map[string]*semantic.FieldInfo{
			"data": {Name: "data", Type: nil, Nullable: true},
		},
	}
	result := formatTypeHover("Widget", typ)
	if !strings.Contains(result, "model Widget") {
		t.Errorf("expected 'model Widget' in hover, got: %s", result)
	}
	if !strings.Contains(result, "?") {
		t.Error("expected nullable marker '?' in hover for nullable field")
	}
	// Should not panic when field.Type is nil
}

// TestFormatTypeHoverMultipleParents covers the i > 0 branch in model parent listing.
func TestFormatTypeHoverMultipleParents(t *testing.T) {
	typ := &semantic.ResolvedType{
		Kind: semantic.TypeModel,
		Name: "Child",
		Parents: []*semantic.ResolvedType{
			{Name: "ParentA"},
			{Name: "ParentB"},
		},
		Fields: map[string]*semantic.FieldInfo{},
	}
	result := formatTypeHover("Child", typ)
	if !strings.Contains(result, "ParentA") {
		t.Error("expected ParentA in hover")
	}
	if !strings.Contains(result, ", ParentB") {
		t.Error("expected ', ParentB' separator in hover for multiple parents")
	}
}

// TestFormatTypeHoverSealedVariantNoFields covers sealed variant with no fields.
func TestFormatTypeHoverSealedVariantNoFields(t *testing.T) {
	typ := &semantic.ResolvedType{
		Kind: semantic.TypeSealed,
		Name: "MySealed",
		Variants: []*semantic.SealedVariantInfo{
			{Name: "Empty"},
			{Name: "WithFields", Fields: []*semantic.FieldInfo{{Name: "code"}, {Name: "message"}}},
		},
	}
	result := formatTypeHover("MySealed", typ)
	if !strings.Contains(result, "sealed MySealed") {
		t.Errorf("expected 'sealed MySealed', got: %s", result)
	}
	if !strings.Contains(result, "Empty") {
		t.Error("expected variant 'Empty' in hover")
	}
	// "Empty" should NOT have parentheses since it has no fields
	// "WithField" should have parentheses
	if !strings.Contains(result, "WithFields(code, message)") {
		t.Errorf("expected 'WithFields(code, message)' in hover, got: %s", result)
	}
}

func TestFormatSymbolHover(t *testing.T) {
	sym := &semantic.Symbol{
		Name: "getUser",
		Kind: semantic.SymApi,
		Type: &semantic.ResolvedType{Name: "User"},
		Doc:  "Retrieves a user by ID",
	}
	result := formatSymbolHover(sym)
	if !strings.Contains(result, "api getUser") {
		t.Errorf("expected 'api getUser', got: %s", result)
	}
	if !strings.Contains(result, "User") {
		t.Error("expected return type 'User' in symbol hover")
	}
	if !strings.Contains(result, "Retrieves a user by ID") {
		t.Error("expected doc comment in symbol hover")
	}
}

func TestFormatSymbolHoverNoDoc(t *testing.T) {
	sym := &semantic.Symbol{
		Name: "helper",
		Kind: semantic.SymFn,
	}
	result := formatSymbolHover(sym)
	if !strings.Contains(result, "fn helper") {
		t.Errorf("expected 'fn helper', got: %s", result)
	}
	if strings.Contains(result, "---") {
		t.Error("should not have doc separator when no doc")
	}
}

// ========== Coverage: extractCallInfo — function-style arg on next line ==========

func TestExtractCallInfoArgOnNextLine(t *testing.T) {
	doc := &Document{Content: "find(\n  User, where: id == 1)"}
	fn, model := doc.FindEnclosingCall(Position{Line: 1, Character: 10})
	if fn != "find" {
		t.Errorf("expected 'find', got %q", fn)
	}
	if model != "User" {
		t.Errorf("expected 'User', got %q", model)
	}
}

// ========== Coverage: FindEnclosingObjectType — col >= len(line) ==========

func TestFindEnclosingObjectTypeColBeyondLine(t *testing.T) {
	store := NewDocumentStore()
	// cursor is inside braces but col exceeds line length — triggers col clamping
	store.Open("file:///test.luxo", 1, "MyType { x: 1\n  y: 2 }")
	doc := store.Get("file:///test.luxo")
	// line 0 has 13 chars ("MyType { x: 1"), character 999 is beyond — should clamp to 12
	// scanning backward from col 12 finds '{' at index 7, then extracts "MyType"
	typeName := doc.FindEnclosingObjectType(Position{Line: 0, Character: 999})
	if typeName != "MyType" {
		t.Errorf("expected 'MyType' with clamped col, got %q", typeName)
	}
}

// ========== Coverage: FindEnclosingObjectType — no matching brace (lineIdx < 0) ==========

func TestFindEnclosingObjectTypeNoBrace(t *testing.T) {
	store := NewDocumentStore()
	store.Open("file:///test.luxo", 1, "just text without braces")
	doc := store.Get("file:///test.luxo")
	typeName := doc.FindEnclosingObjectType(Position{Line: 0, Character: 10})
	if typeName != "" {
		t.Errorf("expected empty for no braces, got %q", typeName)
	}
}

// ========== Coverage: extractIdentBeforePos — only spaces before pos ==========

func TestExtractIdentBeforePosOnlySpaces(t *testing.T) {
	result := extractIdentBeforePos("     {", 5)
	if result != "" {
		t.Errorf("expected empty for only spaces before brace, got %q", result)
	}
}

// ========== Coverage: isDeclarationKeyword — non-keyword returns false ==========

func TestIsDeclarationKeywordFalse(t *testing.T) {
	cases := []string{"api", "fn", "val", "if", "for", "User", ""}
	for _, kw := range cases {
		if isDeclarationKeyword(kw) {
			t.Errorf("expected false for %q", kw)
		}
	}
}

func TestIsDeclarationKeywordAllTrue(t *testing.T) {
	cases := []string{"model", "type", "interface", "enum", "sealed", "error", "event", "extend", "middleware"}
	for _, kw := range cases {
		if !isDeclarationKeyword(kw) {
			t.Errorf("expected true for %q", kw)
		}
	}
}

// ========== Coverage: IsInsideMyLoadCall — col >= len(line) ==========

func TestIsInsideMyLoadCallColBeyondLine(t *testing.T) {
	store := NewDocumentStore()
	// cursor on line 1 which is "  name" (inside the call), col exceeds line length — triggers clamping
	store.Open("file:///test.luxo", 1, "my.load(\n  name\n)")
	doc := store.Get("file:///test.luxo")
	// line 1 is "  name" (len=6), col=999 clamps to 5
	result := doc.IsInsideMyLoadCall(Position{Line: 1, Character: 999})
	if !result {
		t.Error("expected true for my.load with clamped col")
	}
}

// ========== Coverage: isMyLoadBefore — objStart >= objEnd (e.g., ".load(") ==========

func TestIsMyLoadBeforeNoObject(t *testing.T) {
	// ".load(" — dot before load but no object name
	result := isMyLoadBefore(".load(", 5)
	if result {
		t.Error("expected false when no object before dot")
	}
}

// ========== Coverage: isScopeDirectiveBefore — start >= end (no identifier before paren) ==========

func TestIsScopeDirectiveBeforeNoIdent(t *testing.T) {
	// "(" alone — no identifier before paren
	result := isScopeDirectiveBefore("(", 0)
	if result {
		t.Error("expected false when no identifier before paren")
	}
}

// ========== Coverage: extractIdentBeforePos — non-ident char before pos ==========

func TestExtractIdentBeforePosNonIdentChar(t *testing.T) {
	// "= {" — char before brace is '=' (not ident), so idStart >= idEnd
	result := extractIdentBeforePos("= {", 2)
	if result != "" {
		t.Errorf("expected empty for non-ident char before brace, got %q", result)
	}
}

func TestDocumentStorePreservesPartialForEachReturnDiagnostics(t *testing.T) {
	const uri = "file:///partial-return.luxo"
	const source = `fn probe() { [1].forEach { return } } }`
	store := NewDocumentStore()
	t.Cleanup(func() { store.Close(uri) })
	doc := store.Open(uri, 1, source)
	if doc == nil || doc.File == nil || doc.Result == nil || len(doc.File.Functions) != 1 {
		t.Fatal("partial parser output must retain its function and complete semantic analysis")
	}
	found := false
	for _, diagnostic := range doc.Diagnostics() {
		if diagnostic.Source != "luxo/parser" || !strings.Contains(diagnostic.Message, "expected expression") {
			continue
		}
		found = true
		if diagnostic.Severity != 1 || diagnostic.Range.Start.Line != 0 || diagnostic.Range.Start.Character != 34 {
			t.Fatalf("partial return lost its original parser diagnostic: %+v", diagnostic)
		}
	}
	if !found {
		t.Fatalf("semantic analysis discarded the partial return parser diagnostic: %v", doc.Diagnostics())
	}
}
