package behavior

import (
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestMatchingProgramsNeedNoReverseIndex(t *testing.T) {
	const source = `fn price(): Int { return 1 }
api quote(): Int { return price() }`
	a, b := fixture(t, "shop", source), fixture(t, "shop", source)
	if n := testing.AllocsPerRun(50, func() {
		if len(a.Diff(b)) != 0 {
			t.Fatal("matching sources differ")
		}
	}); n != 0 {
		t.Errorf("equal comparison allocated %g times", n)
	}
	if a.callers != nil || b.callers != nil {
		t.Error("unused reverse index was populated")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if ids := a.UnresolvedEntries(); len(ids) != 0 {
				t.Errorf("unexpected unresolved entries: %v", ids)
			}
		})
		wg.Go(func() {
			report, err := a.Query("fn:shop/price")
			if err != nil || len(report.Entries) != 1 || report.Entries[0].ID != "api:shop/quote" {
				t.Errorf("missing reverse edge: %+v / %v", report, err)
			}
		})
	}
	wg.Wait()
}

func TestDiffTracksNewAndRemovedDeclarationsAndTheirCallers(t *testing.T) {
	base := fixture(t, "orders", `api view(): Int { return 1 }`)
	changed := fixture(t, "orders", `fn extra(): Int { return 1 }
api view(): Int { return extra() }`)
	for _, sample := range []struct {
		changes []Change
		before  int
		after   int
	}{{base.Diff(changed), 0, 1}, {changed.Diff(base), 1, 0}} {
		if len(sample.changes) != 2 {
			t.Fatalf("missing the changed entry or added/removed function: %+v", sample.changes)
		}
		for _, item := range sample.changes {
			if !slices.Equal(item.Entries, []string{"api:orders/view"}) {
				t.Fatalf("incorrect affected entries for %s: %+v", item.ID, item.Entries)
			}
		}
		declaration := sample.changes[1]
		if declaration.ID != "fn:orders/extra" || len(declaration.Before) != sample.before || len(declaration.After) != sample.after {
			t.Fatalf("lost the changed side of the function declaration: %+v", declaration)
		}
	}
}

func TestGeneratedDeleteTracksSoftDeleteEffects(t *testing.T) {
	const source = `model Parcel @crud(only: [delete]) @noTime { id: Int @id label: String }`
	base := fixture(t, "ship", source)
	soft := fixture(t, "ship", strings.Replace(source, "@noTime", "@noTime @soft", 1))
	changes := base.Diff(soft)
	if len(changes) != 1 || changes[0].ID != "api:ship/deleteParcel" ||
		!slices.Equal(changes[0].Entries, []string{changes[0].ID}) {
		t.Fatalf("missing delete entry: %+v", changes)
	}
	for _, kind := range []string{"filter", "write"} {
		if !slices.ContainsFunc(changes[0].After, func(s Step) bool {
			return s.Target == "field:ship/Parcel.deletedAt" && s.Kind == kind
		}) {
			t.Fatalf("missing %s after enabling soft delete: %+v", kind, changes)
		}
	}
}

func TestDiffDoesNotDuplicateRelationOrProjectionChanges(t *testing.T) {
	const source = `model Account @noTime { id: Int @id }
model Order @noTime {
 id: Int @id
 buyerId: Int
 accountId: Int
 buyer: Account @by(buyerId -> id)
}
api recent(id: Int): Order { return Order.find(id) }
api nativeProjection(): Account @native`
	base := fixture(t, "orders", source)
	modified := strings.NewReplacer("@by(buyerId -> id)", "@by(accountId -> id)", "Account @native", "Order @native").Replace(source)
	changed := fixture(t, "orders", modified)
	requireUse(t, query(t, base, "Order.buyerId"), "api:orders/recent", "relation")
	requireUse(t, query(t, changed, "Order.accountId"), "api:orders/recent", "relation")
	requireUse(t, query(t, base, "Account.id"), "api:orders/nativeProjection", "projection")
	requireUse(t, query(t, changed, "Order.id"), "api:orders/nativeProjection", "projection")
	if reported := base.Diff(changed); len(reported) != 0 {
		t.Fatalf("duplicated a schema change in the behavior diff: %+v", reported)
	}
}
