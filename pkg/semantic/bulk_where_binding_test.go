package semantic

import (
	"strings"
	"testing"
)

func TestBulkWhereBindsFieldsAndCallerValues(t *testing.T) {
	for _, sample := range []struct {
		name, field, expression, diagnostic string
	}{
		{"delete ordinary", "", "Item.deleteMany(where: name == filter.name)", ""},
		{"update ordinary", "", "Item.updateMany(where: name == filter.name, marker: 1)", ""},
		{"delete with it field", "it: Int", "Item.deleteMany(where: name == filter.name)", ""},
		{"update with it field", "it: Int", "Item.updateMany(where: name == filter.name, marker: 1)", ""},
		{"delete function style", "it: Int", "deleteMany(Item, where: name == filter.name)", ""},
		{"update function style", "it: Int", "updateMany(Item, where: name == filter.name, marker: 1)", ""},
		{"query builder", "it: Int", "query.updateMany(where: name == filter.name, marker: 1)", ""},
		{"missing delete parameter", "it: Int", "Item.deleteMany(where: name == name)", "undefined: 'name'"},
		{"missing update parameter", "it: Int", "Item.updateMany(where: name == name, marker: 1)", "undefined: 'name'"},
		{"bare it field", "it: Int", "Item.deleteMany(where: it == key)", ""},
		{"bare it field in lambda", "it: Int", "Item.where { it == key }.deleteMany(where: true)", ""},
		{"qualified it row", "it: Int", "Item.deleteMany(where: it.id == key)", ""},
		{"safe qualified it row", "it: Int", "Item.deleteMany(where: it?.id == key)", ""},
		{"qualified boolean column", "it: Int enabled: Boolean", "Item.deleteMany(where: it.enabled)", ""},
		{"qualified string column", "it: Int", "Item.deleteMany(where: it.name.startsWith(filter.name))", ""},
		{"qualified and bare it", "it: Int", "Item.updateMany(where: it.id == key && it == key, marker: 1)", ""},
		{"explicit row alias", "it: Int", "Item.where { row -> row.name == filter.name }.updateMany(where: it == key, marker: 1)", ""},
		{"row cannot bind itself", "it: Int", "Item.deleteMany(where: it.id == it.id)", "query value must be row-independent"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			declarations := "type Filter { name: String }\nmodel Item @noTime { id: Int @id marker: Int name: String filter: Int " + sample.field + " }\n"
			setup := ""
			if strings.HasPrefix(sample.expression, "query.") {
				setup = "val query = Item.where() "
			}
			body := "fn probe(filter: Filter, key: Int): Int { " + setup + "return " + sample.expression + " }"
			result := analyze(t, declarations+body)
			if sample.diagnostic != "" {
				expectError(t, result, sample.diagnostic)
			} else {
				expectNoErrors(t, result)
			}
		})
	}
}

func TestBulkWhereUsesReceiverModelWithRelatedItField(t *testing.T) {
	const source = `
model Other @noTime { id: Int @id }
model Item @noTime {
  id: Int @id
  name: String
  otherId: Int
  it: Other @by(otherId -> id)
}
fn probe(names: [String]): Int {
  val query = Item.where()
  return query.deleteMany(where: name in names)
}
`
	expectNoErrors(t, analyze(t, source))
}
