package serve

import "testing"

func TestParse(t *testing.T) {
	for _, args := range [][]string{nil, {"-dsn", "postgres://fixture", "-pool", "0"}, {"-dsn", "postgres://fixture", "-pool", "-1"}, {"-unknown"}} {
		if _, err := Parse(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	got, err := Parse([]string{"-dsn", "postgres://fixture", "-pool", "2", "-listen", "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if got.DSN != "postgres://fixture" || got.Pool != 2 || got.Listen != "127.0.0.1:0" {
		t.Fatal(got)
	}
}
