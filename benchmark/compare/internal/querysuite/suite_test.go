package querysuite

import "testing"

func TestBalancedOrder(t *testing.T) {
	for _, graphql := range []bool{false, true} {
		suite := Suite{GraphQL: graphql}
		names := suite.Names()
		n := len(names)
		if graphql && n != 4 || !graphql && n != 3 {
			t.Fatal(names)
		}
		counts := make(map[string][]int)
		for round := range n {
			for pos, name := range suite.Order(round) {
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
		if !suite.Balanced(n) || suite.Balanced(1) || suite.Balanced(n+1) {
			t.Fatal("invalid round balance")
		}
		names[0] = "changed"
		if suite.Names()[0] == "changed" {
			t.Fatal("mutable global list")
		}
		if len(suite.Files()) != n*3+2 {
			t.Fatal(suite.Files())
		}
	}
}

func TestFiveFrameworkOrder(t *testing.T) {
	suite := Suite{GraphQL: true, Connect: true}
	if !suite.Balanced(5) || !suite.Balanced(10) || suite.Balanced(4) || suite.Balanced(6) {
		t.Fatal("invalid five-framework round balance")
	}
	names := suite.Names()
	if len(names) != 5 || names[4] != "connect-pg" || len(suite.Files()) != 17 {
		t.Fatal("five-framework fixture inventory is incomplete")
	}
	for position := range names {
		seen := map[string]bool{}
		for round := range names {
			seen[suite.Order(round)[position]] = true
		}
		if len(seen) != len(names) {
			t.Fatalf("position %d was not balanced: %v", position, seen)
		}
	}
}

func TestConnectCodecSuiteSharesOneServer(t *testing.T) {
	suite := Suite{ConnectCodecs: true}
	if !suite.Balanced(4) || suite.Balanced(5) || len(suite.Files()) != 8 {
		t.Fatal("invalid codec fixture or round balance")
	}
	for _, name := range suite.Names() {
		if ServerBinary(name) != "connect-pg" {
			t.Fatalf("%s does not use the shared Connect-Go server", name)
		}
	}
	if suite.Order(0)[0] == suite.Order(1)[0] {
		t.Fatal("paired codec order did not rotate")
	}
}
