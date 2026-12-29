package builtin

// WriteValidation identifies the scalar checks applied after @beforeSave.
func WriteValidation(name string) bool {
	switch name {
	case "email", "notBlank", "minLength", "maxLength", "pattern", "range":
		return true
	}
	return false
}
