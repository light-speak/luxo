package jsonutil

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadRequiredFields(t *testing.T) {
	n := int64(7)
	if err := ReadRequiredField(nil, &n, ParseInt64); err == nil || err.Error() != "missing required field" || n != 7 {
		t.Fatalf("missing required token: %d, %v", n, err)
	}
	if err := ReadRequiredField([]byte("0"), &n, ParseInt64); err != nil || n != 0 {
		t.Fatalf("explicit zero: %d, %v", n, err)
	}
	var ptr *int64
	if err := ReadRequiredNullableField(nil, &ptr, ParseInt64); err == nil || err.Error() != "missing required field" || ptr != nil {
		t.Fatalf("missing required nullable token: %v, %v", ptr, err)
	}
	if err := ReadRequiredNullableField([]byte("null"), &ptr, ParseInt64); err != nil || ptr != nil {
		t.Fatalf("explicit null: %v, %v", ptr, err)
	}
	if err := ReadRequiredNullableField([]byte("0"), &ptr, ParseInt64); err != nil || ptr == nil || *ptr != 0 {
		t.Fatalf("nullable zero: %v, %v", ptr, err)
	}
	previous := ptr
	for _, raw := range [][]byte{nil, []byte("invalid")} {
		if err := ReadRequiredNullableField(raw, &ptr, ParseInt64); err == nil || ptr != previous {
			t.Fatalf("failed read changed the previous value for %q: %v, %v", raw, ptr, err)
		}
	}
	if err := ReadRequiredNullableField([]byte("null"), &ptr, ParseInt64); err != nil || ptr != nil {
		t.Fatalf("explicit null retained the previous value: %v, %v", ptr, err)
	}
}

func TestReadFieldsPublishOnlyParsedTokens(t *testing.T) {
	value := int64(42)
	if err := ReadField(nil, &value, ParseInt64); err != nil || value != 42 {
		t.Fatalf("missing field: %d, %v", value, err)
	}
	if err := ReadField([]byte("invalid"), &value, ParseInt64); err == nil || value != 42 {
		t.Fatalf("malformed field: %d, %v", value, err)
	}
	if err := ReadField([]byte("17"), &value, ParseInt64); err != nil || value != 17 {
		t.Fatalf("valid field: %d, %v", value, err)
	}
	var optional *int64
	for _, raw := range [][]byte{nil, []byte("null")} {
		if err := ReadOptionalField(raw, &optional, ParseInt64); err != nil || optional != nil {
			t.Fatalf("absent optional field: %v, %v", optional, err)
		}
	}
	if err := ReadOptionalField([]byte("19"), &optional, ParseInt64); err != nil || optional == nil || *optional != 19 {
		t.Fatalf("valid optional field: %v, %v", optional, err)
	}
	if err := ReadOptionalField([]byte("invalid"), &optional, ParseInt64); err == nil || *optional != 19 {
		t.Fatalf("malformed optional field: %v, %v", optional, err)
	}
	if err := ReadOptionalField(nil, &optional, ParseInt64); err != nil || optional == nil || *optional != 19 {
		t.Fatalf("missing optional token changed the previous value: %v, %v", optional, err)
	}
	if err := ReadOptionalField([]byte("null"), &optional, ParseInt64); err != nil || optional != nil {
		t.Fatalf("optional null retained the previous value: %v, %v", optional, err)
	}
}

func TestParseArrayBoundedPreservesTokenAndLimitErrors(t *testing.T) {
	values, err := ParseArrayBounded([]byte("[1,2]"), 2, ParseInt64)
	if err != nil || !slices.Equal(values, []int64{1, 2}) {
		t.Fatalf("valid list: %v, %v", values, err)
	}
	values, err = ParseArrayBounded([]byte("[]"), 0, ParseInt64)
	if err != nil || values == nil || len(values) != 0 {
		t.Fatalf("empty list: %v, %v", values, err)
	}
	values, err = ParseArrayBounded([]byte("[1,2]"), 1, ParseInt64)
	if err == nil || err.Error() != "array size exceeds limit 1" || values != nil {
		t.Fatalf("oversized list: %v, %v", values, err)
	}
	values, err = ParseArrayBounded([]byte("[1,!]"), 1, ParseInt64)
	if err == nil || strings.Contains(err.Error(), "exceeds limit") || values != nil {
		t.Fatalf("malformed list: %v, %v", values, err)
	}
}

