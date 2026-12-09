package lux

import (
	"errors"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func TestDecimalAlignmentBudget(t *testing.T) {
	for _, operation := range []struct {
		name string
		call func(decimal.Decimal, decimal.Decimal) (decimal.Decimal, error)
		ref  func(decimal.Decimal, decimal.Decimal) decimal.Decimal
	}{{"add", AddDecimal, decimal.Decimal.Add}, {"subtract", SubDecimal, decimal.Decimal.Sub}} {
		t.Run(operation.name, func(t *testing.T) {
			for _, gap := range []int32{-4097, -4096, -1, 0, 1, 4096, 4097} {
				left, right := decimal.New(7, gap), decimal.New(3, 0)
				got, err := operation.call(left, right)
				if gap < -4096 || gap > 4096 {
					if !errors.Is(err, ErrDecimalAlignment) || !got.IsZero() {
						t.Fatal("alignment budget not enforced", gap, err)
					}
					continue
				}
				if err != nil || CompareDecimal(got, operation.ref(left, right)) != 0 {
					t.Fatal("bounded exact arithmetic changed", gap, err)
				}
			}
			for _, exponent := range []int32{-2147483648, 2147483647} {
				value := decimal.New(7, exponent)
				got, err := operation.call(value, decimal.Decimal{})
				if err != nil || CompareDecimal(got, value) != 0 {
					t.Fatal("right zero expanded", err)
				}
				got, err = operation.call(decimal.Decimal{}, value)
				want := value
				if operation.name == "subtract" {
					want = value.Neg()
				}
				if err != nil || CompareDecimal(got, want) != 0 {
					t.Fatal("left zero expanded", err)
				}
			}
		})
	}
}

func TestCompareDecimalAtCoefficientBitBounds(t *testing.T) {
	for _, gap := range []int32{65, 128} {
		left := decimal.New(1, gap)
		for _, width := range []int{3, 4} {
			for offset := -1; offset <= 1; offset++ {
				bit := uint(width*int(gap) + offset)
				right := decimal.NewFromBigInt(new(big.Int).Lsh(big.NewInt(1), bit), 0)
				want := left.Cmp(right)
				if CompareDecimal(left, right) != want || CompareDecimal(right, left) != -want ||
					CompareDecimal(left.Neg(), right.Neg()) != -want {
					t.Fatalf("incorrect ordering at exponent gap %d and coefficient bit %d", gap, bit)
				}
			}
		}
	}
}

func TestCompareDecimal(t *testing.T) {
	if got := CompareDecimal(decimal.Decimal{}, decimal.New(0, 100000)); got != 0 {
		t.Fatal("uninitialized zero changed", got)
	}
	for _, sample := range []struct {
		left, right string
		want        int
	}{
		{"0", "0e2147483647", 0}, {"0", "1e-2147483648", -1},
		{"-1e2147483647", "0", -1}, {"1e2147483647", "-1e2147483647", 1},
		{"1e2147483647", "1e-2147483648", 1}, {"1e-2147483648", "1e2147483647", -1},
		{"-1e2147483647", "-1e-2147483648", -1},
		{"1e30", "1000000000000000000000000000000", 0},
		{"1e30", "1000000000000000000000000000001", -1},
		{"1000000000000000000000000000001", "1e30", 1},
		{"9e30", "8000000000000000000000000000000", 1},
		{"-1e30", "-1000000000000000000000000000001", 1},
		{"1.23", "1.2300", 0}, {"-1", "-2", 1},
		{"1e80", "1" + strings.Repeat("0", 80), 0},
		{"1e80", "1" + strings.Repeat("0", 79) + "1", -1},
		{"1" + strings.Repeat("0", 79) + "1", "1e80", 1},
		{"9e80", "8" + strings.Repeat("0", 80), 1},
	} {
		left, right := mustParseDecimal(t, sample.left), mustParseDecimal(t, sample.right)
		if got := CompareDecimal(left, right); got != sample.want {
			t.Errorf("%s vs %s: got %d want %d", sample.left, sample.right, got, sample.want)
		}
	}
}

func TestCompareDecimalAgainstBoundedReference(t *testing.T) {
	random := rand.New(rand.NewPCG(17, 42))
	for range 10000 {
		left := decimal.New(int64(random.Uint64()), int32(random.IntN(201)-100))
		right := decimal.New(int64(random.Uint64()), int32(random.IntN(201)-100))
		if got, want := CompareDecimal(left, right), left.Cmp(right); got != want {
			t.Fatalf("bounded reference differs: got %d want %d", got, want)
		}
		if got := CompareDecimal(right, left); got != -CompareDecimal(left, right) {
			t.Fatal("comparison is not antisymmetric")
		}
	}
}

func TestFormatDecimal(t *testing.T) {
	for _, sample := range []struct{ input, want string }{
		{"0", "0"}, {"1.2300", "1.23"}, {"-123.45678901234567890123456789", "-123.45678901234567890123456789"},
		{"1e1024", "1" + strings.Repeat("0", 1024)},
		{"1e-1024", "0." + strings.Repeat("0", 1023) + "1"},
		{"1e1025", "1e1025"}, {"1e-1025", "1e-1025"},
		{"-12e2147483647", "-12e2147483647"}, {"12e-2147483648", "12e-2147483648"},
		{"-9223372036854775808e-2147483648", "-9223372036854775808e-2147483648"},
		{"9223372036854775808e2147483647", "9223372036854775808e2147483647"},
		{"-9223372036854775809e-2147483648", "-9223372036854775809e-2147483648"},
		{"0e2147483647", "0"}, {"0e-2147483648", "0"},
	} {
		value := mustParseDecimal(t, sample.input)
		got := FormatDecimal(value)
		if got != sample.want {
			t.Fatalf("%s: unexpected formatted value of length %d", sample.input, len(got))
		}
		parsed, err := ParseDecimal(got)
		if err != nil || CompareDecimal(value, parsed) != 0 {
			t.Fatal("decimal precision changed", err)
		}
	}
	if FormatDecimal(decimal.Decimal{}) != "0" {
		t.Fatal("default decimal changed")
	}
}

func TestParseDecimalCompatibility(t *testing.T) {
	for _, sample := range []struct {
		text, coefficient string
		exponent          int32
	}{
		{"1234.560", "1234560", -3},
		{"1e10000", "1", 10000}, {"1e10001", "1", 10001},
		{"1e-10000", "1", -10000}, {"1e-10001", "1", -10001},
		{"1e-16383", "1", -16383}, {"1e131071", "1", 131071},
		{"1e2147483647", "1", 2147483647}, {"-1e-2147483648", "-1", -2147483648},
		{"-1.20E-16383", "-120", -16385}, {".5e10002", "5", 10001}, {"+5.e10001", "5", 10001},
		{"0.00e-16383", "0", -16385},
		{"-12345678901234567890.123456789e-16383", "-12345678901234567890123456789", -16392},
		{"0." + strings.Repeat("0", 10000) + "1", "1", -10001},
	} {
		got := mustParseDecimal(t, sample.text)
		if got.Exponent() != sample.exponent || got.Coefficient().String() != sample.coefficient {
			t.Fatalf("input of length %d: got %s with exponent %d, want %s with exponent %d",
				len(sample.text), got.Coefficient(), got.Exponent(), sample.coefficient, sample.exponent)
		}
	}
	for _, text := range []string{"", ".", ".+5e10001", ".-5e10001", "5..1e10002", "e10001", "1e", "1e1e10001", "12345678901234567890E1e10001", "12345678901234567890e1E10001",
		"1e2147483648", "1.1e-2147483648", "1e-2147483649", "12345678901234567890.1e-2147483648", "1_00e10001", " 1e10001", "1e10001 ",
		"\u22121.25", "1e\u22122", "\u22121e-12000"} {
		if _, err := ParseDecimal(text); err == nil {
			t.Errorf("accepted invalid decimal %q", text)
		}
	}
	if _, err := decimal.NewFromString("1e-16383"); err == nil {
		t.Fatal("upstream exponent limit was relaxed")
	}
}

func TestParseWideDecimal(t *testing.T) {
	for _, text := range []string{
		"1234567890123456789", "+123456789012345678901234567890.12345678",
		"-99999999999999999999999999999999999999", "-.00000000000000000000120",
		"12345678901234567890123456789012345678.", "000000000000000000000",
		"18446744073709551615", "18446744073709551616",
		"-12345678901234567890.12345E-12", "+123456789012345678e+14",
	} {
		got, ok := parseWideDecimal(text)
		want, err := decimal.NewFromString(text)
		if err != nil || !ok || got.Exponent() != want.Exponent() || !got.Equal(want) {
			t.Errorf("decimal %q: got %v, %t; want %v", text, got, ok, want)
		}
	}
	for _, text := range []string{
		"123456789012345678901234567890123456789", "1.123456789012345e-2147483648",
		"00000000000000000e+", "0.00000000000000e1e2", "+.e0000000000000000",
		"12345678901234567890..1", "00000000000000000.+1", "00000000000000000_1",
		"−12345678901234567890.1", "00000000000000000é",
	} {
		if _, ok := parseWideDecimal(text); ok {
			t.Errorf("wide fixed parser accepted %q", text)
		}
	}
}

func mustParseDecimal(t *testing.T, text string) decimal.Decimal {
	t.Helper()
	value, err := ParseDecimal(text)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
