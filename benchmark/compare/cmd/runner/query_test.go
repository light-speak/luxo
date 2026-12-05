package main

import (
	"luxo-benchmark/internal/querysuite"
	"testing"
)

func TestQueryOrder(t *testing.T) {
	counts := map[string][3]int{}
	for round := 0; round < 3; round++ {
		for index, name := range querysuite.Order(round, false) {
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
