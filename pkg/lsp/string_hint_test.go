package lsp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStringInvocationHints(t *testing.T) {
	for _, sample := range []struct {
		name, expression, signature string
		example                     string
	}{
		{"trim", `text.trim()`, "trim(): String", ""},
		{"lowercase", `text.lowercase()`, "lowercase(): String", ""},
		{"uppercase", `text.uppercase()`, "uppercase(): String", ""},
		{"trimStart", `text.trimStart(cutset: "-")`, "trimStart(cutset?: String): String", ""},
		{"trimEnd", `text.trimEnd()`, "trimEnd(cutset?: String): String", ""},
		{"contains", `text.contains(substr: "x")`, "contains(substr: String): Boolean", ""},
		{"split", `text.split(sep: ",")`, "split(sep: String): [String]", ""},
		{"startsWith", `text.startsWith(prefix: "x")`, "startsWith(prefix: String): Boolean", ""},
		{"endsWith", `text.endsWith(suffix: "x")`, "endsWith(suffix: String): Boolean", ""},
		{"replace", `text.replace(old: "x", new: "y")`, "replace(old: String, new: String): String", ""},
		{"replaceAll", `text.replaceAll(new: "y", old: "x")`, "replaceAll(old: String, new: String): String", ""},
		{"substring", `text.substring(start: 0)`, "substring(start: Int, end?: Int): String", ""},
		{"repeat", `text.repeat(count: 2)`, "repeat(count: Int): String", ""},
		{"padStart", `text.padStart(pad: "0", length: 4)`, "padStart(length: Int, pad: String): String", ""},
		{"padEnd", `text.padEnd(length: 4, pad: "0")`, "padEnd(length: Int, pad: String): String", ""},
		{"matches", `text.matches(pattern: "x+")`, "matches(pattern: String): Boolean", ""},
		{"reversed", `text.reversed()`, "reversed(): String", ""},
		{"toInt", `text.toInt()?`, "toInt(): Result<Int>", "text.toInt()?"},
		{"toFloat", `text.toFloat()?`, "toFloat(): Result<Float>", "text.toFloat()?"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			checkStringHints(t, "text: String", sample.expression, sample.name, sample.signature, sample.example)
		})
	}
}

func TestCollectionPropertyHintKeepsPropertySyntax(t *testing.T) {
	checkStringHints(t, "items: [Int]", "items.size", "size", "size", "")
}

func checkStringHints(t *testing.T, parameter, expression, name, signature, example string) {
	t.Helper()
	server, output := newTestServer()
	const uri = "file:///string_hint.luxo"
	const assignment = "  val sample = "
	openDoc(server, output, uri, "fn example("+parameter+") {\n"+assignment+expression+"\n}")
	if errors := server.docs.Get(uri).Result.Errors; len(errors) != 0 {
		t.Fatalf("example has semantic errors: %v", errors)
	}

	position := Position{Line: 1, Character: len(assignment) + strings.IndexByte(expression, '.') + 1}
	var completion CompletionList
	readStringHintResponse(t, requestCompletion(server, output, uri, position), &completion)
	found := false
	for _, item := range completion.Items {
		if item.Label != name {
			continue
		}
		detail := item.Detail + " " + item.Documentation
		found = found || strings.Contains(detail, signature) && strings.Contains(detail, example)
		if strings.Contains(detail, "or collection") {
			t.Fatalf("described String reversal as a collection operation: %s", detail)
		}
	}
	if !found {
		t.Errorf("completion missing %q and %q", signature, example)
	}

	output.Reset()
	var hover Hover
	readStringHintResponse(t, requestHover(server, output, uri, position), &hover)
	if hint := hover.Contents.Value; !strings.Contains(hint, signature) || !strings.Contains(hint, example) || strings.Contains(hint, "or collection") {
		t.Errorf("hover missing %q and %q, got %q", signature, example, hint)
	}
}

func readStringHintResponse(t *testing.T, frame string, result any) {
	t.Helper()
	_, payload, framed := strings.Cut(frame, "\r\n\r\n")
	if !framed {
		t.Fatalf("missing LSP response: %q", frame)
	}
	response := Response{Result: result}
	if err := json.Unmarshal([]byte(payload), &response); err != nil || response.Error != nil {
		t.Fatalf("invalid LSP response: %v, %v", err, response.Error)
	}
}

func TestCommonMemberCompletionsReuseStaticEntries(t *testing.T) {
	// Callers append the immutable entries to a request-local result.
	if allocations := testing.AllocsPerRun(10, func() {
		_ = getCollectionMethodCompletions()
		_ = memberMethodDescription("size")
	}); allocations != 0 {
		t.Fatalf("rebuilt common hints for a repeated request: %v allocations", allocations)
	}
}
