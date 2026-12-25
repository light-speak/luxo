package parser

import (
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
)

func TestByDiagnosticCodesAndFieldScope(t *testing.T) {
	for _, tc := range []struct {
		source, code string
		modelField   bool
	}{
		{"model User { teams: [Team] @by(userId, ownerId) }", ByLegacyOrderCode, true},
		{"extend User { teams: [Team] @by(userId, ownerId) }", ByLegacyOrderCode, true},
		{"model User @by(userId, ownerId) {}", ByLegacyOrderCode, false},
		{"type Result { teams: [Team] @by(userId, ownerId) }", ByLegacyOrderCode, false},
		{"model User { teams: [Team] @by(userId) }", "parser.by_implicit_local", false},
		{"model User { teams: [Team] @by(ownerId -> 1) }", "parser.by_invalid_mapping", false},
		{"model User { teams: [Team", "parser.syntax", false},
	} {
		t.Run(tc.source, func(t *testing.T) {
			tokens, lexErrors := lexer.New(tc.source, "fields.luxo").Tokenize()
			if len(lexErrors) != 0 {
				t.Fatal(lexErrors)
			}
			_, problems := New(tokens).Parse("fields.luxo")
			if len(problems) != 1 || problems[0].DiagnosticCode() != tc.code ||
				problems[0].LegacyByModelField() != tc.modelField {
				t.Fatalf("expected %s with field scope %t, got %v", tc.code, tc.modelField, problems)
			}
		})
	}
}
