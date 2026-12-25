package inferred_test

import (
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func BenchmarkPaginationBuilders(b *testing.B) {
	for _, sample := range []struct{ name, body string }{
		{"direct", "return Node.where(id > 0).all()"},
		{"alias", "val query = Node.where() val copy = query return copy.all()"},
		{"independent", "val query = Node.where() if choose { Node.where().limit(1) } return query.all()"},
		{"rebind", "var query = Node.where() val original = query if choose { query = Node.where() query.limit(1) } return original.all()"},
		{"loop", "val rows = Node.where() for id in [1, 2] { rows.where(id > 0) } return rows.all()"},
		{"alternatives", "val query = Node.where() return when { choose -> query.all() else -> Node.all() }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parsePagination(b, "model Node @noTime { id: Int @id } api page(choose: Boolean): [Node] @paginate { "+sample.body+" }")
			if result := semantic.Analyze([]*ast.File{file}); len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			models := map[string]*ast.ModelDecl{"Node": file.Models[0]}
			b.ReportAllocs()
			for b.Loop() {
				plan, err := inferred.PlanPagination(file.APIs[0], models, nil)
				if err != nil || len(plan.Queries) == 0 {
					b.Fatal("missing page query", err)
				}
			}
		})
	}
}
