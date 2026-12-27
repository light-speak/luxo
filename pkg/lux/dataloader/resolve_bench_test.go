package dataloader

import (
	"context"
	"fmt"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

// Isolate the cost of protecting a custom loader's cached data. The resolver
// writes the computed value locally; SQL latency is deliberately excluded.
func BenchmarkBatchResolution(b *testing.B) {
	for _, n := range []int{1, 128} {
		rows := make(map[int]*invoice, n)
		group := make([]*invoice, n)
		keys := make([]int, n)
		for k := range n {
			rows[k] = &invoice{}
			group[k], keys[k] = rows[k], k
		}
		groups := map[int][]*invoice{0: group}
		one := New(func(context.Context, []int, []*selection.Field) (map[int]*invoice, error) {
			return rows, nil
		}, DefaultConfig())
		many := New(func(context.Context, []int, []*selection.Field) (map[int][]*invoice, error) {
			return groups, nil
		}, DefaultConfig())
		resolve := func(_ context.Context, rows []*invoice, _ []*selection.Field) error {
			for _, row := range rows {
				row.total = 7
			}
			return nil
		}
		column := ComputedColumn{Name: "total", Dependency: "ref"}
		singles, lists := ResolveRows(one, resolve, column), ResolveGroups(many, resolve, column)
		for _, op := range []string{"stored", "single", "group", "missing-dependency", "deferred-row", "deferred-group"} {
			b.Run(fmt.Sprintf("%s/%d", op, n), func(b *testing.B) {
				fields := []*selection.Field{{Name: "total"}}
				ctx := b.Context()
				switch op {
				case "deferred-row", "deferred-group":
					ctx = WithDeferredResolution[invoice](ctx)
					fields[0].Name = "ref"
				case "stored":
					fields[0].Name = "id"
				case "single", "group":
					fields = append(fields, &selection.Field{Name: "ref"})
				}
				b.ReportAllocs()
				for b.Loop() {
					if op == "group" || op == "deferred-group" {
						got, err := lists.LoadAll(ctx, keys[:1], fields)
						if err != nil || got[0][n-1] == rows[n-1] || (got[0][n-1].total == 7) != (op == "group") {
							b.Fatal("group", err)
						}
						continue
					}
					got, err := singles.LoadAll(ctx, keys, fields)
					if err != nil || (got[n-1] == rows[n-1]) != (op == "stored") ||
						(got[n-1].total == 7) != (op != "stored" && op != "deferred-row") {
						b.Fatal("single", err)
					}
				}
			})
		}
	}
}
