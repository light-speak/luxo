package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var savepointSequence atomic.Uint64

const (
	savepointPrefix       = "luxo_"
	maxSavepointNameBytes = len(savepointPrefix) + 13 // uint64 in base 36
)

// A savepoint holds the root driver transaction and guards its own lifetime.
// All levels share the root connection. Each savepoint needs a distinct name
// even when a deeper call is made through an ancestor's DB handle.
type savepoint struct {
	tx     pgx.Tx
	id     uint64
	closed bool
}

func appendSavepointName(sql []byte, id uint64) []byte {
	return strconv.AppendUint(append(sql, savepointPrefix...), id, 36)
}

func (db *DB) runSavepoint(ctx context.Context, tx pgx.Tx, fn func(*DB) error) error {
	const statement = "savepoint "
	id := savepointSequence.Add(1)
	var buffer [len(statement) + maxSavepointNameBytes]byte
	query := string(appendSavepointName(append(buffer[:0], statement...), id))
	tag, err := tx.Exec(ctx, query)
	if err != nil {
		cause := fmt.Errorf("pg: begin tx: %w", err)
		// A server rejection can leave an aborted parent that its own
		// savepoint can still recover. ErrTxClosed can refer to a root
		// transaction that has already returned its connection to the pool.
		if _, rejected := errors.AsType[*pgconn.PgError](err); rejected ||
			errors.Is(err, pgx.ErrTxClosed) || pgconn.SafeToRetry(err) {
			return cause
		}
		return discardUnconfirmedSavepointStart(ctx, tx, cause)
	}
	if err := confirmSavepoint(tx, tag, "SAVEPOINT"); err != nil {
		return discardUnconfirmedSavepointStart(ctx, tx, fmt.Errorf("pg: begin tx: %w", err))
	}
	sp := &savepoint{tx: tx, id: id}
	return db.runTransaction(ctx, sp, fn)
}

func discardUnconfirmedSavepointStart(ctx context.Context, tx pgx.Tx, cause error) error {
	ctx, cancel := transactionCleanupContext(ctx)
	defer cancel()
	return discardTxConnection(ctx, tx, cause)
}

func (sp *savepoint) Commit(ctx context.Context) error {
	return sp.finish(ctx, false)
}

func (sp *savepoint) Rollback(ctx context.Context) error {
	return sp.finish(ctx, true)
}

func (sp *savepoint) finish(ctx context.Context, rollback bool) error {
	const undo = "rollback to "
	const release = "release "
	sp.closed = true
	var buffer [len(undo) + len(";") + len(release) + 2*maxSavepointNameBytes]byte
	query := buffer[:0]
	if rollback {
		// PostgreSQL keeps the target of ROLLBACK TO alive. Send RELEASE in the
		// same simple query to reclaim it without another round trip.
		query = appendSavepointName(append(query, undo...), sp.id)
		query = append(query, ';')
	}
	query = appendSavepointName(append(query, release...), sp.id)
	// With no parameters pgx uses the simple protocol and drains every result.
	// PostgreSQL skips subsequent commands after an error in that message.
	tag, err := sp.tx.Exec(ctx, string(query))
	if err != nil {
		return err
	}
	return confirmSavepoint(sp.tx, tag, "RELEASE")
}

func confirmSavepoint(tx pgx.Tx, tag pgconn.CommandTag, want string) error {
	conn := tx.Conn().PgConn()
	if status := conn.TxStatus(); tag.String() != want || status != 'T' || conn.IsClosed() {
		return fmt.Errorf("pg: savepoint command %s unconfirmed (command %q, transaction status %q)", want, tag.String(), status)
	}
	return nil
}

func discardTxConnection(ctx context.Context, tx pgx.Tx, cause error) error {
	if err := tx.Conn().Close(ctx); err != nil {
		return errors.Join(cause, fmt.Errorf("pg: close tx connection: %w", err))
	}
	return cause
}

func (sp *savepoint) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if sp.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return sp.tx.Exec(ctx, query, args...)
}

func (sp *savepoint) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if sp.closed {
		return nil, pgx.ErrTxClosed
	}
	return sp.tx.Query(ctx, query, args...)
}

func (sp *savepoint) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if sp.closed {
		return rejectedRow{err: pgx.ErrTxClosed}
	}
	return sp.tx.QueryRow(ctx, query, args...)
}
