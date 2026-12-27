package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

const inferredParameterModel = `
model Item @noTime {
 id: Int @id
 score: Int
 enabled: Boolean
 note: String?
}
`

const inferredClauseModel = `
enum Status { OPEN CLOSED }
model Ticket {
 id: Int @id
 title: String?
 enabled: Boolean
 elapsed: Duration
 data: JSON?
 raw: Bytes
 ref: UUID
 years: [Int]
 state: Status
 notes: [Note]
 val total: Int get @count(notes)
}
model Note @noTime { id: Int @id ticketId: Int }
`

func TestInferredEffectiveParameterNames(t *testing.T) {
	const model = `model Ticket @noTime { id: Int @id idFrom: Int idTo: Int idNext: Int title: String summary: String page: Int pageSize: Int }
`
	for _, sample := range []struct{ declaration, diagnostic string }{
		{"listTicketsByTitleContainingOrSummaryContaining", "duplicate inferred parameter 'keyword'"},
		{"countTicketsByIdOrIdGreaterThan", "duplicate inferred parameter 'id'"},
		{"countTicketsByIdBetweenAndIdFrom", "duplicate inferred parameter 'idFrom'"},
		{"countTicketsByIdFromAndIdBetween", "duplicate inferred parameter 'idFrom'"},
		{"countTicketsByIdToAndIdBetween", "duplicate inferred parameter 'idTo'"},
		{"listTicketsByPage", "pagination reserves parameter 'page'"},
		{"listTicketsByPageSize", "pagination reserves parameter 'pageSize'"},
		{"listTicketsById(page: Int): [Ticket]", "pagination reserves parameter 'page'"},
		{"listTicketsById(page: Int): [Ticket] @paginate", "automatically injects 'page'"},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			result := analyze(t, model+"api "+sample.declaration)
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, sample.diagnostic) {
				t.Fatalf("want one error containing %q, got %v", sample.diagnostic, result.Errors)
			}
		})
	}
	for _, declaration := range []string{
		"listTicketsByTitleContainingOrSummaryContaining(title: String, summary: String)",
		"listTicketsByPage(sheet: Int): [Ticket]",
		"listTicketsByPage(sheet: Int): [Ticket] @paginate",
		"listTop2TicketsByPage",
		"listTicketsByPageBetween",
		"listTicketsByPageIn",
		"listTicketsOrderByPage",
		"countTicketsByPage",
		"countTicketsById(page: Int): Int",
		"countTicketsByIdBetweenAndIdNext",
	} {
		t.Run(declaration, func(t *testing.T) {
			expectNoErrors(t, analyze(t, model+"api "+declaration))
		})
	}
}

func TestInferredListRequiresPositiveFixedWindow(t *testing.T) {
	const model = "model Ticket @noTime { id: Int @id }\n"
	for _, declaration := range []string{
		"listTop0Tickets",
		"listFirst0Tickets(): [Ticket] @paginate",
	} {
		expectError(t, analyze(t, model+"api "+declaration), "invalid limit after Top or First")
	}
	expectNoErrors(t, analyze(t, model+"api listTop1Tickets\napi listTickets"))
}

func TestInferredParameterNamesAcrossWideDeclarations(t *testing.T) {
	const model = `model Ticket @noTime {
  id: Int @id p0: Int p1: Int p2: Int p3: Int p4: Int p5: Int p6: Int p7: Int p8: Int
}
`
	const conditions = "ByP0AndP1AndP2AndP3AndP4AndP5AndP6AndP7AndP8"
	result := analyze(t, model+"api countTicket"+conditions+"\napi existsTicket"+conditions+"\napi listTickets"+conditions+"OrP8")
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "duplicate inferred parameter 'p8' in API 'listTickets") {
		t.Fatalf("expected one duplicate from the last API, got %v", result.Errors)
	}
}

