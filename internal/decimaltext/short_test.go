package decimaltext

import "testing"

func TestParseShort(t *testing.T) {
	for _, sample := range []struct {
		text        string
		coefficient int64
		exponent    int32
	}{
		{"0", 0, 0}, {"-.7", -7, -1}, {"+03.200", 3200, -3}, {"5.", 5, 0},
		{"-5.1e-10000", -51, -10001}, {"1e+2147483647", 1, 2147483647},
		{"1e-2147483648", 1, -2147483648}, {"999999999999999999", 999999999999999999, 0},
		{"1e-4", 1, -4}, {"1e+40", 1, 40}, {"1e-400", 1, -400},
		{"1E1638", 1, 1638}, {"1e-16383", 1, -16383}, {"1e0000000000000001", 1, 1},
	} {
		coefficient, exponent, ok := ShortParts([]byte(sample.text))
		if !ok || coefficient != sample.coefficient || exponent != sample.exponent {
			t.Errorf("invalid parts for %q", sample.text)
		}
		word, wordOK := ParseShort(sample.text)
		raw, rawOK := ParseShort([]byte(sample.text))
		if !wordOK || !rawOK || word.CoefficientInt64() != sample.coefficient || word.Exponent() != sample.exponent ||
			raw.CoefficientInt64() != sample.coefficient || raw.Exponent() != sample.exponent {
			t.Errorf("decimal representation changed for %q", sample.text)
		}
	}
	for _, invalid := range []string{"", "9999999999999999999", "-", ".", "1.2.3", ".-5", "e3", ".e3",
		"1e", "1e+", "1e2e3", "1e2147483648", "1e-2147483649", "1.0e-2147483648",
		"1e-1x", "1e-x1", "1e-12x", "1e-x12", "1e-1 2", "\xff"} {
		_, wordOK := ParseShort(invalid)
		_, rawOK := ParseShort([]byte(invalid))
		_, _, ok := ShortParts([]byte(invalid))
		if wordOK || rawOK || ok {
			t.Errorf("accepted invalid short decimal %q", invalid)
		}
	}
}
