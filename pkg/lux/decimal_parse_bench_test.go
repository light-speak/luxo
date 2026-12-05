package lux

import (
	"testing"

	"github.com/shopspring/decimal"
)

func BenchmarkParseDecimal(b *testing.B) {
	for _, sample := range []struct {
		name, input string
		exponent    int32
	}{
		{"amount", "1234.56", -2},
		{"precise", "12345678901234567890.123456789", -9},
		{"scientific", "1e-400", -400},
		{"compact", "1e-16383", -16383},
		{"compactPrecise", "12345678901234567890.123456789e-16383", -16392},
	} {
		b.Run(sample.name, func(b *testing.B) {
			var value decimal.Decimal
			var err error
			b.ReportAllocs()
			for b.Loop() {
				value, err = ParseDecimal(sample.input)
			}
			if err != nil || value.Exponent() != sample.exponent {
				b.Fatalf("decimal value changed: exponent=%d, error=%v", value.Exponent(), err)
			}
		})
	}
}
