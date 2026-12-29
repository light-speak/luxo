package lockfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lux/codec"
)

func lockValidationPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "luxo.lock")
}

func TestLoadRejectsCorruptIdentifierAssignments(t *testing.T) {
	tests := map[string]func(*LockFile){
		"missing models":           func(lf *LockFile) { lf.Models = nil },
		"missing apis":             func(lf *LockFile) { lf.APIs = nil },
		"null model":               func(lf *LockFile) { lf.Models["M"] = nil },
		"empty name":               func(lf *LockFile) { lf.Models[""] = lf.Models["M"] },
		"null fields":              func(lf *LockFile) { lf.Types["T"].Fields = nil },
		"unknown kind":             func(lf *LockFile) { lf.Types["T"].Kind = "future" },
		"missing service":          func(lf *LockFile) { lf.Types["T"].Service = "" },
		"overlapping declarations": func(lf *LockFile) { lf.Types["M"] = lf.Models["M"] },
		"unknown result":           func(lf *LockFile) { lf.APIs["read"].Result = "Missing?" },
		"unknown type":             func(lf *LockFile) { lf.APIs["read"].Params["p"] = Field{ID: 1, Type: "[Missing]"} },
		"no params":                func(lf *LockFile) { lf.APIs["read"].Params = nil },
		"no access":                func(lf *LockFile) { lf.APIs["read"].Access = "private" },
		"mode":                     func(lf *LockFile) { lf.APIs["read"].Mode = "unknown" },
		"duplicate sorter":         func(lf *LockFile) { lf.APIs["read"].Sorters = []string{"v", "v"} },
		"unordered filters":        func(lf *LockFile) { lf.APIs["read"].Filters["v"] = []string{"lt", "eq"} },
		"empty filter":             func(lf *LockFile) { lf.APIs["read"].Filters["v"] = []string{} },
		"empty enum":               func(lf *LockFile) { lf.Enums["State"] = nil },
		"empty member":             func(lf *LockFile) { lf.Enums["State"] = []string{""} },
		"unordered enum":           func(lf *LockFile) { lf.Enums["State"] = []string{"OLD", "NEW"} },
		"reserved in use":          func(lf *LockFile) { lf.RetiredParams["read"] = 2 },
		"invalid retired":          func(lf *LockFile) { lf.RetiredParams["gone"] = 1 },
		"retired overflow":         func(lf *LockFile) { lf.RetiredParams["gone"] = MaxParameterID + 2 },
		"empty method name":        func(lf *LockFile) { lf.APIs[""] = methodWithID(2); lf.NextAPIID = 3 },
		"invalid method":           func(lf *LockFile) { lf.APIs["read"] = nil },
		"zero id":                  func(lf *LockFile) { lf.APIs["read"].ID = 0 },
		"negative id":              func(lf *LockFile) { lf.APIs["read"].ID = -1 },
		"shared id":                func(lf *LockFile) { lf.APIs["other"] = methodWithID(1) },
		"shared param":             func(lf *LockFile) { lf.APIs["read"].Params["q"] = Field{ID: 1, Type: "Int"} },
		"shared field":             func(lf *LockFile) { lf.Types["T"].Fields["w"] = Field{ID: 1, Type: "Int"} },
		"unadvanced next":          func(lf *LockFile) { lf.Models["M"].NextID = 1 },
		"unadvanced api":           func(lf *LockFile) { lf.NextAPIID = 1 },
		"unadvanced param":         func(lf *LockFile) { lf.APIs["read"].NextID = 1 },
		"policy and default": func(lf *LockFile) {
			lf.Models["M"].Fields["v"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Policy: wire.Preserve, Default: "9"}}}
		},
	}
	for name, corrupt := range tests {
		t.Run(name, func(t *testing.T) {
			lf := snapshotFixture()
			corrupt(lf)
			if lf.Validate() == nil {
				t.Fatal("invalid snapshot accepted")
			}
			path := lockValidationPath(t)
			if err := os.WriteFile(path, []byte(lockJSON(t, lf)), 0600); err != nil {
				t.Fatal(err)
			}
			if lock, err := Load(path); err == nil || lock != nil {
				t.Fatal("invalid file accepted")
			}
		})
	}
}

