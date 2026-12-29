package testplan

import (
	"slices"
	"strings"
	"testing"
)

func TestCaseKeyBindsLinkedContractSourceDigests(t *testing.T) {
	base, next := sample(t, "before", sampleSource), sample(t, "after", sampleSource)
	for _, snapshot := range []*Snapshot{&base, &next} {
		if err := snapshot.Graph.Bind([]byte(assignment)); err != nil {
			t.Fatal(err)
		}
		snapshot.ContractSources = map[string]string{"stockCheck": evidenceDigest("approved source")}
	}
	old := passes(t, base)
	fresh := passes(t, next)
	for id, receipt := range fresh {
		receipt.RunID = "fresh"
		fresh[id] = receipt
	}
	oldPlan := Build(base, next, old)
	if got := CompareFull(oldPlan, next, fresh, &Suite{RunID: "fresh", Status: "passed"}); !got.Complete {
		t.Fatal(got)
	}

	next.ContractSources["stockCheck"] = evidenceDigest("amended source")
	newPlan := Build(base, next, old)
	for i, before := range oldPlan.Decisions {
		after := newPlan.Decisions[i]
		if after.ID != before.ID || (after.InputKey != before.InputKey) != (before.ID == "public") {
			t.Fatalf("source digest affected the wrong keys: %+v / %+v", oldPlan.Decisions, newPlan.Decisions)
		}
	}
	if got := CompareFull(oldPlan, next, fresh, &Suite{RunID: "fresh", Status: "passed"}); got.Complete || !slices.Equal(got.Invalid, []string{"public"}) {
		t.Fatalf("audit accepted a changed source binding: %+v", got)
	}

	base.ContractSources["stockCheck"] = next.ContractSources["stockCheck"]
	decision(t, Build(base, next, old), "public", "run", "receipt-key-mismatch")
}

func TestBindingIncludesTheLinkedContractID(t *testing.T) {
	base, next := sample(t, "before", sampleSource), sample(t, "after", sampleSource)
	if err := base.Graph.Bind([]byte(assignment)); err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(assignment, "stockCheck", "stockRenamed", 1)
	if err := next.Graph.Bind([]byte(renamed)); err != nil {
		t.Fatal(err)
	}
	digest := evidenceDigest("same source")
	base.ContractSources = map[string]string{"stockCheck": digest}
	next.ContractSources = map[string]string{"stockRenamed": digest}
	if requireCaseKey(t, base.bound(), "public") == requireCaseKey(t, next.bound(), "public") {
		t.Fatal("renamed contract left the linked case key unchanged")
	}
}

func TestBoundCaseKeysIgnoreOrderWithoutMutatingTheInventory(t *testing.T) {
	snapshot := sample(t, "same", sampleSource)
	item := snapshot.Cases["one"]
	item.Entries = []string{reserve, lookup}
	snapshot.Cases["one"] = item
	if err := snapshot.Graph.Bind([]byte(`{"version":1,"contracts":[
		{"id":"z","source":"spec.md","subjects":["api:stock/reserve"],"tests":["one"]},
		{"id":"a","source":"spec.md","subjects":["api:stock/lookup"],"tests":["one"]}
	]}`)); err != nil {
		t.Fatal(err)
	}
	snapshot.ContractSources = map[string]string{"z": evidenceDigest("second"), "a": evidenceDigest("first")}
	original := requireCaseKey(t, snapshot, "one")
	bound := snapshot.bound()
	key := requireCaseKey(t, bound, "one")
	if key == original || !slices.Equal(snapshot.Cases["one"].Entries, []string{reserve, lookup}) {
		t.Fatalf("binding lost coverage or changed the runner's inventory: %v", snapshot.Cases["one"])
	}
	if got := requireCaseKey(t, bound.bound(), "one"); got != key {
		t.Fatalf("rebinding changed the key: %q != %q", got, key)
	}
	if got := requireCaseKey(t, snapshot, "one"); got != original {
		t.Fatalf("binding changed the original key: %q != %q", got, original)
	}

	item.Entries = []string{lookup, reserve}
	snapshot.Cases["one"] = item
	if err := snapshot.Graph.Bind([]byte(`{"version":1,"contracts":[
		{"id":"a","source":"spec.md","subjects":["api:stock/lookup"],"tests":["one"]},
		{"id":"z","source":"spec.md","subjects":["api:stock/reserve"],"tests":["one"]}
	]}`)); err != nil {
		t.Fatal(err)
	}
	snapshot.ContractSources = map[string]string{"a": evidenceDigest("first"), "z": evidenceDigest("second")}
	if got := requireCaseKey(t, snapshot.bound(), "one"); got != key {
		t.Fatalf("reordering equivalent bindings changed the key: %q != %q", got, key)
	}
	delete(bound.Cases, "one")
	if _, exists := snapshot.Cases["one"]; !exists {
		t.Fatal("bound cases share the original map")
	}
}

func TestBindingDistinguishesListBoundariesAndHandlesAbsentGraph(t *testing.T) {
	bare := Snapshot{}
	if got := bare.bound(); got.Graph != nil || got.Cases != nil {
		t.Fatal(got)
	}
	makeSnapshot := func(entries ...string) Snapshot {
		return Snapshot{Cases: map[string]Case{"one": {Entries: entries, Inputs: evidenceInputs()}}}
	}
	first := requireCaseKey(t, makeSnapshot("a", "bc").bound(), "one")
	for _, other := range [][]string{{"ab", "c"}, {"abc"}, {"a", "bc", ""}, nil} {
		if got := requireCaseKey(t, makeSnapshot(other...).bound(), "one"); got == first {
			t.Errorf("distinct entry list %v produced the same key", other)
		}
	}
}

func requireCaseKey(t *testing.T, snapshot Snapshot, id string) string {
	t.Helper()
	key, err := snapshot.Cases[id].Inputs.Key(id)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestBindingDigestPreservesCanonicalFraming(t *testing.T) {
	entries := []string{"beta", "alpha", "alpha"}
	digest := bindingDigest(entries, []contractBinding{{"z", "second"}, {"a", "first"}})
	const frame = "luxo:testplan:binding:v1\x00\x03\x05alpha\x05alpha\x04beta\x02\x01a\x05first\x01z\x06second"
	if digest != evidenceDigest(frame) || !slices.Equal(entries, []string{"beta", "alpha", "alpha"}) {
		t.Fatalf("canonical binding changed: %q, %v", digest, entries)
	}
}

func TestBindingDigestAllocatesOnlyTheResultForOneEntry(t *testing.T) {
	var key string
	allocs := testing.AllocsPerRun(50, func() {
		key = bindingDigest([]string{"api:stock/reserve"}, nil)
	})
	if key == "" || allocs > 1 {
		t.Fatalf("expected a binding key with at most one allocation, got %q in %.0f", key, allocs)
	}
}
