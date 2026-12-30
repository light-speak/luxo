package schema

import (
	"testing"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func BenchmarkRemoteFieldMask(b *testing.B) {
	for _, tc := range []struct {
		name   string
		id     int
		fields string
	}{
		{"ordinary", 3, "author{id,name}"},
		{"partial", 3, "author{id}"},
		{"root", 3, "id"},
		{"sparse", 32768, "author{id,name},editor{id,name},reviewer{name,id}"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := New()
			post := &Model{Name: "Post", Fields: []Field{
				{ID: 1, Name: "id", Type: FieldInt},
				{ID: 2, Name: "author", Type: FieldModel, TypeName: "User", Relation: true},
				{ID: 3, Name: "editor", Type: FieldModel, TypeName: "User", Relation: true},
				{ID: 4, Name: "reviewer", Type: FieldModel, TypeName: "User", Relation: true},
			}}
			user := &Model{Name: "User", Fields: []Field{
				{ID: 1, Name: "id", Type: FieldInt},
				{ID: tc.id, Name: "name", Type: FieldString},
			}}
			for _, m := range []*Model{post, user} {
				if err := s.RegisterModel(m); err != nil {
					b.Fatal(err)
				}
			}
			fields, err := selection.Parse(tc.fields)
			if err != nil {
				b.Fatal(err)
			}
			defaults := RemoteDefaults{"User": {1, tc.id}}
			b.ReportAllocs()
			for b.Loop() {
				mask, err := defaults.SelectToFieldMask(fields, post, s)
				if err != nil || len(mask) == 0 {
					b.Fatal("invalid mask", err)
				}
			}
		})
	}
}
