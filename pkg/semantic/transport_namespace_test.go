package semantic

import (
	"testing"
)

func TestReservedTransportNamespaceDiagnostics(t *testing.T) {
	for _, expression := range []struct{ source, name string }{
		{`http.get("https://example.test")`, "http.get"},
		{`http.post("https://example.test", "body")`, "http.post"},
		{`json.parse("{}")`, "json.parse"},
		{`json.stringify("{}")`, "json.stringify"},
		{`request.ip`, "request.ip"},
		{`request.method`, "request.method"},
		{`request.header("User-Agent")`, "request.header"},
		{`request.fields.has("name")`, "request.fields"},
	} {
		t.Run(expression.name, func(t *testing.T) {
			result := analyze(t, "api example(): Int { val v = "+expression.source+" return 0 }")
			want := "built-in '" + expression.name + "' is not supported / 当前编译器不支持内建 '" + expression.name + "'"
			for _, diagnostic := range result.Errors {
				if diagnostic.Message == want {
					return
				}
			}
			t.Fatalf("expected unavailable namespace diagnostic, got %v", result.Errors)
		})
	}
}

func TestTransportNamespaceShadowing(t *testing.T) {
	expectNoErrors(t, analyze(t, `
type Local { value: String }
fn example(http: Local, json: Local, request: Local): String {
	return http.value + json.value + request.value
}
`))
}

func TestJSONNamespaceRejectsUnbuildableCalls(t *testing.T) {
	for _, call := range []string{
		"json.valid(value)", "json.valid(raw)", "json.valid()", "json.rawMessage([1])", "json.valid",
		"json.valid(ignored: null)", "json?.valid(null)", "json.valid<Bytes>(null)",
	} {
		t.Run(call, func(t *testing.T) {
			result := analyze(t, "fn example(value: String, raw: Bytes?): Int { val result = "+call+" return 0 }")
			if len(result.Errors) == 0 {
				t.Fatal("unbuildable JSON expression was accepted")
			}
		})
	}
}

func TestJSONNamespaceValidArguments(t *testing.T) {
	expectNoErrors(t, analyze(t, `
fn example(raw: Bytes, doc: JSON): Boolean {
	return json.valid(raw) && json.Valid(doc) && json.valid(null) && json.valid(json.rawMessage(raw))
}
`))
}
