package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCodecConfiguration(t *testing.T) {
	c := config{Rounds: 4, Timeout: time.Minute}
	if err := validateCodec(c); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*config){
		func(c *config) { c.Rounds = 3 }, func(c *config) { c.Timeout = time.Second },
		func(c *config) { c.TLS = true }, func(c *config) { c.RequestLogs = "async" },
		func(c *config) { c.QueryAssets = "query" },
		func(c *config) { c.QueryGraphQL = true },
	} {
		bad := c
		change(&bad)
		if validateCodec(bad) == nil {
			t.Fatal("invalid configuration accepted", bad)
		}
	}
}
func codecOutput(implementation string) string {
	var b strings.Builder
	for _, name := range codecNames(implementation) {
		fmt.Fprintf(&b, "%s-2 100 1.23 ns/op 0 B/op 0 allocs/op\n", name)
	}
	return b.String() + "PASS\nPASS\n"
}
func TestCodecOutputRequiresCompleteUniqueSamples(t *testing.T) {
	good := codecOutput("Luxo")
	if err := validateCodecOutput([]byte(good), "Luxo"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", strings.Replace(good, "ns/op", "bad", 1), good + strings.Split(good, "\n")[0] + "\n", strings.Replace(good, "1.23 ns/op", "NaN ns/op", 1), strings.Replace(good, "PASS\n", "", 1)} {
		if validateCodecOutput([]byte(bad), "Luxo") == nil {
			t.Fatal("accepted incomplete or invalid output")
		}
	}
	if validateCodecOutput([]byte(good), "Proto") == nil {
		t.Fatal("accepted other implementation")
	}
}
