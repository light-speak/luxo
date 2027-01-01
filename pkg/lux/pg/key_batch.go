package pg

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
)

// Equality and short IN lists let PostgreSQL plan small key lookups
// precisely. A single array keeps bulk lookups below the bind limit.
const keyBatchArrayMin = 128

// QueryIntBatch reads matching rows for a generated Int key lookup.
// Use quoted SQL identifiers and keep keys unchanged until this call returns.
func (db *DB) QueryIntBatch[T any](ctx context.Context, scan ScanFunc[T], table string, fields []string, column string, keys []int64, filters ...lux.Condition) ([]*T, error) {
	return db.queryKeyBatch(ctx, scan, table, fields, db.intKeyBatch(column, keys), filters)
}

// QueryStringBatch reads generated String keys stored as text or varchar.
// Use quoted SQL identifiers and keep keys unchanged until this call returns.
func (db *DB) QueryStringBatch[T any](ctx context.Context, scan ScanFunc[T], table string, fields []string, column string, keys []string, filters ...lux.Condition) ([]*T, error) {
	return db.queryKeyBatch(ctx, scan, table, fields, db.stringKeyBatch(column, keys), filters)
}

// QueryLiteralBatch sends the textual representation of String keys stored
// in other database types. Preserve the native column type and its index.
// Use quoted SQL identifiers and keep keys unchanged until this call returns.
func (db *DB) QueryLiteralBatch[T any](ctx context.Context, scan ScanFunc[T], table string, fields []string, column string, keys []string, filters ...lux.Condition) ([]*T, error) {
	return db.queryKeyBatch(ctx, scan, table, fields, literalKeyBatch(column, keys), filters)
}

// QueryUUIDBatch reads matching rows for a generated UUID key lookup.
// Use quoted SQL identifiers and keep keys unchanged until this call returns.
func (db *DB) QueryUUIDBatch[T any](ctx context.Context, scan ScanFunc[T], table string, fields []string, column string, keys []uuid.UUID, filters ...lux.Condition) ([]*T, error) {
	return db.queryKeyBatch(ctx, scan, table, fields, db.uuidKeyBatch(column, keys), filters)
}

// Bind and execute on the same database. An optimized array view cannot
// escape to a connection that uses a different parameter format.
func (db *DB) queryKeyBatch[T any](ctx context.Context, scan ScanFunc[T], table string, fields []string, key lux.Condition, filters []lux.Condition) ([]*T, error) {
	// Generated lookups have at most one additional soft-delete predicate.
	var conditions [2]lux.Condition
	conditions[0] = key
	query, args := lux.BuildSelectSQL(table, fields, append(conditions[:1], filters...), nil, 0, 0)
	return db.QueryRows(ctx, scan, query, args...)
}

func (db *DB) describesParameters() bool {
	_, ok := db.conn.(*pgxpool.Pool)
	return ok
}

func (db *DB) intKeyBatch(column string, keys []int64) lux.Condition {
	if len(keys) != 0 && db.describesParameters() {
		return describedKeyCondition(column, intKeys{keys})
	}
	if len(keys) == 1 {
		return lux.NewIntField(column).Eq(keys[0])
	}
	if len(keys) < keyBatchArrayMin {
		return lux.NewIntField(column).In(keys...)
	}
	return keyArrayCondition[[]int64]{column: column, values: keys}
}

func (db *DB) stringKeyBatch(column string, keys []string) lux.Condition {
	if len(keys) != 0 && db.describesParameters() {
		return describedKeyCondition(column, stringKeys{keys})
	}
	if len(keys) >= keyBatchArrayMin {
		return keyArrayCondition[[]string]{column: column, values: keys}
	}
	return smallStringKeyBatch(column, keys)
}

// An extension array OID may have no registered encoder. Native string
// values also avoid a failed binary encode for each scalar inet parameter.
func literalKeyBatch(column string, keys []string) lux.Condition {
	if len(keys) < keyBatchArrayMin {
		return smallStringKeyBatch(column, keys)
	}
	// Bind a single string so pgx always chooses text, even for arrays
	// whose element type only has a binary decoder for a different Go type.
	// This is the PostgreSQL array input format, never interpolated SQL.
	var data strings.Builder
	size := 1 + 3*len(keys)
	for _, key := range keys {
		size += len(key)
	}
	data.Grow(size)
	data.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			data.WriteByte(',')
		}
		data.WriteByte('"')
		start := 0
		for j := 0; j < len(key); j++ {
			if key[j] == '"' || key[j] == '\\' {
				data.WriteString(key[start:j])
				data.WriteByte('\\')
				start = j
			}
		}
		data.WriteString(key[start:])
		data.WriteByte('"')
	}
	data.WriteByte('}')
	return keyArrayCondition[string]{column: column, values: data.String()}
}

func smallStringKeyBatch(column string, keys []string) lux.Condition {
	if len(keys) == 1 {
		return lux.NewStringField(column).Eq(keys[0])
	}
	return lux.NewStringField(column).In(keys...)
}

