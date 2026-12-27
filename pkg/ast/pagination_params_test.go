package ast

import "testing"

func TestEffectivePaginationPreservesExplicitParametersAndSpareCapacity(t *testing.T) {
	for _, names := range [][]string{nil, {"page"}, {"pageSize"}, {"pageSize", "page"}, {"query", "page", "pageSize"}} {
		original := make([]*ParamDecl, len(names)+2)
		for i, k := range names {
			original[i] = &ParamDecl{Name: k}
		}
		end := &ParamDecl{Name: "unrelated"}
		original[len(names)] = end
		api := &ApiDecl{Directives: []*Directive{{Name: "paginate"}}, Params: original[:len(names)]}
		got := api.EffectiveParams()
		for i := range names {
			if got[i] != original[i] {
				t.Fatal("replaced explicit parameter", names)
			}
		}
		count := map[string]int{}
		for _, p := range got {
			count[p.Name]++
		}
		if count["page"] != 1 || count["pageSize"] != 1 {
			t.Fatal(count)
		}
		got[0] = nil
		if original[len(names)] != end || original[0] == nil {
			t.Fatal("pagination changed the parsed parameter slice", names)
		}
	}
}
