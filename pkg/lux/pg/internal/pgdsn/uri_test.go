package pgdsn

import "testing"

func TestNormalizeURI(t *testing.T) {
	for _, sample := range []struct{ name, input, want string }{
		{"unchanged", "postgres://host/db?sslmode=verify-full", "postgres://host/db?sslmode=verify-full"},
		{"keyword", "dbname='shared+db' options='flag?key=value+test'", "dbname='shared+db' options='flag?key=value+test'"},
		{"no query", "postgres://host/shared+db", "postgres://host/shared+db"},
		{"only credentials", "postgres://user+dev:secret+dev@host/db?sslmode=disable", "postgres://user+dev:secret+dev@host/db?sslmode=disable"},
		{"fragment before query", "postgres://host/db#v?label=foo+bar", "postgres://host/db"},
		{"URI query and fragment", "postgresql://host/db?application_name=one+two%2Bthree&options=-c+k%3Dv#keep+fragment", "postgresql://host/db?application_name=one%20two%2Bthree&options=-c%20k%3Dv"},
		{"fragment without spaces", "postgres://host/db?sslmode=disable#label", "postgres://host/db?sslmode=disable"},
		{"bare fragment", "postgres://host/db#label", "postgres://host/db"},
		{"encoded fragment character", "postgres://host/db%23archive?tag=a%23b#label", "postgres://host/db%23archive?tag=a%23b"},
		{"keyword hash", "dbname=archive#blue options=a+b", "dbname=archive#blue options=a+b"},
		{"parse errors preserved", "postgres://host/db?params=a+%zz", "postgres://host/db?params=a%20%zz"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if got := NormalizeURI(sample.input); got != sample.want {
				t.Fatalf("connection URI = %q, want %q", got, sample.want)
			}
		})
	}
}
