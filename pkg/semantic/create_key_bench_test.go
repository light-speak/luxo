package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeCreateKeyWarnings(b *testing.B) {
	for _, sample := range []struct{ name, models, call string }{
		{"manual-member", `model Item @noTime { id: Int @id label: String }`, `Item.create(id: 0, label: "item")`},
		{"manual-function", `model Item @noTime { id: Int @id label: String }`, `create(Item, id: 0, label: "item")`},
		{"automatic-member", `model Item @noTime { id: Int @id @auto label: String }`, `Item.create(label: "item")`},
		{"ordinary-id-omitted", `model Item @noTime { id: Int sku: String @id label: String }`, `Item.create(sku: "key", label: "item")`},
		{"inherited-key-given", `model Base @noTime { sku: String @id } model Item : Base @noTime { label: String }`, `Item.create(sku: "key", label: "item")`},
		{"inherited-value-omitted", `model Base @noTime { label: String } model Item : Base @noTime { id: Int @id }`, `Item.create(id: 0)`},
		{"complete-inherited-value", `model Base @noTime { label: String } model Item : Base @noTime { id: Int @id }`, `Item.create(id: 0, label: "item")`},
		{"inherited-key-omitted", `model Base @noTime { sku: String @id } model Item : Base @noTime { label: String }`, `Item.create(label: "item")`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, sample.models+" api probe(): Item { return "+sample.call+" }")
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func BenchmarkAnalyzeInternalCreates(b *testing.B) {
	const record = "model Item @noTime @crud { id: Int @id tag: String @internal }"
	const withDefault = `model Item @noTime @crud { id: Int @id tag: String = "new" @internal }`
	for _, tc := range []struct{ name, src string }{
		{"generated-missing", record},
		{"generated-default", withDefault},
		{"generated-overridden", record + " api createItem(): Int {return 1}"},
		{"default-overridden", withDefault + " api createItem(): Int {return 1}"},
		{"bulk-missing", "model Item @noTime { id: Int @id tag: String @internal } api bulk(items: [Item]): [Item] { return Item.createMany(items) }"},
		{"bulk-default", withDefault + " api bulk(items: [Item]): [Item] { return Item.createMany(items) }"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			source := []*ast.File{parseFile(b, tc.src)}
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze(source); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func BenchmarkAnalyzeCreateTimestamps(b *testing.B) {
	for _, n := range []int{1, 128, 512} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var source strings.Builder
			for i := 0; i < n; i++ {
				fmt.Fprintf(&source, "model Item%[1]d { id: Int @id createdAt: DateTime updatedAt: DateTime } api save%[1]d(): Item%[1]d { return Item%[1]d.create(id: 0) }\n", i)
			}
			file := parseFile(b, source.String())
			b.ReportAllocs()
			for b.Loop() {
				if r := Analyze([]*ast.File{file}); len(r.Errors) != 0 || len(r.Warnings) != 0 {
					b.Fatal(r.Errors, r.Warnings)
				}
			}
		})
	}
}
