package convert_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/convert"
)

func TestFloatToIntContract(t *testing.T) {
	const nonFinite = "cannot be converted to int64"
	const overflow = "overflows int64"
	for _, sample := range []struct {
		input  float64
		value  int64
		reason string
	}{
		{0, 0, ""}, {math.Copysign(0, -1), 0, ""},
		{12.75, 13, ""}, {12.25, 12, ""}, {-12.75, -13, ""}, {-12.25, -12, ""},
		{0.5, 1, ""}, {-0.5, -1, ""},
		{math.Nextafter(0.5, 0), 0, ""}, {math.Nextafter(-0.5, 0), 0, ""},
		{math.SmallestNonzeroFloat64, 0, ""}, {-math.SmallestNonzeroFloat64, 0, ""},
		{math.Nextafter(0x1p52, 0), 1 << 52, ""}, {math.Nextafter(-0x1p52, 0), -(1 << 52), ""},
		{math.Nextafter(0x1p63, 0), math.MaxInt64 - 1023, ""},
		{-0x1p63, math.MinInt64, ""}, {math.Nextafter(-0x1p63, 0), math.MinInt64 + 1024, ""},
		{0x1p63, 0, overflow}, {math.Nextafter(0x1p63, math.Inf(1)), 0, overflow},
		{math.Nextafter(-0x1p63, math.Inf(-1)), 0, overflow},
		{math.MaxFloat64, 0, overflow}, {-math.MaxFloat64, 0, overflow},
		{math.Inf(1), 0, nonFinite}, {math.Inf(-1), 0, nonFinite},
		{math.NaN(), 0, nonFinite}, {math.Float64frombits(0xfff0000000000001), 0, nonFinite},
	} {
		wantErr := ""
		if sample.reason != "" {
			wantErr = fmt.Sprintf("convert: float %v %s", sample.input, sample.reason)
		}
		checkFloatToInt(t, sample.input, sample.value, wantErr)
	}
}

func TestFloatToIntMatchesRoundThenRange(t *testing.T) {
	random := rand.NewPCG(239, 601)
	for i := 0; i < 32768; i++ {
		input := math.Float64frombits(random.Uint64())
		rounded := math.Round(input)
		var want int64
		var wantErr string
		switch {
		case math.IsNaN(input) || math.IsInf(input, 0):
			wantErr = fmt.Sprintf("convert: float %v cannot be converted to int64", input)
		case rounded < -0x1p63 || rounded >= 0x1p63:
			wantErr = fmt.Sprintf("convert: float %v overflows int64", input)
		default:
			want = int64(rounded)
		}
		checkFloatToInt(t, input, want, wantErr)
	}
}

func checkFloatToInt(t *testing.T, input float64, want int64, wantErr string) {
	t.Helper()
	got, err := convert.FloatToInt(input)
	if got != want || errorText(err) != wantErr {
		t.Errorf("FloatToInt(%016x) = %d, %v; want %d, %q", math.Float64bits(input), got, err, want, wantErr)
	}
	got, err = convert.ToInt(input)
	if got != want || errorText(err) != wantErr {
		t.Errorf("ToInt(%016x) = %d, %v; want %d, %q", math.Float64bits(input), got, err, want, wantErr)
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