func TestInferredNamesRejectInvalidColumnOperations(t *testing.T) {
	for _, sample := range []struct{ name, want string }{
		{"countTicketByElapsedGreaterThan", "Ticket.elapsed"},
		{"listTicketsByElapsedIn", "Ticket.elapsed"},
		{"getTicketByIdOrElapsedNotIn", "Ticket.elapsed"},
		{"countTicketByRawBetween", "Ticket.raw"},
		{"existsTicketByDataNotIn", "Ticket.data"},
		{"deleteTicketByDataLessThanOrEnabledTrue", "Ticket.data"},
		{"deleteTicketByTitleAndRefLessThan", "Ticket.ref"},
		{"deleteTicketByEnabledGreaterThan", "Ticket.enabled"},
		{"countTicketByStateBetween", "Ticket.state"},
		{"getTicketByTitleFalse", "Ticket.title"},
		{"listTicketsByIdTrueOrTitle", "Ticket.id"},
		{"countTicketsByIdLike", "Ticket.id"},
		{"countTicketsByRefIgnoreCase", "Ticket.ref"},
		{"existsTicketByEnabledStartingWith", "Ticket.enabled"},
		{"getTicketByRawContaining(keyword: String): Ticket", "Ticket.raw"},
		{"getTicketByYears", "Ticket.years"},
		{"getTicketByYearsIn", "Ticket.years"},
		{"deleteTicketByNotesIsNotNull", "Ticket.notes"},
		{"countTicketByNotes", "Ticket.notes"},
		{"listTicketsOrderByNotes", "Ticket.notes"},
		{"existsTicketByTotal", "Ticket.total"},
		{"listTicketsOrderByTotal", "Ticket.total"},
		{"getTicketByIdOrderByTitle", "OrderBy requires a list"},
		{"countTicketByIdOrderByTitle", "OrderBy requires a list"},
		{"existsTicketOrderById", "OrderBy requires a list"},
		{"deleteTicketByIdOrderByTitle", "OrderBy requires a list"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectError(t, analyze(t, inferredClauseModel+"api "+sample.name), sample.want)
		})
	}
}

func TestInferredNamesKeepSupportedColumnOperations(t *testing.T) {
	for _, name := range []string{
		"getTicketByTitleContaining", "countTicketByTitleBetween", "existsTicketByTitleLessThan",
		"countTicketsByState", "countTicketByStateIn", "getTicketByStateNot", "deleteTicketByEnabledNotIn",
		"countTicketByIdAndEnabledTrueOrTitleIsNull", "listTicketsByEnabledFalseOrderByTitleDesc",
		"countTicketByRaw", "countTicketByDataNot", "countTicketByDataIsNull", "getTicketByElapsed",
		"countTicketByElapsedNot", "countTicketByYearsIsNotNull", "getTicketByRefNotIn",
		"listTicketsByCreatedAtAfterOrderByUpdatedAtDesc", "countTicketByCreatedAtBetween",
	} {
		t.Run(name, func(t *testing.T) {
			expectNoErrors(t, analyze(t, inferredClauseModel+"api "+name))
		})
	}
	expectError(t, analyze(t, `interface Entry { rank: Int } model Book : Entry { id: Int @id }
api deleteBookByRankContaining(keyword: String): Int`), "Book.rank")
	expectNoErrors(t, analyze(t, `model Ticket { id: Int @id }
api countTicketByIdTrue(): Int { return 1 }`))
}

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

func TestSignedInferredAPIsReportRejectedNames(t *testing.T) {
	for _, test := range []struct {
		name       string
		signature  string
		diagnostic string
	}{
		{"listItemsBy", "(score: Int): [Item]", "missing field name after By"},
		{"listItemsBy", "(): [Item]", "missing field name after By"},
		{"listItemsByOrderByScore", "(): [Item]", "missing field name after By"},
		{"listTop999999999999999999999999999999Items", "(): [Item]", "invalid limit"},
		{"listFirst999999999999999999999999999999ItemsByScore", "(score: Int): [Item]", "invalid limit"},
		{"listItemsByMissing", "(score: Int): [Item]", "unknown field 'missing'"},
		{"listItemsOrderByMissing", "(): [Item]", "unknown field 'missing'"},
		{"listItemsByScoreAnd", "(score: Int): [Item]", "missing field name after And"},
	} {
		t.Run(test.name+test.signature, func(t *testing.T) {
			result := analyze(t, inferredParameterModel+"api "+test.name+test.signature)
			declaration := result.Files[0].APIs[0]
			if len(result.Errors) != 1 || result.Errors[0].Pos != declaration.Pos ||
				!strings.Contains(result.Errors[0].Message, test.diagnostic) {
				t.Fatalf("want one API diagnostic at %v containing %q; got %v", declaration.Pos, test.diagnostic, result.Errors)
			}
		})
	}
}

