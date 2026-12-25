package pg

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/light-speak/luxo/pkg/lux"
)

// Exercise the builder and binding costs with a fixed response. Database
// execution and the meaning of the selected rows are tested separately.
type readWindowBenchConn struct{ queryMethodConn }

func (c *readWindowBenchConn) QueryRow(context.Context, string, ...any) pgx.Row { return c }
func (c *readWindowBenchConn) Scan(dest ...any) error {
	for _, d := range dest {
		switch v := d.(type) {
		case *int64:
			*v = 42
		case *bool:
			*v = true
		default:
			return errInvalidScanValue
		}
	}
	return nil
}

func BenchmarkReadWindow(b *testing.B) {
	db := &DB{conn: &readWindowBenchConn{queryMethodConn{rows: queryMethodRows{value: 42}}}}
	ctx := b.Context()
	for _, shape := range []string{"plain", "bounded"} {
		q := NewQuery(db, "jobs", scanMethodValue, []lux.Condition{lux.NewIntField("owner").Eq(2)}).Select("id")
		if shape == "bounded" {
			q.OrderBy("score DESC").Limit(8).Offset(2)
		}
		b.Run(shape+"/all", func(b *testing.B) {
			for b.Loop() {
				v, err := q.All(ctx)
				if err != nil || len(v) != 1 || *v[0] != 42 {
					b.Fatal(v, err)
				}
			}
		})
		b.Run(shape+"/exists", func(b *testing.B) {
			for b.Loop() {
				v, err := q.Exists(ctx)
				if err != nil || !v {
					b.Fatal(v, err)
				}
			}
		})
		for _, fn := range []struct {
			name string
			read func() (int64, error)
		}{
			{"count", func() (int64, error) { return q.Count(ctx) }},
			{"sum", func() (int64, error) { return q.Sum(ctx, "score") }},
		} {
			b.Run(shape+"/"+fn.name, func(b *testing.B) {
				for b.Loop() {
					v, err := fn.read()
					if err != nil || v != 42 {
						b.Fatal(v, err)
					}
				}
			})
		}
	}
}

func BenchmarkReadWindowFilteredBatch(b *testing.B) {
	db := &DB{conn: &readWindowBenchConn{}}
	q := NewQuery(db, "jobs", scanMethodValue, []lux.Condition{lux.NewIntField("owner").Eq(2)}).
		OrderBy("score DESC").Limit(8).Offset(2)
	specs := []lux.AggregateSpec{
		{Function: lux.AggregateCount},
		{Function: lux.AggregateSum, Column: "score", Conditions: []lux.Condition{lux.NewIntField("id").Gt(2)}},
	}
	for b.Loop() {
		v, err := q.AggregateBatch(b.Context(), specs...)
		if err != nil || len(v) != 2 || v[0] != 42 || v[1] != 42 {
			b.Fatal(v, err)
		}
	}
}

func BenchmarkReadWindowAggregateSQL(b *testing.B) {
	for _, shape := range []struct{ name, order string }{
		{"named", "id DESC"},
		{"position", "1 DESC"},
	} {
		q := NewQuery[int64](nil, "jobs", nil, []lux.Condition{lux.NewIntField("owner").Eq(2)}).
			Select("id", "score").OrderBy(shape.order).Limit(8).Offset(2)
		specs := []lux.AggregateSpec{{Function: lux.AggregateCount}, {Function: lux.AggregateSum, Column: "score"}}
		for _, terminal := range []struct {
			name  string
			build func() (string, []any, error)
		}{
			{"scalar", func() (string, []any, error) { return q.aggregateSQL("SUM", "score") }},
			{"batch", func() (string, []any, error) { return q.aggregateBatchSQL(specs) }},
		} {
			b.Run(shape.name+"/"+terminal.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					query, args, err := terminal.build()
					if err != nil || query == "" || len(args) != 3 {
						b.Fatal(query, args, err)
					}
				}
			})
		}
	}
}

func BenchmarkReadWindowPageWithCount(b *testing.B) {
	db := &DB{conn: &queryMethodConn{rows: queryMethodRows{value: 42}}}
	const size = 8
	for _, page := range []int{1, 2} {
		terminal := NewQuery(db, "jobs", scanMethodValue, []lux.Condition{lux.NewIntField("owner").Eq(2)}).
			Select("id").OrderBy("score DESC")
		chain := *terminal
		for _, read := range []struct {
			name string
			run  func(context.Context) ([]*int64, int64, error)
		}{
			{"chain", func(ctx context.Context) ([]*int64, int64, error) {
				return chain.Limit(size).Offset((page - 1) * size).AllWithCount(ctx)
			}},
			{"terminal", func(ctx context.Context) ([]*int64, int64, error) {
				return terminal.PageWithCount(ctx, page, size)
			}},
		} {
			b.Run(strconv.Itoa(page)+"/"+read.name, func(b *testing.B) {
				b.ReportAllocs()
				ctx := b.Context()
				for b.Loop() {
					rows, total, err := read.run(ctx)
					if err != nil || len(rows) != 1 || total != 42 || *rows[0] != 42 {
						b.Fatal(rows, total, err)
					}
				}
			})
		}
	}
}
