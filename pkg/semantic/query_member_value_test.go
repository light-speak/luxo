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

const staticModelFields = `
model User @noTime { id: Int @id score: Int }
fn accept(value: Int): Int { return value }
`

func TestStaticModelFieldsRequireInstance(t *testing.T) {
	for _, sample := range []struct {
		name string
		body string
	}{
		{"return", "fn probe(): Int { return User.score }"},
		{"discarded-statement", "fn probe() { User.score }"},
		{"function-argument", "fn probe(): Int { return accept(User.score) }"},
		{"named-function-argument", "fn probe(): Int { return accept(value: User.score) }"},
		{"query-update", "fn probe(userId: Int, points: Int): Int { return User.where(id: userId).update(score: User.score + points) }"},
		{"query-create", "fn probe(): Int { User.create(id: 1, score: User.score) return 0 }"},
		{"named-filter-value", "fn probe(): [User] { return User.where(score: User.score).all() }"},
		{"predicate-bound-value", "fn probe(): [User] { return User.where(it.score == User.score).all() }"},
		{"list-element", "fn probe(): [Int] { return [User.score] }"},
		{"member-chain", "fn probe(): Duration { return User.score.seconds }"},
		{"safe-access", "fn probe(): Int? { return User?.score }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, staticModelFields+sample.body)
			if len(result.Errors) != 1 {
				t.Fatalf("expected one model field error, got %v", result.Errors)
			}
			err := result.Errors[0]
			if err.Pos.Line != 4 || !strings.Contains(err.Message, "field 'User.score' requires an instance") ||
				!strings.Contains(err.Message, "需要实例") {
				t.Fatalf("expected a located bilingual model field diagnostic, got %v", err)
			}
		})
	}
}

func TestModelFieldSelectorsAndValuesKeepTheirBindings(t *testing.T) {
	expectError(t, analyze(t, staticModelFields+`fn probe(): Int { return User.missing }`), "has no field 'missing'")
	expectNoErrors(t, analyze(t, staticModelFields+`
enum Status { READY }
type ScoreGroup { score: Int total: Int }
type ScoreView { score: Int }
model Post @noTime { id: Int @id authorId: Int author: User @by(authorId -> id) }

fn returned(row: User): Int { return row.score }
fn constructed(): Int { return (User { id: 1, score: 2 }).score }
fn related(row: Post): Int { return row.author.score }
fn shadowedParameter(User: User): Int { return accept(User.score) }
fn shadowedLocal(row: User): Int { val User = row return User.score }
fn shadowedObject(User: ScoreView): Int { return User.score }
fn enumerated(): Status { return Status.READY }
fn ordered(): [User] { return User.where(it.score > 0).orderBy(it.score.desc, id.asc).all() }
fn orderedFunction(): [User] { return findMany(User, where: score > 0, order: it.score.desc) }
fn aggregated(): Int { return User.sum(score) }
fn aggregateRow(): Int { return User.where(id: 1).sum(it.score) }
fn projected(): [ScoreGroup] {
  return User.groupBy { it.score }.select { ScoreGroup { score: it.key, total: it.sum { it.score } } }
}
fn updated(row: User, points: Int): Int {
  return User.where(id: row.id).update(score: row.score + points)
}
`))
}

const declaredReceivers = staticModelFields + `
type Box { value: Int }
type Outer { box: Box }
interface Contract { value: Int }
interface Nested { box: Box }
`

