package lockfile

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/parser"
)

func sealedFiles(t *testing.T, source string) []*ast.File {
	t.Helper()
	tokens, errors := lexer.New(source, "sealed.luxo").Tokenize()
	if len(errors) != 0 {
		t.Fatal(errors)
	}
	file, diagnostics := parser.New(tokens).Parse("sealed.luxo")
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	return []*ast.File{file}
}

func TestSealedTagsAndPayloadIDsSurviveEvolution(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Success(value: Int, note: String) Pending }`))
	if lf.Types["Outcome"] == nil || lf.Types["Outcome.Success"] == nil {
		t.Fatal("missing independent stable tag/payload namespaces")
	}
	first, value := lf.Types["Outcome"].Fields["Success"], lf.Types["Outcome.Success"].Fields["value"]
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Pending Success(note: String, value: Int, extra: Int = 1) }`))
	if lf.Types["Outcome"].Fields["Success"] != first || lf.Types["Outcome.Success"].Fields["value"] != value {
		t.Fatal("declaration reorder renumbered wire IDs")
	}
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Pending }`))
	encoded, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	lf, err = readLock(encoded)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Success(value: Int) Pending }`))
	if lf.Types["Outcome"].Fields["Success"].ID <= first.ID || lf.Types["Outcome.Success"].Fields["value"].ID <= value.ID {
		t.Fatal("removed tag or payload ID was reused")
	}
}

func TestSealedKindAndNewCasesAreBreaking(t *testing.T) {
	lf := New()
	input := sealedFiles(t, `sealed Empty {} sealed Outcome { Pending }`)
	mustUpdate(t, lf, input)
	if lf.Types["Empty"].Kind != "sealed" || lf.Types["Outcome.Pending"].Kind != "sealedVariant" {
		t.Fatal("uninhabited sum lost declaration identity")
	}
	if changes := breaking(t, lf, input); len(changes) != 0 {
		t.Fatal("unchanged sum changed its wire contract", changes)
	}
	for _, source := range []string{`type Empty {} sealed Outcome { Pending }`, `sealed Empty {} sealed Outcome { Pending NewCase }`} {
		if changes := breaking(t, lf, sealedFiles(t, source)); len(changes) == 0 {
			t.Fatal("closed sum change was hidden", source)
		}
	}
}

