package jsonutil

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestVisitUniqueObject(t *testing.T) {
	for _, raw := range []string{`{"id":1,"id":2}`, `{"id":1,"\u0069d":2}`, `{"nested":{"id":1,"id":2}}`} {
		if err := VisitUniqueObject([]byte(raw), func(_, _ []byte) error { return nil }); err == nil {
			t.Errorf("accepted duplicate fields: %s", raw)
		}
	}
	var got string
	if err := VisitUniqueObject([]byte(`{"id":9007199254740993}`), func(_, value []byte) error { got = string(value); return nil }); err != nil || got != "9007199254740993" {
		t.Fatalf("valid unique object: %s %v", got, err)
	}
	if err := VisitUniqueObject([]byte(`{}`), nil); err == nil {
		t.Fatal("nil visitor accepted")
	}
}

func TestVisitValidatedObject(t *testing.T) {
	for _, raw := range []string{
		" \t {\r\n } ",
		` { "plain":false, "\u0069d":3.14e-9, "list":[{},["b]",{}]], "id":null, "text":"{\"quoted\": \\" } `,
		`{"object":{"key":"}}", "items":[1,2]},"nested":[ [ 1 ], [ null ] ],"𐐷":true}`,
	} {
		var strict, fast [][2]string
		for _, mode := range []struct {
			visit func([]byte, func([]byte, []byte) error) error
			dst   *[][2]string
		}{{VisitObject, &strict}, {VisitValidatedObject, &fast}} {
			if err := mode.visit([]byte(raw), func(name, value []byte) error {
				*mode.dst = append(*mode.dst, [2]string{string(name), string(value)})
				return nil
			}); err != nil {
				t.Fatal(raw, err)
			}
		}
		if len(fast) != len(strict) {
			t.Fatalf("fields differ: %q, %q", fast, strict)
		}
		for i := range fast {
			if fast[i] != strict[i] {
				t.Fatalf("field %d: got %q, want %q", i, fast[i], strict[i])
			}
		}
	}
	if err := VisitValidatedObject([]byte(`[]`), func(_, _ []byte) error { return nil }); !errors.Is(err, errExpectedObject) {
		t.Fatal(err)
	}
}

func TestVisitValidatedObjectRejectsMissingBoundaries(t *testing.T) {
	noOp := func(_, _ []byte) error { return nil }
	for _, raw := range []string{
		`{1:2}`, `{"name}`, `{"name"}`, `{"name" 1}`, `{"name":}`,
		`{"name":"unterminated}`, `{"name":[1}`, `{"name":,}`,
		`{"name":1 "other":2}`, `{"name":1,}`, `{"\uDD00":1}`,
	} {
		if err := VisitValidatedObject([]byte(raw), noOp); err == nil {
			t.Errorf("missing boundary accepted: %q", raw)
		}
	}
	if err := VisitValidatedObject([]byte(`{}`), nil); !errors.Is(err, errNilObjectVisitor) {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	if err := VisitValidatedObject([]byte(`{"name":1,"other":2}`), func(_, _ []byte) error {
		return stop
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

func TestVisitObjectFields(t *testing.T) {
	raw := []byte(` { "id": "overridden", "\u0069d": 9223372036854775807, "data": {"n":123456789012345678901234567890}, "items": [] } `)
	var slots [3][]byte
	calls := 0
	err := VisitObject(raw, func(name, value []byte) error {
		calls++
		switch string(name) {
		case "id":
			slots[0] = value
		case "data":
			slots[1] = value
		case "items":
			slots[2] = value
		default:
			t.Fatalf("unexpected name: %q", name)
		}
		return nil
	})
	if err != nil || calls != 4 {
		t.Fatalf("collect fields: calls=%d err=%v", calls, err)
	}
	for i, want := range []string{"9223372036854775807", `{"n":123456789012345678901234567890}`, "[]"} {
		if string(slots[i]) != want {
			t.Fatalf("slot %d = %q, want %s", i, slots[i], want)
		}
	}
	// Values must refer to the immutable caller input, never pooled decoder data.
	for range 10 {
		if _, err := ParseObject([]byte(`{"key":"different content"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if string(slots[0]) != "9223372036854775807" {
		t.Fatal("pool reuse changed retained field")
	}
	index := bytes.Index(raw, slots[0])
	raw[index] = '8'
	if slots[0][0] != '8' {
		t.Fatal("field copied instead of borrowing caller input")
	}
}

func TestVisitObjectNames(t *testing.T) {
	long := strings.Repeat("x", 4096)
	for _, raw := range []string{`{}`, " \n{\t }\r ", `{"":null}`, `{"東京":1,"line\nkey":2,"` + long + `\u0061":3}`} {
		want, err := ParseObject([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string)
		if err := VisitObject([]byte(raw), func(name, value []byte) error {
			got[string(name)] = string(value)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("field count: %d != %d", len(got), len(want))
		}
		for name, value := range want {
			if got[name] != string(value) {
				t.Fatalf("field %q: %q != %q", name, got[name], value)
			}
		}
	}
}

func TestVisitObjectRejectsMalformed(t *testing.T) {
	for _, raw := range []string{
		"", "null", "[]", "true", "42", `"object"`, "{", `{"id"}`, `{"id":}`, `{"id":1,}`,
		`{"id":1} {}`, `{"id":1}garbage`, `{"id":01}`, `{"id":NaN}`,
		`{"\uD800":1}`, `{"id":"\uD800","id":42}`, `{"id":{"\uDFFF":1},"id":42}`,
		"{\"id\":\"\xff\",\"id\":42}", "{\"\xff\":1}",
	} {
		if err := VisitObject([]byte(raw), func(_, _ []byte) error { return nil }); err == nil {
			t.Errorf("accepted malformed object: %q", raw)
		}
	}
	if err := VisitObject([]byte(`{}`), nil); err == nil {
		t.Fatal("accepted nil visitor")
	}
}

func TestVisitObjectStopsOnVisitorError(t *testing.T) {
	want := errors.New("unknown field")
	calls := 0
	err := VisitObject([]byte(`{"unknown":1,"later":2}`), func(_, _ []byte) error {
		calls++
		return want
	})
	if !errors.Is(err, want) || calls != 1 {
		t.Fatalf("visitor error: %v, calls=%d", err, calls)
	}
}

func FuzzVisitObject(f *testing.F) {
	for _, raw := range []string{`{}`, `{"x":1,"\u0078":2}`, `{"key":{"n":12345678901234567890}}`, `{"x":"\uD800"}`, `{"a":[]}tail`} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		want, wantErr := ParseObject(raw)
		got := make(map[string][]byte)
		var members [][2]string
		err := VisitObject(raw, func(name, value []byte) error {
			got[string(name)] = bytes.Clone(value)
			members = append(members, [2]string{string(name), string(value)})
			return nil
		})
		if (err == nil) != (wantErr == nil) {
			t.Fatalf("parser disagreement: %q: %v / %v", raw, err, wantErr)
		}
		if err != nil {
			return
		}
		if len(got) != len(want) {
			t.Fatalf("different field count: %q", raw)
		}
		for name, value := range want {
			if !bytes.Equal(value, got[name]) {
				t.Fatalf("different final value for %q: %q", name, raw)
			}
		}
		index := 0
		if err := VisitValidatedObject(raw, func(name, value []byte) error {
			if index >= len(members) || members[index] != [2]string{string(name), string(value)} {
				t.Fatalf("different validated member at index %d: %q", index, raw)
			}
			index++
			return nil
		}); err != nil || index != len(members) {
			t.Fatalf("validated visitor consumed %d of %d members: %v", index, len(members), err)
		}
	})
}
