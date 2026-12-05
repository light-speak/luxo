package main

import "testing"

func TestArguments(t *testing.T) {
	for _, implementation := range []string{"Luxo", "Proto"} {
		patterns, err := arguments([]string{implementation})
		if err != nil || len(patterns) != 2 {
			t.Fatal(patterns, err)
		}
	}
	for _, args := range [][]string{nil, {"Other"}, {"Luxo", "unexpected"}} {
		if _, err := arguments(args); err == nil {
			t.Fatal("invalid arguments accepted", args)
		}
	}
}