func TestSealedLockStandardJSONRoundTrip(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Value(value: Int = 1) }`))
	data, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	var decoded LockFile
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Types["Outcome.Value"].Kind != "sealedVariant" {
		t.Fatal("standard JSON decoding lost declaration metadata")
	}
	actual, err := json.Marshal(&decoded)
	if err != nil || string(actual) != string(data) {
		t.Fatal("standard JSON roundtrip lost default presence", string(actual), err)
	}
}

func TestSealedPayloadDefaultsPreserveInputCompatibility(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Value(value: Int = 1) }`))
	encoded, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	lf, err = readLock(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{
		`sealed Outcome { Value(value: Int) }`,
		`sealed Outcome { Value(value: Int = 1, added: Int) }`,
		`sealed Outcome { Value(value: Int = 1, added: Int?) }`,
	} {
		if changes := breaking(t, lf, sealedFiles(t, source)); len(changes) == 0 {
			t.Fatal("old omitted payload is no longer accepted", source)
		}
	}
	optional := sealedFiles(t, `sealed Outcome { Value(value: Int = 1, added: Int? = null) }`)
	if changes := breaking(t, lf, optional); len(changes) != 0 {
		t.Fatal("a declared default made an input addition required", changes)
	}
	mustUpdate(t, lf, optional)
	mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Value(added: Int? = null) }`))
	if err := lf.Validate(); err != nil {
		t.Fatal("removed default field left dangling metadata", err)
	}
}

func TestOrdinaryTypeCannotOccupyASealedVariantName(t *testing.T) {
	lf := New()
	lf.Types = map[string]*ModelLock{
		"Outcome.Success": {Service: "shop", NextID: 1, Fields: map[string]Field{}},
	}
	if err := lf.Validate(); err == nil || !strings.Contains(err.Error(), "ordinary type name") {
		t.Fatalf("ordinary type used the reserved payload separator: %v", err)
	}
}

func TestSealedLockKindsRejectInvalidOwnership(t *testing.T) {
	for name, corrupt := range map[string]func(*LockFile){
		"model kind":     func(lf *LockFile) { lf.Models["M"] = lf.Types["Outcome"] },
		"unknown":        func(lf *LockFile) { lf.Types["Outcome"].Kind = "union" },
		"owner":          func(lf *LockFile) { delete(lf.Types, "Outcome") },
		"ordinary":       func(lf *LockFile) { lf.Types["Outcome.Value"].Kind = "" },
		"owner mismatch": func(lf *LockFile) { lf.Types["Outcome.Value"].Service = "foreign" },
		"payload absent": func(lf *LockFile) { delete(lf.Types, "Outcome.Value") },
		"tag type":       func(lf *LockFile) { lf.Types["Outcome"].Fields["Value"] = Field{ID: 1, Type: "Int"} },
		"no variant":     func(lf *LockFile) { lf.Types["Outcome."] = lf.Types["Outcome.Value"] },
		"no separator":   func(lf *LockFile) { lf.Types["Other"] = lf.Types["Outcome.Value"] },
		"nested":         func(lf *LockFile) { lf.Types["Outcome.Value.None"] = lf.Types["Outcome.Value"] },
	} {
		t.Run(name, func(t *testing.T) {
			lf := New()
			mustUpdate(t, lf, sealedFiles(t, `sealed Outcome { Value(value: Int = 1) }`))
			corrupt(lf)
			if err := lf.Validate(); err == nil {
				t.Fatal("invalid sum accepted")
			}
		})
	}
}

func TestSealedUpdateOwnsDeclarationMetadata(t *testing.T) {
	lock := New()
	mustUpdate(t, lock, sealedFiles(t, `sealed Outcome { Value(value: Int = 1, note: String = "old") }`))
	previous := *lock
	before := lockJSON(t, &previous)
	mustUpdate(t, lock, sealedFiles(t, `sealed Outcome { Value(value: Int, note: String = "new") }`))
	if lockJSON(t, &previous) != before || lockJSON(t, lock) == before {
		t.Fatal("successful update shared mutable kind/default metadata with the previous snapshot")
	}
	exhausted := New()
	mustUpdate(t, exhausted, sealedFiles(t, `sealed Outcome { Value(value: Int = 1) }`))
	exhausted.Types["Outcome.Value"].NextID = codec.MaxSelectionFieldID + 1
	before, payload := lockJSON(t, exhausted), exhausted.Types["Outcome.Value"]
	err := exhausted.Update(catalog(t, sealedFiles(t, `sealed Outcome { Value(value: Int, added: Int = 7) }`)))
	if err == nil || !strings.Contains(err.Error(), "outside 1..65535") || lockJSON(t, exhausted) != before || exhausted.Types["Outcome.Value"] != payload {
		t.Fatal("failed update changed default metadata or its published declaration", err)
	}
}

func TestSealedMetadataCompatibilityReportsPreciseChanges(t *testing.T) {
	for _, sample := range []struct {
		name, before, after string
		change              BreakingChange
	}{
		{"kind-added", `type Outcome {}`, `sealed Outcome {}`, BreakingChange{Path: "type Outcome kind", Before: "type", After: "sealed"}},
		{"kind-removed", `sealed Outcome {}`, `type Outcome {}`, BreakingChange{Path: "type Outcome kind", Before: "sealed", After: "type"}},
		{"variant-added", `sealed Outcome { Pending }`, `sealed Outcome { Pending Added }`, BreakingChange{Path: "type Outcome.Added", After: "Outcome.Added"}},
		{"default-removed", `sealed Outcome { Value(value: Int = 1) }`, `sealed Outcome { Value(value: Int) }`, BreakingChange{Path: "type Outcome.Value.value default", Before: "default 1", After: "required"}},
		{"required-added", `sealed Outcome { Value(value: Int = 1) }`, `sealed Outcome { Value(value: Int = 1, added: String) }`, BreakingChange{Path: "type Outcome.Value.added", After: "String"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			lock := New()
			mustUpdate(t, lock, sealedFiles(t, sample.before))
			changes := breaking(t, lock, sealedFiles(t, sample.after))
			if !slices.Equal(changes, []BreakingChange{sample.change}) {
				t.Fatal("sealed compatibility reported the wrong wire change", changes, sample.change)
			}
		})
	}
}
