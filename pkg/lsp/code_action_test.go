package lsp

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"
)

const codeActionCapabilities = `{
  "workspace":{"workspaceEdit":{"documentChanges":true}},
  "textDocument":{
    "publishDiagnostics":{"dataSupport":true,"versionSupport":false},
    "codeAction":{"codeActionLiteralSupport":{"codeActionKind":{"valueSet":["quickfix"]}}}
  }
}`

type codeActionProbe struct {
	Kind string
	Edit struct {
		DocumentChanges []struct {
			TextDocument VersionedTextDocID
			Edits        []TextEdit
		}
	}
}

type diagnosticProbe struct {
	Code, Source, Message string
	Range                 Range
	Data                  json.RawMessage
}

func TestCodeActionRepairsOnlySyntaxPunctuation(t *testing.T) {
	for _, test := range []struct {
		name, source, marker, replacement string
	}{
		{"colon", `api calc(text: String = "中文🙂，：", value：Int): Int { return value } // 中文：，`, "value", ":"},
		{"comma", `api calc(left: Int， right: Int): Int { return left } // 中文：，`, "Int", ","},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, output := newTestServer()
			initializeCodeActionClient(t, server, output, codeActionCapabilities, true)
			diagnostic := openCodeActionFixture(t, server, output, "file:///punctuation.luxo", 7, test.source)
			prefix := test.source[:strings.Index(test.source, test.marker)+len(test.marker)]
			wantStart := len(utf16.Encode([]rune(prefix)))
			wantRange := Range{Start: Position{Character: wantStart}, End: Position{Character: wantStart + 1}}
			if diagnostic.Range != wantRange || len(diagnostic.Data) == 0 {
				t.Fatalf("fix diagnostic = %+v, want range %+v and snapshot data", diagnostic, wantRange)
			}
			actions := requestCodeActions(t, server, output, "file:///punctuation.luxo", wantRange, []any{diagnostic, diagnostic}, nil)
			if len(actions) != 1 || actions[0].Kind != "quickfix" || len(actions[0].Edit.DocumentChanges) != 1 {
				t.Fatalf("actions = %+v, want one versioned quick fix", actions)
			}
			edit := actions[0].Edit.DocumentChanges[0]
			if edit.TextDocument != (VersionedTextDocID{URI: "file:///punctuation.luxo", Version: 7}) ||
				len(edit.Edits) != 1 || edit.Edits[0] != (TextEdit{Range: wantRange, NewText: test.replacement}) {
				t.Fatalf("edit = %+v", edit)
			}
			if actions := requestCodeActions(t, server, output, edit.TextDocument.URI, Range{Start: wantRange.End, End: wantRange.End}, []any{diagnostic}, nil); len(actions) != 1 {
				t.Fatalf("cursor just after punctuation offered %+v", actions)
			}
			testUnsupportedCodeActionRequests(t, server, output, diagnostic)
		})
	}
}

func testUnsupportedCodeActionRequests(t *testing.T, server *Server, output *synchronizedBuffer, diagnostic diagnosticProbe) {
	t.Helper()
	uri := "file:///punctuation.luxo"
	forged := diagnostic
	forged.Data = json.RawMessage(`{"revision":999,"uri":"file:///another.luxo","edit":{"newText":"remove default"}}`)
	wrongMessage := diagnostic
	wrongMessage.Message = "client-provided replacement"
	noDiagnostic := []any{map[string]any{"code": 13, "range": diagnostic.Range, "source": diagnostic.Source, "message": diagnostic.Message}}
	adjacent := Range{Start: diagnostic.Range.End, End: Position{Line: diagnostic.Range.End.Line, Character: diagnostic.Range.End.Character + 1}}
	for _, test := range []struct {
		name        string
		rangeValue  Range
		diagnostics []any
		only        []string
	}{
		{"not in requested range", Range{Start: Position{Line: 5}, End: Position{Line: 5}}, []any{diagnostic}, nil},
		{"adjoining selection", adjacent, []any{diagnostic}, nil},
		{"reversed selection", Range{Start: diagnostic.Range.End, End: diagnostic.Range.Start}, []any{diagnostic}, nil},
		{"other action kind", diagnostic.Range, []any{diagnostic}, []string{"refactor"}},
		{"no matching diagnostic", diagnostic.Range, noDiagnostic, nil},
		{"forged diagnostic message", diagnostic.Range, []any{wrongMessage}, nil},
		{"forged fix", diagnostic.Range, []any{forged}, nil},
	} {
		if actions := requestCodeActions(t, server, output, uri, test.rangeValue, test.diagnostics, test.only); len(actions) != 0 {
			t.Errorf("%s offered edits: %+v", test.name, actions)
		}
	}
}

