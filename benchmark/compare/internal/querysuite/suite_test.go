package querysuite

import "testing"

func TestBalancedOrder(t *testing.T) {
	for _, graphql := range []bool{false, true} {
		names := Names(graphql)
		n := len(names)
		if graphql && n != 4 || !graphql && n != 3 {
			t.Fatal(names)
		}
		counts := make(map[string][]int)
		for round := range n {
			for pos, name := range Order(round, graphql) {
				if counts[name] == nil {
					counts[name] = make([]int, n)
				}
				counts[name][pos]++
			}
		}
		for _, count := range counts {
			for _, v := range count {
				if v != 1 {
					t.Fatal(counts)
				}
			}
		}
		if !Balanced(n, graphql) || Balanced(1, graphql) || Balanced(n+1, graphql) {
			t.Fatal("invalid round balance")
		}
		names[0] = "changed"
		if Names(graphql)[0] == "changed" {
			t.Fatal("mutable global list")
		}
		if len(Files(graphql)) != n*3+2 {
			t.Fatal(Files(graphql))
		}
	}
}
