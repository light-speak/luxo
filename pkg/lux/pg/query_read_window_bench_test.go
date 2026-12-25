package pg

import (
	"context"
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
