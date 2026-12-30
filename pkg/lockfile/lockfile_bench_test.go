package lockfile

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/token"
)

// This measures cold-tool parsing, excluding disk I/O and ID validation. The
// legacy reader does not reject duplicate names, invalid Unicode or unknown keys.
func BenchmarkReadLockMetadata(b *testing.B) {
	for _, count := range []int{1, 128} {
		lf := New()
		for i := range count {
			name := "Entry" + strconv.Itoa(i)
			lf.Models[name] = &ModelLock{Service: "bench", NextID: 4, Fields: map[string]Field{"id": {ID: 1, Type: "Int"}, "name": {ID: 2, Type: "String"}}}
			lf.APIs[name] = methodWithID(i + 1)
			lf.APIs[name].Params["id"] = Field{ID: 1, Type: "Int"}
			lf.APIs[name].NextID = 3
			lf.APIs[name].Result = name
			lf.NextAPIID = int64(i) + 2
		}
		raw, err := json.Marshal(lf)
		if err != nil {
			b.Fatal(err)
		}
		for _, reader := range []struct {
			name string
			read func([]byte) (*LockFile, error)
		}{
			{"legacy", func(raw []byte) (*LockFile, error) {
				lf := New()
				err := json.Unmarshal(raw, lf)
				return lf, err
			}},
			{"strict", readLock},
		} {
			b.Run(strconv.Itoa(count)+"/"+reader.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					lf, err := reader.read(raw)
					if err != nil || len(lf.Models) != count || len(lf.APIs) != count {
						b.Fatal("invalid benchmark result", err)
					}
				}
			})
		}
	}
}

func BenchmarkValidateIdentifiers(b *testing.B) {
	for _, count := range []int{1, 128} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			lf := New()
			for i := range count {
				name := "Entry" + strconv.Itoa(i)
				lf.Models[name] = &ModelLock{Service: "bench", NextID: 4, Fields: map[string]Field{"id": {ID: 1, Type: "Int"}, "name": {ID: 2, Type: "String"}}}
				lf.APIs[name] = methodWithID(i + 1)
				lf.APIs[name].Params["id"] = Field{ID: 1, Type: "Int"}
				lf.APIs[name].NextID = 3
				lf.APIs[name].Result = name
				lf.NextAPIID = int64(i) + 2
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := lf.Validate(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkUpdate(b *testing.B) {
	// 10 models × 20 fields each
	var models []*ast.ModelDecl
	for i := range 10 {
		var fields []*ast.FieldDecl
		for j := range 20 {
			fields = append(fields, &ast.FieldDecl{
				Name: "field_" + string(rune('a'+i)) + "_" + string(rune('0'+j)),
				Type: &ast.TypeRef{Name: "String"},
			})
		}
		models = append(models, &ast.ModelDecl{
			Name:   "Model" + string(rune('A'+i)),
			Fields: fields,
		})
	}
	ff := []*ast.File{{Name: "bench.luxo", Models: models}}

	b.ResetTimer()
	for range b.N {
		lf := New()
		mustUpdate(b, lf, ff)
	}
}

func BenchmarkUpdateExistingSnapshot(b *testing.B) {
	for _, count := range []int{1, 128} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			lf := New()
			input := []*ast.File{{}}
			for i := range count {
				name := "Entry" + strconv.Itoa(i)
				input[0].Models = append(input[0].Models, &ast.ModelDecl{Name: name, Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}})
				input[0].APIs = append(input[0].APIs, &ast.ApiDecl{Name: "get" + name, Params: []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}})
			}
			mustUpdate(b, lf, input)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				mustUpdate(b, lf, input)
			}
		})
	}
}

func BenchmarkAPIParameterDefaults(b *testing.B) {
	for _, size := range []int{1, 128} {
		for _, mode := range []string{"required", "defaulted", "nullable-defaulted"} {
			api := &ast.ApiDecl{Name: "search"}
			for index := range size {
				param := &ast.ParamDecl{Name: "p" + strconv.Itoa(index), Type: &ast.TypeRef{Name: "Int", Nullable: mode == "nullable-defaulted"}}
				if mode != "required" {
					param.Default = &ast.Literal{Kind: token.Int, Value: "5"}
				}
				api.Params = append(api.Params, param)
			}
			input := []*ast.File{{APIs: []*ast.ApiDecl{api}}}
			name := strconv.Itoa(size) + "/" + mode
			b.Run(name+"/update", func(b *testing.B) {
				lf := New()
				mustUpdate(b, lf, input)
				b.ReportAllocs()
				for b.Loop() {
					mustUpdate(b, lf, input)
				}
			})
			b.Run(name+"/compatible", func(b *testing.B) {
				// Match the service name used by catalog without timing fixture
				// repair or testing.TB.Helper. Compile the contract on every check.
				source := []*ast.File{{Name: "test.luxo", APIs: input[0].APIs}}
				lf := New()
				mustUpdate(b, lf, source)
				b.ReportAllocs()
				for b.Loop() {
					plan, err := codegen.CompileWire(source)
					if err != nil {
						b.Fatal(err)
					}
					if changes := lf.BreakingChanges(plan.Catalog); len(changes) != 0 {
						b.Fatal(changes)
					}
				}
			})
		}
	}
}

func BenchmarkSaveLoad(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "luxo.lock")

	lf := New()
	for i := range 10 {
		ml := &ModelLock{
			NextID: 21, Service: "bench",
			Fields: make(map[string]Field, 20),
		}
		for j := 1; j <= 20; j++ {
			ml.Fields["field_"+string(rune('0'+j))] = Field{ID: j, Type: "Int"}
		}
		lf.Models["Model"+string(rune('A'+i))] = ml
	}
	if err := lf.Save(path); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for range b.N {
		loaded, err := Load(path)
		if err != nil {
			b.Fatal(err)
		}
		if err := loaded.Save(path); err != nil {
			b.Fatal(err)
		}
	}
}
