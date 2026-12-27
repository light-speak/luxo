package convert

import (
	gomath "math"
	"testing"
)

func TestIntegerListUsesOneOutputBuffer(t *testing.T) {
	bytes := make([]byte, 4096)
	for i := range bytes {
		bytes[i] = byte(i)
	}
	values := []int64{gomath.MinInt64, -9999, -100, -10, -1, 0, 9, 10, 99, 100, 255, 999, 1000, gomath.MaxInt64}
	checkIntegerListBuffer(t, values)
	checkIntegerListBuffer(t, bytes)
	for i := range bytes {
		bytes[i] = 255
	}
	checkIntegerListBuffer(t, bytes)
	clear(bytes)
	checkIntegerListBuffer(t, bytes)
}

func checkIntegerListBuffer[T byte | int64](t *testing.T, values []T) {
	t.Helper()
	var got string
	allocs := testing.AllocsPerRun(10, func() { got = IntegerListToString(values) })
	if got != ToString(values) {
		t.Fatalf("format changed for %d %T elements", len(values), values[0])
	}
	if allocs > 1 {
		t.Errorf("formatting %d %T elements used %g allocations, want at most one", len(values), values[0], allocs)
	}
}

func TestListToString(t *testing.T) {
	for _, values := range [][]int64{nil, {}, {0}, {-3, 4, gomath.MinInt64}, {gomath.MaxInt64}} {
		if got, want := ListToString(values, IntToString), ToString(values); got != want {
			t.Fatalf("format %v: got %q, want %q", values, got, want)
		}
		if got, want := IntegerListToString(values), ToString(values); got != want {
			t.Fatalf("format %v: got %q, want %q", values, got, want)
		}
	}
	if got := IntegerListToString([]byte{0, 8, 255}); got != "[0 8 255]" {
		t.Fatal(got)
	}
	floats := []float64{0, gomath.Copysign(0, -1), 1000000, gomath.SmallestNonzeroFloat64, gomath.MaxFloat64, gomath.NaN(), gomath.Inf(1)}
	if got, want := FloatListToString(floats), ToString(floats); got != want {
		t.Fatalf("float list: got %q, want %q", got, want)
	}
}

func TestNullablePreservesZeroAndDistinguishesFailedConversions(t *testing.T) {
	if got := Nullable(StringToInt("0")); got == nil || *got != 0 {
		t.Fatalf("zero integer: got %v", got)
	}
	if got := Nullable(StringToFloat("3.5")); got == nil || *got != 3.5 {
		t.Fatalf("valid float: got %v", got)
	}
	if Nullable(StringToInt("1.5")) != nil || Nullable(StringToFloat("x")) != nil {
		t.Fatal("invalid input must produce null")
	}
}

