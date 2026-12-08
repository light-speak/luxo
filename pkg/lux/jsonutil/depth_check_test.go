package jsonutil

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckJSONDepthBudget(t *testing.T) {
	for _, containers := range [][2]string{{"[", "]"}, {`{"x":`, "}"}} {
		for _, depth := range []int{0, 128, 129} {
			raw := []byte(strings.Repeat(containers[0], depth) + "0" + strings.Repeat(containers[1], depth))
			err := CheckJSONDepth(raw)
			if depth <= 128 && err != nil || depth > 128 && !errors.Is(err, errJSONDepth) {
				t.Fatalf("depth=%d: %v", depth, err)
			}
		}
	}
	for _, raw := range [][]byte{nil, []byte(`"` + strings.Repeat("[", 1000) + `"`), []byte(" true ")} {
		if err := CheckJSONDepth(raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJSONSingletonArrayValidation(t *testing.T) {
	cases := []struct {
		name  string
		value string
		depth int
		valid bool
	}{
		{"number", "0", 128, true},
		{"null", "null", 128, true},
		{"boolean", "true", 128, true},
		{"wide exponent", "1e9999", 128, true},
		{"unicode", `"精度 \uD83D\uDE42"`, 128, true},
		{"comma inside a string", `"a,b"`, 128, true},
		{"unpaired high surrogate", `"\uD800"`, 128, false},
		{"unpaired low surrogate", `"\uDFFF"`, 128, false},
		{"invalid UTF-8", "\"\xff\"", 128, false},
		{"duplicate names", `{"x":1,"x":2}`, 127, true},
		{"object over budget", `{"x":1,"x":2}`, 128, false},
		{"siblings at the innermost level", "1,2", 126, true},
		{"trailing comma", "1,", 126, false},
		{"missing comma", "false true", 126, false},
		{"array over budget", "[]", 128, false},
		{"empty innermost array", "", 128, true},
		{"empty innermost array with whitespace", " ", 128, true},
		{"extra wrapper", "0", 129, false},
		{"array siblings", "[1,2],[3,4]", 125, true},
	}
	for _, sample := range cases {
		t.Run(sample.name, func(t *testing.T) {
			raw := strings.Repeat("[", sample.depth) + sample.value + strings.Repeat("]", sample.depth)
			if actual := ValidUTF8JSON([]byte(raw)); actual != sample.valid {
				t.Errorf("ValidUTF8JSON with %d wrappers = %v, want %v", sample.depth, actual, sample.valid)
			}
		})
	}
}

func TestJSONSingletonArrayLargeScalar(t *testing.T) {
	text := strings.Repeat("text,", 256)
	prefix, suffix := strings.Repeat("[", 128), strings.Repeat("]", 128)
	if !ValidUTF8JSON([]byte(prefix + `"` + text + `"` + suffix)) {
		t.Fatal("valid large scalar in nested arrays was rejected")
	}
	if ValidUTF8JSON([]byte(prefix + `"` + text + `\uD800"` + suffix)) {
		t.Fatal("unpaired surrogate in a large scalar was accepted")
	}
}

func TestJSONSingletonArrayFallbackWithSibling(t *testing.T) {
	raw := strings.Repeat("[", 32) + "0" + strings.Repeat("]", 31) + ",1]"
	if !ValidUTF8JSON([]byte(raw)) {
		t.Fatal("valid array with an outer sibling was rejected")
	}
	if ValidUTF8JSON([]byte(raw + " true")) {
		t.Fatal("array with trailing data was accepted")
	}
}
