package jsonutil

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestValidUTF8JSON(t *testing.T) {
	for _, raw := range []string{"null", "-0", "1e99999", "[null,9223372036854775808]", `{"a":1,"a":2,"text":"精度"}`} {
		if !ValidUTF8JSON([]byte(raw)) {
			t.Errorf("rejected valid raw JSON %s", raw)
		}
	}
	shortTruncated := strings.Repeat("[", MaxJSONDepth+1) + strings.Repeat("]", MaxJSONDepth)
	for _, raw := range [][]byte{nil, []byte(""), []byte("{"), []byte("NaN"), []byte("true false"), {'"', 0xff, '"'}, []byte(shortTruncated)} {
		if ValidUTF8JSON(raw) {
			t.Errorf("accepted invalid raw JSON %q", raw)
		}
	}
}

func TestCloneJSONValueDepthAndOwnership(t *testing.T) {
	for _, depth := range []int{0, 127, 128, 129} {
		raw := []byte(strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth))
		got, err := CloneJSONValue(raw)
		if depth > 128 {
			if err == nil || got != nil {
				t.Fatalf("deep value returned: %q / %v", got, err)
			}
			continue
		}
		if err != nil || string(got) != string(raw) {
			t.Fatalf("depth %d: %q / %v", depth, got, err)
		}
		raw[depth] = '1'
		if got[depth] != '0' {
			t.Fatal("JSON input retained borrowed source")
		}
	}
}

func TestJSONDepthAfterWidePrefix(t *testing.T) {
	prefix := strings.Repeat("{},", 128)
	for _, depth := range []int{0, 127, 128, 129} {
		raw := "[" + prefix + strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth) + "]"
		if got := ValidUTF8JSON([]byte(raw)); got != (depth <= 127) {
			t.Fatalf("depth %d after wide prefix: %t", depth, got)
		}
	}
}

func TestCanonicalJSONUnicode(t *testing.T) {
	data, err := os.ReadFile("../codec/testdata/protocol-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		JSONUnicodeCases []struct {
			Name, Raw string
			Valid     bool
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.JSONUnicodeCases) == 0 {
		t.Fatal("missing canonical Unicode cases")
	}
	for _, item := range fixture.JSONUnicodeCases {
		t.Run(item.Name, func(t *testing.T) {
			raw := []byte(item.Raw)
			if got := ValidUTF8JSON(raw); got != item.Valid {
				t.Errorf("valid=%t, want %t for %s", got, item.Valid, item.Raw)
			}
			if string(raw) != item.Raw {
				t.Fatal("validation mutated the original JSON")
			}
		})
	}
}

func TestCanonicalJSONNumberConversions(t *testing.T) {
	data, err := os.ReadFile("../codec/testdata/protocol-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		JSONNumberConversions []struct {
			Token              string
			Int64, Float64Bits *string
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.JSONNumberConversions) == 0 {
		t.Fatal("missing canonical JSON number conversions")
	}
	for _, item := range fixture.JSONNumberConversions {
		t.Run(item.Token, func(t *testing.T) {
			raw := []byte(item.Token)
			if !json.Valid(raw) {
				t.Fatal("conversion fixture must contain valid JSON")
			}
			integer, intErr := ParseInt64(raw)
			if item.Int64 == nil {
				if intErr == nil {
					t.Fatal("accepted non-Int64 token")
				}
			} else if intErr != nil || strconv.FormatInt(integer, 10) != *item.Int64 {
				t.Fatalf("integer = %d, error = %v", integer, intErr)
			}
			value, floatErr := ParseFloat64(raw)
			if item.Float64Bits == nil {
				if floatErr == nil {
					t.Fatal("accepted out-of-range Float token")
				}
			} else if floatErr != nil || fmt.Sprintf("%016x", math.Float64bits(value)) != *item.Float64Bits {
				t.Fatalf("Float bits = %016x, error = %v", math.Float64bits(value), floatErr)
			}
		})
	}
}

func TestParseFloat64TextMatchesBytes(t *testing.T) {
	for _, input := range []string{"1.25", "-0", "5e-324", "1.7976931348623157e308", "0e-9999", "1E+2", "0.5e+1", " 1.5\n", "", "-", "-x", "true", "null", "NaN", "Infinity", "1e309", "1e-9999", "+1", "01", "0x1p2", "1_000", "1 2", "1.", "1.e2", "1e", "1e+", "1e-", "1e+a", ".1"} {
		want, before := ParseFloat64([]byte(input))
		got, err := ParseFloat64Text(input)
		if (err == nil) != (before == nil) || math.Float64bits(got) != math.Float64bits(want) {
			t.Errorf("%q: %v %v; want %v %v", input, got, err, want, before)
		}
	}
}