func TestParseBoolArrayLimit(t *testing.T) {
	for _, raw := range []string{" []\n", "[true]", "[false, true,\tfalse]", "[true,]", "[tru]", "[true false]",
		"null", "[null]", "[1]", "[\"false\"]", "[[]]", "[{}]", "[false]0", "[true, false, \x00]",
		"[true,[", `[true,{"x":}]`, `[true,{"nested":[true,]}]`} {
		for _, limit := range []int{0, 1, 3} {
			checkBoolArrayLimit(t, []byte(raw), limit)
		}
	}
}

func checkBoolArrayLimit(t *testing.T, raw []byte, limit int) {
	t.Helper()
	got, err := ParseBoolArrayLimit(raw, limit)
	want, referenceErr := ParseArrayBounded(raw, limit, ParseBool)
	if (err == nil) != (referenceErr == nil) || (err != nil && err.Error() != referenceErr.Error()) ||
		(got == nil) != (want == nil) || !slices.Equal(got, want) {
		t.Fatalf("%q at %d: got %v, %v; want %v, %v", raw, limit, got, err, want, referenceErr)
	}
}

func TestParseFloat64ArrayLimit(t *testing.T) {
	value, err := ParseFloat64ArrayLimit([]byte(`[1.5,-0,5e-324,1.7976931348623157e308,0e-9999]`), 5)
	if err != nil || len(value) != 5 || value[0] != 1.5 || !math.Signbit(value[1]) || value[2] != math.SmallestNonzeroFloat64 || value[3] != math.MaxFloat64 || value[4] != 0 {
		t.Fatalf("Float array = %v, %v", value, err)
	}
	if value, err := ParseFloat64ArrayLimit([]byte(`[]`), 0); err != nil || value == nil || len(value) != 0 {
		t.Fatalf("empty = %v, %v", value, err)
	}
	for _, raw := range []string{`null`, `true`, `[null]`, `["NaN"]`, `["1"]`, `[1e999]`, `[1e-999]`, `[1,2,3]`, `[1,]`, `[`, `[1`, `[1e]`, `[01]`, `[]true`} {
		if value, err := ParseFloat64ArrayLimit([]byte(raw), 2); err == nil || value != nil {
			t.Errorf("invalid %s = %v, %v", raw, value, err)
		}
	}
}

func TestParseRawArray(t *testing.T) {
	input := []byte(" \n[null, 123456789012345678901234567890, {\"n\":0.123456789012345678901}, \"\\u6771京\"] \t")
	want := []string{"null", "123456789012345678901234567890", `{"n":0.123456789012345678901}`, `"\u6771京"`}
	values, err := ParseRawArray(input, 4)
	if err != nil || len(values) != len(want) {
		t.Fatalf("raw array: %v", err)
	}
	for range 3 {
		if _, err := ParseRawArray([]byte(`["overwrite"]`), 1); err != nil {
			t.Fatal(err)
		}
	}
	for i := range values {
		if string(values[i]) != want[i] {
			t.Fatalf("raw token changed at %d: %q", i, values[i])
		}
	}
	if values, err := ParseRawArray([]byte("[]"), 0); err != nil || values == nil || len(values) != 0 {
		t.Fatalf("empty raw array: %v / %v", values, err)
	}
	for _, raw := range []string{"", "null", "{}", "[", "[1,]", "[]true", `["\uD800"]`, "[0,1]"} {
		if values, err := ParseRawArray([]byte(raw), 1); err == nil || values != nil {
			t.Errorf("invalid or oversized raw array accepted: %q", raw)
		}
	}
}

