package lockfile

import (
	"encoding/json"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"slices"
	"strings"
	"testing"
)

func methodWithID(id int) *APILock {
	return &APILock{ID: id, Mode: "unary", Service: "test", Access: "public", Result: "Void", Params: map[string]Field{}, NextID: 1}
}

func catalog(t testing.TB, input []*ast.File) Contract {
	t.Helper()
	for i, f := range input {
		if f.Name != "" {
			continue
		}
		copy := *f
		copy.Name = "test.luxo"
		input = slices.Clone(input)
		input[i] = &copy
	}
	plan, err := codegen.CompileWire(input)
	if err != nil {
		t.Fatal(err)
	}
	return plan.Catalog
}

func breaking(t testing.TB, lf *LockFile, input []*ast.File) []BreakingChange {
	t.Helper()
	return lf.BreakingChanges(catalog(t, input))
}

func lockJSON(t *testing.T, lf *LockFile) string {
	t.Helper()
	data, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mustUpdate(t testing.TB, lf *LockFile, input []*ast.File) {
	t.Helper()
	if err := lf.Update(catalog(t, input)); err != nil {
		t.Fatal(err)
	}
}

func snapshotFixture() *LockFile {
	lf := New()
	lf.NextAPIID = 2
	lf.APIs["read"] = methodWithID(1)
	m := lf.APIs["read"]
	m.Result = "M"
	m.NextID = 2
	m.Params["p"] = Field{ID: 1, Type: "Int"}
	m.Filters = map[string][]string{"v": {"eq", "lt"}}
	m.Sorters = []string{"v"}
	lf.Enums = map[string][]string{"State": {"NEW", "OLD"}}
	lf.RetiredParams = map[string]int64{"gone": 3}
	for _, name := range []string{"M", "T", "E"} {
		obj := &ModelLock{Service: "test", NextID: 2, Fields: map[string]Field{"v": {ID: 1, Type: "Int"}}}
		switch name {
		case "M":
			lf.Models[name] = obj
		case "T":
			lf.Types = map[string]*ModelLock{name: obj}
		case "E":
			lf.Events[name] = obj
		}
	}
	return lf
}

func TestLastWireIDRoundTripsIndependentlyOfHostIntSize(t *testing.T) {
	lf := snapshotFixture()
	lf.NextAPIID = codec.MaxAPIID
	lf.Events["E"].NextID = codec.MaxEventFieldID
	input := snapshotFixture()
	input.APIs["last"] = methodWithID(0)
	input.Events["E"].Fields["last"] = Field{Type: "Int"}
	if err := lf.Update(input.Catalog); err != nil {
		t.Fatal(err)
	}
	data, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := readLock(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatal(err)
	}
	if decoded.APIID("last") != codec.MaxAPIID || decoded.Events["E"].Fields["last"].ID != codec.MaxEventFieldID ||
		int64(decoded.NextAPIID) != 1<<31 || int64(decoded.Events["E"].NextID) != 1<<31 {
		t.Fatalf("last ID or counter lost: %s", data)
	}
}

func TestUpdateExhaustionDoesNotMutateOriginal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exhaust func(*LockFile)
		add     func(*LockFile)
	}{
		{"api", func(lf *LockFile) { lf.NextAPIID = codec.MaxAPIID + 1 }, func(lf *LockFile) { lf.APIs["new"] = methodWithID(0) }},
		{"param", func(lf *LockFile) { lf.APIs["read"].NextID = MaxParameterID + 1 }, func(lf *LockFile) { lf.APIs["read"].Params["new"] = Field{Type: "String"} }},
		{"retired param", func(lf *LockFile) { lf.RetiredParams["gone"] = MaxParameterID + 1 }, func(lf *LockFile) {
			lf.APIs["gone"] = methodWithID(0)
			lf.APIs["gone"].Params["new"] = Field{Type: "String"}
		}},
		{"model", func(lf *LockFile) { lf.Models["M"].NextID = codec.MaxSelectionFieldID + 1 }, func(lf *LockFile) { lf.Models["M"].Fields["new"] = Field{Type: "String"} }},
		{"type", func(lf *LockFile) { lf.Types["T"].NextID = codec.MaxSelectionFieldID + 1 }, func(lf *LockFile) { lf.Types["T"].Fields["new"] = Field{Type: "String"} }},
		{"event", func(lf *LockFile) { lf.Events["E"].NextID = codec.MaxEventFieldID + 1 }, func(lf *LockFile) { lf.Events["E"].Fields["new"] = Field{Type: "String"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf := snapshotFixture()
			tc.exhaust(lf)
			if err := lf.Update(snapshotFixture().Catalog); err != nil {
				t.Fatal("an exhausted space must permit existing entries", err)
			}
			before := lockJSON(t, lf)
			input := snapshotFixture()
			tc.add(input)
			if err := lf.Update(input.Catalog); err == nil || !strings.Contains(err.Error(), "outside 1..") {
				t.Fatal("exhausted identifier accepted", err)
			}
			if lockJSON(t, lf) != before {
				t.Fatal("partial changes published")
			}
		})
	}
}