func TestParseFloat64(t *testing.T) {
	for _, token := range []string{"0", "-0", "0.00", "0e99999", "-0E-99999", "1.25", "1E+03", "5e-324", "-5e-324",
		"2.4703282292062328e-324", "1.7976931348623157e308", "9223372036854775808", " \n1.25\r\t"} {
		var want float64
		if err := json.Unmarshal([]byte(token), &want); err != nil {
			t.Fatal(err)
		}
		got, err := ParseFloat64([]byte(token))
		if err != nil || math.Float64bits(got) != math.Float64bits(want) {
			t.Errorf("%q: got %g, err %v", token, got, err)
		}
	}
	for _, token := range []string{"", "-", "+1", "01", "-01", ".1", "1.", "1e", "1e+", "1f", "0x1p0", "1_0", "١",
		"NaN", "Infinity", "null", "true", `"1"`, "[]", "{}", "1 2", "1e400", "-1e400", "1e-400", "-1e-400", "2.4703282292062327e-324"} {
		if _, err := ParseFloat64([]byte(token)); err == nil {
			t.Errorf("accepted %q", token)
		}
	}
}

func FuzzParseFloat64(f *testing.F) {
	for _, token := range []string{"0", "-0", "1e-400", "5e-324", "1.25", "null", "1e400", `"1"`} {
		f.Add([]byte(token))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		got, err := ParseFloat64(raw)
		text, textErr := ParseFloat64Text(string(raw))
		want, valid := referenceFloat64(raw)
		if (err == nil) != valid || (textErr == nil) != valid {
			t.Fatalf("%q: byte error %v, text error %v, reference valid=%t", raw, err, textErr, valid)
		}
		if valid && (math.Float64bits(got) != math.Float64bits(want) || math.Float64bits(text) != math.Float64bits(want)) {
			t.Fatalf("%q: byte %g, text %g, reference %g", raw, got, text, want)
		}
	})
}

