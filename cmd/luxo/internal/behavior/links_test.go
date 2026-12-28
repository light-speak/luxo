package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const bindings = `{"version":1,"contracts":[
 {"id":"parcel.audit","source":"requirements/parcel.md#events","subjects":["event:orders/Sent","field:history/History.actorId"],"tests":["TestAudit","TestRollback"]},
 {"id":"parcel.bulk","source":"requirements/parcel.md#batch","subjects":["api:orders/bulk"]}
]}`

func TestBindingsAreReferencesNotDuplicatePredicates(t *testing.T) {
	g := fixture(t, "orders", orderSource, "history", listenerSource)
	if err := g.Bind([]byte(bindings)); err != nil {
		t.Fatal(err)
	}
	if got := g.Contracts(); len(got) != 2 || got[0].ID != "parcel.audit" || got[1].ID != "parcel.bulk" {
		t.Fatalf("missing or unordered contracts: %+v", got)
	}
	for _, selector := range []string{"send", "dispatch", "contract:parcel.audit", "history/History.actorId"} {
		r := query(t, g, selector)
		if len(r.Entries) != 1 || r.Entries[0].ID != "api:orders/send" || len(r.Contracts) != 1 || r.Contracts[0].ID != "parcel.audit" || !slices.Equal(r.Contracts[0].Tests, []string{"TestAudit", "TestRollback"}) || r.TestsRun {
			t.Fatal(selector, r)
		}
	}
	if r := query(t, g, ""); len(r.Contracts) != 2 {
		t.Fatal(r)
	}
	if _, err := g.Query("contract:not-here"); err == nil {
		t.Fatal("missing contract")
	}
	if err := g.Bind(nil); err != nil || len(query(t, g, "").Contracts) != 0 {
		t.Fatal(err)
	}
	if got := g.Contracts(); len(got) != 0 {
		t.Fatalf("cleared contracts are still visible: %+v", got)
	}
}

func TestBindingValidation(t *testing.T) {
	g := fixture(t, "orders", orderSource, "history", listenerSource)
	for _, raw := range []string{
		"", "null", "[]", `{"version":1}`, `{"version":1,"contracts":null}`,
		strings.Replace(bindings, "1", "2", 1),
		strings.Replace(bindings, "parcel.bulk", "parcel.audit", 1),
		strings.Replace(bindings, "TestRollback", "TestAudit", 1),
		strings.Replace(bindings, "parcel.audit", " ", 1),
		strings.Replace(bindings, "requirements/", "../", 1),
		strings.Replace(bindings, "requirements/", "https://", 1),
		strings.Replace(bindings, "event:orders/Sent", "absent", 1),
		strings.Replace(bindings, "event:orders/Sent", "field:history/History.actorId", 1),
		strings.Replace(bindings, `"api:orders/bulk"`, "", 1),
		strings.Replace(bindings, "TestRollback", "\u0000", 1),
		strings.Replace(bindings, "TestRollback", "not a command | run", 1),
		strings.Replace(bindings, "subjects", "unknown", 1),
		strings.Replace(bindings, `"version":1`, `"version":1,"version":1`, 1),
	} {
		if err := g.Bind([]byte(raw)); err == nil {
			t.Fatalf("unexpected binding success %q", raw)
		}
		if len(query(t, g, "").Contracts) > 0 {
			t.Fatal("partial bindings")
		}
	}
}

func TestDiffReportsBothDirectionsAndHiddenValueChanges(t *testing.T) {
	old := fixture(t, "orders", orderSource, "history", listenerSource)
	next := fixture(t, "orders", strings.Replace(orderSource, `"sent"`, `"posted"`, 1), "history", listenerSource)
	if err := old.Bind([]byte(bindings)); err != nil {
		t.Fatal(err)
	}
	if diff := old.Diff(old); len(diff) > 0 {
		t.Fatal(diff)
	}
	for _, diff := range [][]Change{old.Diff(next), next.Diff(old)} {
		if len(diff) != 1 || !slices.Equal(diff[0].Entries, []string{"api:orders/send"}) || !slices.Contains(diff[0].Contracts, "parcel.audit") {
			t.Fatal(diff)
		}
		data, _ := json.Marshal(diff)
		if strings.Contains(string(data), "posted") || strings.Contains(string(data), "sent") {
			t.Fatal("exported a hidden literal")
		}
	}
}
