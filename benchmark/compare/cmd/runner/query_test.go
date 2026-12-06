package main

import (
	"luxo-benchmark/internal/querysuite"
	"strings"
	"testing"
)

func TestConnectQueryModeRequiresAssets(t *testing.T) {
	for _, c := range []config{{QueryConnect: true}, {QueryConnectCodecs: true}} {
		err := validateRunMode(c, "", false)
		if err == nil || !strings.Contains(err.Error(), "verified query asset bundle") {
			t.Fatalf("expected missing asset error, got %v", err)
		}
		c.QueryAssets = "verified-assets"
		if err := validateRunMode(c, "", false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryOrder(t *testing.T) {
	counts := map[string][3]int{}
	suite := querysuite.Suite{}
	for round := 0; round < 3; round++ {
		for index, name := range suite.Order(round) {
			value := counts[name]
			value[index]++
			counts[name] = value
		}
	}
	if len(counts) != 3 {
		t.Fatal(counts)
	}
	for name, count := range counts {
		if count != [3]int{1, 1, 1} {
			t.Fatal(name, count)
		}
	}
}
