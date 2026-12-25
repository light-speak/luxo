package pg

import (
	"os"
	"testing"
)

// BenchmarkCheckedReturning isolates the transaction cost from the field codec.
// Use one schema, value, scanner and SQL statement for all three paths.
func BenchmarkCheckedReturning(b *testing.B) {
	if os.Getenv("LUXO_TEST_DATABASE_URL") == "" {
		b.Skip("set LUXO_TEST_DATABASE_URL for PostgreSQL round trips")
	}
	db := testDB(b)
	createCheckedTable(b, db)
	ctx := b.Context()
	seed := checkedCreate(db, 1, "value")
	if _, err := seed.ExecChecked(ctx); err != nil {
		b.Fatal(err)
	}
	update := checkedUpdate(db, "value")
	cases := []struct {
		name string
		run  func() (*string, error)
	}{
		{"ordinary", func() (*string, error) { return update.Exec(ctx) }},
		{"transaction", func() (*string, error) {
			var row *string
			err := db.Tx(ctx, func(tx *DB) error {
				write := update
				write.Db = tx
				var err error
				row, err = write.Exec(ctx)
				return err
			})
			return row, err
		}},
		{"checked", func() (*string, error) { return update.ExecChecked(ctx) }},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				row, err := tc.run()
				if err != nil || row == nil || *row != "value" {
					b.Fatalf("invalid returned row: %v, %v", row, err)
				}
			}
		})
	}
}
