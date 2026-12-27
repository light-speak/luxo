package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeScopeSubjects(b *testing.B) {
	const source = `
model Account @noTime @withAuth(stores: [id]) { id: String @id }
model Operator @noTime @withAuth(stores: [id]) { id: Int @id }
model Record @noTime {
 id: Int @id
 owner: String
 scope byOwner = where(owner: "id:${my.id}")
 scope byRole = where(owner: my.role)
}
`
	for _, sample := range []struct{ name, apis string }{
		{"common", `api list(): Int @auth(subject: Account) @scope(byRole) { return Record.count() }`},
		{"reused", `api list(): Int @auth(subject: Account) @scope(byOwner) { return Record.count() }
api countRecords(): Int @auth(subject: Account) @scope(byOwner) { return Record.count() }`},
		{"distinct", `api list(): Int @auth(subject: Account) @scope(byOwner) { return Record.count() }
api countRecords(): Int @auth(subject: Operator) @scope(byOwner) { return Record.count() }`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, source+sample.apis)
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
