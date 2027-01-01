package pg

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
)

func TestPGKeyBatchKeepsSmallPredicates(t *testing.T) {
	for _, sample := range []struct {
		batch, original lux.Condition
	}{
		{(&DB{}).intKeyBatch(`"key"`, nil), lux.NewIntField(`"key"`).In()},
		{(&DB{}).intKeyBatch(`"key"`, []int64{-7}), lux.NewIntField(`"key"`).Eq(-7)},
		{(&DB{}).stringKeyBatch(`"key"`, nil), lux.NewStringField(`"key"`).In()},
		{(&DB{}).stringKeyBatch(`"key"`, []string{""}), lux.NewStringField(`"key"`).Eq("")},
		{(&DB{}).uuidKeyBatch(`"key"`, nil), lux.NewUUIDField(`"key"`).In()},
		{(&DB{}).uuidKeyBatch(`"key"`, []uuid.UUID{uuid.Nil}), lux.NewUUIDField(`"key"`).In(uuid.Nil)},
	} {
		gotSQL, gotValues := sample.batch.ToSQL(11)
		wantSQL, wantValues := sample.original.ToSQL(11)
		if gotSQL != wantSQL || !slices.Equal(gotValues, wantValues) {
			t.Errorf("small batch: got %s %v, want %s %v", gotSQL, gotValues, wantSQL, wantValues)
		}
	}
}

// Empty batches match nothing. Single keys use equality when possible,
// short batches retain individual parameters, and bulk requests use one array.
func TestPGKeyBatchParameterShapes(t *testing.T) {
	const column = "k"
	db := &DB{conn: new(pgxpool.Pool)}
	for _, n := range []int{0, 1, 2, 7, 8, 15, 16, 127, 128, 4096} {
		ids, names, tokens := make([]int64, n), make([]string, n), make([]uuid.UUID, n)
		for _, q := range []struct {
			name      string
			condition lux.Condition
			useArray  bool
		}{
			{"int", db.intKeyBatch(column, ids), n >= 128},
			{"text", db.stringKeyBatch(column, names), n >= 128},
			{"uuid", db.uuidKeyBatch(column, tokens), n >= 128},
			{"external_int", (&DB{}).intKeyBatch(column, ids), n >= 128},
			{"external_uuid", (&DB{}).uuidKeyBatch(column, tokens), n >= 128},
		} {
			sql, args := q.condition.ToSQL(9)
			switch {
			case q.useArray:
				if sql != "k = ANY($9)" || len(args) != 1 {
					t.Errorf("%s %d: expected one array parameter", q.name, n)
				}
			case n == 0:
				if sql != "FALSE" || len(args) != 0 {
					t.Errorf("%s: empty batch matched rows", q.name)
				}
			case n == 1 && q.name != "external_uuid":
				if sql != "k = $9" || len(args) != 1 {
					t.Errorf("%s: expected direct equality, got %s", q.name, sql)
				}
			default:
				if len(args) != n || !strings.HasPrefix(sql, "k IN ($9") {
					t.Errorf("%s %d: unexpected scalar shape %s", q.name, n, sql)
				}
			}
		}
	}
}

func TestPGKeyBatchScalarBindings(t *testing.T) {
	db := &DB{conn: new(pgxpool.Pool)}
	ids := []int64{math.MinInt64, 257, math.MaxInt64}
	names := []string{"", "NULL", "猫"}
	tokens := []uuid.UUID{{}, {0xff}, {15: 1}}
	checkScalarBindings(t, db.intKeyBatch("k", ids), (*intKey)(&ids[0]), (*intKey)(&ids[2]))
	checkScalarBindings(t, db.stringKeyBatch("k", names), (*stringKey)(&names[0]), (*stringKey)(&names[2]))
	checkScalarBindings(t, db.uuidKeyBatch("k", tokens), (*uuidKey)(&tokens[0]), (*uuidKey)(&tokens[2]))
}

