package changes

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

const publicTypeFixture = `
enum State { Zulu Alpha Middle }
type Empty {}
type Detail { label: String = "shown" note: String? state: State secret: String @hidden }
sealed Choice { Ready(detail: Detail, tags: [String]?, retries: Int = 2, state: State) Pending }
type Output { detail: Detail? choice: Choice states: [State] }
api getOutput(): Output @native
`

func TestValidatePublicTypesMatchesCompilerOutput(t *testing.T) {
	dir := compiledProject(t, publicTypeFixture)
	lf, doc := readTypeFixture(t, dir)
	checkPublicTypes(t, lf, doc, "")
	if !slices.Equal(doc.Enums["State"].Values, []string{"Zulu", "Alpha", "Middle"}) {
		t.Fatalf("validation reordered the schema enum: %v", doc.Enums["State"].Values)
	}
	slices.Reverse(doc.Types["Output"].Fields)
	slices.Reverse(doc.Sealeds["Choice"].Variants)
	slices.Reverse(publicChoiceReady(doc).Fields)
	slices.Sort(doc.Enums["State"].Values)
	checkPublicTypes(t, lf, doc, "")
}

func TestValidatePublicTypesRejectsStaleAndInvalidMetadata(t *testing.T) {
	dir := compiledProject(t, publicTypeFixture)
	for _, tc := range []struct {
		name, want string
		edit       func(*schema.Schema)
	}{
		{"missing type", "Output", func(d *schema.Schema) { delete(d.Types, "Output") }},
		{"extra type", "Extra", func(d *schema.Schema) { d.Types["Extra"] = &schema.TypeDecl{Name: "Extra", Module: "shop"} }},
		{"type service", "Output", func(d *schema.Schema) { d.Types["Output"].Module = "old" }},
		{"missing field", "Output", func(d *schema.Schema) { d.Types["Output"].Fields = d.Types["Output"].Fields[1:] }},
		{"extra field", "Output", func(d *schema.Schema) {
			t := d.Types["Output"]
			t.Fields = append(t.Fields, schema.Field{ID: 41, Name: "retired", Type: schema.FieldString, TypeName: "String"})
		}},
		{"field id", "Output.detail", func(d *schema.Schema) { d.Types["Output"].Fields[0].ID = 41 }},
		{"type rename", "Output.detail", func(d *schema.Schema) { d.Types["Output"].Fields[0].TypeName = "Empty" }},
		{"shape", "Output.states", func(d *schema.Schema) { d.Types["Output"].Fields[2].IsList = false }},
		{"nested value relation", "Output.detail", func(d *schema.Schema) { d.Types["Output"].Fields[0].Relation = false }},
		{"bad field kind", "Output.states", func(d *schema.Schema) { d.Types["Output"].Fields[2].Type = schema.FieldString }},
		{"type default", "Detail.label", func(d *schema.Schema) { d.Types["Detail"].Fields[0].HasDefault = false }},
		{"nullable needs no default", "Detail.note", func(d *schema.Schema) { d.Types["Detail"].Fields[1].HasDefault = true }},
		{"hidden field exposed", "Detail", func(d *schema.Schema) {
			t := d.Types["Detail"]
			t.Fields = append(t.Fields, schema.Field{ID: 3, Name: "secret", Type: schema.FieldString, TypeName: "String"})
		}},
		{"duplicate field", "duplicate", func(d *schema.Schema) { d.Types["Output"].Fields[1] = d.Types["Output"].Fields[0] }},
		{"missing sealed", "Choice", func(d *schema.Schema) { delete(d.Sealeds, "Choice") }},
		{"extra sealed", "Extra", func(d *schema.Schema) { d.Sealeds["Extra"] = &schema.Sealed{Name: "Extra", Module: "shop"} }},
		{"sealed service", "Choice", func(d *schema.Schema) { d.Sealeds["Choice"].Module = "old" }},
		{"payload masquerading as type", "Choice.Ready", func(d *schema.Schema) {
			d.Types["Choice.Ready"] = &schema.TypeDecl{Name: "Choice.Ready", Module: "shop"}
		}},
		{"missing variant", "Choice", func(d *schema.Schema) { d.Sealeds["Choice"].Variants = d.Sealeds["Choice"].Variants[1:] }},
		{"variant name", "Choice.Unknown", func(d *schema.Schema) { publicChoiceReady(d).Name = "Unknown" }},
		{"variant id", "Choice.Ready", func(d *schema.Schema) { publicChoiceReady(d).ID = 41 }},
		{"payload field missing", "Choice.Ready", func(d *schema.Schema) {
			v := publicChoiceReady(d)
			v.Fields = v.Fields[1:]
		}},
		{"payload scalar with type name", "Choice.Ready.retries", func(d *schema.Schema) {
			publicChoiceReady(d).Fields[2].TypeName = "Int"
		}},
		{"payload field id", "Choice.Ready.retries", func(d *schema.Schema) { publicChoiceReady(d).Fields[2].ID = 41 }},
		{"payload field shape", "Choice.Ready.tags", func(d *schema.Schema) { publicChoiceReady(d).Fields[1].Nullable = false }},
		{"payload default", "Choice.Ready.retries", func(d *schema.Schema) { publicChoiceReady(d).Fields[2].HasDefault = false }},
		{"payload field kind", "Choice.Ready.state", func(d *schema.Schema) {
			f := &publicChoiceReady(d).Fields[3]
			f.Type = schema.FieldString
			f.TypeName = ""
		}},
		{"duplicate payload field", "duplicate", func(d *schema.Schema) { publicChoiceReady(d).Fields[1] = publicChoiceReady(d).Fields[0] }},
		{"missing enum", "State", func(d *schema.Schema) { delete(d.Enums, "State") }},
		{"extra enum", "Extra", func(d *schema.Schema) { d.Enums["Extra"] = &schema.Enum{Name: "Extra", Values: []string{"Unexpected"}} }},
		{"enum name", "State", func(d *schema.Schema) { d.Enums["State"].Name = "OldState" }},
		{"enum value changed", "State", func(d *schema.Schema) { d.Enums["State"].Values[2] = "Gone" }},
		{"enum duplicated value", "State", func(d *schema.Schema) { d.Enums["State"].Values[2] = d.Enums["State"].Values[0] }},
		{"enum empty values", "State", func(d *schema.Schema) { d.Enums["State"].Values = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf, doc := readTypeFixture(t, dir)
			tc.edit(doc)
			checkPublicTypes(t, lf, doc, tc.want)
		})
	}
}