func TestCodeActionRejectsInvalidParameters(t *testing.T) {
	server, output := newTestServer()
	id := json.RawMessage(`1`)
	if err := server.handleMessage(&Request{Method: "textDocument/codeAction", ID: &id, Params: json.RawMessage(`123`)}); err != nil {
		t.Fatal(err)
	}
	var response Response
	decodeCodeActionMessage(t, output, &response)
	if response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("invalid code action response = %+v", response)
	}
	for _, method := range []string{"initialize", "textDocument/didSave"} {
		if err := server.handleMessage(&Request{Method: method, Params: json.RawMessage(`123`)}); err == nil {
			t.Errorf("%s accepted invalid parameters", method)
		}
	}
}

func TestCodeActionRejectsExpiredDiagnostics(t *testing.T) {
	const uri = "file:///punctuation.luxo"
	const original = `api calc(value：Int): Int { return 1 }`
	server, output := newTestServer()
	initializeCodeActionClient(t, server, output, codeActionCapabilities, true)
	old := openCodeActionFixture(t, server, output, uri, 1, original)
	codeActionMessage(t, server, output, "textDocument/didChange", DidChangeParams{
		TextDocument:   VersionedTextDocID{URI: uri, Version: 2},
		ContentChanges: []TextDocumentChange{{Text: strings.Replace(original, "return 1", "return 2", 1)}},
	}, false)
	if actions := requestCodeActions(t, server, output, uri, old.Range, []any{old}, nil); len(actions) != 0 {
		t.Fatalf("stale edits before analysis: %+v", actions)
	}
	server.docs.analyzeAll()
	if actions := requestCodeActions(t, server, output, uri, old.Range, []any{old}, nil); len(actions) != 0 {
		t.Fatalf("stale edits after analysis: %+v", actions)
	}
	if current := server.docs.Update(uri, 1, original); current.Version != 2 || !strings.Contains(current.Content, "return 2") {
		t.Fatalf("out-of-order edit replaced the current document: %+v", current)
	}
	codeActionMessage(t, server, output, "textDocument/didClose", DidCloseParams{TextDocument: TextDocumentID{URI: uri}}, false)
	openCodeActionFixture(t, server, output, uri, 1, original)
	if actions := requestCodeActions(t, server, output, uri, old.Range, []any{old}, nil); len(actions) != 0 {
		t.Fatalf("stale edits after reopening: %+v", actions)
	}
}

func TestCodeActionNegotiatesClientCapabilities(t *testing.T) {
	for _, test := range []struct{ old, new string }{
		{`"documentChanges":true`, `"documentChanges":false`},
		{`"dataSupport":true`, `"dataSupport":false`},
		{`"codeActionLiteralSupport"`, `"unknown"`},
		{`"valueSet":["quickfix"]`, `"valueSet":["refactor"]`},
	} {
		server, output := newTestServer()
		initializeCodeActionClient(t, server, output, strings.Replace(codeActionCapabilities, test.old, test.new, 1), false)
		diagnostic := openCodeActionFixture(t, server, output, "file:///punctuation.luxo", 1, `api calc(value：Int): Int { return 1 }`)
		if actions := requestCodeActions(t, server, output, "file:///punctuation.luxo", diagnostic.Range, []any{diagnostic}, nil); len(actions) != 0 {
			t.Fatalf("client %s offered edits: %+v", test.new, actions)
		}
	}
}