func TestToString(t *testing.T) {
	tests := []struct {
		input any
		want  string
	}{
		{42, "42"},
		{3.14, "3.14"},
		{"hello", "hello"},
		{true, "true"},
		{false, "false"},
		{nil, "<nil>"},
		{int64(100), "100"},
		{[]int{1, 2}, "[1 2]"},
	}
	for _, tt := range tests {
		if got := ToString(tt.input); got != tt.want {
			t.Errorf("ToString(%v) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestToInt(t *testing.T) {
	t.Run("valid conversions", func(t *testing.T) {
		tests := []struct {
			name  string
			input any
			want  int64
		}{
			{"int64", int64(42), 42},
			{"int", int(42), 42},
			{"int8", int8(42), 42},
			{"int16", int16(42), 42},
			{"int32", int32(42), 42},
			{"uint", uint(42), 42},
			{"uint8", uint8(42), 42},
			{"uint16", uint16(42), 42},
			{"uint32", uint32(42), 42},
			{"uint64", uint64(42), 42},
			{"float64", float64(3.9), 4}, // rounds to nearest
			{"float32", float32(3.9), 4},
			{"string", "42", 42},
			{"bool true", true, 1},
			{"bool false", false, 0},
		}
		for _, tt := range tests {
			got, err := ToInt(tt.input)
			if err != nil {
				t.Errorf("ToInt(%v) [%s] error = %v", tt.input, tt.name, err)
				continue
			}
			if got != tt.want {
				t.Errorf("ToInt(%v) [%s] = %v, want %v", tt.input, tt.name, got, tt.want)
			}
		}
	})
	t.Run("invalid string", func(t *testing.T) {
		_, err := ToInt("not a number")
		if err == nil {
			t.Errorf("ToInt(\"not a number\") expected error")
		}
	})
	t.Run("unsupported type", func(t *testing.T) {
		_, err := ToInt([]int{1})
		if err == nil {
			t.Errorf("ToInt([]int) expected error")
		}
	})
}

func TestToFloat(t *testing.T) {
	t.Run("valid conversions", func(t *testing.T) {
		tests := []struct {
			name  string
			input any
			want  float64
		}{
			{"float64", float64(3.14), 3.14},
			{"float32", float32(3.0), 3.0},
			{"int", int(42), 42.0},
			{"int8", int8(42), 42.0},
			{"int16", int16(42), 42.0},
			{"int32", int32(42), 42.0},
			{"int64", int64(42), 42.0},
			{"uint", uint(42), 42.0},
			{"uint8", uint8(42), 42.0},
			{"uint16", uint16(42), 42.0},
			{"uint32", uint32(42), 42.0},
			{"uint64", uint64(42), 42.0},
			{"string", "3.14", 3.14},
			{"bool true", true, 1.0},
			{"bool false", false, 0.0},
		}
		for _, tt := range tests {
			got, err := ToFloat(tt.input)
			if err != nil {
				t.Errorf("ToFloat(%v) [%s] error = %v", tt.input, tt.name, err)
				continue
			}
			if got != tt.want {
				t.Errorf("ToFloat(%v) [%s] = %v, want %v", tt.input, tt.name, got, tt.want)
			}
		}
	})
	t.Run("invalid string", func(t *testing.T) {
		_, err := ToFloat("abc")
		if err == nil {
			t.Errorf("ToFloat(\"abc\") expected error")
		}
	})
	t.Run("unsupported type", func(t *testing.T) {
		_, err := ToFloat([]int{1})
		if err == nil {
			t.Errorf("ToFloat([]int) expected error")
		}
	})
}

func TestToBool(t *testing.T) {
	t.Run("valid conversions", func(t *testing.T) {
		tests := []struct {
			name  string
			input any
			want  bool
		}{
			{"bool true", true, true},
			{"bool false", false, false},
			{"string true", "true", true},
			{"string TRUE", "TRUE", true},
			{"string 1", "1", true},
			{"string t", "t", true},
			{"string false", "false", false},
			{"string FALSE", "FALSE", false},
			{"string 0", "0", false},
			{"string f", "f", false},
			{"int non-zero", int(42), true},
			{"int zero", int(0), false},
			{"int64 non-zero", int64(1), true},
			{"int64 zero", int64(0), false},
			{"float64 non-zero", float64(1.5), true},
			{"float64 zero", float64(0), false},
		}
		for _, tt := range tests {
			got, err := ToBool(tt.input)
			if err != nil {
				t.Errorf("ToBool(%v) [%s] error = %v", tt.input, tt.name, err)
				continue
			}
			if got != tt.want {
				t.Errorf("ToBool(%v) [%s] = %v, want %v", tt.input, tt.name, got, tt.want)
			}
		}
	})
	t.Run("invalid string", func(t *testing.T) {
		_, err := ToBool("maybe")
		if err == nil {
			t.Errorf("ToBool(\"maybe\") expected error")
		}
	})
	t.Run("unsupported type", func(t *testing.T) {
		_, err := ToBool([]int{1})
		if err == nil {
			t.Errorf("ToBool([]int) expected error")
		}
	})
}

func TestIntToString(t *testing.T) {
	tests := []struct {
		input int64
		want  string
	}{
		{0, "0"},
		{42, "42"},
		{-100, "-100"},
		{9223372036854775807, "9223372036854775807"},
	}
	for _, tt := range tests {
		if got := IntToString(tt.input); got != tt.want {
			t.Errorf("IntToString(%v) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestFloatToString(t *testing.T) {
	tests := []struct {
		input float64
		want  string
	}{
		{0, "0"},
		{3.14, "3.14"},
		{-1.5, "-1.5"},
		{100, "100"},
		{0.1, "0.1"},
	}
	for _, tt := range tests {
		if got := FloatToString(tt.input); got != tt.want {
			t.Errorf("FloatToString(%v) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestToIntUint64Overflow(t *testing.T) {
	_, err := ToInt(uint64(gomath.MaxInt64 + 1))
	if err == nil {
		t.Fatal("should error on uint64 overflow")
	}
}

func TestToIntUintBoundary(t *testing.T) {
	input := ^uint(0)
	got, err := ToInt(input)
	if uint64(input) > gomath.MaxInt64 {
		if err == nil || got != 0 {
			t.Fatalf("ToInt(%d) = %d, %v; want overflow", input, got, err)
		}
		return
	}
	if err != nil || got != int64(input) {
		t.Fatalf("ToInt(%d) = %d, %v; want exact value", input, got, err)
	}
}

func TestToIntFloat64Rounds(t *testing.T) {
	v, err := ToInt(float64(1.9))
	if err != nil {
		t.Fatal(err)
	}
	if v != 2 {
		t.Errorf("ToInt(1.9) = %d, want 2 (rounded)", v)
	}
}

func TestToIntNaN(t *testing.T) {
	_, err := ToInt(gomath.NaN())
	if err == nil {
		t.Error("expected error for NaN")
	}
}

func TestToIntInf(t *testing.T) {
	_, err := ToInt(gomath.Inf(1))
	if err == nil {
		t.Error("expected error for +Inf")
	}
	_, err = ToInt(gomath.Inf(-1))
	if err == nil {
		t.Error("expected error for -Inf")
	}
}

func TestToIntFloat32NaN(t *testing.T) {
	_, err := ToInt(float32(gomath.NaN()))
	if err == nil {
		t.Error("expected error for float32 NaN")
	}
}

func TestToIntFloat64Overflow(t *testing.T) {
	_, err := ToInt(float64(1e19))
	if err == nil {
		t.Error("expected error for float64 overflow")
	}
}

func TestToIntFloatBoundary(t *testing.T) {
	for _, input := range []any{float64(0x1p63), float32(0x1p63), gomath.Nextafter(-0x1p63, gomath.Inf(-1))} {
		if value, err := ToInt(input); err == nil || value != 0 {
			t.Errorf("ToInt(%T %v) accepted overflow: value=%d err=%v", input, input, value, err)
		}
	}
	for _, sample := range []struct {
		input any
		want  int64
	}{
		{gomath.Nextafter(0x1p63, 0), gomath.MaxInt64 - 1023},
		{float64(-0x1p63), gomath.MinInt64},
		{float32(-0x1p63), gomath.MinInt64},
		{gomath.Nextafter(-0x1p63, 0), gomath.MinInt64 + 1024},
		{gomath.Copysign(0, -1), 0},
		{0.5, 1},
		{-0.5, -1},
	} {
		if got, err := ToInt(sample.input); err != nil || got != sample.want {
			t.Errorf("ToInt(%T %v) = %d, %v; want %d", sample.input, sample.input, got, err, sample.want)
		}
	}
}

func TestBoolToString(t *testing.T) {
	if got := BoolToString(true); got != "true" {
		t.Errorf("BoolToString(true) = %q, want %q", got, "true")
	}
	if got := BoolToString(false); got != "false" {
		t.Errorf("BoolToString(false) = %q, want %q", got, "false")
	}
}

func TestStringToInt(t *testing.T) {
	for _, sample := range []struct {
		input   string
		want    int64
		invalid bool
	}{
		{"42", 42, false}, {"-9223372036854775808", -9223372036854775808, false},
		{"invalid", 0, true}, {"", 0, true}, {"9223372036854775808", 0, true}, {"-9223372036854775809", 0, true},
	} {
		got, err := StringToInt(sample.input)
		if (err != nil) != sample.invalid || got != sample.want {
			t.Errorf("%q: %d, %v", sample.input, got, err)
		}
	}
}

func TestStringToFloat(t *testing.T) {
	for _, sample := range []struct {
		input   string
		want    float64
		invalid bool
	}{
		{"3.14", 3.14, false}, {"5e-324", 5e-324, false}, {"invalid", 0, true}, {"", 0, true},
		{"1e999", 0, true}, {"NaN", 0, true}, {"+Inf", 0, true}, {"-Inf", 0, true},
	} {
		got, err := StringToFloat(sample.input)
		if (err != nil) != sample.invalid || got != sample.want {
			t.Errorf("%q: %g, %v", sample.input, got, err)
		}
	}
}

func TestToFloatRejectsNonFinite(t *testing.T) {
	for _, input := range []any{gomath.NaN(), gomath.Inf(1), gomath.Inf(-1), float32(gomath.NaN()), float32(gomath.Inf(1)), "NaN", "+Inf", "-Inf", "1e999"} {
		if value, err := ToFloat(input); err == nil || value != 0 {
			t.Errorf("%v: %g, %v", input, value, err)
		}
	}
	for _, input := range []any{gomath.Copysign(0, -1), float32(gomath.Copysign(0, -1)), "-0"} {
		if value, err := ToFloat(input); err != nil || !gomath.Signbit(value) {
			t.Errorf("negative zero: %g, %v", value, err)
		}
	}
}
