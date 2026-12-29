package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestFieldReverseLookupReportsProjectUnresolvedEntries(t *testing.T) {
	g := fixture(t, "catalog", `
model Price @noTime { id: Int @id amount: Int }
fn amount(price: Price): Int { return price.amount }
fn quote(price: Price): Int @service { return amount(price) }
api localQuote(price: Price): Int { return amount(price) }
`, "orders", `
api estimate(amount: Int): Int @native
`)

	const field = "field:catalog/Price.amount"
	const estimate = "api:orders/estimate"
	if at := g.Declaration(estimate); at.File == "" || at.Line != 2 || g.Declaration("api:missing/estimate") != (Site{}) {
		t.Fatalf("expected a declaration only for the known native entry, got %+v", at)
	}
	report := query(t, g, field)
	if report.Incomplete || !slices.Equal(report.UnresolvedEntries, []string{estimate}) {
		t.Fatalf("field result conflates its resolved slice and the project boundary: %+v", report)
	}
	if len(report.Entries) != 2 {
		t.Fatalf("field result includes unrelated or missing entries: %+v", report.Entries)
	}
	requireUse(t, report, "service:catalog/quote", "read")
	requireUse(t, report, "api:catalog/localQuote", "read")

	chosen := query(t, g, estimate)
	if !chosen.Incomplete || !slices.Equal(chosen.UnresolvedEntries, []string{estimate}) {
		t.Fatalf("an unresolved selected entry was excluded: %+v", chosen)
	}

	inner := g.report(field, g.upstream(field))
	if len(inner.UnresolvedEntries) != 0 {
		t.Fatalf("internal report unexpectedly computes project-wide boundaries: %+v", inner)
	}
}

func TestUnresolvedEntriesDeduplicateSharedNativeCallsAndCycles(t *testing.T) {
	g := fixture(t, "catalog", `
fn remote(): Result<Int> @native
fn missing(): Result<Int> @native
fn directService(): Int @service @native
fn left(n: Int): Int {
 if n > 0 { return right(n - 1) }
 return remote()?
}
fn right(n: Int): Int {
 if n > 0 { return left(n - 1) }
 return remote()?
}
api zebra(n: Int): Int { return left(n) + right(n) }
api alpha(): Int { return remote()? }
api unrelated(): Int { return 0 }
`)

	want := []string{"api:catalog/alpha", "api:catalog/zebra", "service:catalog/directService"}
	if got := g.UnresolvedEntries(); !slices.Equal(got, want) {
		t.Fatalf("UnresolvedEntries() = %v, want %v", got, want)
	}
	report := query(t, g, "")
	if !report.Incomplete || !slices.Equal(report.UnresolvedEntries, want) {
		t.Fatalf("project report lost unresolved entry IDs: %+v", report)
	}
}

func TestUnresolvedEntriesDistinguishPublishersFromSubscribers(t *testing.T) {
	g := fixture(t, "supplier", `
event Changed(value: Int)
api publish(value: Int): Int { emit Changed(value: value) return value }
`, "consumer", `
on Changed @native
api watch: Int @stream(Changed)
api watchNative: Int @stream(Changed) @native
`)
	want := []string{"api:consumer/watchNative", "api:supplier/publish"}
	if got := g.UnresolvedEntries(); !slices.Equal(got, want) {
		t.Fatalf("UnresolvedEntries() = %v, want %v", got, want)
	}
	watch := query(t, g, "api:consumer/watch")
	if watch.Incomplete || !slices.Equal(watch.UnresolvedEntries, want) {
		t.Fatalf("subscription inherited listener side effects: %+v", watch)
	}
}

func TestUnresolvedEntriesOmittedWithoutUnresolvedEntrypoints(t *testing.T) {
	for _, sample := range []struct {
		name, source string
		incomplete   bool
	}{
		{"no unknown", "api ready(): Int { return 1 }", false},
		{"no entry", "fn unused(): Result<Int> @native", true},
		{"no caller", "fn unused(): Result<Int> @native api ready(): Int { return 1 }", true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			g := fixture(t, "catalog", sample.source)
			if got := g.UnresolvedEntries(); len(got) != 0 {
				t.Fatalf("unexpected unresolved entries: %v", got)
			}
			report := query(t, g, "")
			if report.Incomplete != sample.incomplete {
				t.Fatalf("project slice incomplete = %t, want %t", report.Incomplete, sample.incomplete)
			}
			encoded, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "unresolvedEntries") {
				t.Fatalf("empty unresolved entries appeared in JSON: %s", encoded)
			}
		})
	}
}