func TestParseBase64(t *testing.T) {
	for _, raw := range []string{`"AQI="`, `"\u0041QI="`, " \n\"AQI=\"\t", `"A\r\nQI="`} {
		input := []byte(raw)
		value, err := ParseBase64(input)
		clear(input)
		if err != nil || !bytes.Equal(value, []byte{1, 2}) {
			t.Errorf("%s: %x / %v", raw, value, err)
		}
	}
	if value, err := ParseBase64([]byte(`""`)); err != nil || value == nil || len(value) != 0 {
		t.Fatalf("empty bytes: %x / %v", value, err)
	}
	for _, raw := range []string{"", "null", "[]", "[1,2]", `"@@@"`, `"AQI="true`, `"\uD800"`, "\"\xff\"", "\"A\nQI=\"", `"a"b"`} {
		if value, err := ParseBase64([]byte(raw)); err == nil || value != nil {
			t.Errorf("accepted invalid bytes: %s / %x", raw, value)
		}
	}
}

func TestParseValidatedBase64(t *testing.T) {
	for _, test := range []struct {
		raw    string
		space  int
		reused bool
	}{
		{`"AQI="`, 2, false},
		{`"AQI="`, 3, true},
		{`"\u0041QI="`, 3, true},
		{`"A\r\nQI="`, 3, true},
		{`"AQJ="`, 48, true},
	} {
		raw := []byte(test.raw)
		buf := make([]byte, test.space)
		got, err := ParseValidatedBase64(raw, buf[:0])
		if err != nil || !bytes.Equal(got, []byte{1, 2}) || string(raw) != test.raw ||
			(&got[0] == &buf[0]) != test.reused || cap(got) != 3 {
			t.Errorf("%s, scratch %d: got %x (cap %d), err %v", test.raw, test.space, got, cap(got), err)
		}
	}
	var buf [48]byte
	for _, size := range []int{47, 48, 49, 128} {
		want := bytes.Repeat([]byte{0xf1}, size)
		raw := []byte(`"` + base64.StdEncoding.EncodeToString(want) + `"`)
		got, err := ParseValidatedBase64(raw, buf[:])
		if err != nil || !bytes.Equal(got, want) || (&got[0] == &buf[0]) != (size <= len(buf)) {
			t.Fatalf("%d bytes: got %x, err %v", size, got, err)
		}
	}
	for _, raw := range []string{`""`, `"\r\n"`} {
		got, err := ParseValidatedBase64([]byte(raw), nil)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("%s: got %#v, err %v", raw, got, err)
		}
	}
	for raw, want := range map[string]error{`null`: errExpectedBase64, `"AQIDAA?="`: base64.CorruptInputError(6)} {
		if got, err := ParseValidatedBase64([]byte(raw), buf[:]); err != want || got != nil {
			t.Fatalf("%s: got %x, err %v, want %v", raw, got, err, want)
		}
	}
}

func TestParseBase64PaddedQuantumBoundary(t *testing.T) {
	for size := 0; size <= 52; size++ {
		want := bytes.Repeat([]byte{0xb7}, size)
		text := base64.StdEncoding.EncodeToString(want)
		raw := []byte(" \t\"" + text + "\"\r\n")
		got, err := ParseBase64(raw)
		clear(raw)
		if err != nil || got == nil || !bytes.Equal(got, want) ||
			cap(got) != base64.StdEncoding.DecodedLen(len(text)) {
			t.Fatalf("%d bytes: decoded %x with capacity %d, error %v", size, got, cap(got), err)
		}
	}

	for _, text := range []string{"AB==", "AQJ="} {
		want, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseBase64([]byte("\"" + text + "\""))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("padding bits %q decoded as %x, error %v, want %x", text, got, err, want)
		}
	}
	for _, text := range []string{
		"\r\n\r\n", "AQI=\n", "AQI=\r\n", "AQI=\r\n\r", "AQI=\r\n\r\n",
		"AA\nA", "AA\t=", "AA\"=", "AQI=\xff",
	} {
		value, err := ParseBase64([]byte("\"" + text + "\""))
		if value != nil || err != errExpectedBase64 {
			t.Errorf("invalid JSON string %q decoded as %x, error %v", text, value, err)
		}
	}
	for _, text := range []string{"A", "AA?=", "AA==AA==", "caf\u00e9"} {
		_, want := base64.StdEncoding.DecodeString(text)
		value, err := ParseBase64([]byte("\"" + text + "\""))
		if want == nil || value != nil || err != want {
			t.Errorf("invalid Base64 string %q decoded as %x, error %v, want %v", text, value, err, want)
		}
	}
}

