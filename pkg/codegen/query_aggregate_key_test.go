package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
)

const aggregateKeyAssignmentSource = `
model PurchaseLine @noTime {
  id: Int @id
  purchaseRef: String
  qty: Int
}
model PurchasePreview @noTime {
  id: Int @id
  purchaseRef: String
}
model Purchase @noTime {
  id: Int @id
  ref: String @unique
  previewRef: String @unique
  label: String
  lines: [PurchaseLine] @by(ref -> purchaseRef) @hidden
  previews: [PurchasePreview] @by(previewRef -> purchaseRef) @hidden
  val total: Int get @sum(lines.qty)
}
type PurchaseBox { value: Purchase }
type Receipt { value: Purchase previous: Int }
type Tag { ref: String }

fn move(row: Purchase) { row.ref = "B" }
fn lookup(): Purchase { return Purchase.find(1) }

api changedKey(): PurchaseBox {
  val row = Purchase.find(1)
  row.ref = "B"
  return PurchaseBox { value: row }
}
api changedKeyThroughHelper(): PurchaseBox {
  val row = Purchase.find(1)
  move(row)
  return PurchaseBox { value: row }
}
api changedKeyWithPrevious(): Receipt {
  val row = Purchase.find(1)
  val previous = row.total
  row.ref = "B"
  return Receipt { value: row, previous: previous }
}
api changedKeyInCallback(): [PurchaseBox] {
  return Purchase.all().map {
    it.ref = "B"
    PurchaseBox { value: it }
  }
}
api directModel(): Purchase {
  val row = lookup()
  row.ref = "B"
  return row
}
api changedLabel(): PurchaseBox {
  val row = Purchase.find(1)
  row.label = "updated"
  return PurchaseBox { value: row }
}
api changedPreviewKey(): PurchaseBox {
  val row = Purchase.find(1)
  row.previewRef = "updated"
  return PurchaseBox { value: row }
}
api changedLocal(): PurchaseBox {
  val row = Purchase.find(1)
  var ref = "A"
  ref = "B"
  val tag = Tag { ref: "A" }
  tag.ref = ref
  return PurchaseBox { value: row }
}
`

func TestAggregateRelationKeyAssignment(t *testing.T) {
	input := analyzePermissionFixture(t, aggregateKeyAssignmentSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator().withModelReferences(input)
	const fields = "resolvePurchaseComputedFields(ctx, app,"
	want := map[string]struct {
		assignment string
		before     int
		final      string
	}{
		"changedKey":              {`row.Ref = "B"`, 0, fields},
		"changedKeyThroughHelper": {"app.move(ctx,", 1, fields},
		"changedKeyWithPrevious":  {`row.Ref = "B"`, 1, fields},
		"changedKeyInCallback":    {`.Ref = "B"`, 0, fields},
		"directModel":             {`row.Ref = "B"`, 0, "resolvePurchaseComputed(ctx, app,"},
		"changedLabel":            {`row.Label = "updated"`, 1, ""},
		"changedPreviewKey":       {`row.PreviewRef = "updated"`, 1, ""},
		"changedLocal":            {`tag.Ref = ref`, 1, ""},
	}
	for _, api := range input.Files[0].APIs {
		t.Run(api.Name, func(t *testing.T) {
			checks := want[api.Name]
			c := compiler{generator: g, api: api, models: models, functions: functions, selectionFunctions: selected}
			c.planAPIQueries()
			var out strings.Builder
			g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
			code := out.String()
			left, right, found := strings.Cut(code, checks.assignment)
			if !found || c.deferAggregates != (checks.final != "") || strings.Count(left, fields) != checks.before {
				t.Fatalf("unexpected aggregate plan before %s: %s", checks.assignment, code)
			}
			if checks.final != "" && strings.Count(right, checks.final) != 1 || checks.final == "" && strings.Contains(right, fields) {
				t.Fatalf("unexpected aggregate resolution after %s: %s", checks.assignment, code)
			}
			if api.Name == "directModel" && !strings.Contains(left, `_aggregateRead0.Select(req.Select)`) {
				t.Fatalf("lookup must defer its response aggregate: %s", code)
			}
		})
	}
}
