package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/sourcecontext"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

const contextFieldFixture = `model Order @crud(only: [get]) @noTime {
 id: Int @id
 status: String
 note: String? @hidden
}
model Shipment @noTime { id: Int @id status: String }
fn pending(item: Order): Boolean { return item.status == "pending" }
api waiting(item: Order): Boolean { return pending(item) }
api closeOrder(id: Int): Int { return Order.where(id:id).update(status:"closed") }
api countStatus(name: String): Int { return Order.where(status: name).count() }
api other(shipment: Shipment): String { return shipment.status }
api listOrders(limit: Int = 20): Int { return limit }`

func TestContextFieldEncryptionDescribesStorageWithoutValues(t *testing.T) {
	const input = `model Record @noTime { id: Int @id note: String? = "fixture-private-value" @encrypt }
api lookup(id: Int): Record? { return Record.find(id) }`
	writeGlobalGenerationProject(t, map[string]string{"shop/api": input})
	before := addProjectSnapshot(t)
	var output bytes.Buffer
	if err := contextCommand(t, &output, "Record.note"); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Field struct {
			Storage struct {
				Encrypted bool   `json:"encrypted"`
				Action    string `json:"action"`
			} `json:"storage"`
			Wire wireReport `json:"wire"`
		} `json:"field"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || !result.Field.Storage.Encrypted ||
		!strings.Contains(result.Field.Storage.Action, "离线转换") || len(result.Field.Wire.Changes) != 0 ||
		strings.Contains(output.String(), "fixture-private-value") {
		t.Fatalf("wrong storage context: %v %s", err, &output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestContextByNameAndField(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": contextFieldFixture})
	before := addProjectSnapshot(t)
	full := querySource(t, "Order")
	if full.Module != "shop" || len(full.Declarations) != 1 || full.Declarations[0].Name != "Order" {
		t.Fatal(full)
	}
	automatic := querySource(t, "getOrder")
	if len(automatic.Declarations) != 1 || automatic.Declarations[0].Kind != "crud" {
		t.Fatal(automatic)
	}
	report := querySource(t, "Order.status")
	f := report.Field
	if report.Module != "shop" || f == nil || f.Owner != "Order" || f.Name != "status" || f.Kind != "model" || f.Type != "String" || f.At != "origin/shop/api.luxo:3:2" {
		t.Fatalf("field metadata %+v", f)
	}
	checkOrderUse(t, f)
	other := querySource(t, "shop/Order.note").Field
	if other == nil || !other.Nullable || !slices.Contains(other.Directives, "hidden") || len(other.Wire.Affected) != 0 {
		t.Fatal(other)
	}
	param := querySource(t, "listOrders.limit").Field
	if param == nil || !param.Default || param.Kind != "api" || param.Type != "Int" || param.At == "" || !slices.Equal(param.Wire.Affected, []string{"listOrders"}) {
		t.Fatal(param)
	}
	assertAddProjectSnapshot(t, before)
}

func TestContextParamAndContractUseSameSource(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": contextFieldFixture})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "release.lock", string(contractFile(t, "luxo.lock")))
	writeCoverageFile(t, checkPath, strings.Replace(contextFieldFixture, "limit: Int = 20", "limit: Int", 1))
	snapshot := addProjectSnapshot(t)
	report := querySource(t, "shop/listOrders.limit")
	check := checkIssue(t, checkJSON(t, false), "contract.default_changed")
	f := report.Field
	if f == nil || f.Default || !f.Wire.BaselineFound || f.Wire.Baseline != "luxo.lock" || len(f.Wire.Changes) != 1 {
		t.Fatalf("%+v", f)
	}
	c := f.Wire.Changes[0]
	if c.Code != check.Code || c.Range != check.Range || c.Change.Path != check.Change.Path || c.Change.After != "required" {
		t.Fatal(c)
	}
	assertAddProjectSnapshot(t, snapshot)
	setGenerationFlag(t, "allow-breaking", "true")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	if f := querySource(t, "listOrders.limit").Field; len(f.Wire.Changes) != 0 {
		t.Fatal(f)
	}
	cmd := newContextCommand()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"listOrders.limit", "--base-lock", "release.lock"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var historical sourceReport
	if json.Unmarshal(output.Bytes(), &historical) != nil || historical.Field.Wire.Baseline != "release.lock" || len(historical.Field.Wire.Changes) != 1 {
		t.Fatal(output.String())
	}
}

func TestContextDeletedAndUnknownFields(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": contextFieldFixture})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, checkPath, strings.Replace(contextFieldFixture, "note: String? @hidden", "", 1))
	f := querySource(t, "Order.note").Field
	if f.Wire.Found || !f.Wire.BaselineFound || f.At != "" || len(f.Wire.Changes) == 0 || f.Wire.Changes[0].Code != "contract.removed" {
		t.Fatal(f)
	}
	for _, v := range []string{"Order.typo", ".status", "Order.", "Order.status.bad", "missing/Order.status", "shop/Order.status/x", "shop/", "Order..name", "/Order.status", "Unknown.id"} {
		var output bytes.Buffer
		if err := contextCommand(t, &output, v); err == nil || output.Len() != 0 {
			t.Fatalf("accepted %q %s", v, output.String())
		}
	}
	writeCoverageFile(t, "luxo.lock", `{"version":2}`)
	var out bytes.Buffer
	if err := contextCommand(t, &out, "Order.status"); err == nil || out.Len() > 0 {
		t.Fatal(err, out.String())
	}
}

func TestContextBadExplicitBaseline(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": checkAPI})
	for _, args := range [][]string{{"--base-lock", "missing.lock", "listOrders.limit"}, {"--base-lock=", "listOrders.limit"}, {"--base-lock", "old.lock", "shop"}, {"--base-lock", "old.lock"}} {
		cmd := newContextCommand()
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || output.Len() != 0 {
			t.Fatal(args, err, output.String())
		}
	}
}
func TestContextLocatesNamedSetterAndValueIndependently(t *testing.T) {
	source := `enum State { OPEN CLOSED }
model Order @noTime { id: Int @id state: State count: Int }
api close(id: Int): Int { return Order.where(id: id).update(state: State.CLOSED) }
api mirror(row: Order): Int { return Order.where(state: row.state).count() }
api copy(row: Order): Int { return Order.where(id: row.id).update(count: row.count + 1) }`
	writeGlobalGenerationProject(t, map[string]string{"shop/api": source})
	for _, key := range []string{"state", "count"} {
		f := querySource(t, "Order."+key).Field
		minimum := map[string]int{"state": 3, "count": 2}
		if len(f.Sites) < minimum[key] {
			t.Fatalf("missed use %+v", f)
		}
		for _, s := range f.Sites {
			line := strings.Split(source, "\n")[s.Range.Start.Line]
			want, mark := strings.Index(line, key+":"), key+":"
			if s.Kind == "read" {
				want, mark = strings.LastIndex(line, "."+key)+1, "."+key
			}
			if s.Expression || s.Range.Start.Character != want || s.Range.End.Character != want+len(key) {
				t.Errorf("wanted %s @%d in %q, got %+v", mark, want, line, s)
			}
		}
	}
}

func TestContextTypeGeneratedAndInvalidWire(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": `type Filter { state: String }
model Order @noTime @crud(only: [get]) { id: Int @id @auto }
api filtered(value: Filter): String { return value.state }`})
	if f := querySource(t, "Filter.state").Field; f.Kind != "type" || f.Type != "String" || !slices.Equal(f.Entries, []string{"shop.filtered"}) {
		t.Fatal(f)
	}
	if f := querySource(t, "getOrder.id").Field; f.Kind != "generated" || !f.Incomplete || f.Type != "Int" || !f.Wire.Found {
		t.Fatal(f)
	}
	writeCoverageFile(t, checkPath, `api duplicate(): Int {return 1}
api duplicate(): Int {return 2}`)
	var out bytes.Buffer
	if err := contextCommand(t, &out, "duplicate.id"); err == nil || out.Len() > 0 {
		t.Fatal(out.String(), err)
	}
	checkIssue(t, checkJSON(t, false), "contract.compile")
}

func TestContextAmbiguousModuleAndParameters(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": `event Change(id: Int)
api sample(value: String, limit: Int = 4): Int { return limit }`, "audit/main": `on Change { }`})
	for _, key := range []string{"Change", "missing/sample", "sample.absent"} {
		var out bytes.Buffer
		if err := contextCommand(t, &out, key); err == nil || out.Len() != 0 {
			t.Fatalf("selector %s: %s %v", key, out.String(), err)
		}
	}
	if f := querySource(t, "shop/sample.limit").Field; f.Type != "Int" || !f.Default {
		t.Fatal(f)
	}
}
func TestContextRangesKeepExpressionWhenLabelIsLost(t *testing.T) {
	const src = "Order.update(price: compute(a, status: b).x + c, state: State.CLOSED)"
	tokens, errors := lexer.New(src, checkPath).Tokenize()
	if len(errors) != 0 {
		t.Fatal(errors)
	}
	project := sourceProject{tokens: map[string][]token.Token{checkPath: tokens}, sources: map[string]string{checkPath: src}}
	for _, tok := range tokens {
		if tok.Type != token.Plus {
			continue
		}
		site := sourcecontext.Site{Position: tok.Pos, File: checkPath, Named: true, Kind: "write"}
		if got := project.fieldSite(site, "price"); got.Expression || got.Range.Start.Character != strings.Index(src, "price") {
			t.Fatal(got)
		}
		if got := project.fieldSite(site, "status"); !got.Expression || got.Range.Start.Character != strings.Index(src, "+") {
			t.Fatal(got)
		}
	}
}
func TestContextInferredAndGeneratedInputs(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"orders": `model Order @crud(only: [create]) @noTime {
  id: Int @id @auto
  status: String
  labels: [String]?
}
api getOrderByStatus
`})
	if f := querySource(t, "createOrder.labels").Field; f.Type != "String" || !f.List || !f.Nullable || f.Kind != "generated" || !f.Wire.Found {
		t.Fatal(f)
	}
	if f := querySource(t, "getOrderByStatus.status").Field; f.Type != "String" || f.Kind != "api" || f.At != "" || !f.Wire.Found {
		t.Fatal(f)
	}
}

func checkOrderUse(t *testing.T, f *fieldReport) {
	t.Helper()
	if len(f.Sites) != 3 || !slices.Equal(f.Entries, []string{"shop.closeOrder", "shop.countStatus", "shop.waiting"}) || f.Incomplete {
		t.Fatalf("reads and writes: %+v", f)
	}
	for i, kind := range []string{"read", "write", "filter"} {
		s := f.Sites[i]
		if s.Kind != kind || s.File != checkPath || s.Subject == "" || s.Range.End.Character-s.Range.Start.Character != 6 {
			t.Fatal(s)
		}
	}
	if f.Wire.Baseline != "" || !f.Wire.Found || !slices.Equal(f.Wire.Affected, []string{"getOrder", "svc:batchLoad:Order", "waiting"}) || len(f.Wire.Changes) > 0 {
		t.Fatalf("wire exposure %+v", f.Wire)
	}
}

func TestContextCompositeUnique(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": `
model Membership @noTime @unique(fields: [accountId, "teamId"]) { id: Int @id accountId: Int teamId: Int }
api roster(): [Membership] {return Membership.all()}
`})
	for _, name := range []string{"accountId", "teamId"} {
		f := querySource(t, "Membership."+name).Field
		if len(f.Sites) != 1 || len(f.Entries) != 0 || slices.Contains(f.Directives, "unique") {
			t.Fatalf("model constraint must not imply a field constraint or read: %+v", f)
		}
		site := f.Sites[0]
		if site.Kind != "unique" || site.Subject != "shop.Membership(accountId, teamId)" || site.Expression || site.Range.End.Character-site.Range.Start.Character != len(name) {
			t.Fatalf("wrong unique constraint site: %+v", site)
		}
	}
}

func TestContextRelationPath(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": `
model User @noTime { id: Int @id ref: String teams: [Team] @via(memberships.team) memberships: [Membership] @by(ref -> account) }
model Membership @noTime { id: Int @id account: String teamId: Int team: Team }
model Team @noTime { id: Int @id name: String }
api roster(): [User] {return User.all()}
`})
	before := addProjectSnapshot(t)
	f := querySource(t, "User.teams").Field
	if f.Relation == nil || f.Relation.Via != "memberships.team" || len(f.Relation.Hops) != 2 {
		t.Fatal(f)
	}
	want := []relationHop{
		{Field: "User.memberships", Local: "User.ref", Target: "Membership.account"},
		{Field: "Membership.team", Local: "Membership.teamId", Target: "Team.id", Inferred: true},
	}
	if !slices.Equal(f.Relation.Hops, want) {
		t.Fatal(f.Relation.Hops)
	}
	first := querySource(t, "User.memberships").Field
	if first.Relation == nil || first.Relation.Via != "" || !slices.Equal(first.Relation.Hops, want[:1]) {
		t.Fatal(first)
	}
	for _, tc := range []struct{ path, subject, selected string }{
		{"User.memberships", "shop.User.teams", "memberships"},
		{"Membership.team", "shop.User.teams", "team"},
		{"User.ref", "shop.User.memberships", "ref"},
		{"Membership.account", "shop.User.memberships", "account"},
	} {
		report := querySource(t, tc.path).Field
		if len(report.Sites) != 1 || len(report.Entries) != 0 {
			t.Fatalf("missing relation site or inferred runtime read for %s: %+v", tc.path, report)
		}
		site := report.Sites[0]
		if site.Kind != "relation" || site.Subject != tc.subject || site.Expression ||
			site.Range.End.Character-site.Range.Start.Character != len(tc.selected) {
			t.Fatalf("imprecise relation site for %s: %+v", tc.path, site)
		}
	}
	if f := querySource(t, "Team.name").Field; f.Relation != nil {
		t.Fatal(f)
	}
	assertAddProjectSnapshot(t, before)
}

func TestLocalExtensionContextUsesEffectiveRelationAndSourceSites(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"notes/models": `model Base @noTime { key: Int @id }
model Note : Base @noTime { id: String ownerId: Int }
model User @noTime { id: Int @id }
model Tag @noTime { id: Int @id noteKey: Int }`,
		"notes/relations": `extend Note { id: String tags: [Tag] owner: User @by(ownerId -> id) }`,
	})
	if got := querySource(t, "Note").Declarations; len(got) != 2 {
		t.Fatalf("source declarations merged: %+v", got)
	}
	for _, hop := range []relationHop{
		{Field: "Note.tags", Local: "Note.key", Target: "Tag.noteKey", Inferred: true},
		{Field: "Note.owner", Local: "Note.ownerId", Target: "User.id"},
	} {
		f := querySource(t, hop.Field).Field
		if f.Relation == nil || f.Incomplete || !slices.Equal(f.Relation.Hops, []relationHop{hop}) || !strings.HasPrefix(f.At, "origin/notes/relations.luxo:") {
			t.Fatalf("missing effective relation or source: %+v", f)
		}
	}
	uses := querySource(t, "Note.ownerId").Field.Sites
	if len(uses) != 1 || uses[0].File != "origin/notes/relations.luxo" {
		t.Fatalf("incorrect local relation sites: %+v", uses)
	}
}

func TestContextIncompleteProjection(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/api": `model User @noTime { id: Int @id memberships: [Membership] teams: [Team] @via(memberships.team) }
model Membership @noTime { id: Int @id userId: Int teamId: Int team: Team }
model Team @noTime { id: Int @id }`})
	p, issues := readSourceProject()
	if p == nil {
		t.Fatal(issues)
	}
	for _, missing := range []string{"User", "Membership", "Team", "User.memberships", "Membership.team"} {
		t.Run(missing, func(t *testing.T) {
			models := inferred.Models(p.files)
			root, part, found := strings.Cut(missing, ".")
			if found {
				model := *models[root]
				model.Fields = slices.Clone(model.Fields)
				for i, field := range model.Fields {
					if field.Name == part {
						model.Fields = slices.Delete(model.Fields, i, i+1)
						break
					}
				}
				models[root] = &model
			} else {
				delete(models, root)
			}
			entry := fieldReport{Owner: "User"}
			entry.Name = "teams"
			entry.describeRelation(models)
			if !entry.Incomplete || entry.Relation != nil {
				t.Fatalf("invalid data yielded a projection: %+v", entry)
			}
		})
	}
}