func TestParseBase64Array(t *testing.T) {
	input := []byte(`["AQI=","\u0041QI=","", "AQI="]`)
	values, err := ParseBase64Array(input, 4)
	clear(input)
	if err != nil || len(values) != 4 || !bytes.Equal(values[0], []byte{1, 2}) || !bytes.Equal(values[1], values[0]) || len(values[2]) != 0 {
		t.Fatalf("base64 array: %x / %v", values, err)
	}
	values[0][0] = 3
	if values[1][0] != 1 || values[3][0] != 1 {
		t.Fatal("base64 values share mutable storage")
	}
	if values, err := ParseBase64Array([]byte("[]"), 0); err != nil || values == nil || len(values) != 0 {
		t.Fatalf("empty base64 array: %x / %v", values, err)
	}
	for _, raw := range []string{"[", "[null]", `[[1]]`, `["AQI=","AQI="]`, `["AQI=","@@@"]`, `["AQI=","\uD800"]`} {
		if values, err := ParseBase64Array([]byte(raw), 1); err == nil || values != nil {
			t.Errorf("accepted invalid base64 array: %s / %x", raw, values)
		}
	}
}

func TestParseBase64ArrayTokenBoundaries(t *testing.T) {
	input := []byte(" \r\n[\t\"AQI=\" , \"A\\r\\nQI=\" , \"\\u0041QI=\" , \"AB==\" , \"\"\n]  ")
	values, err := ParseBase64Array(input, 5)
	clear(input)
	if err != nil || len(values) != 5 {
		t.Fatalf("array with whitespace and escaped tokens: %v, %v", values, err)
	}
	for i, text := range []string{"AQI=", "A\r\nQI=", "AQI=", "AB==", ""} {
		want, err := base64.StdEncoding.DecodeString(text)
		got := values[i]
		if err != nil || got == nil || !bytes.Equal(got, want) || cap(got) != base64.StdEncoding.DecodedLen(len(text)) {
			t.Fatalf("item %d: decoded %x with capacity %d, want %x, error %v", i, got, cap(got), want, err)
		}
	}
	spare := append(values[0], 0xff)
	spare[0] = 0xff
	if !bytes.Equal(values[1], []byte{1, 2}) || !bytes.Equal(values[2], []byte{1, 2}) {
		t.Fatal("array items share writable storage")
	}
}

func TestParseBase64ArrayTokenErrors(t *testing.T) {
	for _, test := range []struct {
		raw   string
		limit int
		want  error
	}{
		{`[null]`, 1, errExpectedBase64},
		{`["AQI=", "AA?="]`, 2, base64.CorruptInputError(2)},
		{`["AQI=", "AA?="]`, 1, errArrayLimit},
		{`["AQI=", "\uD800"]`, 1, nil},
		{"[\"A\nQI=\"]", 1, nil},
		{`["AQI="] true`, 1, errTrailingArray},
	} {
		values, err := ParseBase64Array([]byte(test.raw), test.limit)
		var syntax *jsontext.SyntacticError
		if values != nil || err == nil || test.want != nil && err != test.want ||
			test.want == nil && !errors.As(err, &syntax) {
			t.Errorf("%q, limit %d: got %x / %v, want %v", test.raw, test.limit, values, err, test.want)
		}
	}
}

func TestParseRawArrayBorrowsOnlyInput(t *testing.T) {
	input := []byte(`[0, {"name":"` + strings.Repeat("東京", 12000) + `"}, 9223372036854775807]`)
	original := bytes.Clone(input)
	values, err := ParseRawArray(input, 3)
	if err != nil || len(values) != 3 || !bytes.Equal(input, original) {
		t.Fatalf("raw array changed input or failed: %v", err)
	}
	input[1] = '9'
	if string(values[0]) != "9" {
		t.Fatal("raw value did not borrow the caller's input")
	}
	for range 3 {
		_, _ = ParseRawArray(bytes.Repeat([]byte{' '}, len(input)), 3)
	}
	if string(values[2]) != "9223372036854775807" || !bytes.Equal(values[1], original[4:len(original)-22]) {
		t.Fatal("raw values borrowed the reusable reader buffer")
	}
}