func checkScalarBindings[K intKey | stringKey | uuidKey](t *testing.T, condition lux.Condition, first, last *K) {
	t.Helper()
	sql, args := condition.ToSQL(99)
	if sql != "k IN ($99, $100, $101)" || len(args) != 3 || args[0] != first || args[2] != last {
		t.Errorf("expected three borrowed scalar parameters, got %s (%d arguments)", sql, len(args))
	}
}

func TestPGKeyBatchKeepsSmallBatchAllocations(t *testing.T) {
	const column = `"owner_key"`
	for _, count := range []int{1, 16, 127} {
		ints := make([]int64, count)
		texts := make([]string, count)
		uuids := make([]uuid.UUID, count)
		for i := range ints {
			ints[i] = 4096 + int64(i)
			texts[i] = "owner"
			uuids[i][0] = byte(i + 1)
		}
		for _, sample := range []struct {
			name            string
			batch, original func() lux.Condition
		}{
			{"int", func() lux.Condition { return (&DB{}).intKeyBatch(column, ints) }, func() lux.Condition { return lux.NewIntField(column).In(ints...) }},
			{"text", func() lux.Condition { return (&DB{}).stringKeyBatch(column, texts) }, func() lux.Condition { return lux.NewStringField(column).In(texts...) }},
			{"uuid", func() lux.Condition { return (&DB{}).uuidKeyBatch(column, uuids) }, func() lux.Condition { return lux.NewUUIDField(column).In(uuids...) }},
		} {
			wantSQL, wantArgs := sample.original().ToSQL(11)
			batchSQL := wantSQL
			if count == 1 && sample.name != "uuid" {
				batchSQL = column + " = $11"
			}
			allocations := func(create func() lux.Condition, expectedSQL string) float64 {
				return testing.AllocsPerRun(20, func() {
					query, args := create().ToSQL(11)
					if query != expectedSQL || !slices.Equal(args, wantArgs) {
						t.Fatalf("%s, %d keys: small batch changed its SQL or bindings", sample.name, count)
					}
				})
			}
			if got, want := allocations(sample.batch, batchSQL), allocations(sample.original, wantSQL); got > want {
				t.Errorf("%s, %d keys: got %g allocations, want at most %g", sample.name, count, got, want)
			}
		}
	}
}

func TestPGKeyBatchUsesOneParameterBeyondBindLimit(t *testing.T) {
	keys := make([]int64, 65536)
	keys[0], keys[len(keys)-1] = math.MinInt64, math.MaxInt64
	fields := []string{`"id"`, `"owner_key"`}
	conditions := []lux.Condition{
		(&DB{}).intKeyBatch(`"owner_key"`, keys),
		lux.NewTimeField(`"deleted_at"`).IsNull(),
		lux.NewIntField(`"tenant"`).Eq(9),
	}
	query, values := lux.BuildSelectSQLStartingAt(7, `"posts"`, fields, conditions, nil, 0, 0)
	const want = `SELECT "id", "owner_key" FROM "posts" WHERE "owner_key" = ANY($7) AND "deleted_at" IS NULL AND "tenant" = $8`
	if query != want || len(values) != 2 || values[1] != int64(9) {
		t.Fatalf("unexpected batch query (%d parameters): %.150s", len(values), query)
	}
	bound, ok := values[0].([]int64)
	if !ok || len(bound) != len(keys) || &bound[0] != &keys[0] {
		t.Fatalf("integer batch did not bind the typed key slice: %T", values[0])
	}
}

