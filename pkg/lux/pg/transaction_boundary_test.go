package pg

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type lifecycleTransaction struct {
	pgx.Tx
	commits, rollbacks int
}

func (tx *lifecycleTransaction) Commit(context.Context) error   { tx.commits++; return nil }
func (tx *lifecycleTransaction) Rollback(context.Context) error { tx.rollbacks++; return nil }

func TestTransactionAbnormalExitRollsBack(t *testing.T) {
	for _, mode := range []string{"panic", "goexit"} {
		t.Run(mode, func(t *testing.T) {
			tx := &lifecycleTransaction{}
			db := &DB{}
			done := make(chan struct{})
			var recovered any
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				_ = db.runTransaction(context.Background(), tx, func(*DB) error {
					if mode == "panic" {
						panic("transaction failure")
					}
					runtime.Goexit()
					return nil
				})
			}()
			<-done
			if tx.commits != 0 || tx.rollbacks != 1 {
				t.Fatalf("commits=%d rollbacks=%d; want 0/1", tx.commits, tx.rollbacks)
			}
			if mode == "panic" && recovered != "transaction failure" {
				t.Fatalf("panic changed: %v", recovered)
			}
		})
	}
}

func TestTransactionNormalReturnFinalization(t *testing.T) {
	callbackErr := errors.New("callback failed")
	for _, test := range []struct {
		name               string
		err                error
		commits, rollbacks int
	}{{"commit", nil, 1, 0}, {"rollback", callbackErr, 0, 1}} {
		t.Run(test.name, func(t *testing.T) {
			tx := &lifecycleTransaction{}
			db := &DB{}
			err := db.runTransaction(context.Background(), tx, func(inner *DB) error {
				if inner.conn != tx {
					t.Fatal("callback is not bound to transaction")
				}
				return test.err
			})
			if err != test.err || tx.commits != test.commits || tx.rollbacks != test.rollbacks {
				t.Fatalf("error=%v commits=%d rollbacks=%d", err, tx.commits, tx.rollbacks)
			}
		})
	}
}

func TestTransactionGoexitDiscardsDatabaseWrites(t *testing.T) {
	for _, nested := range []bool{false, true} {
		name := "direct"
		if nested {
			name = "nested"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			ctx := t.Context()
			done := make(chan struct{})
			var operationErr error
			returned := false
			go func() {
				defer close(done)
				operationErr = db.Tx(ctx, func(tx *DB) error {
					if err := insertTransactionUser(ctx, tx, "outer"); err != nil {
						return err
					}
					if nested {
						return tx.Tx(ctx, func(inner *DB) error {
							if err := insertTransactionUser(ctx, inner, "inner"); err != nil {
								return err
							}
							runtime.Goexit()
							return nil
						})
					}
					runtime.Goexit()
					return nil
				})
				returned = true
			}()
			<-done
			if returned || operationErr != nil {
				t.Fatalf("callback returned: %v, error: %v", returned, operationErr)
			}
			count, err := db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users")
			if err != nil || count != 0 {
				t.Fatalf("writes survived Goexit: count=%d error=%v", count, err)
			}
			if acquired := db.Pool().Stat().AcquiredConns(); acquired != 0 {
				t.Fatalf("leaked %d connections", acquired)
			}
			if err := db.Tx(ctx, func(tx *DB) error { return insertTransactionUser(ctx, tx, "after") }); err != nil {
				t.Fatal(err)
			}
			count, err = db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users")
			if err != nil || count != 1 {
				t.Fatalf("subsequent commit: count=%d error=%v", count, err)
			}
		})
	}
}

