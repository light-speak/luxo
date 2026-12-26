package semantic

import "testing"

func TestQueryBuilderUpdateReturnsAffectedRows(t *testing.T) {
	const model = `model Entry @noTime { id: Int @id value: Int }`
	for _, test := range []struct{ name, source string }{
		{"direct builder", `fn direct(id: Int): Int { return Entry.where(id: id).update(value: 42) }`},
		{"query alias", `fn alias(id: Int): Int {
 val selection = Entry.where(id: id)
 val affected: Int = selection.update(value: 42)
 return affected + 1
}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectNoErrors(t, analyze(t, model+"\n"+test.source))
		})
	}
	for _, test := range []struct{ name, source string }{
		{"model method", `fn direct(value: Int): Entry { return Entry.update(id: 1, value: value) }`},
		{"function", `fn direct(value: Int): Entry { return update(Entry, id: 1, value: value) }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectError(t, analyze(t, model+"\n"+test.source), "update requires a model instance")
		})
	}
}
