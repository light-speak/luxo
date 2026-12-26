package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/semantic"
)

// Measure analysis, planning and reversible SQL creation without a database.
func BenchmarkModelKeyMigration(b *testing.B) {
	for _, size := range []int{1, 128} {
		for _, directive := range []string{"index", "unique"} {
			b.Run(fmt.Sprintf("%s/%d", directive, size), func(b *testing.B) {
				var source strings.Builder
				for i := range size {
					fmt.Fprintf(&source, "model Entry%d @noTime @%s(fields: [accountId, teamId]) { id: Int @id accountId: Int teamId: Int }\n", i, directive)
				}
				files := analyzePermissionFixture(b, source.String()).Files
				d := pgDialect()
				b.ReportAllocs()
				for b.Loop() {
					state, err := ComputeState(semantic.Analyze(files), nil, d)
					if err != nil {
						b.Fatal(err)
					}
					ops, err := Diff(&SchemaState{}, state, nil)
					if err != nil {
						b.Fatal(err)
					}
					up, _, err := GenerateMigrationSQL(ops, state, d)
					if err != nil || len(up) == 0 {
						b.Fatal("migration failed", err)
					}
				}
			})
		}
	}
}
