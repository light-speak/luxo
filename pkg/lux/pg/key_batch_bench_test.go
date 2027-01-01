package pg

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
)

// Measure SQL construction and prepared-parameter binding with real pgx
// codecs. Keep this independent from network latency and result scanning.
func BenchmarkKeyBatchBinding(b *testing.B) {
	db := &DB{conn: new(pgxpool.Pool)}
	const col = "owner_id"
	for _, n := range []int{1, 2, 4, 8, 16, 32, 64, 127, 128, 1024, 4096} {
		ids, names, tokens := make([]int64, n), make([]string, n), make([]uuid.UUID, n)
		addresses := make([]string, n)
		for i := range ids {
			ids[i] = int64(i) + 1<<40
			names[i] = strconv.FormatInt(ids[i], 10)
			addresses[i] = "192.0.2." + strconv.Itoa(i%256)
			binary.BigEndian.PutUint64(tokens[i][8:], uint64(ids[i]))
		}
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			benchmarkKeyBinding(b, "int", n, pgtype.Int8OID, pgtype.Int8ArrayOID,
				func() lux.Condition { return lux.NewIntField(col).In(ids...) },
				func() lux.Condition { return db.intKeyBatch(col, ids) })
			benchmarkKeyBinding(b, "string", n, pgtype.TextOID, pgtype.TextArrayOID,
				func() lux.Condition { return lux.NewStringField(col).In(names...) },
				func() lux.Condition { return db.stringKeyBatch(col, names) })
			benchmarkKeyBinding(b, "inet", n, pgtype.InetOID, pgtype.InetArrayOID,
				func() lux.Condition { return lux.NewStringField(col).In(addresses...) },
				func() lux.Condition { return literalKeyBatch(col, addresses) })
			benchmarkKeyBinding(b, "uuid", n, pgtype.UUIDOID, pgtype.UUIDArrayOID,
				func() lux.Condition { return lux.NewUUIDField(col).In(tokens...) },
				func() lux.Condition { return db.uuidKeyBatch(col, tokens) })
		})
	}
}

func benchmarkKeyBinding(b *testing.B, name string, n int, scalar, array uint32, single, batch func() lux.Condition) {
	for _, implementation := range []struct {
		name      string
		predicate func() lux.Condition
	}{{"in", single}, {"batch", batch}} {
		b.Run(name+"/"+implementation.name, func(b *testing.B) {
			oid, count := scalar, n
			if implementation.name == "batch" && n >= keyBatchArrayMin {
				oid, count = array, 1
			}
			desc := pgconn.StatementDescription{ParamOIDs: make([]uint32, count)}
			for i := range desc.ParamOIDs {
				desc.ParamOIDs[i] = oid
			}
			types := pgtype.NewMap()
			var binder pgx.ExtendedQueryBuilder
			fields := []string{"id", "owner_id"}
			visible := lux.NewTimeField("deleted_at").IsNull()
			b.ReportAllocs()
			for b.Loop() {
				query, args := lux.BuildSelectSQL("items", fields, []lux.Condition{implementation.predicate(), visible}, nil, 0, 0)
				if len(query) == 0 || len(args) != count {
					b.Fatal("unexpected SQL parameter count")
				}
				if err := binder.Build(types, &desc, args); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A real round trip with a fixed result size also measures the driver's
// statement reuse, wire traffic and PostgreSQL parameter decoding.
func BenchmarkKeyBatchQuery(b *testing.B) {
	db := testDB(b)
	ctx := b.Context()
	const table = "(VALUES (1000000::bigint),(NULL)) AS items(owner_id)"
	fields := []string{"owner_id"}
	scan := func(row Rows) (*int64, error) {
		var n int64
		return &n, row.Scan(&n)
	}
	for _, n := range []int{1, 128, 4096} {
		ids := make([]int64, n)
		for i := range ids {
			ids[i] = int64(i) + 1000000
		}
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rows, err := db.QueryIntBatch(ctx, scan, table, fields, "owner_id", ids)
				if err != nil {
					b.Fatal(err)
				}
				if len(rows) != 1 || *rows[0] != ids[0] {
					b.Fatal("unexpected match")
				}
			}
		})
	}
}
