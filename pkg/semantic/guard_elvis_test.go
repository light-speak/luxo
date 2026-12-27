package semantic

import (
	"strings"
	"testing"
)

func TestElvisBooleanThrowRequiresExplicitIf(t *testing.T) {
	for _, source := range []string{
		"allowed ?: throw error.Conflict",
		"return allowed ?: throw error.Conflict",
	} {
		t.Run(source, func(t *testing.T) {
			result := analyze(t, "api guard(allowed: Boolean): Boolean { "+source+" }")
			for _, issue := range result.Errors {
				if strings.Contains(issue.Message, "if !allowed { throw ... }") {
					return
				}
			}
			t.Errorf("expected explicit if suggestion, got %v", result.Errors)
		})
	}
}

func TestElvisKeepsNullableBooleanPresenceAndDefault(t *testing.T) {
	expectNoErrors(t, analyze(t, `fn constantFallback(): String { return null ?: "default" }`))
	source := `api guard(value: Boolean?): Boolean {
  value ?: throw error.Conflict
  return value
}
api fallback(value: Boolean?): Boolean { return value ?: false }
api keepBoolean(value: Boolean): Boolean { return value ?: true }
api explicit(allowed: Boolean): Boolean {
  if !allowed { throw error.Conflict }
  return allowed
}`
	result := analyze(t, source)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
}