func TestUpdateRejectsInvalidOriginal(t *testing.T) {
	if err := (*LockFile)(nil).Update(Contract{}); err == nil {
		t.Fatal("nil receiver accepted")
	}
	for _, invalid := range []func(*LockFile){
		func(lf *LockFile) { lf.NextAPIID = 1 }, func(lf *LockFile) { lf.Version = 2 }, func(lf *LockFile) { lf.APIs["read"].NextID = 1 },
	} {
		lf := snapshotFixture()
		invalid(lf)
		before := lockJSON(t, lf)
		if err := lf.Update(Contract{}); err == nil || lockJSON(t, lf) != before {
			t.Fatal("corrupt lock repaired")
		}
	}
	for _, change := range []func(*LockFile){
		func(lf *LockFile) { lf.APIs["a"] = nil }, func(lf *LockFile) { lf.Models["M"] = nil },
		func(lf *LockFile) { lf.Types["T"] = nil }, func(lf *LockFile) { lf.Events["E"] = nil },
		func(lf *LockFile) { lf.APIs["read"].Params["m"] = Field{Type: "Missing"} },
	} {
		lf := snapshotFixture()
		input := snapshotFixture()
		change(input)
		before := lockJSON(t, lf)
		if err := lf.Update(input.Catalog); err == nil || lockJSON(t, lf) != before {
			t.Fatal("invalid input published")
		}
	}
}

func TestUpdateOwnsEveryMutableMapAndSlice(t *testing.T) {
	lf := snapshotFixture()
	previous := *lf
	input := snapshotFixture()
	if err := lf.Update(input.Catalog); err != nil {
		t.Fatal(err)
	}
	before := lockJSON(t, lf)
	for _, other := range []*LockFile{&previous, input} {
		other.Models["M"].Fields["v"] = Field{}
		other.Types["T"].Fields["v"] = Field{}
		other.Events["E"].Fields["v"] = Field{}
		other.Enums["State"][0] = "CHANGED"
		method := other.APIs["read"]
		method.Filters["v"][0] = "bad"
		method.Sorters[0] = "bad"
		method.Params["p"] = Field{}
		method.Service = "other"
		other.RetiredParams["gone"] = 9
		delete(other.APIs, "read")
		if lockJSON(t, lf) != before {
			t.Fatal("snapshot aliases old lock or input")
		}
	}
}

func TestUpdateRepeatedRemovalPreservesTombstones(t *testing.T) {
	lf := snapshotFixture()
	for range 3 {
		if err := lf.Update(Contract{}); err != nil {
			t.Fatal(err)
		}
		if lf.NextAPIID != 2 || lf.RetiredParams["read"] != 2 || lf.RetiredParams["gone"] != 3 {
			t.Fatal("lost method counter")
		}
		path := lockValidationPath(t)
		if err := lf.Save(path); err != nil {
			t.Fatal(err)
		}
		restored, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		lf = restored
	}
	if err := lf.Update(snapshotFixture().Catalog); err != nil {
		t.Fatal(err)
	}
	if lf.APIID("read") != 2 || lf.APIParamID("read", "p") != 2 || lf.FieldID("M", "v") != 2 || lf.EventFieldID("E", "v") != 2 || lf.Types["T"].Fields["v"].ID != 2 || lf.RetiredParams["read"] != 0 {
		t.Fatalf("reused an ID: %s", lockJSON(t, lf))
	}
}