func (db *DB) uuidKeyBatch(column string, keys []uuid.UUID) lux.Condition {
	if len(keys) != 0 && db.describesParameters() {
		return describedKeyCondition(column, uuidKeys{keys})
	}
	if len(keys) < keyBatchArrayMin {
		return lux.NewUUIDField(column).In(keys...)
	}
	return keyArrayCondition[pgtype.FlatArray[*pgtype.UUID]]{column: column, values: registeredUUIDs(keys)}
}

// QueryRawUUIDBatch reads generated aggregates with one UUID array
// parameter, including single-key queries. Keys must not change while in use.
func (db *DB) QueryRawUUIDBatch(ctx context.Context, query string, keys []uuid.UUID) (Rows, error) {
	if db.describesParameters() {
		return db.queryBound(ctx, query, uuidKeys{keys})
	}
	return db.queryBound(ctx, query, registeredUUIDs(keys))
}

func registeredUUIDs(keys []uuid.UUID) pgtype.FlatArray[*pgtype.UUID] {
	// pgx knows this array type even without a server-supplied OID. Using
	// pointers to contiguous values avoids boxing each UUID during encoding.
	values := make([]pgtype.UUID, len(keys))
	array := make(pgtype.FlatArray[*pgtype.UUID], len(keys))
	for i, key := range keys {
		values[i] = pgtype.UUID{Bytes: key, Valid: true}
		array[i] = &values[i]
	}
	return array
}

type describedKeys interface {
	intKeys | stringKeys | uuidKeys
	pgtype.ArrayGetter
	length() int
}

func describedKeyCondition[K describedKeys](column string, keys K) lux.Condition {
	if keys.length() >= keyBatchArrayMin {
		return keyArrayCondition[K]{column: column, values: keys}
	}
	return scalarKeyCondition[K]{column: column, values: keys}
}

// Index borrows a pointer into the typed key slice. The SQL and pgx
// parameter lists use interfaces, with no heap object per key.
type scalarKeyCondition[K describedKeys] struct {
	column string
	values K
}

func (c scalarKeyCondition[K]) ToSQL(offset int) (string, []any) {
	n := c.values.length()
	if n == 1 {
		return c.column + " = $" + strconv.Itoa(offset), []any{c.values.Index(0)}
	}
	args := make([]any, n)
	var query strings.Builder
	query.Grow(len(c.column) + len(" IN ()") + n*5)
	query.WriteString(c.column)
	query.WriteString(" IN (")
	var digits [20]byte
	for i := range args {
		if i != 0 {
			query.WriteString(", ")
		}
		query.WriteByte('$')
		query.Write(strconv.AppendInt(digits[:0], int64(offset+i), 10))
		args[i] = c.values.Index(i)
	}
	query.WriteByte(')')
	return query.String(), args
}

type keyArrayCondition[Array []int64 | []string | string | pgtype.FlatArray[*pgtype.UUID] | intKeys | stringKeys | uuidKeys] struct {
	column string
	values Array
}

func (c keyArrayCondition[Array]) ToSQL(offset int) (string, []any) {
	return c.column + " = ANY($" + strconv.Itoa(offset) + ")", []any{c.values}
}

// pgtype.ArrayGetter requires an interface for each item. Return pointers
// into the existing slice with the corresponding pgx value method, so the
// driver does not have to allocate one object per key. Only queries whose
// parameter types are described by the server can use these unregistered
// array views.
type keySlice[T int64 | string | uuid.UUID] []T

func (keys keySlice[T]) length() int { return len(keys) }

func (keys keySlice[T]) Dimensions() []pgtype.ArrayDimension {
	return []pgtype.ArrayDimension{{Length: int32(len(keys)), LowerBound: 1}}
}

type intKeys struct{ keySlice[int64] }
type stringKeys struct{ keySlice[string] }
type uuidKeys struct{ keySlice[uuid.UUID] }

type intKey int64
type stringKey string
type uuidKey uuid.UUID

func (keys intKeys) Index(i int) any { return (*intKey)(&keys.keySlice[i]) }
func (intKeys) IndexType() any       { return (*intKey)(nil) }
func (k *intKey) Int64Value() (pgtype.Int8, error) {
	return pgtype.Int8{Int64: int64(*k), Valid: true}, nil
}

func (keys stringKeys) Index(i int) any { return (*stringKey)(&keys.keySlice[i]) }
func (stringKeys) IndexType() any       { return (*stringKey)(nil) }
func (k *stringKey) TextValue() (pgtype.Text, error) {
	return pgtype.Text{String: string(*k), Valid: true}, nil
}

func (keys uuidKeys) Index(i int) any { return (*uuidKey)(&keys.keySlice[i]) }
func (uuidKeys) IndexType() any       { return (*uuidKey)(nil) }
func (k *uuidKey) UUIDValue() (pgtype.UUID, error) {
	return pgtype.UUID{Bytes: [16]byte(*k), Valid: true}, nil
}
