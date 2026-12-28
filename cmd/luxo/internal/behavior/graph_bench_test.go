package behavior

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkBehaviorModuleFunctions(b *testing.B) {
	for _, count := range []int{8, 128, 512} {
		for _, soft := range []bool{false, true} {
			b.Run(fmt.Sprintf("functions%d/soft%t", count, soft), func(b *testing.B) {
				var src strings.Builder
				src.WriteString("model Parcel @noTime ")
				if soft {
					src.WriteString("@soft ")
				}
				src.WriteString("{ id: Int @id }\n")
				for i := range count {
					fmt.Fprintf(&src, "fn price%d(weight: Int): Int { return weight + %d }\n", i, i)
				}
				src.WriteString("api quote(weight: Int): Int { return price0(weight) }\n")
				result, catalog := checkedFixture(b, "shipping", src.String())
				b.ReportAllocs()
				for b.Loop() {
					Build(result, catalog)
				}
			})
		}
	}
}

func BenchmarkBehaviorWritePaths(b *testing.B) {
	const model = `model Entry {
 id: Int @id @auto
 title: String @notBlank @beforeSave { it.trim() }
 note: String? @notBlank
 status: String = "draft" @internal @notBlank
 updatedAt: DateTime
}
`
	for _, tc := range []struct{ name, body string }{
		{"update", `api rename(id: Int, title: String): Int { return Entry.where(id: id).update(title: title) }`},
		{"save", `api rename(row: Entry, title: String): Int { row.title = title row.save() return 1 }`},
		{"batch", `api importRows(rows: [Entry]): Int { Entry.createMany(rows) return 1 }`},
		{"nullable", `api clear(id: Int): Int { return Entry.where(id: id).update(note: null) }`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			result, catalog := checkedFixture(b, "catalog", model+tc.body)
			b.ReportAllocs()
			for b.Loop() {
				Build(result, catalog)
			}
		})
	}
}
