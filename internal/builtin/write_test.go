package builtin

import "testing"

func TestWriteValidationDirective(t *testing.T) {
	for _, name := range []string{"email", "notBlank", "minLength", "maxLength", "pattern", "range"} {
		if !WriteValidation(name) {
			t.Errorf("missing write check for @%s", name)
		}
	}
	for _, name := range []string{"beforeSave", "hidden", "immutable", "unique"} {
		if WriteValidation(name) {
			t.Errorf("@%s is not a value check", name)
		}
	}
}