func TestNestedTransactionUsesCurrentConnection(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	abort := errors.New("abort outer transaction")
	err := db.Tx(ctx, func(outer *DB) error {
		if err := insertTransactionUser(ctx, outer, "outer-visible"); err != nil {
			return err
		}
		if err := outer.Tx(ctx, func(inner *DB) error {
			count, err := inner.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users WHERE name='outer-visible'")
			if err != nil {
				return err
			}
			if count != 1 {
				t.Errorf("nested transaction cannot count outer write: count=%d", count)
			}
			rows, err := inner.QueryRows(ctx, scanUser, "SELECT * FROM users WHERE name='outer-visible'")
			if err != nil {
				return err
			}
			if len(rows) != 1 {
				t.Errorf("nested transaction cannot see outer write: count=%d", len(rows))
			}
			return insertTransactionUser(ctx, inner, "inner-committed")
		}); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("transaction error = %v", err)
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users")
	if err != nil || count != 0 {
		t.Fatalf("outer rollback retained writes: count=%d, err=%v", count, err)
	}
}

func TestNestedTransactionRollbackKeepsOuterUsable(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	abort := errors.New("abort savepoint")
	err := db.Tx(ctx, func(outer *DB) error {
		if err := insertTransactionUser(ctx, outer, "before"); err != nil {
			return err
		}
		err := outer.Tx(ctx, func(inner *DB) error {
			if err := insertTransactionUser(ctx, inner, "rolled-back"); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Errorf("savepoint error = %v, want %v", err, abort)
			return err
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users WHERE name IN ('before','after')")
	if err != nil || count != 2 {
		t.Fatalf("outer commit lost writes: count=%d, err=%v", count, err)
	}
	count, err = db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users WHERE name='rolled-back'")
	if err != nil || count != 0 {
		t.Fatalf("savepoint rollback retained a write: count=%d, err=%v", count, err)
	}
}

func TestNestedTransactionRollbackReleasesSavepoint(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	abort := errors.New("abort savepoint")
	const countContexts = `SELECT count(*) FROM pg_backend_memory_contexts WHERE name = 'CurTransactionContext'`
	var before, after int64
	err := db.Tx(ctx, func(outer *DB) error {
		if err := insertTransactionUser(ctx, outer, "before"); err != nil {
			return err
		}
		var err error
		before, err = outer.QueryScalar[int64](ctx, countContexts)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				t.Skip("test role cannot read pg_backend_memory_contexts")
			}
			return err
		}
		for range 256 {
			if err := outer.Tx(ctx, func(inner *DB) error {
				if err := insertTransactionUser(ctx, inner, "discarded"); err != nil {
					return err
				}
				return abort
			}); err != abort {
				t.Fatalf("nested transaction error = %v, want %v", err, abort)
			}
		}
		after, err = outer.QueryScalar[int64](ctx, countContexts)
		if err != nil {
			return err
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT count(*) FROM users")
	if err != nil || count != 2 {
		t.Fatalf("outer commit: got count %d and error %v, want two rows", count, err)
	}
	if after != before {
		t.Fatalf("256 rolled-back nested transactions retained transaction memory contexts: before=%d after=%d; outer committed %d rows", before, after, count)
	}
	t.Logf("256 rolled-back nested transactions, transaction contexts before=%d after=%d, outer committed %d rows", before, after, count)
}

func TestNestedTransactionRollbackAfterPostgresError(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	err := db.Tx(ctx, func(outer *DB) error {
		if err := insertTransactionUser(ctx, outer, "unique"); err != nil {
			return err
		}
		err := outer.Tx(ctx, func(inner *DB) error {
			if err := insertTransactionUser(ctx, inner, "discarded"); err != nil {
				return err
			}
			violation := insertTransactionUser(ctx, inner, "unique")
			err := inner.Tx(ctx, func(*DB) error {
				t.Fatal("aborted parent accepted nested callback")
				return nil
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "25P02" {
				t.Fatalf("failed savepoint creation lost aborted-transaction error: %v", err)
			}
			return violation
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Fatalf("nested transaction lost the duplicate-key error: %v", err)
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "after,unique")
}

func TestNestedTransactionPanicKeepsOuterUsable(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	panicValue := errors.New("nested transaction panic")
	err := db.Tx(ctx, func(outer *DB) error {
		var observed any
		var operationErr error
		func() {
			defer func() { observed = recover() }()
			operationErr = outer.Tx(ctx, func(inner *DB) error {
				if err := insertTransactionUser(ctx, inner, "discarded"); err != nil {
					return err
				}
				panic(panicValue)
			})
		}()
		if observed != panicValue || operationErr != nil {
			t.Fatalf("panic = %v, transaction error = %v", observed, operationErr)
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "after")
}

func TestNestedTransactionPreservesThreeDepths(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	abort := errors.New("rollback middle savepoint")
	err := db.Tx(ctx, func(outer *DB) error {
		if _, err := Exec(ctx, outer, "SAVEPOINT sp_1"); err != nil {
			return err
		}
		err := outer.Tx(ctx, func(first *DB) error {
			if err := insertTransactionUser(ctx, first, "first"); err != nil {
				return err
			}
			err := first.Tx(ctx, func(middle *DB) error {
				if err := insertTransactionUser(ctx, middle, "middle"); err != nil {
					return err
				}
				if err := first.Tx(ctx, func(third *DB) error {
					return insertTransactionUser(ctx, third, "third")
				}); err != nil {
					return err
				}
				return abort
			})
			if err != abort {
				t.Fatalf("middle transaction error = %v, want %v", err, abort)
			}
			return insertTransactionUser(ctx, first, "last")
		})
		if err != nil {
			return err
		}
		_, err = Exec(ctx, outer, "RELEASE SAVEPOINT sp_1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "first,last")
}

func TestNestedTransactionEscapedScopeRejectsOperations(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	abort := errors.New("rollback inner")
	err := db.Tx(ctx, func(outer *DB) error {
		for _, expected := range []error{nil, abort} {
			var escaped *DB
			if err := outer.Tx(ctx, func(inner *DB) error {
				escaped = inner
				return expected
			}); err != expected {
				t.Fatalf("inner error = %v, want %v", err, expected)
			}
			if _, err := escaped.queryBound(ctx, "SELECT 1"); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("escaped Query returned %v", err)
			}
			if _, err := escaped.QueryScalar[int64](ctx, "SELECT 1"); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("escaped QueryRow returned %v", err)
			}
			if err := insertTransactionUser(ctx, escaped, "escaped"); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("escaped Exec returned %v", err)
			}
			if err := escaped.Tx(ctx, func(*DB) error {
				t.Fatal("escaped transaction invoked callback")
				return nil
			}); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("escaped Tx returned %v", err)
			}
		}
		return insertTransactionUser(ctx, outer, "outer")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "outer")
}

func assertTransactionUserNames(t *testing.T, ctx context.Context, db *DB, want string) {
	t.Helper()
	names, err := db.QueryScalar[string](ctx, "SELECT string_agg(name, ',' ORDER BY name) FROM users")
	if err != nil || names != want {
		t.Fatalf("persisted users = %q, error %v, want %q", names, err, want)
	}
}

func TestNestedTransactionRollbackSurvivesContextCancellation(t *testing.T) {
	for _, mode := range []string{"callback-error", "callback-success"} {
		t.Run(mode, func(t *testing.T) { assertCanceledSavepointRollsBack(t, mode) })
	}
}

func assertCanceledSavepointRollsBack(t *testing.T, mode string) {
	t.Helper()
	db := testDB(t)
	ctx := t.Context()
	err := db.Tx(ctx, func(outer *DB) error {
		innerCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		err := outer.Tx(innerCtx, func(inner *DB) error {
			if err := insertTransactionUser(innerCtx, inner, "canceled-inner"); err != nil {
				return err
			}
			cancel()
			if mode == "callback-error" {
				return innerCtx.Err()
			}
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("inner transaction error = %v", err)
		}
		return insertTransactionUser(ctx, outer, "outer-commit")
	})
	if err != nil {
		t.Fatal(err)
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users WHERE name='canceled-inner'")
	if err != nil || count != 0 {
		t.Fatalf("canceled savepoint committed: count=%d, err=%v", count, err)
	}
	count, err = db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users WHERE name='outer-commit'")
	if err != nil || count != 1 {
		t.Fatalf("outer transaction did not commit: count=%d, err=%v", count, err)
	}
}

type failingSavepoint struct {
	pgx.Tx
	mode   string
	cancel context.CancelFunc
}

var errInjectedSavepointFinalization = errors.New("injected savepoint finalization failure")

func (tx failingSavepoint) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	const missing = "luxo_test_missing_savepoint"
	if strings.HasPrefix(query, "savepoint ") {
		return tx.execStart(ctx, query, args...)
	}
	if before, after, rollback := strings.Cut(query, ";release "); rollback {
		switch tx.mode {
		case "rollback":
			query = "rollback to " + missing + ";release " + after
		case "release-after-rollback":
			query = before + ";release " + missing
		case "missing-release-tag":
			query = before + ";SELECT 1"
		case "cancel-at-rollback":
			tx.cancel()
		case "socket-closed", "close-failure":
			if err := tx.Conn().PgConn().Conn().Close(); err != nil {
				return pgconn.CommandTag{}, err
			}
			if tx.mode == "close-failure" {
				return pgconn.CommandTag{}, errInjectedSavepointFinalization
			}
		}
	} else if tx.mode == "commit" && strings.HasPrefix(query, "release ") {
		query = "release " + missing
	}
	return tx.Tx.Exec(ctx, query, args...)
}

func (tx failingSavepoint) execStart(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch tx.mode {
	case "wrong-start-tag":
		return tx.Tx.Exec(ctx, "SELECT 1")
	case "socket-closed-at-start":
		if err := tx.Conn().PgConn().Conn().Close(); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	tag, err := tx.Tx.Exec(ctx, query, args...)
	if err != nil {
		return tag, err
	}
	switch tx.mode {
	case "idle-after-start":
		_, err = tx.Tx.Exec(ctx, "ROLLBACK")
	case "closed-after-start":
		err = tx.Conn().Close(ctx)
	case "reply-lost-after-start":
		// The server accepted SAVEPOINT; simulate the driver losing its reply.
		return pgconn.CommandTag{}, io.ErrUnexpectedEOF
	}
	return tag, err
}

func TestNestedTransactionCancellationAtRollbackEntry(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	callbackErr := errors.New("inner callback failed")
	err := db.Tx(ctx, func(outer *DB) error {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		wrapped := &DB{pool: outer.pool, conn: failingSavepoint{
			Tx: outer.conn.(pgx.Tx), mode: "cancel-at-rollback", cancel: cancel,
		}}
		err := wrapped.Tx(child, func(inner *DB) error {
			if err := insertTransactionUser(child, inner, "discarded"); err != nil {
				return err
			}
			return callbackErr
		})
		if err != callbackErr || child.Err() != context.Canceled {
			t.Fatalf("inner error = %v, context = %v", err, child.Err())
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "after")
}

func TestNestedTransactionFinalizationFailurePreventsOuterCommit(t *testing.T) {
	for _, mode := range []string{"rollback", "release-after-rollback", "commit", "socket-closed", "close-failure", "missing-release-tag"} {
		t.Run(mode, func(t *testing.T) { assertUncertainSavepointAbortsOuter(t, mode) })
	}
}

func assertUncertainSavepointAbortsOuter(t *testing.T, mode string) {
	t.Helper()
	db := testDB(t)
	ctx := t.Context()
	outer, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Rollback(ctx)
	callbackError := errors.New("abort inner transaction")
	wrapper := &DB{pool: db.pool, conn: failingSavepoint{Tx: outer, mode: mode}}
	err = wrapper.Tx(ctx, func(inner *DB) error {
		if err := insertTransactionUser(ctx, inner, "uncertain-inner"); err != nil {
			return err
		}
		if mode != "commit" {
			return callbackError
		}
		return nil
	})
	if mode != "commit" && !errors.Is(err, callbackError) {
		t.Errorf("inner transaction discarded the callback error: %v", err)
	}
	switch mode {
	case "socket-closed", "close-failure":
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("inner transaction discarded connection close error: %v", err)
		}
		if mode == "close-failure" && !errors.Is(err, errInjectedSavepointFinalization) {
			t.Errorf("inner transaction discarded finalization error: %v", err)
		}
	case "missing-release-tag":
		if err == nil || !strings.Contains(err.Error(), "RELEASE unconfirmed") {
			t.Errorf("inner transaction accepted unrelated command confirmation: %v", err)
		}
	default:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "3B001" {
			t.Errorf("inner transaction discarded PostgreSQL savepoint error: %v", err)
		}
	}
	if err := outer.Commit(ctx); err == nil {
		t.Error("outer transaction committed after unconfirmed savepoint finalization")
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM users")
	if err != nil || count != 0 {
		t.Fatalf("unexpected persisted writes after failed savepoint: count=%d, err=%v", count, err)
	}
}

func TestNestedTransactionBeginFailureLeavesOuterUsable(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	err := db.Tx(ctx, func(outer *DB) error {
		begin, cancel := context.WithCancel(ctx)
		cancel()
		err := outer.Tx(begin, func(*DB) error {
			t.Fatal("canceled savepoint invoked callback")
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("savepoint begin error = %v", err)
		}
		return insertTransactionUser(ctx, outer, "after")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertTransactionUserNames(t, ctx, db, "after")
}

func TestNestedTransactionUnconfirmedStartPreventsOuterCommit(t *testing.T) {
	for _, test := range []struct {
		mode string
		err  error
	}{
		{mode: "wrong-start-tag"},
		{mode: "socket-closed-at-start", err: net.ErrClosed},
		{mode: "idle-after-start"},
		{mode: "closed-after-start"},
		{mode: "reply-lost-after-start", err: io.ErrUnexpectedEOF},
	} {
		t.Run(test.mode, func(t *testing.T) { assertUncertainSavepointStartAbortsOuter(t, test.mode, test.err) })
	}
}

func assertUncertainSavepointStartAbortsOuter(t *testing.T, mode string, want error) {
	t.Helper()
	db := testDB(t)
	ctx := t.Context()
	err := db.Tx(ctx, func(outer *DB) error {
		if err := insertTransactionUser(ctx, outer, "before"); err != nil {
			return err
		}
		wrapped := &DB{pool: outer.pool, conn: failingSavepoint{Tx: outer.conn.(pgx.Tx), mode: mode}}
		err := wrapped.Tx(ctx, func(*DB) error {
			t.Fatal("unconfirmed savepoint invoked callback")
			return nil
		})
		if want != nil {
			if !errors.Is(err, want) {
				t.Errorf("savepoint start error = %v, want %v", err, want)
			}
		} else if err == nil || !strings.Contains(err.Error(), "SAVEPOINT unconfirmed") {
			t.Errorf("savepoint accepted invalid confirmation: %v", err)
		}
		return nil
	})
	if err == nil {
		t.Fatal("outer transaction committed after unconfirmed savepoint start")
	}
	count, err := db.QueryScalar[int64](ctx, "SELECT count(*) FROM users")
	if err != nil || count != 0 {
		t.Fatalf("unexpected persisted writes after failed savepoint: count=%d, err=%v", count, err)
	}
}

func TestTransactionCommitFailurePreservesPostgresError(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if _, err := Exec(ctx, db, `CREATE TABLE deferred_keys (id bigint UNIQUE DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	err := db.Tx(ctx, func(tx *DB) error {
		if _, err := Exec(ctx, tx, `INSERT INTO deferred_keys VALUES (1), (1)`); err != nil {
			t.Fatalf("deferred constraint failed before commit: %v", err)
		}
		return nil
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("commit error = %v, want unique violation", err)
	}
	count, err := db.QueryScalar[int64](ctx, `SELECT COUNT(*) FROM deferred_keys`)
	if err != nil || count != 0 {
		t.Fatalf("failed commit persisted data: count=%d, err=%v", count, err)
	}
}

func TestTransactionCancellationBeforeCommitDiscardsWrites(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := db.Tx(ctx, func(tx *DB) error {
		if err := insertTransactionUser(ctx, tx, "canceled-root"); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if err != context.Canceled {
		t.Fatalf("transaction error = %v, want clean rollback after cancellation", err)
	}
	count, err := db.QueryScalar[int64](t.Context(), `SELECT COUNT(*) FROM users`)
	if err != nil || count != 0 {
		t.Fatalf("canceled transaction persisted data: count=%d, err=%v", count, err)
	}
}

func insertTransactionUser(ctx context.Context, db *DB, name string) error {
	_, err := Exec(ctx, db, "INSERT INTO users(id,name,email) VALUES($1,$2,$3)", uuid.New(), name, name+"@test.invalid")
	return err
}
