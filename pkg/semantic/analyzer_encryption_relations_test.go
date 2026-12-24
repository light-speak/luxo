package semantic

import (
	"strings"
	"testing"
)

func TestEncryptionComposesWithMappedAndViaRelations(t *testing.T) {
	const source = `
model User @noTime {
  id: Int @id
  external: String
  note: String? @encrypt
  memberships: [Membership] @by(external -> account)
  teams: [Team] @via(memberships.team)
}
model Membership @noTime {
  id: Int @id
  account: String
  teamRef: String?
  team: Team? @by(teamRef -> reference)
}
model Team @noTime { id: Int @id reference: String }
api read(id: Int): User? { return User.where(id: id).first() }
`
	expectNoErrors(t, analyze(t, source))
	for _, declaration := range []string{"external: String", "account: String", "teamRef: String?", "reference: String"} {
		t.Run(declaration, func(t *testing.T) {
			project := strings.Replace(source, declaration, declaration+" @encrypt", 1)
			expectError(t, analyze(t, project), "cannot be used in relation key")
		})
	}
	expectError(t, analyze(t, strings.Replace(source, "@via(memberships.team)", "@via(memberships.absent)", 1)), "@via requires a single relation")
}
