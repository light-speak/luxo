package builtin

import "github.com/light-speak/luxo/pkg/ast"

// CallParameter is a compile-time binding, never emitted as runtime metadata.
type CallParameter struct{ Name, Type string }

type CallSignature struct {
	MinArgs, MaxArgs int
	Parameters       [2]CallParameter
}

// StringMethod describes only implemented operations and their static arguments.
func StringMethod(name string) (CallSignature, bool) {
	switch name {
	case "lowercase", "uppercase", "trim", "reversed", "toInt", "toFloat":
		return CallSignature{}, true
	case "trimStart", "trimEnd":
		return CallSignature{0, 1, [2]CallParameter{{"cutset", "String"}}}, true
	case "contains":
		return CallSignature{1, 1, [2]CallParameter{{"substr", "String"}}}, true
	case "startsWith":
		return CallSignature{1, 1, [2]CallParameter{{"prefix", "String"}}}, true
	case "endsWith":
		return CallSignature{1, 1, [2]CallParameter{{"suffix", "String"}}}, true
	case "matches":
		return CallSignature{1, 1, [2]CallParameter{{"pattern", "String"}}}, true
	case "split":
		return CallSignature{1, 1, [2]CallParameter{{"sep", "String"}}}, true
	case "replace", "replaceAll":
		return CallSignature{2, 2, [2]CallParameter{{"old", "String"}, {"new", "String"}}}, true
	case "substring":
		return CallSignature{1, 2, [2]CallParameter{{"start", "Int"}, {"end", "Int"}}}, true
	case "repeat":
		return CallSignature{1, 1, [2]CallParameter{{"count", "Int"}}}, true
	case "padStart", "padEnd":
		return CallSignature{2, 2, [2]CallParameter{{"length", "Int"}, {"pad", "String"}}}, true
	default:
		return CallSignature{}, false
	}
}

type CallBindingIssue struct {
	Kind string
	Name string
}

// Bind maps declaration positions to source positions without rearranging ASTs.
func (s CallSignature) Bind(arguments []*ast.NamedArg) ([2]int, CallBindingIssue) {
	positions := [2]int{-1, -1}
	if len(arguments) < s.MinArgs || len(arguments) > s.MaxArgs {
		return positions, CallBindingIssue{Kind: "count"}
	}
	namedSeen := false
	for index, argument := range arguments {
		position := index
		if argument.Name != "" {
			namedSeen = true
			position = s.parameterIndex(argument.Name)
			if position < 0 {
				return positions, CallBindingIssue{Kind: "unknown", Name: argument.Name}
			}
		} else if namedSeen {
			return positions, CallBindingIssue{Kind: "positional after named"}
		}
		if positions[position] >= 0 {
			return positions, CallBindingIssue{Kind: "duplicate", Name: s.Parameters[position].Name}
		}
		positions[position] = index
	}
	for position := range s.MinArgs {
		if positions[position] < 0 {
			return positions, CallBindingIssue{Kind: "missing", Name: s.Parameters[position].Name}
		}
	}
	return positions, CallBindingIssue{}
}

func (s CallSignature) parameterIndex(name string) int {
	for position := range s.MaxArgs {
		if s.Parameters[position].Name == name {
			return position
		}
	}
	return -1
}
