package codegen

import (
	"bytes"
	"testing"
)

func BenchmarkVisibleCodecGeneration(b *testing.B) {
	for _, sample := range visibilityBenchmarkCases {
		b.Run(sample.name, func(b *testing.B) {
			result := analyzePermissionFixture(b, visibilityBenchmarkSource(sample.condition))
			if len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			g, err := NewGenerator(GeneratorConfig{Driver: DriverPG, IDs: StableIDs{ModelFields: map[string]map[string]int{
				"Account": {"id": 1, "role": 2}, "Document": {"id": 1, "payload": 2},
			}}})
			if err != nil {
				b.Fatal(err)
			}
			if code := g.generateWriteJSONFile(result, "generated", nil); !bytes.Contains(code, []byte(".Payload")) {
				b.Fatal("codec generation omitted the field under @visible")
			}
			b.ReportAllocs()
			for b.Loop() {
				if code := g.generateWriteJSONFile(result, "generated", nil); len(code) == 0 {
					b.Fatal("codec generation produced no source")
				}
			}
		})
	}
}

func BenchmarkVisibleConditionFragment(b *testing.B) {
	for _, sample := range visibilityBenchmarkCases {
		b.Run(sample.name, func(b *testing.B) {
			result := analyzePermissionFixture(b, visibilityBenchmarkSource(sample.condition))
			if len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			field := result.Files[0].Models[1].Fields[1]
			b.ReportAllocs()
			for b.Loop() {
				if code := compileVisibleDirectiveExprWithEnums(field, nil); len(code) == 0 {
					b.Fatal("condition generation produced no source")
				}
			}
		})
	}
}

var visibilityBenchmarkCases = []struct {
	name      string
	condition string
}{
	{"literal", `true`},
	{"identity", `my.role == "member"`},
	{"checked-identity", `my.id + 1 > 0`},
	{"binding", `true.let { active -> active }`},
	{"reserved-binding", `true.let { convert -> convert && "1".toInt()? == 1 }`},
	{"stdlib", `math.isNaN(1.0) || convert.toBool("true")`},
}

func visibilityBenchmarkSource(condition string) string {
	return `model Account @noTime @withAuth(stores: [id, role]) { id: Int @id role: String }
model Document @noTime { id: Int @id payload: String? @visible(` + condition + `) }`
}
