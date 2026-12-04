package pg

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/light-speak/luxo/pkg/lux"
)

type queryTerminalTestConn struct {
	conn
	query func(string, []any) (pgx.Rows, error)
	exec  func(string, []any) (pgconn.CommandTag, error)
}

func (c *queryTerminalTestConn) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.query(sql, args)
}

func (c *queryTerminalTestConn) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.exec(sql, args)
}

func TestQueryFirstKeepsBuilderLimit(t *testing.T) {
	rows := &methodTestRows{left: 2}
	connection := &methodTestConn{rows: rows}
	query := NewQuery(&DB{conn: connection}, "items", scanMethodValue,
		[]lux.Condition{lux.NewIntField("owner").Eq(17)}).Limit(5).Offset(3)
	if row, err := query.First(t.Context()); err != nil || row == nil || *row != 42 {
		t.Fatalf("First returned %v, %v", row, err)
	}
	const sql = "SELECT * FROM items WHERE owner = $1 LIMIT $2 OFFSET $3"
	if connection.sql != sql || !slices.Equal(connection.args, []any{int64(17), 1, 3}) {
		t.Fatalf("First SQL = %q, %v", connection.sql, connection.args)
	}
	connection.rows = &methodTestRows{left: 2}
	if got, err := query.All(t.Context()); err != nil || len(got) != 2 {
		t.Fatalf("All returned %v, %v", got, err)
	}
	if connection.sql != sql || !slices.Equal(connection.args, []any{int64(17), 5, 3}) {
		t.Fatalf("All SQL after First = %q, %v", connection.sql, connection.args)
	}
}

func TestQuerySoftDeleteKeepsBuilderConditions(t *testing.T) {
	owner := lux.NewIntField("owner").Eq(17)
	status := lux.NewStringField("status").Eq("open")
	guard := lux.NewTimeField("deleted_at").IsNull()
	failed := errors.New("write failed")
	for _, sample := range []struct {
		name, filter string
		conditions   []lux.Condition
		bindings     []any
	}{
		{name: "all"},
		{"filtered", "owner = $2 AND status = $3 AND ", []lux.Condition{owner, status}, []any{int64(17), "open"}},
		{"guarded", "owner = $2 AND deleted_at IS NULL AND ", []lux.Condition{owner, guard}, []any{int64(17)}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			backing := append(slices.Clone(sample.conditions), status)
			conditions := backing[:len(sample.conditions)]
			updates := 0
			connection := &queryTerminalTestConn{exec: func(sql string, args []any) (pgconn.CommandTag, error) {
				updates++
				want := "UPDATE items SET deleted_at = $1 WHERE " + sample.filter + "deleted_at IS NULL"
				if sql != want || len(args) != len(sample.bindings)+1 || !slices.Equal(args[1:], sample.bindings) {
					t.Errorf("SoftDelete SQL = %q, %v, want %q with the original bindings", sql, args, want)
				} else if value, ok := args[0].(time.Time); !ok || value.IsZero() {
					t.Errorf("SoftDelete timestamp = %v", args[0])
				}
				if updates == 1 {
					return pgconn.CommandTag{}, failed
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}}
			query := NewQuery(&DB{conn: connection}, "items", scanMethodValue, conditions)
			for _, wantErr := range []error{failed, nil, nil} {
				n, err := query.SoftDelete(t.Context())
				if !errors.Is(err, wantErr) || wantErr == nil && n != 1 || wantErr != nil && n != 0 {
					t.Errorf("SoftDelete returned %d, %v, want original error %v", n, err, wantErr)
				}
			}
			if !slices.Equal(query.conds, sample.conditions) || backing[len(sample.conditions)] != status {
				t.Error("SoftDelete changed the builder or the caller's backing slice")
			}
		})
	}
}

func TestQueryTerminalsCanShareReceiver(t *testing.T) {
	connection := &queryTerminalTestConn{
		query: func(sql string, args []any) (pgx.Rows, error) {
			const want = "SELECT * FROM items WHERE id = $1 LIMIT $2"
			if sql != want || len(args) != 2 || args[0] != int64(1) || args[1] != 1 && args[1] != 5 {
				t.Errorf("read SQL = %q, %v", sql, args)
			}
			return &methodTestRows{left: 1}, nil
		},
		exec: func(sql string, args []any) (pgconn.CommandTag, error) {
			const want = `UPDATE items SET deleted_at = $1 WHERE "id" IN (SELECT "id" FROM items WHERE id = $2 AND deleted_at IS NULL LIMIT $3 FOR UPDATE) AND deleted_at IS NULL`
			if sql != want || len(args) != 3 || args[1] != int64(1) || args[2] != 5 {
				t.Errorf("SoftDelete SQL = %q, %v", sql, args)
			}
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}
	query := NewQuery(&DB{conn: connection}, "items", scanMethodValue, []lux.Condition{lux.NewIntField("id").Eq(1)}).Limit(5)
	start := make(chan struct{})
	var group sync.WaitGroup
	for _, call := range []func() error{
		func() error { _, err := query.First(t.Context()); return err },
		func() error { _, err := query.FirstRequired(t.Context()); return err },
		func() error { _, err := query.All(t.Context()); return err },
		func() error { _, err := query.SoftDeleteWindow(t.Context(), "id"); return err },
		func() error { _, err := query.SoftDeleteWindow(t.Context(), "id"); return err },
	} {
		group.Go(func() {
			<-start
			if err := call(); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	group.Wait()
}