func TestBareInferredAPIsReportRejectedNames(t *testing.T) {
	for _, test := range []struct{ name, diagnostic string }{
		{"listItemsOrderByMissing", "unknown field 'missing'"},
		{"listTop999999999999999999999999999999Items", "invalid limit"},
		{"listFirst999999999999999999999999999999ItemsByScore", "invalid limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := analyze(t, inferredParameterModel+"api "+test.name)
			if len(result.Errors) != 1 || result.Errors[0].Pos != result.Files[0].APIs[0].Pos ||
				!strings.Contains(result.Errors[0].Message, test.diagnostic) {
				t.Fatalf("expected one diagnostic %q at the bare API declaration; got %v", test.diagnostic, result.Errors)
			}
		})
	}
	expectError(t, analyze(t, "model OrderBy @noTime { id: Int @id }\napi listOrderBy"), "cannot be inferred")
}

func TestInferredManagedTimestampsFollowStorage(t *testing.T) {
	for _, test := range []struct{ model, api, diagnostic string }{
		{"", "getItemByCreatedAt(value: DateTime): Item", ""},
		{"", "listItemsOrderByUpdatedAtDesc(): [Item]", ""},
		{"", "listItemsByCreatedAtBetween(from: DateTime, to: DateTime): [Item]", ""},
		{"", "listItemsByUpdatedAtNotIn(values: [DateTime]): [Item]", ""},
		{"", "getItemByCreatedAt(value: String): Item", "expected DateTime"},
		{"", "getItemByCreatedAtContaining(value: String): Item", "unknown field"},
		{"", "listItemsOrderByDeletedAt", "unknown field 'deletedAt'"},
		{"@noTime", "getItemByUpdatedAt", "unknown field 'updatedAt'"},
		{"@noTime", "listItemsOrderByCreatedAt(): [Item]", "unknown field 'createdAt'"},
		{"@noTime @soft", "listItemsOrderByDeletedAt(): [Item]", ""},
		{"@soft", "listItemsByDeletedAtIsNull", ""},
	} {
		t.Run(test.api+" "+test.model, func(t *testing.T) {
			result := analyze(t, "model Item "+test.model+" { id: Int @id }\napi "+test.api)
			if test.diagnostic == "" {
				expectNoErrors(t, result)
			} else {
				expectError(t, result, test.diagnostic)
			}
		})
	}
	expectNoErrors(t, analyze(t, "model Item @noTime { id: Int @id createdAt: DateTime }\napi getItemByCreatedAt(value: DateTime): Item"))
}

