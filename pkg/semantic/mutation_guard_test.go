package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const mutationGuardModels = `
model Child @noTime { id: Int @id itemId: Int }
model Item @noTime {
  id: Int @id
  name: String
  optional: String?
  locked: String @immutable
  counter: Int
  order: Int
  where: Boolean
  children: [Child]
  val computed: Int get @count(children)
}
`

func TestUpdateRejectsUnsafeSetters(t *testing.T) {
	for _, sample := range []struct{ call, diagnostic string }{
		{`row.update()`, "at least one field setter"},
		{`Item.where(id > 0).update()`, "at least one field setter"},
		{`query.update()`, "at least one field setter"},
		{`row.update(1)`, "requires named field setters"},
		{`Item.update(locked: "changed")`, "cannot change an immutable field"},
		{`row.update(locked: "changed")`, "cannot change an immutable field"},
		{`Item.where(id > 0).update(locked: "changed")`, "cannot change an immutable field"},
		{`query.update(computed: 1)`, "setter requires a stored field"},
		{`query.update(children: [])`, "setter requires a stored field"},
		{`Item.where(id > 0).update(missing: 1)`, "setter field does not exist"},
		{`row.update(name: 2)`, "setter value does not match the field type"},
		{`query.update(name: null)`, "setter value does not match the field type"},
		{`row.update(name: "first", name: "second")`, "duplicate argument 'name'"},
		{`row.update(where: true, name: "changed")`, ".where(...).update(...)"},
		{`Item.where(id > 0).update(where: it.id == 1)`, ".where(...).update(...)"},
	} {
		t.Run(sample.call, func(t *testing.T) {
			result := analyze(t, mutationGuardModels+`fn probe(row: Item): Int {
  val query = Item.where(id > 0)
  return `+sample.call+`
}`)
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestUpdateManyRequiresFieldSetters(t *testing.T) {
	for _, call := range []string{
		`Item.updateMany()`,
		`Item.updateMany(where: false)`,
		`Item.where(id > 0).updateMany()`,
		`query.updateMany(where: id < 5)`,
		`updateMany(Item, where: id > 0, where: id < 5)`,
	} {
		t.Run(call, func(t *testing.T) {
			result := analyze(t, mutationGuardModels+`fn probe(): Int { val query = Item.where(id > 0) return `+call+` }`)
			expectError(t, result, "at least one field setter")
		})
	}
}

func TestCreateRejectsUnsafeSetters(t *testing.T) {
	for _, sample := range []struct{ call, diagnostic string }{
		{`Item.create(name: "first", name: "second")`, "duplicate argument 'name'"},
		{`create(Item, name: "first", name: "second")`, "duplicate argument 'name'"},
		{`Item.create(missing: 1)`, "setter field does not exist"},
		{`Item.create(computed: 1)`, "setter requires a stored field"},
		{`Item.create(name: 7)`, "setter value does not match the field type"},
		{`create(Item, name: null)`, "setter value does not match the field type"},
		{`Item.create(order: "bad")`, "setter value does not match the field type"},
		{`Item.create(where: "bad")`, "setter value does not match the field type"},
		{`Item.create(where: true, where: false)`, "duplicate argument 'where'"},
	} {
		t.Run(sample.call, func(t *testing.T) {
			result := analyze(t, mutationGuardModels+`fn probe(): Item { return `+sample.call+` }`)
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestMutationGuardsRejectManagedFieldWrites(t *testing.T) {
	const source = `model Managed { id: Int @serial createdAt: DateTime updatedAt: DateTime secret: String @internal name: String }`
	for _, sample := range []struct{ call, diagnostic string }{
		{`Managed.create(createdAt: stamp)`, "cannot set a database-managed field"},
		{`Managed.create(secret: "input")`, "cannot set an internal field"},
		{`row.update(id: 42)`, "cannot set a database-managed field"},
		{`Managed.updateMany(updatedAt: stamp)`, "cannot set a database-managed field"},
	} {
		t.Run(sample.call, func(t *testing.T) {
			result := analyze(t, source+`fn probe(stamp: DateTime, row: Managed): Boolean { `+sample.call+` return true }`)
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestMutationGuardsPreserveLegalWrites(t *testing.T) {
	expectNoErrors(t, analyze(t, mutationGuardModels+`
model Defaults @noTime { id: Int @id @serial }
fn createDefault(): Defaults { return Defaults.create() }
fn build(id: Int, condition: Boolean): Item {
  return Item.create(id: id, name: "new", locked: "initial", optional: null, order: 2, where: condition)
}
fn change(row: Item, optional: String?, count: Int): Int {
  row.counter += 1
  row.update(optional: optional, order: count)
  Item.where(id > 0).update(optional: null)
  return Item.where(id > 0).updateMany(where: id < 9, where: id > 1, counter: count, order: count)
}
`))
	expectNoErrors(t, analyze(t, mutationGuardModels+`
fn create(order: Int): Int { return order }
fn update(where: Boolean): Boolean { return where }
fn probe(): Boolean { create(order: 1) return update(where: true) }
`))
	expectNoErrors(t, analyze(t, `
model Expression @noTime { id: Int @id where: String }
fn probe(where: String): Expression { return Expression.create(id: 1, where: where) }
`))
}

func BenchmarkAnalyzeMutationSetters(b *testing.B) {
	for _, sample := range []struct{ name, response, expression string }{
		{"create", "Item", `Item.create(id: 1, name: name)`},
		{"instance update", "Int", `row.update(name: name)`},
		{"filtered update", "Int", `Item.where(id > 0).update(name: name)`},
		{"bulk update", "Int", `Item.updateMany(where: id > 0, name: name)`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, `model Item @noTime { id: Int @id name: String } fn write(row: Item, name: String): `+
				sample.response+` { return `+sample.expression+` }`)
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