func referenceFloat64(raw []byte) (float64, bool) {
	token := strings.Trim(string(raw), " \t\r\n")
	if token == "null" {
		return 0, false
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	mantissa := token
	if exponent := strings.IndexAny(token, "eE"); exponent >= 0 {
		mantissa = token[:exponent]
	}
	return value, value != 0 || !strings.ContainsAny(mantissa, "123456789")
}

type testStruct struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func TestParse(t *testing.T) {
	t.Run("struct", func(t *testing.T) {
		var s testStruct
		err := Parse(`{"name":"Alice","age":30}`, &s)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if s.Name != "Alice" || s.Age != 30 {
			t.Errorf("Parse() = %+v, want {Name:Alice Age:30}", s)
		}
	})
	t.Run("map", func(t *testing.T) {
		var m map[string]any
		err := Parse(`{"key":"value"}`, &m)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if m["key"] != "value" {
			t.Errorf("Parse() map[key] = %v, want value", m["key"])
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		var s testStruct
		err := Parse("not json", &s)
		if err == nil {
			t.Errorf("Parse() expected error for invalid JSON")
		}
	})
}

func TestParseTo(t *testing.T) {
	t.Run("struct", func(t *testing.T) {
		s, err := ParseTo[testStruct](`{"name":"Bob","age":25}`)
		if err != nil {
			t.Fatalf("ParseTo() error = %v", err)
		}
		if s.Name != "Bob" || s.Age != 25 {
			t.Errorf("ParseTo() = %+v, want {Name:Bob Age:25}", s)
		}
	})
	t.Run("slice", func(t *testing.T) {
		s, err := ParseTo[[]int](`[1,2,3]`)
		if err != nil {
			t.Fatalf("ParseTo() error = %v", err)
		}
		if len(s) != 3 || s[0] != 1 || s[1] != 2 || s[2] != 3 {
			t.Errorf("ParseTo() = %v, want [1 2 3]", s)
		}
	})
	t.Run("primitive", func(t *testing.T) {
		s, err := ParseTo[string](`"hello"`)
		if err != nil {
			t.Fatalf("ParseTo() error = %v", err)
		}
		if s != "hello" {
			t.Errorf("ParseTo() = %q, want %q", s, "hello")
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		_, err := ParseTo[testStruct]("bad")
		if err == nil {
			t.Errorf("ParseTo() expected error for invalid JSON")
		}
	})
}

func TestStringify(t *testing.T) {
	t.Run("struct", func(t *testing.T) {
		s := testStruct{Name: "Alice", Age: 30}
		got, err := Stringify(s)
		if err != nil {
			t.Fatalf("Stringify() error = %v", err)
		}
		want := `{"name":"Alice","age":30}`
		if got != want {
			t.Errorf("Stringify() = %q, want %q", got, want)
		}
	})
	t.Run("slice", func(t *testing.T) {
		got, err := Stringify([]int{1, 2, 3})
		if err != nil {
			t.Fatalf("Stringify() error = %v", err)
		}
		if got != "[1,2,3]" {
			t.Errorf("Stringify() = %q, want %q", got, "[1,2,3]")
		}
	})
	t.Run("unmarshalable", func(t *testing.T) {
		// Channels cannot be marshaled
		ch := make(chan int)
		_, err := Stringify(ch)
		if err == nil {
			t.Errorf("Stringify() expected error for channel")
		}
	})
}

func TestPrettyPrint(t *testing.T) {
	t.Run("struct", func(t *testing.T) {
		s := testStruct{Name: "Alice", Age: 30}
		got, err := PrettyPrint(s)
		if err != nil {
			t.Fatalf("PrettyPrint() error = %v", err)
		}
		want := "{\n  \"name\": \"Alice\",\n  \"age\": 30\n}"
		if got != want {
			t.Errorf("PrettyPrint() = %q, want %q", got, want)
		}
	})
	t.Run("nil", func(t *testing.T) {
		got, err := PrettyPrint(nil)
		if err != nil {
			t.Fatalf("PrettyPrint() error = %v", err)
		}
		if got != "null" {
			t.Errorf("PrettyPrint(nil) = %q, want %q", got, "null")
		}
	})
	t.Run("unmarshalable", func(t *testing.T) {
		ch := make(chan int)
		_, err := PrettyPrint(ch)
		if err == nil {
			t.Errorf("PrettyPrint() expected error for channel")
		}
	})
}

func TestGenericJSONContainerDepth(t *testing.T) {
	for _, shape := range [][2]string{{"[", "]"}, {"{\"x\":", "}"}, {"[{\"x\":", "}]"}} {
		for _, containers := range []int{0, 1, 63, 64, 127, 128, 129, 130} {
			for _, leaf := range []string{"0", "null", "[]", "{}", "\"[{}]\""} {
				text := strings.Repeat(shape[0], containers) + leaf + strings.Repeat(shape[1], containers)
				count := containers
				if shape[0] == "[{\"x\":" {
					count *= 2
				}
				if leaf == "[]" || leaf == "{}" {
					count++
				}
				if got := ValidUTF8JSON([]byte(text)); got != (count <= 128) {
					t.Errorf("containers=%d leaf=%s got=%v", count, leaf, got)
				}
			}
		}
	}
	// Brackets in strings, escaped quotes and duplicated keys cannot hide excess nesting.
	deep := strings.Repeat("[", 129) + "0" + strings.Repeat("]", 129)
	for _, text := range []string{"{\"x\":" + deep + ",\"x\":0}", "[" + deep + ",0]"} {
		if ValidUTF8JSON([]byte(text)) {
			t.Fatal("hidden depth accepted")
		}
	}
}

func TestGenericJSONDepthQuotedText(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("[{}]", 512), strings.Repeat(`\"[`, 256), strings.Repeat(`\\`, 256),
	} {
		raw, err := json.Marshal(text)
		if err != nil || !ValidUTF8JSON(raw) {
			t.Fatal("quoted containers changed depth", err)
		}
		if !ValidUTF8JSON(append(append([]byte{'['}, raw...), ']')) {
			t.Fatal("nested quoted containers changed depth")
		}
		for _, invalid := range [][]byte{raw[:len(raw)-1], append(raw[:len(raw)-1:len(raw)-1], '\\', '"')} {
			if ValidUTF8JSON(invalid) {
				t.Fatal("unterminated long string accepted")
			}
			if ValidUTF8JSON(append([]byte{'['}, invalid...)) {
				t.Fatal("nested unterminated long string accepted")
			}
		}
	}
}
