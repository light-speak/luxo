package lockfile

import (
	"bytes"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lux/codec"
)

func referenceLockJSON(lf *LockFile) ([]byte, error) {
	if err := lf.Validate(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(lf, json.Deterministic(true), jsontext.WithIndent("  "),
		jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func TestDirectLockEncoding(t *testing.T) {
	empty := New()
	empty.Types = map[string]*ModelLock{}
	empty.Enums = map[string][]string{}
	empty.RetiredParams = map[string]int64{}
	all := allLockEncodingFields()
	if err := all.Validate(); err != nil {
		t.Fatalf("all wire fields fixture is invalid: %v", err)
	}
	for _, tc := range []struct {
		name string
		lock *LockFile
	}{
		{"empty", New()},
		{"empty optional maps", empty},
		{"all wire fields", all},
		{"nil", nil},
		{"invalid contract", &LockFile{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertLockEncodingReference(t, tc.lock)
		})
	}
	// Repeat against the same maps, whose randomized iteration order must
	// never change any bytes. The API also exceeds the stack sort buffer.
	for range 10 {
		if got := assertLockEncodingReference(t, all); got == nil {
			t.Fatal("all wire fields fixture did not produce an encoded snapshot")
		}
	}
}

func TestDirectLockEncodingInvalidUTF8(t *testing.T) {
	bad := string([]byte{0xff, 0xe2, 0x80})
	for _, tc := range []struct {
		name string
		set  func(*LockFile)
	}{
		{"retired key", func(lf *LockFile) { lf.RetiredParams[bad] = 7 }},
		{"model key", func(lf *LockFile) { lf.Models[bad] = lf.Models["M"] }},
		{"object service", func(lf *LockFile) { lf.Models["M"].Service = "<先>" + bad }},
		{"field key", func(lf *LockFile) {
			lf.Models["M"].Fields[bad] = lf.Models["M"].Fields["v"]
			delete(lf.Models["M"].Fields, "v")
		}},
		{"type key and field type", func(lf *LockFile) {
			lf.Types[bad] = lf.Types["T"]
			lf.Models["M"].Fields["v"] = Field{ID: 1, Type: bad}
		}},
		{"result type and earlier enum key", func(lf *LockFile) {
			lf.Enums[bad] = []string{"OK"}
			lf.APIs["read"].Result = bad
		}},
		{"event key", func(lf *LockFile) { lf.Events[bad] = lf.Events["E"] }},
		{"enum key", func(lf *LockFile) { lf.Enums[bad] = []string{"OK"} }},
		{"enum value", func(lf *LockFile) { lf.Enums["State"] = []string{bad} }},
		{"API key", func(lf *LockFile) {
			lf.APIs[bad] = lf.APIs["read"]
			delete(lf.APIs, "read")
		}},
		{"API service", func(lf *LockFile) { lf.APIs["read"].Service = bad }},
		{"filter key", func(lf *LockFile) { lf.APIs["read"].Filters[bad] = []string{"eq"} }},
		{"filter operator", func(lf *LockFile) { lf.APIs["read"].Filters["v"] = []string{bad} }},
		{"sorter", func(lf *LockFile) { lf.APIs["read"].Sorters = []string{bad} }},
		{"field source", func(lf *LockFile) {
			lf.Models["M"].Fields["v"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Source: bad}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf := snapshotFixture()
			tc.set(lf)
			if err := lf.Validate(); err != nil {
				t.Fatalf("fixture reached contract validation instead of the JSON encoder: %v", err)
			}
			assertLockEncodingReference(t, lf)
		})
	}
}

func TestDirectLockEncodingText(t *testing.T) {
	var controls [32]byte
	for i := range controls {
		controls[i] = byte(i)
	}
	for _, value := range []string{
		"", "ordinaryASCII", string(controls[:]), "中文\U00020000", "ordinary\uFFFD", "<tag>", "&&<>",
		"with\u2028JS\u2029", "\u2028&\u2029", "\x00\"\x02&\n\\\t\r\x1f",
		"\xff", "a\xed\xa0\x80", "<&>\xe2\x80", "bad\xff<before\xff\u2028after",
	} {
		checkDirectLockText(t, value)
	}
}

func FuzzDirectLockText(f *testing.F) {
	for _, s := range []string{"", "<&>", "\n\t\x00\u2028\u2029", "中文\U00020000", "\xff", "a\xed\xa0\x80"} {
		f.Add(s)
	}
	f.Fuzz(checkDirectLockText)
}

func checkDirectLockText(t *testing.T, value string) {
	t.Helper()
	got, gotErr := appendLockJSONString([]byte("prefix:"), value)
	want, wantErr := json.Marshal(value, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
	if (gotErr == nil) != (wantErr == nil) || gotErr == nil && !bytes.Equal(got, append([]byte("prefix:"), want...)) {
		t.Fatalf("encoding %q: got %q (%v), want %q (%v)", value, got, gotErr, want, wantErr)
	}
	if gotErr == nil && len(want) != len(value)+2+lockJSONEscapeSize(value) {
		t.Fatalf("escape size mismatch for %q", value)
	}
}

func assertLockEncodingReference(t *testing.T, lf *LockFile) []byte {
	t.Helper()
	want, wantErr := referenceLockJSON(lf)
	got, gotErr := lf.Encode()
	if wantErr != nil {
		if got != nil {
			t.Fatalf("encoded invalid input, got bytes=%q and error=%v, expected %v", got, gotErr, wantErr)
		}
		assertLockEncodingError(t, gotErr, wantErr)
		return nil
	}
	if gotErr != nil {
		t.Fatal(gotErr)
	}
	if len(got) != len(want) || !bytes.Equal(got, want) {
		index := 0
		for index < min(len(got), len(want)) && got[index] == want[index] {
			index++
		}
		t.Fatalf("different bytes at offset %d, got %q, want %q", index, got[max(0, index-20):min(index+50, len(got))], want[max(0, index-20):min(index+50, len(want))])
	}
	if hint := lockJSONSizeHint(lf); hint != min(len(got), maxLockJSONReservation) {
		t.Errorf("reserved %d bytes for a %d-byte lock", hint, len(got))
	}
	decoded, err := Decode(got)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := referenceLockJSON(decoded)
	if err != nil || !slices.Equal(roundTrip, got) {
		t.Fatalf("strict decode changed lock bytes: %v", err)
	}
	return got
}

func TestDirectLockEncodingWireSchema(t *testing.T) {
	assertLockSchema[LockFile](t, "Version int version", "NextAPIID int64 next_api_id",
		"RetiredParams map[string]int64 retired_params,omitempty", "embedded Catalog wire.Catalog")
	assertLockSchema[wire.Catalog](t, "Models map[string]*wire.Object models", "Types map[string]*wire.Object types,omitempty",
		"Events map[string]*wire.Object events,omitempty", "Enums map[string][]string enums,omitempty", "APIs map[string]*wire.Method apis")
	assertLockSchema[wire.Object](t, "Service string service,omitempty", "Kind string kind,omitempty",
		"NextID int64 next", "Fields map[string]wire.Field fields")
	assertLockSchema[wire.Method](t, "ID int id", "Service string service", "Access string access", "Mode string mode",
		"NextID int64 next", "Params map[string]wire.Field params", "Result string result",
		"Filters map[string][]string filters,omitempty", "Sorters []string sorters,omitempty")
	assertLockSchema[wire.Field](t, "ID int id", "Type string type", "embedded FieldOptions *wire.FieldOptions")
	assertLockSchema[wire.FieldOptions](t, "Missing wire.Missing missing,omitzero", "Source string source,omitempty",
		"Access wire.Access access,omitzero", "Role wire.Role role,omitzero")
	assertLockSchema[wire.Missing](t, "Default string default,omitempty", "Policy wire.Policy policy,omitzero")
	assertLockLabels[wire.Access](t)
	assertLockLabels[wire.Role](t)
	assertLockLabels[wire.Policy](t)
}

// A new label need not change the field types or appear in the fixtures.
// Compare every valid ordinal against the wire type's own JSON encoding.
func assertLockLabels[T interface {
	~uint8
	Valid() bool
	String() string
}](t *testing.T) {
	t.Helper()
	for i := range 256 {
		label := T(i)
		if !label.Valid() {
			continue
		}
		want, err := json.Marshal(label, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
		got, textErr := appendLockJSONString(nil, label.String())
		if err != nil || textErr != nil || !bytes.Equal(got, want) {
			t.Errorf("%T(%d) encodes as %s (%v), wire JSON is %s (%v)", label, i, got, textErr, want, err)
		}
	}
}

func assertLockSchema[T any](t *testing.T, want ...string) {
	t.Helper()
	typ := reflect.TypeFor[T]()
	var got []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || !f.IsExported() && !f.Anonymous {
			continue
		}
		if slices.Contains(strings.Split(tag, ",")[1:], "omitzero") {
			isZeroer := reflect.TypeFor[interface{ IsZero() bool }]()
			if f.Type.Implements(isZeroer) || reflect.PointerTo(f.Type).Implements(isZeroer) {
				t.Errorf("%s.%s defines IsZero for omitzero; review the direct encoder and its fixture", typ, f.Name)
			}
		}
		signature := strings.TrimSpace(f.Name + " " + f.Type.String() + " " + tag)
		if f.Anonymous {
			signature = "embedded " + signature
		}
		got = append(got, signature)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s schema changed; review the direct encoder and its fixture\n got: %q\nwant: %q", typ, got, want)
	}
	for _, marshaler := range [...]reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.MarshalerTo](),
		reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextAppender]()} {
		if reflect.PointerTo(typ).Implements(marshaler) {
			t.Errorf("%s implements %s; review the direct encoder and its fixture", typ, marshaler)
		}
	}
}

func TestDirectLockEncodingSortBufferBounds(t *testing.T) {
	for _, n := range []int{31, 32, 33} {
		lf := New()
		o := &ModelLock{Service: "boundary", NextID: int64(n + 1), Fields: make(map[string]Field, n)}
		lf.Models["Boundary"] = o
		for i := n; i > 0; i-- {
			o.Fields["field"+strconv.Itoa(i)] = Field{ID: i, Type: "Int"}
		}
		assertLockEncodingReference(t, lf)
	}
}

func TestDirectLockEncodingNumberBounds(t *testing.T) {
	lf := snapshotFixture()
	m := lf.APIs["read"]
	m.ID = codec.MaxAPIID
	m.NextID = MaxParameterID + 1
	m.Params["p"] = Field{ID: MaxParameterID, Type: "Int"}
	lf.NextAPIID = codec.MaxAPIID + 1
	lf.RetiredParams["gone"] = MaxParameterID + 1
	lf.Events["E"].Fields["v"] = Field{ID: codec.MaxEventFieldID, Type: "Int"}
	lf.Events["E"].NextID = codec.MaxEventFieldID + 1
	lf.Models["M"].Fields["v"] = Field{ID: codec.MaxSelectionFieldID, Type: "Int"}
	lf.Models["M"].NextID = codec.MaxSelectionFieldID + 1
	assertLockEncodingReference(t, lf)
}

func TestDirectLockEncodingRejectsInvalidUTF8WithoutPublishing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	lf := snapshotFixture()
	if err := lf.Save(path); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	lf.APIs["read"].Service = "<λ>\xff"
	_, wantErr := referenceLockJSON(lf)
	err = lf.Save(path)
	assertLockEncodingError(t, err, wantErr)

	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || !bytes.Equal(original, data) {
		t.Fatal("failing to encode a lock replaced the original")
	}
	assertOnlyLockDirectoryEntry(t, filepath.Dir(path))
}

func assertLockEncodingError(t *testing.T, got, want error) {
	t.Helper()
	if got == nil || want == nil || got.Error() != want.Error() {
		t.Fatalf("encoding error = %v, want %v", got, want)
	}
	var gotSyntax, wantSyntax *jsontext.SyntacticError
	if errors.As(want, &wantSyntax) {
		if !errors.As(got, &gotSyntax) || gotSyntax.ByteOffset != wantSyntax.ByteOffset ||
			gotSyntax.JSONPointer != wantSyntax.JSONPointer || !errors.Is(got, wantSyntax.Err) {
			t.Fatalf("encoding error details = %#v, want %#v", gotSyntax, wantSyntax)
		}
	}
}
