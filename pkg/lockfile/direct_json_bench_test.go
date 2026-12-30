package lockfile

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
)

func BenchmarkEncodeLock(b *testing.B) {
	lf := allLockEncodingFields()
	if err := lf.Validate(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := lf.Encode(); err != nil {
			b.Fatal(err)
		}
	}
}

func allLockEncodingFields() *LockFile {
	lf := snapshotFixture()
	escaped := "<tag>&\"\t\r\n\b\f\x00\x1f\x7f\u0085 é\U00020000\u2028\u2029\uFFFD\\/"
	lf.Models[escaped] = &ModelLock{Service: escaped, NextID: 2, Fields: map[string]Field{
		escaped: {ID: 1, Type: escaped, FieldOptions: &FieldOptions{
			Missing: Missing{Policy: wire.Database}, Source: escaped, Access: wire.Hidden, Role: wire.Relation,
		}},
	}}
	m := lf.APIs["read"]
	m.Result = escaped
	m.Params["zero"] = Field{ID: 2, Type: "Int", FieldOptions: &FieldOptions{}}
	m.Params["nullable"] = Field{ID: 3, Type: "Int?", FieldOptions: &FieldOptions{Missing: Missing{Policy: wire.UseNull}}}
	m.Params["default"] = Field{ID: 4, Type: "String", FieldOptions: &FieldOptions{
		Missing: Missing{Default: "\"<&>λ\""}, Access: wire.Conditional, Role: wire.Computed,
	}}
	m.Params[escaped] = Field{ID: 5, Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Policy: wire.Preserve}}}
	m.Params["unloaded"] = Field{ID: 6, Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Policy: wire.Unloaded}, Access: wire.Internal, Role: wire.Key}}
	m.NextID = 7
	m.Filters[escaped] = []string{escaped, "ω"}
	m.Sorters = []string{escaped, "v"}
	lf.Enums[escaped] = []string{escaped, "Ω"}
	lf.RetiredParams["retired"+escaped] = 7
	lf.Types["Choice"] = &ModelLock{Kind: "sealed", Service: "s", NextID: 2, Fields: map[string]Field{
		"Pick": {ID: 1, Type: "Choice.Pick"},
	}}
	lf.Types["Choice.Pick"] = &ModelLock{Kind: "sealedVariant", Service: "s", NextID: 1, Fields: map[string]Field{}}
	lf.Models["Retired"] = &ModelLock{NextID: 4, Fields: map[string]Field{}}
	lf.APIs["tail"] = methodWithID(2)
	lf.APIs["tail"].Access, lf.APIs["tail"].Mode = "internal", "nativeStream"
	lf.APIs["tail"].Filters = map[string][]string{}
	lf.APIs["tail"].Sorters = []string{}
	lf.APIs[escaped] = methodWithID(3)
	lf.APIs[escaped].Mode = "page"
	lf.APIs["stream"] = methodWithID(4)
	lf.APIs["stream"].Mode = "stream"
	lf.NextAPIID = 5
	for i := 33; i >= 3; i-- {
		m.Params[strings.Repeat("wide", i)] = Field{ID: int(m.NextID), Type: "Int"}
		m.NextID++
	}
	return lf
}
