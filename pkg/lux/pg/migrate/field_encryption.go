package migrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// EncryptionColumn identifies a physical column in the migration schema.
type EncryptionColumn struct {
	Table, Column string
	Nullable      bool
}

// EncryptionCount summarizes the rows seen before conversion.
type EncryptionCount struct {
	Column                     EncryptionColumn
	Plaintext, Encrypted, Null int64
}

// ConvertField authenticates an existing envelope, or recognizes a legacy
// plaintext value. For a legacy value, return wasPlain even on failure and
// provide converted storage only when apply is true.
type ConvertField func(binding, stored string, apply bool) (converted string, wasPlain bool, err error)

// Encryption errors must only contain trusted identifiers and fixed messages.
// Driver error details can contain data, credentials, or SQL defaults.
type encryptionError string

func (e encryptionError) Error() string { return string(e) }

func (c EncryptionColumn) failure(message string) error {
	return encryptionError(fmt.Sprintf("%q.%q: %s", c.Table, c.Column, message))
}

// EncryptColumns validates all existing envelopes and optionally converts the
// legacy values in one PostgreSQL transaction under the migration lock.
func (r *Runner) EncryptColumns(ctx context.Context, columns []EncryptionColumn, convert ConvertField, apply bool) ([]EncryptionCount, error) {
	if len(columns) == 0 {
		return nil, nil
	}
	if convert == nil {
		return nil, encryptionError("field encryption requires a value converter")
	}
	columns, err := sortedEncryptionColumns(columns)
	if err != nil {
		return nil, err
	}
	var counts []EncryptionCount
	_, err = r.withMigrationLock(ctx, false, func(op *migrationOperation, ctx context.Context) ([]string, error) {
		holder, ok := op.db.(*pgMigrationHolder)
		if !ok || op.metadata.schema == "" {
			return nil, encryptionError("field encryption requires a PostgreSQL migration schema")
		}
		if err := op.checkEncryptionMigrationHistory(ctx); err != nil {
			return nil, err
		}
		holder.wrote = apply
		counts, err = runEncryptionTransaction(ctx, holder.conn, op.metadata.schema, columns, convert, apply)
		return nil, err
	})
	var safe encryptionError
	switch {
	case err == nil:
		return counts, nil
	case errors.As(err, &safe):
		return nil, safe
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		return nil, encryptionError("could not lock or resolve the PostgreSQL migration schema")
	}
}

func sortedEncryptionColumns(columns []EncryptionColumn) ([]EncryptionColumn, error) {
	ordered := slices.Clone(columns)
	slices.SortFunc(ordered, func(a, b EncryptionColumn) int {
		if table := cmp.Compare(a.Table, b.Table); table != 0 {
			return table
		}
		return cmp.Compare(a.Column, b.Column)
	})
	for i, column := range ordered {
		if !validEncryptionIdentifier(column.Table) || !validEncryptionIdentifier(column.Column) {
			return nil, encryptionError("invalid physical identifier for field encryption")
		}
		if i > 0 && ordered[i-1].Table == column.Table && ordered[i-1].Column == column.Column {
			return nil, column.failure("duplicate encrypted column")
		}
	}
	return ordered, nil
}

func validEncryptionIdentifier(name string) bool {
	return name != "" && len(name) <= 63 && utf8.ValidString(name) && !strings.ContainsAny(name, ".\x00")
}

func (op *migrationOperation) checkEncryptionMigrationHistory(ctx context.Context) error {
	if err := op.ensureNoMigrationAttempt(ctx); err != nil {
		return encryptionError("resolve the migration attempt before converting encrypted columns (luxo migrate reconcile)")
	}
	if op.metadata.historyExists {
		if err := op.verifyChecksums(ctx); err != nil {
			return encryptionError("could not verify the migration history before field encryption (luxo migrate status)")
		}
	}
	plan, err := op.pendingPlan(ctx, false)
	if err != nil {
		return encryptionError("could not check for pending schema migrations (luxo migrate status)")
	}
	if len(plan) != 0 {
		return encryptionError("apply pending schema migrations before field encryption (luxo migrate up)")
	}
	return nil
}

