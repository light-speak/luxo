package lockfile

import (
	"os"
	"strings"
	"testing"
)

func TestSaveRefusesUnknownLockVersions(t *testing.T) {
	path := lockValidationPath(t)
	for _, old := range []string{`{"version":2,"models":{},"apis":{}}`, `{"version":4}`, "invalid"} {
		if err := os.WriteFile(path, []byte(old), 0600); err != nil {
			t.Fatal(err)
		}
		if err := New().Save(path); err == nil {
			t.Fatal("overwrote unsupported lock", old)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != old {
			t.Fatal("lock changed", err)
		}
	}
}

func TestBaselineRejectsReassignmentAndRollback(t *testing.T) {
	before := snapshotFixture()
	before.NextAPIID = 4
	before.Models["M"].NextID = 3
	before.APIs["read"].NextID = 3
	tests := map[string]struct {
		path string
		edit func(*LockFile)
	}{
		"method counter": {"apis", func(lf *LockFile) { lf.NextAPIID = 3 }},
		"method retired": {"apis.new", func(lf *LockFile) { lf.APIs["new"] = methodWithID(2) }},
		"method switched": {"apis.other", func(lf *LockFile) {
			lf.APIs["other"] = lf.APIs["read"]
			delete(lf.APIs, "read")
			lf.RetiredParams["read"] = 3
		}},
		"method moved":          {"apis.read", func(lf *LockFile) { lf.APIs["read"].ID = 4; lf.NextAPIID = 5 }},
		"params counter":        {"apis.read.params", func(lf *LockFile) { lf.APIs["read"].NextID = 2 }},
		"params absent":         {"apis.read.params", func(lf *LockFile) { delete(lf.APIs, "read") }},
		"retired params absent": {"apis.gone.params", func(lf *LockFile) { delete(lf.RetiredParams, "gone") }},
		"retired params reused": {"apis.gone.params.p", func(lf *LockFile) {
			delete(lf.RetiredParams, "gone")
			m := methodWithID(4)
			lf.APIs["gone"] = m
			lf.NextAPIID = 5
			m.Params["p"] = Field{ID: 1, Type: "Int"}
			m.NextID = 3
		}},
		"field counter":   {"models.M", func(lf *LockFile) { lf.Models["M"].NextID = 2 }},
		"field retired":   {"models.M.z", func(lf *LockFile) { lf.Models["M"].Fields["z"] = Field{ID: 2, Type: "Int"} }},
		"type space lost": {"types.T", func(lf *LockFile) { delete(lf.Types, "T") }},
		"event reuse": {"events.E.w", func(lf *LockFile) {
			delete(lf.Events["E"].Fields, "v")
			lf.Events["E"].Fields["w"] = Field{ID: 1, Type: "Int"}
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			current, err := readLock([]byte(lockJSON(t, before)))
			if err != nil {
				t.Fatal(err)
			}
			tc.edit(current)
			if err := current.Validate(); err != nil {
				t.Fatal("fixture must be valid on its own", err)
			}
			if err := current.ValidateAgainst(before); err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("want failure at %s, got %v", tc.path, err)
			}
		})
	}
}

func TestUpdateAgainstChecksInputAndOutputBeforeCommit(t *testing.T) {
	base := snapshotFixture()
	current := snapshotFixture()
	bad := snapshotFixture()
	bad.NextAPIID = 1
	if err := current.UpdateAgainst(base.Catalog, bad); err == nil {
		t.Fatal("invalid baseline")
	}
	if err := current.UpdateAgainst(base.Catalog, base); err != nil {
		t.Fatal(err)
	}
	input := snapshotFixture()
	delete(input.Models["M"].Fields, "v")
	if err := current.UpdateAgainst(input.Catalog, base); err != nil {
		t.Fatal(err)
	}
	before := lockJSON(t, current)
	if err := current.UpdateAgainst(base.Catalog, base); err == nil || !strings.Contains(err.Error(), "models.M.v") {
		t.Fatal("reassigned a field protected by the baseline", err)
	}
	if lockJSON(t, current) != before {
		t.Fatal("changed the working snapshot on failed allocation")
	}
	current.NextAPIID = 1
	if err := current.UpdateAgainst(base.Catalog, base); err == nil {
		t.Fatal("invalid working copy")
	}
}

func TestBaselineAllowsIndependentEvolution(t *testing.T) {
	before := snapshotFixture()
	next := snapshotFixture()
	if next.ValidateAgainst(nil) == nil || (*LockFile)(nil).ValidateAgainst(before) == nil {
		t.Fatal("accepted invalid snapshot")
	}
	if err := next.ValidateAgainst(before); err != nil {
		t.Fatal(err)
	}
	if err := next.Update(Contract{}); err != nil {
		t.Fatal(err)
	}
	if err := next.ValidateAgainst(before); err != nil {
		t.Fatal(err)
	}
	old := *next
	if err := next.Update(before.Catalog); err != nil {
		t.Fatal(err)
	}
	if err := next.ValidateAgainst(&old); err != nil {
		t.Fatal(err)
	}
	if err := next.ValidateAgainst(New()); err != nil {
		t.Fatal(err)
	}
}
