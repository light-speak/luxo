package builtin

import "strings"

// UtilityArgument describes an admissible source value and its Go call representation.
type UtilityArgument uint8

const (
	Number UtilityArgument = iota
	Integer
	GoInteger
	Text
	Float
	Boolean
	Scalar
	Stringable
)

// UtilityCall is the static contract for a supported math or conversion call.
type UtilityCall struct {
	Arguments [3]UtilityArgument
	Count     int
	Result    string
	Runtime   bool
	Try       bool
}

func utilitySignature(result string, arguments ...UtilityArgument) UtilityCall {
	signature := UtilityCall{Result: result, Count: len(arguments)}
	copy(signature.Arguments[:], arguments)
	return signature
}

func runtimeMath(result string, arguments ...UtilityArgument) UtilityCall {
	signature := utilitySignature(result, arguments...)
	signature.Runtime = true
	return signature
}

func UtilityNamespace(name string) bool { return name == "math" || name == "convert" }

func UtilityMethod(namespace, name string) (UtilityCall, bool) {
	if name == "" {
		return UtilityCall{}, false
	}
	if name[0] >= 'A' && name[0] <= 'Z' {
		name = strings.ToLower(name[:1]) + name[1:]
	}
	if namespace == "convert" {
		return conversionMethod(name)
	}
	if namespace != "math" {
		return UtilityCall{}, false
	}
	return mathMethod(name)
}

func conversionMethod(name string) (UtilityCall, bool) {
	switch name {
	case "toInt", "tryInt":
		signature := utilitySignature("Int", Scalar)
		signature.Try = name == "tryInt"
		return signature, true
	case "toFloat", "tryFloat":
		signature := utilitySignature("Float", Scalar)
		signature.Try = name == "tryFloat"
		return signature, true
	case "toBool":
		return utilitySignature("Boolean", Scalar), true
	case "toString":
		return utilitySignature("String", Stringable), true
	case "intToString":
		return utilitySignature("String", Integer), true
	case "floatToString":
		return utilitySignature("String", Float), true
	case "boolToString":
		return utilitySignature("String", Boolean), true
	case "stringToInt":
		return utilitySignature("Int", Text), true
	case "stringToFloat":
		return utilitySignature("Float", Text), true
	default:
		return UtilityCall{}, false
	}
}

func mathMethod(name string) (UtilityCall, bool) {
	switch name {
	case "abs", "acos", "acosh", "asin", "asinh", "atan", "atanh", "cbrt", "ceil", "cos", "cosh",
		"erf", "erfc", "erfcinv", "erfinv", "exp", "exp2", "expm1", "floor", "gamma", "j0", "j1",
		"log", "log10", "log1p", "log2", "logb", "round", "roundToEven", "sin", "sinh", "sqrt",
		"tan", "tanh", "trunc", "y0", "y1":
		return utilitySignature("Float", Number), true
	case "atan2", "copysign", "dim", "hypot", "max", "min", "mod", "nextafter", "pow", "remainder":
		return utilitySignature("Float", Number, Number), true
	case "fma", "fMA":
		return utilitySignature("Float", Number, Number, Number), true
	case "ldexp":
		return utilitySignature("Float", Number, GoInteger), true
	case "jn", "yn":
		return utilitySignature("Float", GoInteger, Number), true
	case "inf", "pow10":
		return utilitySignature("Float", GoInteger), true
	case "isInf":
		return utilitySignature("Boolean", Number, GoInteger), true
	case "isNaN", "signbit":
		return utilitySignature("Boolean", Number), true
	case "ilogb":
		return utilitySignature("Int", Number), true
	case "nan", "naN":
		return utilitySignature("Float"), true
	case "clamp":
		return runtimeMath("Float", Number, Number, Number), true
	case "clampInt":
		return runtimeMath("Int", Integer, Integer, Integer), true
	case "absInt":
		return runtimeMath("Int", Integer), true
	case "randInt":
		return runtimeMath("Int", Integer, Integer), true
	case "random":
		return runtimeMath("Float"), true
	default:
		return UtilityCall{}, false
	}
}

func UtilityArgumentAccepts(argument UtilityArgument, name string) bool {
	switch argument {
	case Text:
		return name == "String"
	case Stringable:
		return name == "Int" || name == "Float" || name == "Boolean" || name == "String" ||
			name == "DateTime" || name == "Duration" || name == "UUID" || name == "Decimal" || name == "Bytes"
	case Scalar:
		return name == "Int" || name == "Float" || name == "Boolean" || name == "String"
	case GoInteger, Integer:
		return name == "Int"
	case Boolean:
		return name == "Boolean"
	case Float:
		return name == "Float"
	case Number:
		return name == "Int" || name == "Float"
	default:
		return false
	}
}

// UtilityConstant is a named value from the standard math package.
type UtilityConstant struct {
	GoName string
	Result string
}

func MathConstant(name string) UtilityConstant {
	name = strings.ToLower(name)
	switch name {
	case "e":
		return UtilityConstant{"E", "Float"}
	case "pi":
		return UtilityConstant{"Pi", "Float"}
	case "phi":
		return UtilityConstant{"Phi", "Float"}
	case "sqrt2":
		return UtilityConstant{"Sqrt2", "Float"}
	case "sqrte":
		return UtilityConstant{"SqrtE", "Float"}
	case "sqrtpi":
		return UtilityConstant{"SqrtPi", "Float"}
	case "sqrtphi":
		return UtilityConstant{"SqrtPhi", "Float"}
	case "ln2":
		return UtilityConstant{"Ln2", "Float"}
	case "log2e":
		return UtilityConstant{"Log2E", "Float"}
	case "ln10":
		return UtilityConstant{"Ln10", "Float"}
	case "log10e":
		return UtilityConstant{"Log10E", "Float"}
	case "maxfloat64":
		return UtilityConstant{"MaxFloat64", "Float"}
	case "smallestnonzerofloat64":
		return UtilityConstant{"SmallestNonzeroFloat64", "Float"}
	case "maxfloat32":
		return UtilityConstant{"MaxFloat32", "Float"}
	case "smallestnonzerofloat32":
		return UtilityConstant{"SmallestNonzeroFloat32", "Float"}
	default:
		return mathIntegerConstant(name)
	}
}

func mathIntegerConstant(name string) UtilityConstant {
	switch name {
	case "maxint":
		return UtilityConstant{"MaxInt", "Int"}
	case "minint":
		return UtilityConstant{"MinInt", "Int"}
	case "maxint8":
		return UtilityConstant{"MaxInt8", "Int"}
	case "minint8":
		return UtilityConstant{"MinInt8", "Int"}
	case "maxint16":
		return UtilityConstant{"MaxInt16", "Int"}
	case "minint16":
		return UtilityConstant{"MinInt16", "Int"}
	case "maxint32":
		return UtilityConstant{"MaxInt32", "Int"}
	case "minint32":
		return UtilityConstant{"MinInt32", "Int"}
	case "maxint64":
		return UtilityConstant{"MaxInt64", "Int"}
	case "minint64":
		return UtilityConstant{"MinInt64", "Int"}
	case "maxuint8":
		return UtilityConstant{"MaxUint8", "Int"}
	case "maxuint16":
		return UtilityConstant{"MaxUint16", "Int"}
	case "maxuint32":
		return UtilityConstant{"MaxUint32", "Int"}
	default:
		return UtilityConstant{}
	}
}