func initializeCodeActionClient(t *testing.T, server *Server, output *synchronizedBuffer, capabilities string, want bool) {
	t.Helper()
	codeActionMessage(t, server, output, "initialize", json.RawMessage(`{"capabilities":`+capabilities+`}`), true)
	if got := strings.Contains(output.String(), `"codeActionProvider"`); got != want {
		t.Fatalf("code action provider=%v, want %v: %s", got, want, output.String())
	}
}

func openCodeActionFixture(t *testing.T, server *Server, output *synchronizedBuffer, uri string, version int, source string) diagnosticProbe {
	t.Helper()
	codeActionMessage(t, server, output, "textDocument/didOpen", DidOpenParams{TextDocument: TextDocumentItem{URI: uri, Version: version, Text: source}}, false)
	var notification struct {
		Params struct {
			Version     int
			Diagnostics []diagnosticProbe
		}
	}
	decodeCodeActionMessage(t, output, &notification)
	if notification.Params.Version != version {
		t.Fatalf("published version %d, want %d", notification.Params.Version, version)
	}
	var fixes []diagnosticProbe
	for _, diagnostic := range notification.Params.Diagnostics {
		if diagnostic.Code == "lexer.fullwidth" {
			fixes = append(fixes, diagnostic)
		}
	}
	if len(fixes) != 1 {
		t.Fatalf("want one syntax punctuation diagnostic, got %+v", notification.Params.Diagnostics)
	}
	return fixes[0]
}

func requestCodeActions(t *testing.T, server *Server, output *synchronizedBuffer, uri string, selection Range, diagnostics []any, only []string) []codeActionProbe {
	t.Helper()
	codeActionMessage(t, server, output, "textDocument/codeAction", map[string]any{
		"textDocument": TextDocumentID{URI: uri}, "range": selection,
		"context": map[string]any{"diagnostics": diagnostics, "only": only},
	}, true)
	var response struct {
		Result []codeActionProbe
		Error  *RespError
	}
	decodeCodeActionMessage(t, output, &response)
	if response.Error != nil || response.Result == nil {
		t.Fatalf("expected code action array: %s", output.String())
	}
	return response.Result
}

func codeActionMessage(t *testing.T, server *Server, output *synchronizedBuffer, method string, params any, request bool) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	msg := Request{Method: method, Params: raw}
	if request {
		id := json.RawMessage(`1`)
		msg.ID = &id
	}
	output.Reset()
	if err := server.handleMessage(&msg); err != nil {
		t.Fatal(err)
	}
}

func decodeCodeActionMessage(t *testing.T, output *synchronizedBuffer, actual any) {
	t.Helper()
	body := output.String()
	offset := strings.LastIndex(body, "\r\n\r\n")
	if offset < 0 {
		t.Fatalf("missing LSP frame: %q", body)
	}
	if err := json.Unmarshal([]byte(body[offset+4:]), actual); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

func TestEditorSemanticDiagnosticRanges(t *testing.T) {
	for _, test := range []struct {
		name, source, token, code string
		line, severity            int
	}{
		{"field", "model Product { id: Int @id }\napi describe(product: Product): String { return product.label }", "label", "semantic.unknown_field", 1, 1},
		{"type after UTF-16 text", `api describe(prefix: String = "中文🙂", payload: TypoType): Int { return 1 }`, "TypoType", "semantic.unknown_type", 0, 1},
		{"unused variable", "api quantity(): Int {\n  val sizeHint = 1\n  return 2\n}", "sizeHint", "semantic.unused_variable", 1, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := NewDocumentStore().Open("file:///editor-location.luxo", 1, test.source)
			line := strings.Split(test.source, "\n")[test.line]
			start := len(utf16.Encode([]rune(line[:strings.Index(line, test.token)])))
			want := Range{Start: Position{Line: test.line, Character: start}, End: Position{Line: test.line, Character: start + len(test.token)}}
			diagnostics := doc.Diagnostics()
			if len(diagnostics) != 1 {
				t.Fatalf("want one %s diagnostic, got %+v", test.code, diagnostics)
			}
			diagnostic := diagnostics[0]
			if diagnostic.Code != test.code || diagnostic.Range != want || diagnostic.Severity != test.severity {
				t.Fatalf("diagnostic %+v, want %s at %+v and severity %d", diagnostic, test.code, want, test.severity)
			}
		})
	}
}