func TestRejectUnknownFieldMetadataBeforeAndAfterSerialization(t *testing.T) {
	for _, tc := range []struct {
		field  Field
		member string
	}{
		{Field{FieldOptions: &FieldOptions{Role: 255}}, `"role":"unknown"`},
		{Field{FieldOptions: &FieldOptions{Access: 255}}, `"access":"none"`},
		{Field{FieldOptions: &FieldOptions{Missing: Missing{Policy: 255}}}, `"missing":{"policy":"invalid"}`},
	} {
		lf := snapshotFixture()
		tc.field.ID, tc.field.Type = 1, "Int"
		lf.Models["M"].Fields["v"] = tc.field
		if lf.Validate() == nil {
			t.Fatalf("accepted %s", tc.member)
		}
		if _, err := lf.Encode(); err == nil {
			t.Fatalf("wrote %s", tc.member)
		}
		path := lockValidationPath(t)
		raw := `{"version":3,"next_api_id":1,"apis":{},"models":{"M":{"service":"test","next":2,"fields":{"v":{"id":1,"type":"Int",` + tc.member + `}}}}}`
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if lock, err := Load(path); err == nil || lock != nil {
			t.Fatalf("loaded %s", tc.member)
		}
	}
}

func TestFieldMetadataErrorsPrecedeIdentifierErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  Field
		want string
	}{
		{"type", Field{ID: 1, Type: "Undeclared"}, "M.broken has unknown type"},
		{"default", Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Default: "false"}}}, "invalid field metadata for M.broken"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf := snapshotFixture()
			lf.Models["M"].Fields = map[string]Field{
				"badID":  {ID: -1, Type: "Int"},
				"broken": tc.bad,
			}
			for range 32 {
				if err := lf.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("wanted %q before the ID error, got %v", tc.want, err)
				}
			}
			lf.Models["M"].Fields["broken"] = Field{ID: 1, Type: "Int"}
			if err := lf.Validate(); err == nil || !strings.Contains(err.Error(), "M ID -1 is outside") {
				t.Fatalf("ID error after fixing metadata: %v", err)
			}
		})
	}
}

func TestValidateNilAndFutureLock(t *testing.T) {
	if (*LockFile)(nil).Validate() == nil {
		t.Fatal("accepted nil lock")
	}
	for _, version := range []int{0, 1, 2, 4} {
		lf := New()
		lf.Version = version
		if _, err := lf.Encode(); err == nil {
			t.Fatal("unsupported lock accepted", version)
		}
	}
}

func TestCanonicalMissingDefault(t *testing.T) {
	for _, tc := range []struct {
		typ            string
		valid, invalid []string
	}{
		{"Int", []string{"0", "-9223372036854775808"}, []string{"null", "1.2", "01", "-0", "9223372036854775808"}},
		{"Duration", []string{"60000000000"}, []string{"1m", "-4.2"}},
		{"String", []string{`""`, `"null"`, `"a\nb"`}, []string{"null", "1", `"\x61"`}},
		{"Boolean", []string{"false", "true"}, []string{"0", "True"}},
		{"Float", []string{"-0", "1.1", "1e+25"}, []string{"1.0", "-Inf", "NaN", "1e999999"}},
		{"State", []string{`"NEW"`}, []string{`"forgotten"`, "NEW"}},
		{"Int?", []string{"null", "4"}, []string{"false"}},
		{"JSON", []string{"null"}, []string{"[]"}},
		{"[Int]?", []string{"null"}, []string{"[]", "0"}},
		{"[String]", nil, []string{"null", `"x"`}},
		{"M", nil, []string{"{}"}},
	} {
		for _, group := range []struct {
			values []string
			valid  bool
		}{{tc.valid, true}, {tc.invalid, false}} {
			for _, text := range group.values {
				lf := snapshotFixture()
				lf.APIs["read"].Params["p"] = Field{ID: 1, Type: tc.typ, FieldOptions: &FieldOptions{Missing: Missing{Default: text}}}
				if err := lf.Validate(); (err == nil) != group.valid {
					t.Errorf("%s = %q, want valid=%v, got %v", tc.typ, text, group.valid, err)
				}
			}
		}
	}
}