func runEncryptionTransaction(ctx context.Context, conn *pgx.Conn, schema string, columns []EncryptionColumn, convert ConvertField, apply bool) ([]EncryptionCount, error) {
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if apply {
		// Table locks acquired before reading hold writes out until commit.
		opts = pgx.TxOptions{AccessMode: pgx.ReadWrite}
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, encryptionError("could not start the field encryption transaction")
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), pgLockCleanupTimeout)
		defer stop()
		_ = tx.Rollback(cleanup)
	}()
	// A role subject to row-level security must fail, rather than omit rows.
	if _, err := tx.Exec(ctx, `SET LOCAL row_security = off`); err != nil {
		return nil, encryptionError("could not enforce complete row visibility for field encryption")
	}
	if err := lockEncryptionTables(ctx, tx, schema, columns, apply); err != nil {
		return nil, err
	}
	for _, column := range columns {
		if err := validateEncryptionColumn(ctx, tx, schema, column); err != nil {
			return nil, err
		}
	}
	counts := make([]EncryptionCount, 0, len(columns))
	for _, column := range columns {
		count, err := encryptPhysicalColumn(ctx, tx, schema, column, convert, apply)
		if err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, encryptionError("could not confirm the field encryption commit; preview again before retrying")
	}
	return counts, nil
}

func lockEncryptionTables(ctx context.Context, tx pgx.Tx, schema string, columns []EncryptionColumn, apply bool) error {
	mode := " IN ACCESS SHARE MODE"
	if apply {
		mode = " IN SHARE ROW EXCLUSIVE MODE"
	}
	last := ""
	for _, column := range columns {
		if column.Table == last {
			continue
		}
		last = column.Table
		if _, err := tx.Exec(ctx, `LOCK TABLE ONLY `+pgx.Identifier{schema, last}.Sanitize()+mode); err != nil {
			return column.failure("could not lock the PostgreSQL table; check schema and privileges")
		}
	}
	return nil
}

func validateEncryptionColumn(ctx context.Context, tx pgx.Tx, schema string, column EncryptionColumn) error {
	var textColumn, nullable, hasDefault, updateTrigger, updateRule, foreignKey bool
	// PostgreSQL catalog UPDATE is bit 16 in pg_trigger.tgtype and event 2 in
	// pg_rewrite.ev_type. UPDATE hooks can make writes beyond RETURNING's view.
	err := tx.QueryRow(ctx, `
		SELECT a.atttypid = 'pg_catalog.text'::pg_catalog.regtype, NOT a.attnotnull,
		       a.atthasdef OR a.attgenerated <> '' OR a.attidentity <> '',
		       EXISTS (SELECT 1 FROM pg_catalog.pg_trigger AS t WHERE t.tgrelid = c.oid
		               AND NOT t.tgisinternal AND t.tgenabled <> 'D' AND (t.tgtype & 16) <> 0),
		       EXISTS (SELECT 1 FROM pg_catalog.pg_rewrite AS r WHERE r.ev_class = c.oid
		               AND r.ev_enabled <> 'D' AND r.ev_type = '2'),
		       EXISTS (SELECT 1 FROM pg_catalog.pg_constraint AS f WHERE f.contype = 'f' AND (
		               (f.conrelid = c.oid AND a.attnum = ANY(f.conkey)) OR
		               (f.confrelid = c.oid AND a.attnum = ANY(f.confkey))))
		FROM pg_catalog.pg_attribute AS a
		JOIN pg_catalog.pg_class AS c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2 AND a.attname = $3
		  AND c.relkind = 'r' AND c.relpersistence = 'p' AND a.attnum > 0 AND NOT a.attisdropped
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits AS i WHERE i.inhparent = c.oid OR i.inhrelid = c.oid)
	`, schema, column.Table, column.Column).Scan(&textColumn, &nullable, &hasDefault, &updateTrigger, &updateRule, &foreignKey)
	if err != nil || !textColumn || nullable != column.Nullable {
		return column.failure("expected a persistent PostgreSQL TEXT column with matching nullability; run luxo migrate up")
	}
	if hasDefault {
		return column.failure("remove the PostgreSQL DEFAULT with a schema migration before conversion (luxo migrate up)")
	}
	if updateTrigger {
		return column.failure("an enabled UPDATE trigger can change the converted data; address it before offline conversion")
	}
	if updateRule {
		return column.failure("an enabled UPDATE rule can redirect or add writes; address it before offline conversion")
	}
	if foreignKey {
		return column.failure("this encrypted column participates in a PostgreSQL foreign key; resolve the constraint before conversion")
	}
	return nil
}

const encryptionBatchSize = 256

var encryptionFetchQuery = fmt.Sprintf("FETCH FORWARD %d FROM luxo_encrypt_cursor", encryptionBatchSize)