func TestTypeDeclarationsAreNotRuntimeValues(t *testing.T) {
	for _, sample := range []struct {
		name string
		body string
		want string
	}{
		{"model", "fn read(): User { return User }", "type 'User' cannot be used as a value"},
		{"type", "fn read(): Box { return Box }", "type 'Box' cannot be used as a value"},
		{"interface", "fn read(): Int { val local = Contract return local.value }", "type 'Contract' cannot be used as a value"},
		{"model-is", "fn test(): Boolean { return User is User }", "type 'User' cannot be used as a value"},
		{"model-when", "fn test(): Int { return when (User) { is User -> 1 else -> 0 } }", "type 'User' cannot be used as a value"},
		{"model-assign", "fn write() { User.score = 1 }", "field 'User.score' requires an instance"},
		{"type-assign", "fn write() { Box.value = 1 }", "field 'Box.value' requires an instance"},
		{"interface-assign", "fn write() { Contract.value = 1 }", "field 'Contract.value' requires an instance"},
		{"model-alias", "fn write() { var local = User local.score = 1 }", "type 'User' cannot be used as a value"},
		{"model-list", "fn read(): [User] { return [User] }", "type 'User' cannot be used as a value"},
		{"model-argument", "fn acceptRow(row: User): Int { return row.id } fn read(): Int { return acceptRow(User) }", "type 'User' cannot be used as a value"},
		{"named-argument", "fn acceptRow(row: User): Int { return row.id } fn read(): Int { return acceptRow(row: User) }", "type 'User' cannot be used as a value"},
		{"query-value", "fn read(): User { return User.create(id: 1, score: Box.value) }", "field 'Box.value' requires an instance"},
		{"type-field", "fn read(): Int { return Box.value }", "field 'Box.value' requires an instance"},
		{"interface-field", "fn read(): Int { return Contract.value }", "field 'Contract.value' requires an instance"},
		{"type-nested-set", "fn write() { Outer.box.value = 1 }", "field 'Outer.box' requires an instance"},
		{"interface-nested-set", "fn write() { Nested.box.value = 1 }", "field 'Nested.box' requires an instance"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, declaredReceivers+sample.body)
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, sample.want) ||
				!strings.Contains(result.Errors[0].Message, " / ") || result.Errors[0].Pos.Line != 9 {
				t.Fatalf("expected one located diagnostic containing %q, got %v", sample.want, result.Errors)
			}
		})
	}
}

func TestTypePositionsAndShadowedReceiversRemainValid(t *testing.T) {
	expectNoErrors(t, analyze(t, declaredReceivers+`
fn shadowed(Box: Box, Contract: Contract): Int { return Box.value + Contract.value }
fn read(row: Outer): Int { var local = row local.box.value = 1 return local.box.value }
fn query(id: Int): User { return find(User, id) }
fn add(id: Int): User { return create(User, id: id, score: 0) }
fn many(values: [User]): [User] { return createMany(User, values) }
fn change(id: Int): Int { return User.where(id: id).update(score: 1) }
fn remove(id: Int): Int { return User.where(id: id).delete() }
fn newBox(): Box { return Box { value: 1 } }
`))
}

func TestObjectLiteralsRequireConcreteRecords(t *testing.T) {
	for _, literal := range []string{"Contract { value: 1 }", "Role {}", "Int {}", "String {}", "DateTime {}", "Channel {}"} {
		t.Run(literal, func(t *testing.T) {
			result := analyze(t, declaredReceivers+"enum Role { USER }\nfn read() { val x = "+literal+" }")
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "cannot be constructed with an object literal") ||
				!strings.Contains(result.Errors[0].Message, "不能使用对象字面量构造") {
				t.Fatalf("expected one object literal diagnostic, got %v", result.Errors)
			}
		})
	}
	expectError(t, analyze(t, declaredReceivers+"fn read() { val x = Contract { value: missing } }"), "undefined: 'missing'")
}

func TestDeclarationCallsAndAliasesUseLexicalBindings(t *testing.T) {
	for _, expression := range []string{"User(1)", "Contract(1)", "Box(1)", "count(User)"} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, declaredReceivers+"fn count(row: User): Int { return row.id } fn read() { val x = "+expression+" }")
			expectError(t, result, "cannot be used as a value")
		})
	}
	expectError(t, analyze(t, declaredReceivers+`fn write(row: User?) { row?.score = 1 }`), "assignment target is not writable")
	expectNoErrors(t, analyze(t, declaredReceivers+`
fn read(User: User): User { return User }
fn scores(rows: [User]): [Int] { return rows.map { User -> User.score } }
fn count(row: User): Int { return row.id }
fn query(row: User): Int { return count(row) }
`))
}
