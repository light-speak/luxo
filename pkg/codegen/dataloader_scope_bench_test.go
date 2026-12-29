package codegen

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// The applied scope is the only load. Unrelated bodyless APIs must not
// hide it or cause us to process every API twice to find its loader.
func BenchmarkScopedLoaderGeneration(b *testing.B) {
	for _, count := range []int{0, 128} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			for i := range count {
				fmt.Fprintf(&source, "api status%d(): Int @native\n", i)
			}
			source.WriteString(`
model Article @noTime {
 id: Int @id
 scope guarded = limit(Flag.load(42)?.value ?: 1)
}
model Flag @noTime { id: Int @id value: Int }
api deleteArticles(): Int @scope(guarded)
`)
			input := analyzePermissionFixture(b, source.String())
			if len(input.Errors) > 0 {
				b.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
				"Article": {"id": 1}, "Flag": {"id": 1, "value": 2},
			}})
			generator := mustNewGenerator(b, GeneratorConfig{IDs: ids})
			var output *GenerateResult
			var err error
			b.ReportAllocs()
			for b.Loop() {
				output, err = generator.Generate(input, "generated", nil)
				if err != nil {
					b.Fatal(err)
				}
			}
			if !bytes.Contains(output.Files["handler.gen.go"], []byte("app.loaders.ExtendFlag.Load(ctx,")) {
				b.Fatal("missing scope loader")
			}
		})
	}
}
