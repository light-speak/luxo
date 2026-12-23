package jsonutil

import (
	"errors"
	"strings"
	"testing"
)

func TestCaptureScalarValidatesDiscardedValues(t *testing.T) {
	var slot []byte
	first, last := []byte("false"), []byte("null")
	if err := CaptureScalar(&slot, first); err != nil || &slot[0] != &first[0] {
		t.Fatalf("first token was copied or rejected: %v", err)
	}
	if err := CaptureScalar(&slot, last); err != nil || &slot[0] != &last[0] {
		t.Fatalf("last token was copied or rejected: %v", err)
	}
	slot = []byte(strings.Repeat("[", MaxJSONDepth) + "1234" + strings.Repeat("]", MaxJSONDepth))
	if err := CaptureScalar(&slot, last); err != nil || &slot[0] != &last[0] {
		t.Fatalf("valid discarded value at the depth limit: %v", err)
	}
	slot = []byte(strings.Repeat("[", MaxJSONDepth+1) + "0" + strings.Repeat("]", MaxJSONDepth+1))
	if err := CaptureScalar(&slot, last); !errors.Is(err, errJSONDepth) {
		t.Fatalf("discarded deep value lost its depth check: %v", err)
	}
}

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
	for _, raw := range [][]byte{
		nil, []byte(`"` + strings.Repeat("[", 1000) + `"`), []byte(" true "),
		[]byte(strings.Repeat("[", MaxJSONDepth) + " 0 " + strings.Repeat("]", MaxJSONDepth)),
		[]byte("[" + strings.Repeat("0,", 63) + " [" + strings.Repeat("0,", 64) + "0]]"),
	} {
		if err := CheckJSONDepth(raw); err != nil {
			t.Fatal(err)
		}
	}
}