func TestValidatePublicTypesRejectsStaleCompilerSnapshot(t *testing.T) {
	old := compiledProject(t, publicTypeFixture)
	for _, next := range []struct{ before, after, want string }{
		{"states: [State]", "states: [State] price: Int?", "Output"},
		{"Zulu Alpha Middle", "Zulu Alpha Gone", "State"},
	} {
		_, oldSchema := readTypeFixture(t, old)
		lf, _ := readTypeFixture(t, compiledProject(t, strings.Replace(publicTypeFixture, next.before, next.after, 1)))
		checkPublicTypes(t, lf, oldSchema, next.want)
	}
}

func TestValidatePublicTypesKeepsRetiredNumbering(t *testing.T) {
	lf := lockfile.New()
	compiledProjectWithLock(t, publicTypeFixture+`
type Removed { unused: Int }
sealed RemovedChoice { Was(value: String) }
`, lf)
	source := strings.Replace(publicTypeFixture, " Pending", "", 1)
	lf, doc := readTypeFixture(t, compiledProjectWithLock(t, source, lf))
	for _, name := range []string{"Removed", "RemovedChoice", "RemovedChoice.Was", "Choice.Pending"} {
		if retired := lf.Types[name]; retired == nil || retired.Service != "" {
			t.Fatalf("fixture did not retire %s: %+v", name, retired)
		}
	}
	checkPublicTypes(t, lf, doc, "")
	doc.Types["Removed"] = &schema.TypeDecl{Name: "Removed", Module: "shop"}
	checkPublicTypes(t, lf, doc, "Removed")
}

func TestValidatePublicTypesAcceptsGeneratedGenericAndEmptyDeclarations(t *testing.T) {
	lf, doc := readTypeFixture(t, compiledProject(t, `
model Item @noTime { id: Int @id }
type Box<T> { value: T }
sealed Uninhabited {}
sealed Wrapper { Boxed(value: Box<Item>) Empty }
api getPage(): Page<Item> @native
api getWrapper(): Wrapper @native
`))
	if decl := doc.Sealeds["Uninhabited"]; decl == nil || len(decl.Variants) != 0 {
		t.Fatalf("expected an empty sealed declaration: %+v", decl)
	}
	checkPublicTypes(t, lf, doc, "")
}

func publicChoiceReady(doc *schema.Schema) *schema.Variant {
	for i := range doc.Sealeds["Choice"].Variants {
		if variant := &doc.Sealeds["Choice"].Variants[i]; variant.Name == "Ready" {
			return variant
		}
	}
	return nil
}

func readTypeFixture(t *testing.T, dir string) (*lockfile.LockFile, *schema.Schema) {
	t.Helper()
	lf, err := lockfile.LoadExisting(filepath.Join(dir, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	doc := new(schema.Schema)
	if err := json.Unmarshal(raw, doc); err != nil {
		t.Fatal(err)
	}
	return lf, doc
}

func checkPublicTypes(t *testing.T, lf *lockfile.LockFile, doc *schema.Schema, want string) {
	t.Helper()
	err := doc.ValidateDeclarations()
	if err == nil {
		err = validatePublicTypes(lf, doc)
	}
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Fatalf("expected error mentioning %q, got %v", want, err)
	}
}
