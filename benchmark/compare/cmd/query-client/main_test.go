package main

import "testing"

func TestSelectExchange(t *testing.T) {
	for _, raw := range []string{`[`, `[]`, `[{"name":"page"},{"name":"page"}]`} {
		if _, err := selectExchange([]byte(raw), "page"); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	got, err := selectExchange([]byte(`[{"name":"other"},{"name":"page","path":"/luvia","status":200}]`), "page")
	if err != nil || got.Path != "/luvia" || got.Status != 200 {
		t.Fatal(got, err)
	}
}
