package lux

import (
	"cmp"
	"errors"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/decimaltext"
	"github.com/shopspring/decimal"
)

// MaxDecimalAlignment bounds additional decimal places materialized by arithmetic.
const MaxDecimalAlignment = 4096

// ErrDecimalAlignment rejects excessive alignment without truncation or rounding.
var ErrDecimalAlignment = errors.New("decimal exponent alignment exceeds 4096 digits")

var errDecimalUnicodeMinus = errors.New("decimal sign must be ASCII")

// AddDecimal adds exact values within the exponent-alignment resource budget.
func AddDecimal(left, right decimal.Decimal) (decimal.Decimal, error) {
	if right.IsZero() {
		return left, nil
	}
	if left.IsZero() {
		return right, nil
	}
	if !decimalAlignmentAllowed(left, right) {
		return decimal.Decimal{}, ErrDecimalAlignment
	}
	return left.Add(right), nil
}

// SubDecimal subtracts exact values without expanding a zero operand.
func SubDecimal(left, right decimal.Decimal) (decimal.Decimal, error) {
	if right.IsZero() {
		return left, nil
	}
	if left.IsZero() {
		return right.Neg(), nil
	}
	if !decimalAlignmentAllowed(left, right) {
		return decimal.Decimal{}, ErrDecimalAlignment
	}
	return left.Sub(right), nil
}

func decimalAlignmentAllowed(left, right decimal.Decimal) bool {
	gap := int64(left.Exponent()) - int64(right.Exponent())
	return gap >= -MaxDecimalAlignment && gap <= MaxDecimalAlignment
}

// ParseDecimal decodes Luxo's decimal text with its signed 32-bit exponent.
// Large exponents stay compact; Luxo formatting and arithmetic have separate budgets.
func ParseDecimal(text string) (decimal.Decimal, error) {
	if short, ok := decimaltext.ParseShort(text); ok {
		return short, nil
	}
	if len(text) >= 19 && len(text) <= 40 {
		if wide, ok := parseWideDecimal(text); ok {
			return wide, nil
		}
	}
	// Keep Luxo's wire signs independent of the upstream text parser's aliases.
	if strings.Contains(text, "\u2212") {
		return decimal.Decimal{}, errDecimalUnicodeMinus
	}
	marker := strings.IndexByte(text, 'e')
	if upper := strings.IndexByte(text, 'E'); marker < 0 || (upper >= 0 && upper < marker) {
		marker = upper
	}
	if marker >= 0 {
		if compact, ok := parseDecimalWithExponent(text[:marker], text[marker+1:]); ok {
			return compact, nil
		}
	}
	value, err := decimal.NewFromString(text)
	if err == nil {
		return value, nil
	}
	if compact, ok := parseCompactDecimal(text, marker); ok {
		return compact, nil
	}
	return decimal.Decimal{}, err
}

// Parse a mantissa of up to 38 decimal digits in two words.
// The caller bounds the input and the general parser handles larger mantissas.
func parseWideDecimal(text string) (decimal.Decimal, bool) {
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	var low, high uint64
	var exponent int64
	point, digits, end := -1, 0, len(text)
mantissa:
	for i := 0; i < len(text); i++ {
		char := text[i]
		digit := char - '0'
		switch {
		case digit <= 9:
			if digits == 38 {
				return decimal.Decimal{}, false
			}
			digits++
			upper, lower := bits.Mul64(low, 10)
			var carry uint64
			low, carry = bits.Add64(lower, uint64(digit), 0)
			high = high*10 + upper + carry
		case char == '.' && point == -1:
			point = i
		case char == 'e' || char == 'E':
			var err error
			exponent, err = strconv.ParseInt(text[i+1:], 10, 32)
			if err != nil {
				return decimal.Decimal{}, false
			}
			end = i
			break mantissa
		default:
			return decimal.Decimal{}, false
		}
	}
	if point >= 0 {
		exponent -= int64(end - point - 1)
	}
	if digits == 0 || exponent < math.MinInt32 {
		return decimal.Decimal{}, false
	}
	return wideDecimalFromWords(low, high, int32(exponent), negative), true
}

func wideDecimalFromWords(low, high uint64, exponent int32, negative bool) decimal.Decimal {
	var coefficient big.Int
	if bits.UintSize == 64 {
		coefficient.SetBits([]big.Word{big.Word(low), big.Word(high)})
	} else {
		coefficient.SetBits([]big.Word{big.Word(low), big.Word(low >> 32), big.Word(high), big.Word(high >> 32)})
	}
	if negative {
		coefficient.Neg(&coefficient)
	}
	return decimal.NewFromBigInt(&coefficient, exponent)
}

