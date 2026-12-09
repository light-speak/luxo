// Package decimaltext reads compact decimal values without expanding the exponent.
package decimaltext

import (
	"math"

	"github.com/shopspring/decimal"
)

// ParseShort decodes ASCII decimal text of at most 18 bytes.
// This bound leaves room in int64 for every coefficient and exponent digit.
func ParseShort[T ~string | ~[]byte](text T) (decimal.Decimal, bool) {
	if len(text) == 0 || len(text) > 18 {
		return decimal.Decimal{}, false
	}
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	if len(text) == 0 || len(text) == 1 && text[0] == '.' {
		return decimal.Decimal{}, false
	}
	var coefficient, exponent int64
	point := -1
	end := len(text)
mantissa:
	for index := 0; index < len(text); index++ {
		char := text[index]
		digit := char - '0'
		switch {
		case digit <= 9:
			coefficient = coefficient*10 + int64(digit)
		case char == '.' && point < 0:
			point = index
		case char == 'e' || char == 'E':
			if index == 0 || point == 0 && index == 1 {
				return decimal.Decimal{}, false
			}
			var ok bool
			exponent, ok = parseExponent(text[index+1:])
			if !ok {
				return decimal.Decimal{}, false
			}
			end = index
			break mantissa
		default:
			return decimal.Decimal{}, false
		}
	}
	if point >= 0 {
		exponent -= int64(end - point - 1)
	}
	if exponent < math.MinInt32 {
		return decimal.Decimal{}, false
	}
	if negative {
		coefficient = -coefficient
	}
	return decimal.New(coefficient, int32(exponent)), true
}

func parseExponent[T ~string | ~[]byte](text T) (int64, bool) {
	if len(text) == 0 {
		return 0, false
	}
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	if len(text) == 0 {
		return 0, false
	}
	var exponent int64
	index := len(text) & 1
	if index != 0 {
		digit := text[0] - '0'
		if digit > 9 {
			return 0, false
		}
		exponent = int64(digit)
	}
	for ; index+1 < len(text); index += 2 {
		tens, ones := text[index]-'0', text[index+1]-'0'
		if tens > 9 || ones > 9 {
			return 0, false
		}
		exponent = exponent*100 + int64(tens)*10 + int64(ones)
	}
	if negative {
		exponent = -exponent
	}
	return exponent, exponent >= math.MinInt32 && exponent <= math.MaxInt32
}