func FuzzRawJSONArray(f *testing.F) {
	for _, raw := range []string{`[]`, `[null,true,-0]`, `[123456789012345678901234567890]`,
		`[{"n":0.12345678901234567890},"\u6771京"]`, `["\uD800"]`, `[1,]`, `[]true`,
		"[\"\xff\"]", `[{"a":1,"a":2}]`} {
		f.Add([]byte(raw), uint8(5))
	}
	f.Fuzz(func(t *testing.T, raw []byte, size uint8) {
		if len(raw) > 65536 {
			return
		}
		original := bytes.Clone(raw)
		limit := int(size)
		var want []json.RawMessage
		valid := ValidUTF8JSON(raw) && json.Unmarshal(raw, &want) == nil && want != nil && len(want) <= limit
		got, err := ParseRawArray(raw, limit)
		if !bytes.Equal(raw, original) || (err == nil) != valid || (!valid && got != nil) {
			t.Fatalf("raw array acceptance or ownership mismatch: %q / %v", raw, err)
		}
		if valid && !slices.EqualFunc(got, want, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			t.Fatalf("raw tokens changed: %q / %q", got, want)
		}
	})
}

func TestParseStringArrayLimit(t *testing.T) {
	for _, item := range []struct {
		raw   string
		limit int
		valid bool
	}{
		{"[]", 0, true}, {`["a"]`, 0, false}, {`["a"]`, 1, true},
		{`["a","b"]`, 1, false}, {`["a","\u6771京"]`, 2, true},
		{`["\uD800"]`, 1, false}, {`[null]`, 1, false}, {`["a"]true`, 1, false},
	} {
		values, err := ParseStringArrayLimit([]byte(item.raw), item.limit)
		if (err == nil) != item.valid || (!item.valid && values != nil) {
			t.Errorf("%s limit=%d: %v / %v", item.raw, item.limit, values, err)
		}
		if item.valid {
			want, err := ParseStringArray([]byte(item.raw))
			if err != nil || !slices.Equal(values, want) {
				t.Fatalf("bounded parser changed strings: %v / %v", values, want)
			}
		}
	}
}

func TestParseNamedStringArrayLimit(t *testing.T) {
	type state string
	for _, tc := range []struct {
		raw   string
		limit int
		valid bool
	}{
		{`[]`, 0, true}, {`["OPEN","\u0043LOSED"]`, 2, true},
		{`["OPEN"]`, 0, false}, {`["OPEN","CLOSED"]`, 1, false},
		{`["OPEN",null]`, 2, false}, {`["\uD800"]`, 2, false},
	} {
		got, err := ParseStringValuesLimit[state]([]byte(tc.raw), tc.limit)
		if (err == nil) != tc.valid || (!tc.valid && got != nil) {
			t.Fatalf("%s limit=%d: %v / %v", tc.raw, tc.limit, got, err)
		}
		if tc.valid && tc.limit == 2 && (len(got) != 2 || got[0] != "OPEN" || got[1] != "CLOSED") {
			t.Fatal(got)
		}
	}
}