// Reapply the exponent to a validated mantissa without materializing padding.
func parseDecimalWithExponent(mantissa, text string) (decimal.Decimal, bool) {
	exponent, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return decimal.Decimal{}, false
	}
	value, err := decimal.NewFromString(mantissa)
	if err != nil || exponent+int64(value.Exponent()) < math.MinInt32 {
		return decimal.Decimal{}, false
	}
	// The mantissa has no exponent suffix, so its exponent is nonpositive.
	return value.Shift(int32(exponent)), true
}

func parseCompactDecimal(text string, marker int) (decimal.Decimal, bool) {
	var exponent int64
	if marker >= 0 {
		var err error
		exponent, err = strconv.ParseInt(text[marker+1:], 10, 32)
		if err != nil {
			return decimal.Decimal{}, false
		}
		text = text[:marker]
	}
	whole, fraction, _ := strings.Cut(text, ".")
	// An exponent can shrink when the mantissa has fractional digits.
	if int64(len(fraction)) > exponent-math.MinInt32 {
		return decimal.Decimal{}, false
	}
	if whole == "" && len(fraction) > 0 && (fraction[0] == '+' || fraction[0] == '-') {
		return decimal.Decimal{}, false
	}
	if strings.Contains(fraction, ".") {
		return decimal.Decimal{}, false
	}
	coefficient, err := decimal.NewFromString(whole + fraction)
	if err != nil {
		return decimal.Decimal{}, false
	}
	return coefficient.Shift(int32(exponent - int64(len(fraction)))), true
}

// FormatDecimal preserves precision without expanding unbounded exponent padding.
// Ordinary values retain Decimal.String formatting; large exponents stay explicit.
func FormatDecimal(value decimal.Decimal) string {
	exponent := value.Exponent()
	if exponent >= -1024 && exponent <= 1024 {
		return value.String()
	}
	if value.IsZero() {
		return "0"
	}
	coefficient := value.Coefficient()
	if coefficient.IsInt64() {
		var text [32]byte // Signed int64, e, and signed int32.
		mantissa := strconv.AppendInt(text[:0], coefficient.Int64(), 10)
		return string(strconv.AppendInt(append(mantissa, 'e'), int64(exponent), 10))
	}
	return coefficient.String() + "e" + strconv.FormatInt(int64(exponent), 10)
}

// CompareDecimal compares exact values without expanding large exponent gaps.
func CompareDecimal(left, right decimal.Decimal) int {
	gap := int64(left.Exponent()) - int64(right.Exponent())
	// At most 64 decimal places of rescaling cannot amplify a short exponent.
	if gap >= -64 && gap <= 64 {
		return left.Cmp(right)
	}
	return compareDecimalWide(left, right, gap)
}

func compareDecimalWide(left, right decimal.Decimal, gap int64) int {
	leftSign, rightSign := left.Sign(), right.Sign()
	if leftSign != rightSign {
		return cmp.Compare(leftSign, rightSign)
	}
	if leftSign == 0 {
		return 0
	}
	leftCoefficient, rightCoefficient := left.Coefficient(), right.Coefficient()
	bitGap := int64(rightCoefficient.BitLen()) - int64(leftCoefficient.BitLen())
	// Since 2^3 < 10 < 2^4, these bounds can decide the order without
	// allocating digit strings or rescaling either coefficient.
	boundThree, boundFour := 3*gap, 4*gap
	if bitGap < min(boundThree, boundFour) {
		return leftSign
	}
	if bitGap > max(boundThree, boundFour) {
		return -leftSign
	}
	leftDigits := strings.TrimPrefix(leftCoefficient.String(), "-")
	rightDigits := strings.TrimPrefix(rightCoefficient.String(), "-")
	leftMagnitude := int64(len(leftDigits)) + int64(left.Exponent())
	rightMagnitude := int64(len(rightDigits)) + int64(right.Exponent())
	if order := cmp.Compare(leftMagnitude, rightMagnitude); order != 0 {
		return leftSign * order
	}
	return leftSign * compareDecimalDigits(leftDigits, rightDigits)
}

// Missing trailing coefficient digits are virtual zeroes, never allocated padding.
func compareDecimalDigits(left, right string) int {
	for index := range max(len(left), len(right)) {
		leftDigit, rightDigit := byte('0'), byte('0')
		if index < len(left) {
			leftDigit = left[index]
		}
		if index < len(right) {
			rightDigit = right[index]
		}
		if order := cmp.Compare(leftDigit, rightDigit); order != 0 {
			return order
		}
	}
	return 0
}