func TestStreamContractDoesNotInferQueryParametersFromItsName(t *testing.T) {
	expectNoErrors(t, analyze(t, inferredParameterModel+`
event Changed(value: Int)
api getItem(score: Int): Int @stream(Changed)
api listItemsBy(score: Int): Int @stream(Changed)
`))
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

func TestSignedInferredAPIsResolveInheritedFieldsAcrossFiles(t *testing.T) {
	files := []*ast.File{
		parseFileWithName(t, "interface Ranked { rank: Int }", "ranked.luxo"),
		parseFileWithName(t, "model Item : Ranked @noTime { id: Int @id }", "item.luxo"),
		parseFileWithName(t, `
model Other : Ranked @noTime { id: Int @id }
api listOthersOrderByRank(): [Other]
api getOtherByRank(rank: Int): Other
`, "other.luxo"),
	}
	expectNoErrors(t, Analyze(files))
}

func TestSignedInferredCompleteFieldKeepsOperatorParameterTypes(t *testing.T) {
	const model = `model Item @noTime { id: Int @id score: Int scoreIn: Boolean }
`
	for _, signature := range []string{"(): [Item]", "(values: [Int]): [Item]"} {
		expectNoErrors(t, analyze(t, model+"api listItemsByScoreIn"+signature))
	}
	expectError(t, analyze(t, model+"api listItemsByScoreIn(value: Boolean): [Item]"), "inferred parameter")
}

func TestUnresolvedInferredFieldDoesNotInventAnotherType(t *testing.T) {
	a := &Analyzer{}
	lookup := inferredNameFieldResolver{analyzer: a}
	lookup.check(&ast.ModelDecl{Name: "External"}, inferred.InferClause{Field: "id", Op: "eq"}, false)
	if supportsInferredPredicate(&ResolvedType{Kind: TypeInt}, "unknown") {
		t.Fatal("unknown predicate accepted")
	}
}

func TestInferredNameFieldResolverKeepsInterleavedDeclarations(t *testing.T) {
	declaration := func(name, file, field string) *ast.ModelDecl {
		return &ast.ModelDecl{Name: name, Pos: token.Position{File: file, Line: 1}, Fields: []*ast.FieldDecl{{Name: field}}}
	}
	first := declaration("Item", "item.luxo", "alpha")
	other := declaration("Other", "other.luxo", "beta")
	shadow := declaration("Item", "shadow.luxo", "gamma")
	inherited := declaration("Item", "item.luxo", "rank")
	inherited.Parents = []string{"Ranked"}
	extension := declaration("Item", "", "label")
	wrongCount := declaration("Item", "item.luxo", "alpha")
	wrongCount.Fields = append(wrongCount.Fields, &ast.FieldDecl{Name: "extra"})
	unresolved := declaration("Unknown", "unknown.luxo", "omega")
	wrongKind := declaration("EnumLike", "enum.luxo", "tag")
	a := newAnalyzer()
	a.types["EnumLike"] = &ResolvedType{Kind: TypeEnum, Pos: wrongKind.Pos}
	a.types["Item"] = &ResolvedType{Kind: TypeModel, Pos: first.Pos, Fields: map[string]*FieldInfo{"alpha": {Name: "alpha"}}}
	a.types["Other"] = &ResolvedType{Kind: TypeModel, Pos: other.Pos, Fields: map[string]*FieldInfo{"beta": {Name: "beta"}}}
	lookup := inferredNameFieldResolver{analyzer: a}
	for _, test := range []struct {
		model      *ast.ModelDecl
		name, want string
	}{
		{first, "Alpha", "alpha"}, {first, "Missing", ""}, {other, "Beta", "beta"},
		{shadow, "Gamma", "gamma"}, {first, "Alpha", "alpha"}, {inherited, "Rank", "rank"},
		{extension, "Label", "label"}, {wrongCount, "Extra", "extra"}, {other, "Beta", "beta"},
		{unresolved, "Omega", "omega"}, {wrongKind, "Tag", "tag"},
	} {
		got, ok := lookup.find(test.model, test.name)
		want, wantOK := stockInferredNameFieldForTest(a, test.model, test.name)
		if got != test.want || ok != (test.want != "") || got != want || ok != wantOK {
			t.Fatalf("model %s/%s field %s = (%q,%v), stock (%q,%v)", test.model.Name, test.model.Pos.File, test.name, got, ok, want, wantOK)
		}
	}
}

func stockInferredNameFieldForTest(a *Analyzer, model *ast.ModelDecl, name string) (string, bool) {
	resolved := a.types[model.Name]
	if len(model.Parents) != 0 || model.Pos.File == "" || resolved == nil || resolved.Kind != TypeModel || resolved.Pos != model.Pos || len(resolved.Fields) != len(model.Fields) {
		return inferred.MatchNameField(model, name)
	}
	if field, ok := inferred.LookupNameField(resolved.Fields, name); ok {
		return field.Name, true
	}
	return "", false
}

func TestInferredNameFieldResolverDoesNotAllocateOrOutlivePass(t *testing.T) {
	model := &ast.ModelDecl{Name: "Item", Pos: token.Position{File: "item.luxo", Line: 1}, Fields: []*ast.FieldDecl{{Name: "score"}, {Name: "scoreIn"}}}
	a := newAnalyzer()
	a.types["Item"] = &ResolvedType{Kind: TypeModel, Pos: model.Pos, Fields: map[string]*FieldInfo{"score": {Name: "score"}, "scoreIn": {Name: "scoreIn"}}}
	models := map[string]*ast.ModelDecl{"Item": model}
	if got := testing.AllocsPerRun(20, func() {
		lookup := inferredNameFieldResolver{analyzer: a}
		if issue := inferred.CheckName("listItemsByScoreIn", models, nil, lookup.find); issue.Kind != inferred.NameValid {
			t.Fatal(issue)
		}
	}); got != 0 {
		t.Fatalf("pass-local field resolver allocations = %v", got)
	}
	// A later pass on the same source pointer must select its fresh index.
	model.Fields = []*ast.FieldDecl{{Name: "changed"}}
	a.types["Item"].Fields = map[string]*FieldInfo{"changed": {Name: "changed"}}
	later := inferredNameFieldResolver{analyzer: a}
	if got, ok := later.find(model, "Changed"); !ok || got != "changed" {
		t.Fatalf("later pass retained an old field index: %q,%v", got, ok)
	}
}

func TestSignedInferredNamesKeepInterleavedModelCatalogs(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Text @noTime { id: Int @id label: String }
model Number @noTime { id: Int @id count: Int }
interface Ranked { rank: Int }
model Entry : Ranked @noTime { id: Int @id }
api getTextByLabel(value: String): Text
api getNumberByCount(value: Int): Number
api listTextsByLabel(): [Text]
api getEntryByRank(value: Int): Entry
api listNumbersOrderByCount(): [Number]
api listTextsOrderByLabel(): [Text]
`))
}