type fieldEncryptionBatch struct {
	ids    [encryptionBatchSize]pgtype.TID
	values [encryptionBatchSize]string
	size   int
}

func encryptPhysicalColumn(ctx context.Context, tx pgx.Tx, schema string, column EncryptionColumn, convert ConvertField, apply bool) (EncryptionCount, error) {
	table, field := pgx.Identifier{schema, column.Table}.Sanitize(), pgx.Identifier{column.Column}.Sanitize()
	if _, err := tx.Exec(ctx, `DECLARE luxo_encrypt_cursor NO SCROLL CURSOR FOR SELECT ctid, `+field+` FROM ONLY `+table); err != nil {
		return EncryptionCount{}, column.failure("could not open a cursor for field encryption")
	}
	count := EncryptionCount{Column: column}
	update := ""
	if apply {
		update = encryptionUpdateQuery(table, field)
	}
	var batch fieldEncryptionBatch
	for {
		fetched, err := readEncryptionBatch(ctx, tx, &count, &batch, convert, apply)
		if err != nil {
			return EncryptionCount{}, err
		}
		if batch.size > 0 {
			if !writeEncryptionBatch(ctx, tx, update, &batch) {
				return EncryptionCount{}, column.failure("could not safely update every field value in the batch")
			}
			clear(batch.values[:batch.size])
			batch.size = 0
		}
		if fetched < encryptionBatchSize {
			break
		}
	}
	if _, err := tx.Exec(ctx, `CLOSE luxo_encrypt_cursor`); err != nil {
		return EncryptionCount{}, column.failure("could not close the field encryption cursor")
	}
	return count, nil
}

func readEncryptionBatch(ctx context.Context, tx pgx.Tx, count *EncryptionCount, batch *fieldEncryptionBatch, convert ConvertField, apply bool) (int, error) {
	rows, err := tx.Query(ctx, encryptionFetchQuery)
	if err != nil {
		return 0, count.Column.failure("could not read all field values")
	}
	defer rows.Close()
	binding := count.Column.Table + "." + count.Column.Column
	fetched := 0
	for rows.Next() {
		var id pgtype.TID
		var stored pgtype.Text
		if err := rows.Scan(&id, &stored); err != nil || !id.Valid {
			return 0, count.Column.failure("could not scan a field value")
		}
		if err := classifyEncryptionValue(count, batch, convert, binding, stored, id, apply); err != nil {
			return 0, err
		}
		fetched++
	}
	if err := rows.Err(); err != nil {
		return 0, count.Column.failure("could not read all field values")
	}
	return fetched, nil
}

func classifyEncryptionValue(count *EncryptionCount, batch *fieldEncryptionBatch, convert ConvertField, binding string, stored pgtype.Text, id pgtype.TID, apply bool) error {
	if !stored.Valid {
		count.Null++
		return nil
	}
	value, wasPlain, err := convert(binding, stored.String, apply)
	if !wasPlain && err != nil {
		return count.Column.failure("could not authenticate an existing encrypted value; check key and column binding")
	}
	if !wasPlain {
		count.Encrypted++
		return nil
	}
	if err != nil {
		return count.Column.failure("could not encrypt a legacy field value")
	}
	count.Plaintext++
	if !apply {
		return nil
	}
	if value == "" || value == stored.String {
		return count.Column.failure("field encryption converter did not replace the legacy field value")
	}
	batch.ids[batch.size], batch.values[batch.size] = id, value
	batch.size++
	return nil
}

func encryptionUpdateQuery(table, field string) string {
	return `WITH converted AS (
		UPDATE ONLY ` + table + ` AS target SET ` + field + ` = source.stored
		FROM ROWS FROM (pg_catalog.unnest($1::pg_catalog.tid[]), pg_catalog.unnest($2::pg_catalog.text[])) AS source(row_id, stored)
		WHERE target.ctid = source.row_id
		RETURNING target.` + field + ` COLLATE pg_catalog."C" IS NOT DISTINCT FROM source.stored AS matched
	) SELECT count(*) = $3 AND COALESCE(bool_and(matched), true) FROM converted`
}

func writeEncryptionBatch(ctx context.Context, tx pgx.Tx, query string, batch *fieldEncryptionBatch) bool {
	var allUpdated bool
	err := tx.QueryRow(ctx, query, batch.ids[:batch.size], batch.values[:batch.size], batch.size).Scan(&allUpdated)
	return err == nil && allUpdated
}
