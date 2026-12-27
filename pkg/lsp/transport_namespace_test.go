package lsp

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/builtin"
)

func TestTransportNamespaceCompletionsMatchCompiler(t *testing.T) {
	for _, entry := range []struct{ prefix, supported, unsupported string }{
		{"http.", "", "get"},
		{"request.", "", "header"},
		{"request.fields.", "", "has"},
		{"json.", "valid", "parse"},
	} {
		t.Run(entry.prefix, func(t *testing.T) {
			server, output := newTestServer()
			uri := "file:///transport_members.luxo"
			line := "  val item = " + entry.prefix
			openDoc(server, output, uri, "api probe(): Int {\n"+line+"\n  return 0\n}")
			result := requestCompletion(server, output, uri, Position{Line: 1, Character: len(line)})
			if entry.supported == "" && !strings.Contains(result, `"items":[]`) {
				t.Errorf("unexpected completions for unsupported namespace: %s", result)
			}
			if entry.supported != "" && !strings.Contains(result, `"label":"`+entry.supported+`"`) {
				t.Errorf("missing supported member %s in %s", entry.supported, result)
			}
			if strings.Contains(result, `"label":"`+entry.unsupported+`"`) {
				t.Errorf("offered unavailable member %s in %s", entry.unsupported, result)
			}
		})
	}
}

func TestTransportNamespaceHoverMatchesCompiler(t *testing.T) {
	if _, handled := transportNamespaceHover(&Document{}, "valid", Position{}); handled {
		t.Fatal("hover requires an analyzed document")
	}
	for _, entry := range []struct{ source, member, want string }{
		{`http.get("https://example.test")`, "get", "not supported"},
		{`request.fields.has("post")`, "has", "not supported"},
		{`json.parse("{}")`, "parse", "not supported"},
		{`json.valid(raw)`, "valid", "check JSON syntax"},
		{`json.rawMessage(raw)`, "rawMessage", "without parsing"},
	} {
		t.Run(entry.member, func(t *testing.T) {
			server, output := newTestServer()
			uri := "file:///transport_hover.luxo"
			line := "  val item = " + entry.source
			openDoc(server, output, uri, "api probe(raw: Bytes): Int {\n"+line+"\n  return 0\n}")
			result := requestHover(server, output, uri, Position{Line: 1, Character: strings.Index(line, entry.member)})
			if !strings.Contains(result, entry.want) {
				t.Errorf("expected %q in hover, got %s", entry.want, result)
			}
		})
	}
}

func TestUtilityCompletionMatchesCompilerResult(t *testing.T) {
	for _, namespace := range []string{"math", "convert"} {
		for _, method := range getStdlibModuleMethods(namespace) {
			signature, ok := builtin.UtilityMethod(namespace, method.Label)
			want := signature.Result
			if signature.Try {
				want += "?"
			}
			if !ok || !strings.Contains(method.Detail, "): "+want+" ") {
				t.Errorf("wrong return type for %s.%s: %q, want %q", namespace, method.Label, method.Detail, want)
			}
		}
	}
	for _, namespace := range []string{"math", "convert"} {
		s, doc, pos := relationFixture(t, "type Local { total: Int } fn sum("+namespace+": Local) { "+namespace+".| }")
		checkQueryCompletionLabels(t, s.getCompletions(doc, pos), []string{"total"}, []string{"max", "toInt"})
	}
}

func TestTransportNamespaceCompletionPreservesLocalBinding(t *testing.T) {
	server, output := newTestServer()
	uri := "file:///transport_shadow.luxo"
	line := "  return request.header"
	openDoc(server, output, uri, "type Local { header: String }\nfn probe(request: Local): String {\n"+line+"\n}")
	result := requestCompletion(server, output, uri, Position{Line: 2, Character: strings.Index(line, "header") + 3})
	if !strings.Contains(result, `"label":"header"`) {
		t.Fatalf("missing real field from local request binding: %s", result)
	}
}

func TestTransportNamespaceMemberSuffixPreservesReceiver(t *testing.T) {
	const declarations = `
type Payload { json: String }
fn payload(): Payload { return Payload { json: "ready" } }
model Article @noTime { id: Int @id title: String }
type Container { json: Article }
fn make(value: Article): Container { return Container { json: value } }
`
	for _, test := range []struct {
		name, source, member string
	}{
		{"call", "fn probe(): String { return payload().json.|uppercase() }", "uppercase"},
		{"index", "fn probe(items: [Payload]): String { return items[0].json.|uppercase() }", "uppercase"},
		{"model field", "fn probe(row: Article): String { return make(row).json.|title }", "title"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, declarations+test.source)
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{test.member}, []string{"valid", "rawMessage"})
			if hover := server.resolveHover(doc, test.member, pos); strings.Contains(hover, "not supported by the compiler") {
				t.Fatalf("a real field was treated as a namespace: %s", hover)
			}
		})
	}
}

func TestFieldDirectiveBodiesShadowTransportNamespaces(t *testing.T) {
	for _, directive := range []string{"transform", "beforeSave"} {
		t.Run(directive, func(t *testing.T) {
			server, doc, pos := relationFixture(t, "model Record { title: String @"+directive+" { it.let { json -> json.|uppercase() } } }")
			hover := server.resolveHover(doc, "uppercase", pos)
			if !strings.Contains(hover, "Convert to uppercase") {
				t.Fatalf("lambda parameter did not shadow the namespace: %s", hover)
			}
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"uppercase"}, []string{"valid", "rawMessage"})

			pending := *doc
			pending.analysisRevision = 0
			checkQueryCompletionLabels(t, server.getCompletions(&pending, pos), []string{"uppercase"}, []string{"valid", "rawMessage"})
		})
	}
}
