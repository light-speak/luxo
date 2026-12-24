package semantic

import "testing"

func TestWhenChecksFiniteSubjectCoverage(t *testing.T) {
	const declarations = `
enum Mode { READY BLOCKED }
enum Alternative { READY BLOCKED }
type DynamicModes { READY: Mode BLOCKED: Mode }
sealed Status { Open Closed }
`
	for _, sample := range []struct {
		name, source, missing string
	}{
		{"Boolean complete", `fn check(value: Boolean): String { return when value { true -> "yes" false -> "no" } }`, ""},
		{"Boolean missing false", `fn check(value: Boolean): String { return when value { true -> "yes" } }`, "missing false"},
		{"Boolean missing true", `fn check(value: Boolean): String { return when value { false -> "no" } }`, "missing true"},
		{"Boolean dynamic", `fn check(value: Boolean, other: Boolean): String { return when value { other -> "same" false -> "no" } }`, "missing true"},
		{"nullable Boolean complete", `fn check(value: Boolean?): String { return when value { true -> "yes" false -> "no" null -> "none" } }`, ""},
		{"nullable Boolean missing null", `fn check(value: Boolean?): String { return when value { true -> "yes" false -> "no" } }`, "missing null"},
		{"nullable enum complete", `fn check(value: Mode?): String { return when value { Mode.READY -> "ready" Mode.BLOCKED -> "blocked" null -> "none" } }`, ""},
		{"nullable enum missing null", `fn check(value: Mode?): String { return when value { Mode.READY -> "ready" Mode.BLOCKED -> "blocked" } }`, "missing null"},
		{"enum dynamic fields", `fn check(value: Mode, other: DynamicModes): String { return when value { other.READY -> "ready" other.BLOCKED -> "blocked" } }`, "missing value 'READY'"},
		{"wrong enum constant", `fn check(value: Mode): String { return when value { Alternative.READY -> "ready" Mode.BLOCKED -> "blocked" } }`, "missing value 'READY'"},
		{"enum list", `fn check(value: [Mode], other: [Mode]): String { return when value { other -> "same" } }`, "must have 'else'"},
		{"nullable sealed complete", `fn check(value: Status?): String { return when value { is Open -> "open" is Closed -> "closed" null -> "none" } }`, ""},
		{"nullable sealed missing null", `fn check(value: Status?): String { return when value { is Open -> "open" is Closed -> "closed" } }`, "missing null"},
		{"sealed missing variant", `fn check(value: Status): String { return when value { is Open -> "open" } }`, "missing variant 'Closed'"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, declarations+sample.source)
			if sample.missing == "" {
				expectNoErrors(t, result)
				return
			}
			expectError(t, result, sample.missing)
		})
	}
}
