package builtin

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestTimeCallBindings(t *testing.T) {
	for _, tc := range []struct {
		namespace           bool
		name, input, output string
	}{
		{true, "now", "", "DateTime"},
		{true, "parse", "String", "DateTime"},
		{true, "since", "DateTime", "Duration"},
		{true, "until", "DateTime", "Duration"},
		{true, "today", "", ""},
		{false, "format", "String", "String"},
		{false, "add", "Duration", "DateTime"},
		{false, "sub", "Duration", "DateTime"},
		{false, "before", "DateTime", "Boolean"},
		{false, "after", "DateTime", "Boolean"},
		{false, "year", "", "Int"},
		{false, "unix", "", "Int"},
		{false, "parse", "", ""},
	} {
		lookup := DateTimeMember
		if tc.namespace {
			lookup = TimeFunction
		}
		signature, ok := lookup(tc.name)
		if ok != (tc.output != "") || signature.Result != tc.output || signature.Parameters[0].Type != tc.input || signature.MinArgs != signature.MaxArgs {
			t.Errorf("unexpected %s signature %+v, known=%t", tc.name, signature, ok)
		}
	}
	parse, _ := TimeFunction("parse")
	positions, issue := parse.Bind([]*ast.NamedArg{{Name: "layout"}, {Name: "str"}})
	if issue.Kind != "" || positions != [2]int{1, 0} || parse.Parameters[1].Type != "String" {
		t.Errorf("parse(layout, str) binding = %v, issue = %+v", positions, issue)
	}
}
