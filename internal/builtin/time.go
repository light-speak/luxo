package builtin

// TimeCall describes a time function or DateTime member. Members without
// parameters are read-only properties.
type TimeCall struct {
	CallSignature
	Result string
}

func singleTimeArgument(name, kind, result string) TimeCall {
	return TimeCall{CallSignature{1, 1, [2]CallParameter{{name, kind}}}, result}
}

// TimeFunction describes the implemented functions of the time namespace.
func TimeFunction(name string) (TimeCall, bool) {
	switch name {
	case "now":
		return TimeCall{Result: "DateTime"}, true
	case "parse":
		return TimeCall{CallSignature{2, 2, [2]CallParameter{{"str", "String"}, {"layout", "String"}}}, "DateTime"}, true
	case "since", "until":
		return singleTimeArgument("t", "DateTime", "Duration"), true
	default:
		return TimeCall{}, false
	}
}

// DateTimeMember describes an operation on a DateTime value.
func DateTimeMember(name string) (TimeCall, bool) {
	switch name {
	case "format":
		return singleTimeArgument("layout", "String", "String"), true
	case "add", "sub":
		return singleTimeArgument("duration", "Duration", "DateTime"), true
	case "before", "after":
		return singleTimeArgument("other", "DateTime", "Boolean"), true
	case "year", "month", "day", "hour", "minute", "second", "unix":
		return TimeCall{Result: "Int"}, true
	default:
		return TimeCall{}, false
	}
}
