package semantic

import (
	"strings"
	"testing"
)

const queryMemberModel = `
model Item @noTime {
  id: Int @id
  exists: String
  count: String
  createMany: String
  name: String
}
`

func TestQueryMembersRequireInvocation(t *testing.T) {
	for _, source := range []struct {
		name   string
		body   string
		method string
	}{
		{"visible", "type View { secret: String? @visible(Item.exists) }", "exists"},
		{"static-collision", "fn probe(): Int { return Item.count }", "count"},
		{"builder", "fn probe(): Boolean { return Item.where(id > 0).exists }", "exists"},
		{"builder-alias", "fn probe(): Int { val query = Item.where(id > 0) return query.count }", "count"},
		{"shadowed-builder", "fn probe(): Int { val Item = Item.where(id > 0) return Item.count }", "count"},
		{"receiver-chain", "fn probe(): Int { return Item.where.count() }", "where"},
		{"create-many", "fn probe(): [Item] { return Item.createMany }", "createMany"},
	} {
		t.Run(source.name, func(t *testing.T) {
			result := analyze(t, queryMemberModel+source.body)
			for _, err := range result.Errors {
				if strings.Contains(err.Message, source.method+" requires an invocation") && strings.Contains(err.Message, "必须显式调用") && err.Pos.Line > 0 {
					return
				}
			}
			t.Fatalf("expected a located bilingual invocation diagnostic, got %v", result.Errors)
		})
	}
}

func TestQueryMemberReadsPreserveNonQueryBindings(t *testing.T) {
	expectNoErrors(t, analyze(t, queryMemberModel+`
fn read(instance: Item): String { return instance.exists + instance.count + instance.createMany }
fn shadow(Item: Item): String { return Item.exists }
fn localShadow(instance: Item): String { val Item = instance return Item.count }
fn ordinaryType(Item: Text): String { return Item.count }
fn optional(instance: Item?): String? { return instance?.exists }
fn collection(rows: [Item]): Int { return rows.size }
fn terminal(): Boolean { return Item.where(it.count == "one").orderBy(count.asc).exists() }
fn aggregate(): Int { return Item.where(count == "one").count() }
type Text { count: String }
`))
}
