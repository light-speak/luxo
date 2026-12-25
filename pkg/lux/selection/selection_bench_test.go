package selection

import "testing"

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