func TestParseInt64(t *testing.T) {
	for raw, want := range map[string]int64{
		"0": 0, "-0": 0, "42": 42, " \t\r\n-42 \n": -42,
		"9223372036854775807": math.MaxInt64, "-9223372036854775808": math.MinInt64,
	} {
		if got, err := ParseInt64([]byte(raw)); err != nil || got != want {
			t.Errorf("%q: got %d / %v, want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", " ", "-", "+1", "00", "-01", "1.0", "1e0", "0x1", "1_0", "1 2", "1\u00a0",
		"null", "true", `"1"`, "[]", "{}", "9223372036854775808", "-9223372036854775809", "\xff"} {
		if _, err := ParseInt64([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestParseInt64OnlyTrimsJSONWhitespace(t *testing.T) {
	for char := byte(0); char <= ' '; char++ {
		valid := char == ' ' || char == '\t' || char == '\r' || char == '\n'
		for _, raw := range [][]byte{{char, '4', '2'}, {'4', '2', char}, {char, '4', '2', char}} {
			got, err := ParseInt64(raw)
			if (err == nil) != valid || (valid && got != 42) {
				t.Errorf("boundary %q: %d / %v, valid=%t", raw, got, err, valid)
			}
		}
		if _, err := ParseInt64([]byte{'4', char, '2'}); err == nil {
			t.Errorf("accepted embedded control character %x", char)
		}
	}
	for _, raw := range []string{"\u008542", "42\u0085", "\u00a042", "42\u00a0", "\u202842", "42\u2029"} {
		if _, err := ParseInt64([]byte(raw)); err == nil {
			t.Errorf("accepted non-JSON whitespace %q", raw)
		}
	}
}

func TestParseBool(t *testing.T) {
	for raw, want := range map[string]bool{"true": true, "false": false, " \tfalse\r\n": false} {
		if got, err := ParseBool([]byte(raw)); err != nil || got != want {
			t.Errorf("%q: got %t / %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", " \t\r\n", "null", "0", "1", `"true"`, "TRUE", "true false", "[true]", "{}", "true\u00a0"} {
		if _, err := ParseBool([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestParseBoolTokenEdges(t *testing.T) {
	for _, token := range []string{"true", "false"} {
		for i := range 256 {
			edge := string([]byte{byte(i)})
			space := strings.IndexByte(" \t\r\n", byte(i)) >= 0
			for _, raw := range []string{edge + token, token + edge, edge + token + edge} {
				got, err := ParseBool([]byte(raw))
				if !space {
					if !errors.Is(err, errExpectedBoolean) {
						t.Fatalf("ParseBool(%q) error = %v, want invalid boolean", raw, err)
					}
					continue
				}
				if err != nil || got != (token == "true") {
					t.Fatalf("ParseBool(%q) = %v, %v", raw, got, err)
				}
			}
		}
	}
}

func TestParseString(t *testing.T) {
	for _, want := range []string{"", "plain", "東京", "\ufffd", "\U0001f642", "\x00\b\f\n\r\t\\\"/", strings.Repeat("東京", 12000)} {
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(append([]byte(" \t\n"), raw...), '\r', ' ')
		got, err := ParseString(raw)
		clear(raw)
		if err != nil || got != want {
			t.Errorf("text was rejected or aliased input: len=%d err=%v", len(want), err)
		}
	}
	for raw, want := range map[string]string{`"\ud83d\ude42"`: "\U0001f642", `"\u0041\/\u0000"`: "A/\x00",
		`"` + strings.Repeat(`\u0041`, 200) + `"`: strings.Repeat("A", 200)} {
		if got, err := ParseString([]byte(raw)); err != nil || got != want {
			t.Errorf("escaped text rejected: %q / %v", got, err)
		}
	}
	for _, raw := range []string{"", `"`, "null", "1", "false", "[]", `"a" "b"`, `"a"junk"`, `"\uD800"`,
		`"\uDC00"`, `"\uD800x"`, `"\x41"`, `"\q"`, "\"a\nb\"", "\"\xff\"", "\u00a0\"a\""} {
		if got, err := ParseString([]byte(raw)); err == nil || got != "" {
			t.Errorf("accepted or returned partial text for %q: %q / %v", raw, got, err)
		}
	}
}

func TestParseArray(t *testing.T) {
	for raw, want := range map[string][]int64{"[]": {}, " \t[1,-2,9223372036854775807]\n": {1, -2, math.MaxInt64}} {
		got, err := ParseArray([]byte(raw), ParseInt64)
		if err != nil || got == nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v / %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "null", "1", "{}", "[", "[1", "[1,]", "[1 2]", "[null]", "[1,null]", "[1,1.5]", "[1,{}]", "[]true", "[] []"} {
		if got, err := ParseArray([]byte(raw), ParseInt64); err == nil || got != nil {
			t.Errorf("accepted or returned partial array for %q: %v / %v", raw, got, err)
		}
	}
	raw := []byte(`["first","\ud83d\ude42","` + strings.Repeat("東京", 128) + `"]`)
	got, err := ParseArray(raw, ParseString)
	clear(raw)
	if err != nil || !slices.Equal(got, []string{"first", "\U0001f642", strings.Repeat("東京", 128)}) {
		t.Fatalf("array lost ownership or reused a reader value: %v / %v", got, err)
	}
}

func TestTypedScalarArrays(t *testing.T) {
	for _, raw := range []string{"", "null", "true", "[", "[null]", "[1,]", "[1,null]", "[{}]", "[[1]]", "[1.5]", "[1e0]", "[9223372036854775808]", "[]true"} {
		if got, err := ParseInt64Array([]byte(raw)); err == nil || got != nil {
			t.Errorf("accepted invalid integer array %q: %v / %v", raw, got, err)
		}
	}
	got, err := ParseInt64Array([]byte(`[-9223372036854775808,9223372036854775807,0]`))
	if err != nil || !slices.Equal(got, []int64{math.MinInt64, math.MaxInt64, 0}) {
		t.Fatal(got, err)
	}
	for _, raw := range []string{"[]", `["","one","\ud83d\ude42"]`, "[" + strings.Repeat(`"東京",`, 127) + `"東京"]`, `["` + strings.Repeat("x", 300) + `"]`} {
		data := []byte(raw)
		var want []string
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		got, err := ParseStringArray(data)
		clear(data)
		if err != nil || got == nil || !slices.Equal(got, want) {
			t.Fatalf("lost string array ownership for %q: %q / %v", raw, got, err)
		}
	}
	for _, raw := range []string{"[null]", `["ok",1]`, `["\uD800"]`, `["\uDC00"]`, "[\"\xff\"]"} {
		if got, err := ParseStringArray([]byte(raw)); err == nil || got != nil {
			t.Errorf("accepted invalid string array %q: %v / %v", raw, got, err)
		}
	}
}

func TestParseDateTime(t *testing.T) {
	for _, value := range []string{"1969-12-31T23:59:59.999Z", "2026-09-17T12:34:56+09:00"} {
		raw := []byte(`"` + value + `"`)
		want, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseDateTime(raw)
		clear(raw)
		if err != nil || !got.Equal(want) {
			t.Fatal(got, err)
		}
	}
	for _, raw := range []string{"null", "1", `"bad"`, `"2026-99-17T12:34:56Z"`, `"\uD800"`, `"2026-09-17T12:34:56Z" false`} {
		if _, err := ParseDateTime([]byte(raw)); err == nil {
			t.Errorf("accepted invalid date %q", raw)
		}
	}
}

func TestStringArraySharedStorageRetainsOwnership(t *testing.T) {
	for _, source := range []string{
		`["prefix東京","東京","\u6771\u4eac","","東京"]`,
		`["` + strings.Repeat("x", 256) + `","` + strings.Repeat("x", 256) + `","last"]`,
		`["first",` + strings.Repeat(`"東京","different",`, 128) + `"first"]`,
	} {
		raw := []byte(source)
		var want []string
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		got, err := ParseStringArray(raw)
		clear(raw)
		for range 20 {
			if _, err := ParseStringArray([]byte(`["overwrite","\u0041"]`)); err != nil {
				t.Fatal(err)
			}
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("array lost ownership: %q / %v", got, err)
		}
	}
}

func TestStaticScalarAllocation(t *testing.T) {
	integer, boolean := []byte("9223372036854775807"), []byte("true")
	if count := testing.AllocsPerRun(1000, func() {
		i, err := ParseInt64(integer)
		if err != nil || i != math.MaxInt64 {
			t.Fatal(i, err)
		}
		b, err := ParseBool(boolean)
		if err != nil || !b {
			t.Fatal(b, err)
		}
	}); count != 0 {
		t.Fatalf("static scalar reads allocated %v times", count)
	}
}

func FuzzParseValidatedBase64(f *testing.F) {
	for _, raw := range []string{`"AQI="`, `"A\r\nQI="`, `"\u0041QI="`, `"AQJ="`, `""`, `"AQIDAA?="`, `null`, `[]`, `"` + strings.Repeat("YWFh", 17) + `"`} {
		f.Add([]byte(raw), uint8(48))
	}
	f.Fuzz(func(t *testing.T, raw []byte, capacity uint8) {
		if len(raw) > 65536 {
			return
		}
		token := bytes.Trim(raw, " \r\n\t")
		if !jsontext.Value(token).IsValid() {
			return
		}
		original := bytes.Clone(token)
		got, err := ParseValidatedBase64(token, make([]byte, 0, capacity))
		var want []byte
		accepted := token[0] == '"' && json.Unmarshal(token, &want) == nil
		if !bytes.Equal(token, original) || (err == nil) != accepted || (got != nil) != accepted || accepted && !bytes.Equal(got, want) {
			t.Fatalf("%q, scratch %d: got %x / %v, want %x (accepted=%t)", original, capacity, got, err, want, accepted)
		}
	})
}

func FuzzStaticJSONScalars(f *testing.F) {
	for _, raw := range []string{"null", "-0", "9223372036854775807", "9223372036854775808", "-01", "1e0", "true", `"\ud83d\ude42"`, `"\uD800"`, `"\xff"`, `""`} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 65536 {
			return
		}
		valid := ValidUTF8JSON(raw) && !bytes.Equal(bytes.Trim(raw, " \t\r\n"), []byte("null"))
		compareStaticScalar(t, raw, valid, ParseInt64)
		compareStaticScalar(t, raw, valid, ParseBool)
		compareStaticScalar(t, raw, valid, ParseString)
	})
}

func compareStaticScalar[T comparable](t *testing.T, raw []byte, valid bool, parse func([]byte) (T, error)) {
	t.Helper()
	var want T
	accepted := valid && json.Unmarshal(raw, &want) == nil
	got, err := parse(raw)
	if (err == nil) != accepted || (accepted && got != want) {
		t.Fatalf("scalar %q: got %v / %v, want %v (accepted=%t)", raw, got, err, want, accepted)
	}
}

func FuzzStaticJSONArray(f *testing.F) {
	f.Add([]byte("[ true, false ]"))
	f.Add([]byte("[false,null,true]"))
	f.Add([]byte("[true,]"))
	for _, raw := range []string{`[]`, `["a","b"]`, `[null]`, `["\uD800"]`, `[]true`, `[["a"]]`, `["",null]`,
		`["prefix東京","東京","\u6771\u4eac","","東京"]`, `["a","a","\uD800"]`} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 65536 {
			return
		}
		got, err := ParseArray(raw, ParseString)
		packed, packedErr := ParseStringArray(raw)
		if (err == nil) != (packedErr == nil) || !slices.Equal(got, packed) {
			t.Fatalf("string array readers disagree: %q", raw)
		}
		limit := len(raw) % 17
		checkBoolArrayLimit(t, raw, limit)
		bounded, boundedErr := ParseStringArrayLimit(raw, limit)
		validBounded := err == nil && len(got) <= limit
		if (boundedErr == nil) != validBounded || (validBounded && !slices.Equal(bounded, got)) || (!validBounded && bounded != nil) {
			t.Fatalf("bounded string array disagrees: %q limit=%d: %v", raw, limit, boundedErr)
		}
		var values []json.RawMessage
		accepted := ValidUTF8JSON(raw) && json.Unmarshal(raw, &values) == nil && values != nil
		var want []string
		for _, value := range values {
			var s string
			if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &s) != nil {
				accepted = false
			}
			want = append(want, s)
		}
		if (err == nil) != accepted || (accepted && !slices.Equal(got, want)) {
			t.Fatalf("array %q: got %q / %v, want %q (accepted=%t)", raw, got, err, want, accepted)
		}
		integers, intErr := ParseArray(raw, ParseInt64)
		typed, typedErr := ParseInt64Array(raw)
		if (intErr == nil) != (typedErr == nil) || !slices.Equal(integers, typed) {
			t.Fatalf("integer array readers disagree: %q", raw)
		}
	})
}