func TestPGKeyBatchDriverEncoding(t *testing.T) {
	const column = `"owner_key"`
	const count = 128
	intKeys := make([]int64, count)
	copy(intKeys, []int64{math.MinInt64, 0, math.MaxInt64, math.MaxInt64})
	textKeys := make([]string, count)
	copy(textKeys, []string{"", `comma,quote"slash\猫`, "NULL", "NULL"})
	uuidKeys := make([]uuid.UUID, count)
	copy(uuidKeys, []uuid.UUID{uuid.Nil, {0xff}, {1}, {0xff}})
	wantUUIDs := make([]pgtype.UUID, count)
	for i, key := range uuidKeys {
		wantUUIDs[i] = pgtype.UUID{Bytes: key, Valid: true}
	}
	for _, sample := range []struct {
		name      string
		oid       uint32
		condition lux.Condition
		want      any
	}{
		{"int", pgtype.Int8ArrayOID, (&DB{}).intKeyBatch(column, intKeys), intKeys},
		{"text", pgtype.TextArrayOID, (&DB{}).stringKeyBatch(column, textKeys), textKeys},
		{"uuid", pgtype.UUIDArrayOID, (&DB{}).uuidKeyBatch(column, uuidKeys), wantUUIDs},
	} {
		t.Run(sample.name, func(t *testing.T) {
			query, values := sample.condition.ToSQL(1)
			if query != column+" = ANY($1)" || len(values) != 1 {
				t.Fatalf("expected a single array parameter, got %s and %d parameters", query, len(values))
			}
			checkPGKeyBatchEncoding(t, sample.oid, values[0], sample.want)
		})
	}
}

func checkPGKeyBatchEncoding(t *testing.T, oid uint32, argument, expected any) {
	t.Helper()
	types := pgtype.NewMap()
	// Cache/describe modes supply the OID. Exec and simple protocol encode
	// the argument in text format without a server-supplied OID.
	for _, mode := range []struct {
		oid    uint32
		format int16
	}{{oid, pgtype.BinaryFormatCode}, {oid, pgtype.TextFormatCode}, {0, pgtype.TextFormatCode}} {
		want, err := types.Encode(oid, mode.format, expected, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := types.Encode(mode.oid, mode.format, argument, nil)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("oid=%d format=%d: got %x want %x, error %v", mode.oid, mode.format, got, want, err)
		}
	}
}

