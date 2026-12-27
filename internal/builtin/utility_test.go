package builtin

import (
	"strings"
	"testing"
)

func TestUtilityMethodSignatures(t *testing.T) {
	tests := []struct {
		namespace, names, result string
		args                     []UtilityArgument
	}{
		{"convert", "toInt tryInt", "Int", []UtilityArgument{Scalar}},
		{"convert", "toFloat tryFloat", "Float", []UtilityArgument{Scalar}},
		{"convert", "toBool", "Boolean", []UtilityArgument{Scalar}},
		{"convert", "toString", "String", []UtilityArgument{Stringable}},
		{"convert", "intToString", "String", []UtilityArgument{Integer}},
		{"convert", "floatToString", "String", []UtilityArgument{Float}},
		{"convert", "boolToString", "String", []UtilityArgument{Boolean}},
		{"convert", "stringToInt", "Int", []UtilityArgument{Text}},
		{"convert", "stringToFloat", "Float", []UtilityArgument{Text}},
		{"math", "abs log2 roundToEven sqrt", "Float", []UtilityArgument{Number}},
		{"math", "min max pow", "Float", []UtilityArgument{Number, Number}},
		{"math", "fma FMA clamp", "Float", []UtilityArgument{Number, Number, Number}},
		{"math", "ldexp", "Float", []UtilityArgument{Number, GoInteger}},
		{"math", "jn yn", "Float", []UtilityArgument{GoInteger, Number}},
		{"math", "inf pow10", "Float", []UtilityArgument{GoInteger}},
		{"math", "isInf", "Boolean", []UtilityArgument{Number, GoInteger}},
		{"math", "isNaN signbit", "Boolean", []UtilityArgument{Number}},
		{"math", "ilogb", "Int", []UtilityArgument{Number}},
		{"math", "nan NaN random", "Float", nil},
		{"math", "clampInt", "Int", []UtilityArgument{Integer, Integer, Integer}},
		{"math", "absInt", "Int", []UtilityArgument{Integer}},
		{"math", "randInt", "Int", []UtilityArgument{Integer, Integer}},
	}
	for _, test := range tests {
		for _, name := range strings.Fields(test.names) {
			got, found := UtilityMethod(test.namespace, name)
			want := utilitySignature(test.result, test.args...)
			want.Try = strings.HasPrefix(name, "try")
			want.Runtime = strings.HasPrefix(name, "clamp") || strings.HasPrefix(name, "rand") || name == "absInt"
			if !found || got != want || !UtilityNamespace(test.namespace) {
				t.Errorf("%s.%s = %+v, %t, want %+v", test.namespace, name, got, found, want)
			}
		}
	}
}

func TestUtilityArgumentKinds(t *testing.T) {
	for _, bad := range [][2]string{{"math", ""}, {"math", "unknown"}, {"convert", "abs"}, {"other", "abs"}} {
		if _, ok := UtilityMethod(bad[0], bad[1]); ok {
			t.Errorf("unexpected utility %v", bad)
		}
	}
	for kind, valid := range map[UtilityArgument]string{
		Text: "String", Stringable: "String Int Float Boolean Bytes DateTime UUID Duration Decimal",
		Number: "Int Float", Scalar: "String Int Float Boolean", GoInteger: "Int", Integer: "Int",
		Boolean: "Boolean", Float: "Float", 255: "",
	} {
		for _, name := range strings.Fields("String Int Float Boolean Bytes DateTime UUID Duration Decimal Item") {
			want := strings.Contains(" "+valid+" ", " "+name+" ")
			if UtilityArgumentAccepts(kind, name) != want {
				t.Errorf("kind %d, argument %s, want %v", kind, name, want)
			}
		}
	}
}

func TestMathConstantTypes(t *testing.T) {
	for result, group := range map[string]string{
		"Float": "E Pi Phi Sqrt2 SqrtE SqrtPi SqrtPhi Ln2 Log2E Ln10 Log10E MaxFloat64 SmallestNonzeroFloat64 MaxFloat32 SmallestNonzeroFloat32",
		"Int":   "MaxInt MinInt MaxInt8 MinInt8 MaxInt16 MinInt16 MaxInt32 MinInt32 MaxInt64 MinInt64 MaxUint8 MaxUint16 MaxUint32",
	} {
		for _, name := range strings.Fields(group) {
			want := UtilityConstant{name, result}
			if MathConstant(name) != want || MathConstant(strings.ToLower(name)) != want {
				t.Errorf("inconsistent constant %s", name)
			}
		}
	}
	for _, name := range []string{"MaxUint64", "unknown", ""} {
		if got := MathConstant(name); got != (UtilityConstant{}) {
			t.Errorf("%s: unexpected constant %+v", name, got)
		}
	}
}
