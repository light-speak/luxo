package compilerdiag

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkContract(b *testing.B) {
	const direct = `api listOrders(limit: Int = 20): Int { return limit }`
	var nested strings.Builder
	nested.WriteString("type Leaf { value: Int = 20 }\n")
	nested.WriteString("type Envelope { leaf: Leaf }\n")
	for index := range 64 {
		fmt.Fprintf(&nested, "api read%d(value: Envelope): Boolean { return true }\n", index)
	}
	for _, tc := range []struct {
		name, before, after string
		want                int
	}{
		{"unchanged", direct, direct, 0},
		{"parameter", direct, strings.Replace(direct, "Int = 20", "Int", 1), 1},
		{"64-affected-methods", nested.String(), strings.Replace(nested.String(), "Int = 20", "Int", 1), 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			baseline := contractBaseline(b, map[string]string{contractShop: tc.before})
			sources := map[string]string{contractShop: tc.after}
			analyzed := contractAnalysis(b, sources)
			b.ReportAllocs()
			for b.Loop() {
				issues, err := Contract(analyzed, sources, baseline)
				if err != nil || len(issues) != tc.want {
					b.Fatalf("unexpected contract result: %+v, %v", issues, err)
				}
			}
		})
	}
}

func BenchmarkFieldContext(b *testing.B) {
	const old = `model Order @noTime { id: Int @id status: Int = 20 }
api order(id: Int): Order? { return Order.load(id) }`
	const next = `model Order @noTime { id: Int @id status: Int }
api order(id: Int): Order? { return Order.load(id) }`
	sources := map[string]string{contractShop: next}
	analyzed := contractAnalysis(b, sources)
	baseline := contractBaseline(b, map[string]string{contractShop: old})
	b.Run("current", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			report, err := FieldContext(analyzed, sources, nil, "shop", "Order", "status")
			if err != nil || len(report.Affected) != 1 {
				b.Fatalf("unexpected current context: %+v / %v", report, err)
			}
		}
	})
	b.Run("with-baseline", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			report, err := FieldContext(analyzed, sources, baseline, "shop", "Order", "status")
			if err != nil || len(report.Changes) != 1 {
				b.Fatalf("unexpected baseline context: %+v / %v", report, err)
			}
		}
	})
}