func TestPGKeyBatchModes(t *testing.T) {
	for _, sample := range []struct {
		mode      string
		described bool
	}{
		{"cache_statement", true}, {"cache_describe", true}, {"describe_exec", true}, {"exec", false}, {"simple_protocol", false},
	} {
		t.Run(sample.mode, func(t *testing.T) {
			// A lazy pool makes the selected encoding strategy observable without a server.
			db, err := NewDBWithConfig(t.Context(), "postgres://localhost/sample?default_query_exec_mode="+sample.mode, lux.DBConfig{Pool: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if pool, ok := db.ownedPool(); !ok || pool != db.Pool() {
				t.Fatal("lost the owned pool")
			}
			verifyKeyBatchModes(t, db, sample.described)
		})
	}
	for _, db := range []*DB{{}, NewDBFromPool(nil)} {
		if _, ok := db.ownedPool(); ok {
			t.Fatal("treated an external pool or transaction as an owned pool")
		}
		verifyKeyBatchModes(t, db, false)
	}
}

func verifyKeyBatchModes(t *testing.T, db *DB, described bool) {
	t.Helper()
	n := keyBatchArrayMin
	ids := make([]int64, n)
	names := make([]string, n)
	keys := make([]uuid.UUID, n)
	uuids := make([]pgtype.UUID, n)
	for i := range ids {
		ids[i] = int64(i) - 1<<40
		names[i] = `"NULL,猫\"'`
		keys[i][15] = byte(i)
		uuids[i] = pgtype.UUID{Bytes: keys[i], Valid: true}
	}
	for _, s := range []struct {
		oid   uint32
		match lux.Condition
		want  any
	}{
		{pgtype.Int8ArrayOID, db.intKeyBatch("owner_id", ids), ids},
		{pgtype.TextArrayOID, db.stringKeyBatch("owner_name", names), names},
		{pgtype.UUIDArrayOID, db.uuidKeyBatch("public_id", keys), uuids},
	} {
		_, args := s.match.ToSQL(3)
		if len(args) != 1 {
			t.Fatalf("got %d arguments, want one", len(args))
		}
		if !described {
			checkPGKeyBatchEncoding(t, s.oid, args[0], s.want)
			continue
		}
		m := pgtype.NewMap()
		for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
			want, err := m.Encode(s.oid, format, s.want, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Encode(s.oid, format, args[0], nil)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("different encoding for OID %d format %d: %v", s.oid, format, err)
			}
			if format == pgtype.BinaryFormatCode {
				if allocs := testing.AllocsPerRun(10, func() {
					got, err = m.Encode(s.oid, format, args[0], got[:0])
					if err != nil {
						t.Fatal(err)
					}
				}); allocs > 4 {
					t.Fatalf("got %.0f allocations for %d keys, expected no per-element boxing", allocs, n)
				}
			}
		}
	}
}

// Match through the server, so the test also covers type inference for
// ANY, the pgx query builder and the untyped transaction path.
func TestPGKeyBatchDatabase(t *testing.T) {
	base := testDB(t)
	dsn, err := url.Parse(base.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"cache_statement", "cache_describe", "describe_exec", "exec", "simple_protocol"} {
		t.Run(mode, func(t *testing.T) {
			params := dsn.Query()
			params.Set("default_query_exec_mode", mode)
			dsn.RawQuery = params.Encode()
			db, err := NewDBWithConfig(t.Context(), dsn.String(), lux.DBConfig{Pool: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			checkKeyStorageTypes(t, db)
			if err := checkKeyMatches(t.Context(), db); err != nil {
				t.Fatal(err)
			}
			if err := db.Tx(t.Context(), func(tx *DB) error {
				if err := checkKeyMatches(t.Context(), tx); err != nil {
					return err
				}
				return tx.Tx(t.Context(), func(nested *DB) error { return checkKeyMatches(t.Context(), nested) })
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkKeyMatches(ctx context.Context, db *DB) error {
	const size = keyBatchArrayMin
	ids, names, uuids := make([]int64, size), make([]string, size), make([]uuid.UUID, size)
	for i := range ids {
		ids[i] = math.MinInt64
		names[i] = `NULL,"a'b\猫`
		uuids[i][15] = 0xff
	}
	const table = `(VALUES
		('-9223372036854775808'::bigint, $$NULL,"a'b\猫$$::text,'00000000-0000-0000-0000-0000000000ff'::uuid),
		(NULL, NULL, NULL), (1,'other','00000000-0000-0000-0000-000000000000')) AS target(id,name,token)`
	columns := []string{"count(*)"}
	scan := func(row Rows) (*int64, error) {
		var n int64
		return &n, row.Scan(&n)
	}
	check := func(results []*int64, err error) error {
		if err != nil {
			return err
		}
		if len(results) != 1 || *results[0] != 1 {
			return fmt.Errorf("batch predicate returned %v, want one matching row", results)
		}
		return nil
	}
	// Identical values must match one row for equality, IN, and ANY,
	// including on a transaction or connection without parameter OIDs.
	for _, n := range []int{1, 2, size - 1, size} {
		if err := check(db.QueryIntBatch(ctx, scan, table, columns, "id", ids[:n])); err != nil {
			return err
		}
		if err := check(db.QueryStringBatch(ctx, scan, table, columns, "name", names[:n], lux.NewIntField("id").Eq(math.MinInt64))); err != nil {
			return err
		}
		if err := check(db.QueryUUIDBatch(ctx, scan, table, columns, "token", uuids[:n], lux.NewStringField("name").Eq(names[0]), lux.NewIntField("id").Eq(math.MinInt64))); err != nil {
			return err
		}
	}
	return checkUUIDAggregate(ctx, db)
}

// Computed fields aggregate with ANY even for one parent. Test the
// generated statement shape without converting IDs to strings.
func checkUUIDAggregate(ctx context.Context, db *DB) error {
	const query = `SELECT owner_id, SUM(amount)::bigint FROM (VALUES
 ('00000000-0000-0000-0000-000000000000'::uuid, 3),
 ('00000000-0000-0000-0000-000000000000'::uuid, 4),
 ('00000000-0000-0000-0000-000000000001'::uuid, 8),
 (NULL, 12)) AS t(owner_id, amount)
 WHERE owner_id=ANY($1) GROUP BY owner_id`
	for _, keys := range [][]uuid.UUID{nil, {uuid.Nil}, {uuid.Nil, uuid.Nil, {15: 2}}, make([]uuid.UUID, keyBatchArrayMin)} {
		rows, err := db.QueryRawUUIDBatch(ctx, query, keys)
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			var id uuid.UUID
			var amount int64
			if err := rows.Scan(&id, &amount); err != nil {
				rows.Close()
				return err
			}
			if id != uuid.Nil || amount != 7 {
				rows.Close()
				return fmt.Errorf("unexpected aggregate for %s: %d", id, amount)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count != min(1, len(keys)) {
			return fmt.Errorf("got %d grouped rows for %d keys", count, len(keys))
		}
	}
	return nil
}

// Exercise server-selected parameter OIDs, including an array type absent
// from the driver's registry. No optional database extension is required.
func checkKeyStorageTypes(t *testing.T, db *DB) {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Pool().Exec(ctx, `CREATE TYPE pg_temp.batch_key AS ENUM ('alpha','other')`); err != nil {
		t.Fatal(err)
	}
	columns := []string{"count(*)"}
	scan := func(row Rows) (*int64, error) {
		var n int64
		return &n, row.Scan(&n)
	}
	requireMatch := func(rows []*int64, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || *rows[0] != 1 {
			t.Fatal("expected exactly one matching row")
		}
	}
	for _, n := range []int{1, 2, keyBatchArrayMin} {
		for _, sqlType := range []string{"int2", "int4"} {
			table := "(VALUES (1::" + sqlType + "), (2::" + sqlType + ")) AS t(id)"
			requireMatch(db.QueryIntBatch(ctx, scan, table, columns, "id", slices.Repeat([]int64{1}, n)))
		}
		for _, typ := range []struct{ sql, key string }{
			{"varchar", "alpha"},
			{"inet", "127.0.0.1"},
			{"pg_temp.batch_key", "alpha"},
		} {
			table := "(VALUES ('" + typ.key + "'::" + typ.sql + "),(NULL)) AS t(k)"
			keys := slices.Repeat([]string{typ.key}, n)
			if typ.sql == "varchar" {
				requireMatch(db.QueryStringBatch(ctx, scan, table, columns, "k", keys))
			}
			requireMatch(db.QueryLiteralBatch(ctx, scan, table, columns, "k", keys))
		}
	}
}

// Literal arrays must arrive as one bound text value. Quotes and backslashes
// belong to the array representation; none of the values are SQL fragments.
func TestLiteralKeyArrayBinding(t *testing.T) {
	keys := []string{"", "NULL", "null", " space ", "quote\"slash\\猫", "(),{}", "t\t\r\n", "o'hara", "[1,2]", "\\", "\"", "  "}
	for len(keys) < keyBatchArrayMin {
		keys = append(keys, keys...)
	}
	sql, args := literalKeyBatch("k", keys).ToSQL(7)
	if sql != "k = ANY($7)" || len(args) != 1 {
		t.Fatalf("unexpected array query %s, %d parameters", sql, len(args))
	}
	bound, ok := args[0].(string)
	if !ok {
		t.Fatalf("expected one text parameter independent of array OID, got %T", args[0])
	}
	var result []string
	if err := pgtype.NewMap().Scan(pgtype.TextArrayOID, pgtype.TextFormatCode, []byte(bound), &result); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result, keys) {
		t.Fatalf("array values changed: got %#v", result)
	}
}