func TestRetiredModelDoesNotHideAnInputType(t *testing.T) {
	lf := snapshotFixture()
	lf.Models["T"] = &ModelLock{Fields: map[string]Field{}, NextID: 2}
	lf.Enums["Phase"] = []string{"A"}
	lf.APIs["read"].Params["p"] = Field{ID: 1, Type: "T"}
	lf.Types["T"].Fields["v"] = Field{ID: 1, Type: "Phase"}
	if err := lf.Validate(); err != nil {
		t.Fatal(err)
	}
	reached := make(map[string]usage)
	lf.collectDirections(reached)
	if reached["Phase"] != input {
		t.Fatal("retired model hides active nested type")
	}
}

func TestSaveDoesNotOverwriteWithCorruptAssignments(t *testing.T) {
	path := lockValidationPath(t)
	if err := os.WriteFile(path, []byte("preserve original"), 0600); err != nil {
		t.Fatal(err)
	}
	lf := snapshotFixture()
	lf.APIs["other"] = methodWithID(1)
	if err := lf.Save(path); err == nil {
		t.Fatal("invalid lock saved")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "preserve original" {
		t.Fatalf("original replaced: %q %v", data, err)
	}
}

func TestIdentifierSpacesAreIndependent(t *testing.T) {
	lf := snapshotFixture()
	lf.NextAPIID = 4
	lf.Models["M"].NextID = 4
	lf.APIs["read"].NextID = 3
	lf.APIs["other"] = methodWithID(2)
	lf.APIs["other"].Params["v"] = Field{ID: 1, Type: "String"}
	lf.APIs["other"].NextID = 2
	path := lockValidationPath(t)
	if err := lf.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || lockJSON(t, loaded) != lockJSON(t, lf) {
		t.Fatal("lost independent counters", err)
	}
}

func TestClassifiedIdentifierLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		set   func(*LockFile, int, int64)
	}{
		{"models", codec.MaxSelectionFieldID, func(lf *LockFile, id int, next int64) { setLimit(lf.Models["M"], id, next) }},
		{"types", codec.MaxSelectionFieldID, func(lf *LockFile, id int, next int64) { setLimit(lf.Types["T"], id, next) }},
		{"events", codec.MaxEventFieldID, func(lf *LockFile, id int, next int64) { setLimit(lf.Events["E"], id, next) }},
		{"params", MaxParameterID, func(lf *LockFile, id int, next int64) {
			m := lf.APIs["read"]
			m.NextID = next
			clear(m.Params)
			if id != 0 {
				m.Params["p"] = Field{ID: id, Type: "Int"}
			}
		}},
		{"methods", codec.MaxAPIID, func(lf *LockFile, id int, next int64) {
			lf.NextAPIID = next
			clear(lf.APIs)
			if id != 0 {
				lf.APIs["read"] = methodWithID(id)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf := snapshotFixture()
			for _, id := range []int{tc.limit, 0} {
				tc.set(lf, id, int64(tc.limit)+1)
				if err := lf.Validate(); err != nil {
					t.Fatalf("maximum rejected: %v", err)
				}
				tc.set(lf, id, int64(tc.limit)+2)
				if lf.Validate() == nil {
					t.Fatal("invalid next accepted")
				}
			}
			// The first invalid ID is negative when narrowed to a 32-bit host int.
			tc.set(lf, int(int64(tc.limit)+1), int64(tc.limit)+1)
			if lf.Validate() == nil {
				t.Fatal("out-of-range identifier accepted")
			}
		})
	}
}

func setLimit(o *ModelLock, id int, next int64) {
	o.NextID = next
	clear(o.Fields)
	if id != 0 {
		o.Fields["v"] = Field{ID: id, Type: "Int"}
	}
}
