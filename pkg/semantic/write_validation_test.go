package semantic

import "testing"

func TestRejectInertWriteChecks(t *testing.T) {
	for _, sample := range []struct{ declaration, diagnostic string }{
		{"value: String @minLength", "non-negative integer"},
		{"value: String @maxLength(\"4\")", "non-negative integer"},
		{"value: String @minLength(-2)", "non-negative integer"},
		{"value: String @minLength(9223372036854775808)", "Int64"},
		{"value: String @minLength(1 + 2)", "non-negative integer"},
		{"value: String @minLength(6) @maxLength(5)", "exceeds"},
		{"value: String @maxLength(4) @minLength(5)", "exceeds"},
		{"value: String @pattern", "string literal"},
		{"value: String @pattern(true)", "string literal"},
		{"value: String @pattern(\"[\")", "invalid regular expression"},
		{"value: [String] @email", "scalar"},
		{"value: [String]? @pattern(\".*\")", "scalar"},
		{"value: [String] @notBlank", "scalar"},
		{"value: [String] @minLength(1)", "scalar"},
		{"id: Int @id @auto @range(1, 5)", "database-generated"},
		{"id: Int @serial @range(1, 5)", "database-generated"},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			result := analyze(t, "model Sample @noTime { "+sample.declaration+" }")
			expectError(t, result, sample.diagnostic)
		})
	}
	expectNoErrors(t, analyze(t, `model Sample @noTime { id: Int @id @range(0,9) value: String? @minLength(0) @maxLength(010) @pattern("^[0-9]*$") }`))
	expectNoErrors(t, analyze(t, `model Sample @noTime { id: Int @id name: String @notBlank mail: String? @email }`))
}

func TestAutomaticStorageRequiresSupportedValues(t *testing.T) {
	for _, field := range []string{
		`tag: String = "" @auto @notBlank`,
		"flag: Boolean @auto",
		"value: Float @auto @range(1,2)",
		"ids: [UUID] @auto",
		"token: UUID? = null @auto",
	} {
		t.Run(field, func(t *testing.T) {
			expectError(t, analyze(t, "model Sample @noTime { id: Int @id "+field+" }"), "@auto requires")
		})
	}
	expectNoErrors(t, analyze(t, `model Sample @noTime {
	  id: Int @id @auto
	  token: UUID @auto
	  other: UUID? @auto @beforeSave { it }
	}`))
}
