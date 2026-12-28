package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDiffTracksPrivateFunctionDefaultAtItsCallers(t *testing.T) {
	const shop = `fn quote(units: Int, adjustment: Int = 1, bonus: Int = 7): Int {
 return units + adjustment + bonus
}
fn inventory(): Int { return 0 }
api omitted(): Int { return quote(12) }
api namedOmission(): Int { return quote(bonus: 7, units: 12) }
api explicit(): Int { return quote(12, 1) }
api namedExplicit(): Int { return quote(adjustment: 1, units: 12, bonus: 7) }
api stock(): Int { return inventory() }
`
	const shipping = `fn quote(units: Int, adjustment: Int = 50, bonus: Int = 7): Int {
 return units + adjustment + bonus
}
api freight(): Int { return quote(12) }
`
	before := fixture(t, "shop/checkout", shop, "shipping/prices", shipping)
	changed := strings.NewReplacer("adjustment: Int = 1", "adjustment: Int = 2",
		"fn inventory(): Int { return 0 }", "fn inventory(): Int { return 1 }").Replace(shop)
	after := fixture(t, "shop/checkout", changed, "shipping/prices", shipping)

	want := []string{"api:shop/namedOmission", "api:shop/omitted", "api:shop/stock"}
	requireDeclarationDiffEntries(t, before.Diff(after), want)
	requireDeclarationDiffEntries(t, after.Diff(before), want)
}

func TestDiffTracksEntryDefaultsAtOmittedInputs(t *testing.T) {
	const old = `fn delivery(units: Int = 1): Int @service { return units }
api price(count: Int = 1): Int { return count }
api fixed(): Int { return 4 }`
	before := fixture(t, "shop", old)
	after := fixture(t, "shop", strings.ReplaceAll(old, "= 1", "= 2"))
	want := []string{"api:shop/price", "service:shop/delivery"}
	requireDeclarationDiffEntries(t, before.Diff(after), want)
	requireDeclarationDiffEntries(t, after.Diff(before), want)
	both := fixture(t, "shop", strings.Replace(strings.ReplaceAll(old, "= 1", "= 2"), "return units", "return units + 2", 1))
	requireDeclarationDiffEntries(t, before.Diff(both), want)
}

func TestDiffTracksRedactedPrivateFunctionDefault(t *testing.T) {
	const source = `fn label(suffix: String = "old private suffix"): String { return suffix }
api shown(): String { return label() }
api explicitLabel(): String { return label("specified") }
`
	before := fixture(t, "shop/labels", source)
	after := fixture(t, "shop/labels", strings.Replace(source, "old private suffix", "new private suffix", 1))

	diff := before.Diff(after)
	requireDeclarationDiffEntries(t, diff, []string{"api:shop/shown"})
	if len(diff) != 1 || len(diff[0].After) != 1 ||
		diff[0].After[0].At.File != "origin/shop/labels.luxo" || diff[0].After[0].At.Line != 1 {
		t.Fatalf("default change did not retain its declaration location: %+v", diff)
	}
	rejectDeclarationDiffLiterals(t, diff, "old private suffix", "new private suffix")
}

func TestDiffTracksErrorDeclarationThroughBareAndTypedThrows(t *testing.T) {
	const source = `error NotFound { code: 409 message: "old private message" }
error Rejected(reason: String = "unavailable") { code: 409 message: "rejected" }
fn missing(): Int { throw NotFound }
api checkout(): Int { return missing() }
api lookupBuiltin(): Int { throw error.NotFound }
api receive(): Int { throw Rejected(reason: "stock") }
api receiveDefault(): Int { throw Rejected }
api healthy(): Int { return 0 }
`
	before := fixture(t, "shop/checkout", source)
	notFound := query(t, before, "error:shop/NotFound")
	requireUse(t, notFound, "api:shop/checkout", "error")
	if len(notFound.Entries) != 1 {
		t.Fatalf("custom error gained unrelated callers: %+v", notFound.Entries)
	}
	for _, sample := range []struct {
		name, from, to string
		want           []string
	}{
		{"status", "NotFound { code: 409", "NotFound { code: 422", []string{"api:shop/checkout"}},
		{"message", "old private message", "new private message", []string{"api:shop/checkout"}},
		{"internal", `message: "rejected" }`, `message: "rejected" internal: true }`, []string{"api:shop/receive", "api:shop/receiveDefault"}},
		{"payload default", `reason: String = "unavailable"`, `reason: String = "discontinued"`, []string{"api:shop/receiveDefault"}},
		{"payload shape", `reason: String = "unavailable"`, `reason: String = "unavailable", group: Int = 1`, []string{"api:shop/receive", "api:shop/receiveDefault"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			modified := strings.Replace(source, sample.from, sample.to, 1)
			after := fixture(t, "shop/checkout", modified)
			diff := before.Diff(after)
			requireDeclarationDiffEntries(t, diff, sample.want)
			requireDeclarationDiffEntries(t, after.Diff(before), sample.want)
			rejectDeclarationDiffLiterals(t, diff, "old private message", "new private message", "unavailable", "discontinued")
		})
	}
}

func requireDeclarationDiffEntries(t *testing.T, diff []Change, want []string) {
	t.Helper()
	var got []string
	for _, change := range diff {
		got = append(got, change.Entries...)
	}
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		t.Fatalf("affected entries = %v, want %v; diff = %+v", got, want, diff)
	}
}

func rejectDeclarationDiffLiterals(t *testing.T, diff []Change, literals ...string) {
	t.Helper()
	data, err := json.Marshal(diff)
	if err != nil {
		t.Fatal(err)
	}
	for _, literal := range literals {
		if strings.Contains(string(data), literal) {
			t.Fatalf("diff exported %q: %s", literal, data)
		}
	}
}
