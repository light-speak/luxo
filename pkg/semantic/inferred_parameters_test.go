package semantic

import (
	"strings"
	"testing"
)

const inferredParameterModel = `
model Item @noTime {
 id: Int @id
 score: Int
 enabled: Boolean
 note: String?
}
`

func TestInferredUnicodeFieldNames(t *testing.T) {
	for field, suffix := range map[string]string{"école": "École", "用户": "用户", "𐐨value": "𐐀value"} {
		t.Run(field, func(t *testing.T) {
			source := "model User @noTime { id: Int @id " + field + ": String }\napi getUserBy" + suffix
			expectNoErrors(t, analyze(t, source))
		})
	}
}

func TestInferredUnicodeCompoundFields(t *testing.T) {
	for _, name := range []string{"getUserByNameAndÉcole", "getUserByÉcoleOrName", "getUserByNameOr𐐀value", "getUserByOrderIdOrName"} {
		t.Run(name, func(t *testing.T) {
			expectNoErrors(t, analyze(t, "model User @noTime { id: Int @id name: String école: String 𐐨value: String orderId: Int }\napi "+name))
		})
	}
}

func TestAnalyzedFilesIncludeInheritedFieldsForModuleGeneration(t *testing.T) {
	result := analyze(t, `
model Base @noTime { id: Int @id }
model Item : Base @noTime { name: String }
api getItemById(key: Int): Item
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	item := result.Files[0].Models[1]
	if len(item.Fields) != 2 || item.Fields[1].Name != "id" {
		t.Fatal("module generation loses inherited fields when parent files are separated")
	}
}

func TestInferredParametersRejectUnusedOrMissingArguments(t *testing.T) {
	for _, source := range []string{
		`api getItem(id: Int): Item`,
		`api listItems(value: Int): [Item]`,
		`api getItemById(id: Int, unused: Int): Item`,
		`api getItemByIdAndScore(id: Int): Item`,
		`api listItemsByScoreBetween(lower: Int): [Item]`,
		`api listItemsByEnabledTrue(enabled: Boolean): [Item]`,
		`api listItemsByNoteIsNull(note: String): [Item]`,
	} {
		t.Run(source, func(t *testing.T) {
			expectError(t, analyze(t, inferredParameterModel+source), "parameters but its name consumes")
		})
	}
}

func TestInferredAPIsRejectMissingOrderField(t *testing.T) {
	for _, test := range []struct {
		name      string
		signature string
		clause    string
	}{
		{"listItemsOrderBy", "", "OrderBy"},
		{"listItemsOrderByDesc", "", "OrderBy"},
		{"listItemsOrderByAsc", "(): [Item]", "OrderBy"},
		{"listItemsByScoreOrderBy", "", "OrderBy"},
		{"listItemsByScoreOrderByDesc", "(score: Int): [Item]", "OrderBy"},
		{"listItemsBy", "", "By"},
		{"listItemsByOrderBy", "", "By"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := analyze(t, inferredParameterModel+"api "+test.name+test.signature)
			expectError(t, result, "inferred API '"+test.name+"' is incomplete — missing field name after "+test.clause)
		})
	}
}

func TestMissingInferredOrderDiagnosticRequiresAModelAndAction(t *testing.T) {
	for _, name := range []string{"searchOrderBy", "listMissingOrderBy", "listOrderBy"} {
		t.Run(name, func(t *testing.T) {
			source := inferredParameterModel + "model OrderBy @noTime { id: Int @id }\napi " + name + "(): [Item]"
			for _, err := range analyze(t, source).Errors {
				if strings.Contains(err.Message, "missing field name after OrderBy") {
					t.Fatalf("diagnosed a suffix outside an inferred query: %s", err.Message)
				}
			}
		})
	}
}

func TestInferredParametersKeepPositionalAndNativeContracts(t *testing.T) {
	for _, source := range []string{
		`api getItemById(key: Int): Item`,
		`api getItemById`,
		`api listItems`,
		`api listItemsByScoreBetween(lower: Int, upper: Int): [Item]`,
		`api listItemsByIdOrScore(key: Int, score: Int): [Item]`,
		`api listItemsByIdIn(ids: [Int]): [Item]`,
		`api listItemsOrderByScoreAsc(): [Item]`,
		`api listItemsByScoreOrderByIdDesc(score: Int): [Item]`,
		`api listItemsOrderByDesc(): [Item] @native`,
		`api listItemsOrderBy(): Int { return 1 }`,
		`api getItem(id: Int): Item @native`,
		`api getItem(id: Int): Item { return Item.find(id: id) }`,
	} {
		t.Run(source, func(t *testing.T) { expectNoErrors(t, analyze(t, inferredParameterModel+source)) })
	}
}

func TestInferredParametersRejectMismatchedTypes(t *testing.T) {
	for _, source := range []string{
		`api getItemById(id: String): Item`,
		`api listItemsByIdIn(ids: Int): [Item]`,
		`api listItemsByScoreBetween(lower: Int, upper: String): [Item]`,
		`api getItemById(id: Int?): Item`,
	} {
		t.Run(source, func(t *testing.T) { expectError(t, analyze(t, inferredParameterModel+source), "inferred parameter") })
	}
}

func TestInferredParametersValidateInheritedFields(t *testing.T) {
	source := `model Base @noTime { id: Int @id }
model Item : Base @noTime { name: String }
api getItemById(key: String): Item`
	expectError(t, analyze(t, source), "inferred parameter")
}
