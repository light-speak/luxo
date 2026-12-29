package selection

import "testing"

func BenchmarkDeferredFields(b *testing.B) {
	fields := []*Field{{Name: "value", Children: []*Field{{Name: "id"}, {Name: "ref"}, {Name: "total"}}}}
	b.ReportAllocs()
	for b.Loop() {
		if !IncludesAny(At(fields, "value"), "quantity", "total") {
			b.Fatal("missing aggregate")
		}
	}
}

func BenchmarkReadProjection(b *testing.B) {
	ledger := ReadProjection{
		Stored: []*Field{{Name: "id"}, {Name: "ref"}},
		Keys:   map[string]*Field{"total": {Name: "ref"}, "count": {Name: "ref"}},
	}
	box := ReadProjection{Children: map[string]ReadProjection{"value": ledger}}
	for _, tc := range []struct {
		name  string
		plan  ReadProjection
		input []*Field
	}{
		{"storage", ledger, ledger.Stored},
		{"all", ledger, nil},
		{"aggregate", ledger, []*Field{{Name: "id"}, {Name: "total"}, {Name: "count"}}},
		{"nested", box, []*Field{{Name: "value", Children: []*Field{{Name: "id"}, {Name: "total"}}}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tc.plan.Select(tc.input)
			}
		})
	}
}

func BenchmarkParseSimple(b *testing.B) {
	for range b.N {
		Parse("name,email,age")
	}
}

func BenchmarkParseNested(b *testing.B) {
	for range b.N {
		Parse("name,email,posts{title,content,comments{content,user{name,avatar}}}")
	}
}

func BenchmarkParseWide(b *testing.B) {
	input := "a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,s,t,u,v,w,x,y,z"
	for range b.N {
		Parse(input)
	}
}

func BenchmarkParseUnicode(b *testing.B) {
	b.ReportAllocs()
	for range b.N {
		fields, err := Parse("café,中文2{𐐀_name},_é")
		if err != nil || len(fields) != 3 {
			b.Fatal(fields, err)
		}
	}
}

func BenchmarkWithColumn(b *testing.B) {
	for _, name := range []string{"owner_id", "id"} {
		b.Run(name, func(b *testing.B) {
			columns := []string{"title", "owner_id", "status", ""}
			b.ReportAllocs()
			for b.Loop() {
				WithColumn(columns[:3], name)
			}
		})
	}
}

func BenchmarkMergeReadOnly(b *testing.B) {
	b.Run("SharedBranches", func(b *testing.B) {
		left := sharedBinarySelection(16, "id")
		right := sharedBinarySelection(16, "title")
		b.ReportAllocs()
		for b.Loop() {
			MergeReadOnly(left, right)
		}
	})
	b.Run("Ordinary", func(b *testing.B) {
		left := []*Field{{Name: "id"}, {Name: "owner", Children: []*Field{{Name: "name"}}}}
		right := []*Field{{Name: "owner", Children: []*Field{{Name: "email"}}}, {Name: "title"}}
		b.ReportAllocs()
		for b.Loop() {
			MergeReadOnly(left, right)
		}
	})
}

func BenchmarkWithoutLoadedRelation(b *testing.B) {
	loaded, err := Parse("id,parent{id,name,parent{name}}")
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name, fields string
		remaining    int
	}{
		{"first", "parent{name},id", 1},
		{"middle", "name,parent{parent{name}},id", 2},
		{"partial", "parent{parent{id}}", 1},
		{"unrelated", "name,id", 2},
	} {
		b.Run(tc.name, func(b *testing.B) {
			fields, err := Parse(tc.fields)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := WithoutLoadedRelation(fields, loaded, "parent", false); len(got) != tc.remaining {
					b.Fatal("wrong outstanding selection")
				}
			}
		})
	}
}
