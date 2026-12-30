package codegen

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedPrivateNamedKeyOutsideProjection(t *testing.T) {
	ctx := &EventContext{remoteLoadCalls: map[string][]loadCallInfo{
		"owner": {{argNames: []string{"label", "_rank"}}},
	}}
	if !ctx.usesEmbeddedPrivateFields(nil) {
		t.Fatal("a private grouping key needs access even if no reader projects it")
	}
}

func TestGeneratedEmbeddedPrivateFields(t *testing.T) {
	for _, sample := range []struct {
		name, owner, reader string
	}{
		{"field", `
model Ticket @noTime {
  id: Int @id
  child: Ticket? @by(id -> id)
  _rank: Int
  _secret: Int @hidden
  embeddedLoadGet5__rank: Int
  embeddedLoadSet5__rank: Int
}
`, `
extend Ticket { child: Ticket? _rank: Int _secret: Int embeddedLoadGet5__rank: Int embeddedLoadSet5__rank: Int }
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`},
		{"relation", `
model Ticket @noTime { id: Int @id _child: Ticket? @by(id -> id) _items: [Item] @by(id -> ticketId) }
model Item @noTime { id: Int @id ticketId: Int }
`, `
extend Ticket { _child: Ticket? _items: [Item] }
extend Item {}
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`},
		{"nested external relation", `
extend Item { _rank: Int _hidden: Int }
model Ticket @noTime { id: Int @id item: Item? @by(id -> id) }
`, `
extend Ticket { item: Item? }
extend Item { _rank: Int _hidden: Int }
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`},
		{"primary key", `
model Ticket @noTime { _id: Int @id child: Ticket? @by(_id -> _id) }
`, `
extend Ticket { child: Ticket? }
api readTicket(id: Int): Ticket? { return Ticket.load(id) }
`},
		{"hidden named key", `
model Ticket @noTime { id: Int @id child: Ticket? @by(id -> id) _rank: Int @hidden label: String }
`, `
extend Ticket { child: Ticket? _rank: Int label: String }
api readByRank(rank: Int): [Ticket] { return Ticket.load(_rank: rank) }
api readByRankAndLabel(rank: Int, label: String): [Ticket] { return Ticket.load(_rank: rank, label: label) }
`},
		{"named key", `
model Ticket @noTime { id: Int @id child: Ticket? @by(id -> id) _rank: Int luxoKey5_rank: String 标记: Int }
`, `
extend Ticket { child: Ticket? _rank: Int luxoKey5_rank: String 标记: Int }
api readByRank(rank: Int): [Ticket] { return Ticket.load(_rank: rank) }
api readByRankAndLabel(rank: Int, label: String, flag: Int): [Ticket] { return Ticket.load(_rank: rank, luxoKey5_rank: label, 标记: flag) }
`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			sources := map[string]string{"owner": sample.owner, "reader": sample.reader}
			if sample.name == "nested external relation" {
				sources["directory"] = "model Item @noTime { id: Int @id _rank: Int _hidden: Int @hidden }"
			}
			project := analyzeEmbeddedModules(t, sources)
			dir := newGeneratedFixtureDir(t)
			modulePath := "github.com/light-speak/luxo/.tmp/" + filepath.Base(dir)
			modules := compileEmbeddedProjectionModules(t, project, dir, modulePath)
			for module, generated := range modules {
				for name, data := range generated.Files {
					writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "luxo", name), data)
				}
				writeStatelessFixtureFile(t, dir, filepath.Join("service", module, "resolver", "setup.go"), generateModuleResolver(modulePath, module))
			}
			entry, err := GenerateEntryFileChecked(project, modulePath, EntryBackends{}.WithRPCModules(modules))
			if err != nil {
				t.Fatal(err)
			}
			writeStatelessFixtureFile(t, dir, "main.go", entry)
			if sample.name == "field" {
				writeEmbeddedPrivateCopyFixture(t, dir, modulePath)
			}
			if sample.name == "nested external relation" && strings.Contains(string(entry), "_hidden") {
				t.Fatal("copy through an intermediate extension exposed the owner's hidden field")
			}
			if sample.name == "hidden named key" {
				for _, pkg := range modules {
					if strings.Contains(string(pkg.Files["model.gen.go"]), "EmbeddedLoadGet5__rank") ||
						strings.Contains(string(pkg.Files["model.gen.go"]), "EmbeddedLoadSet5__rank") {
						t.Fatal("hidden lookup field generated a general accessor")
					}
				}
			}
			command := generatedCompilationCommand(dir, []string{"."}, false)
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated entry failed to compile: %v\n%s", err, out)
			}
		})
	}
}

func writeEmbeddedPrivateCopyFixture(t *testing.T, dir, modulePath string) {
	t.Helper()
	writeStatelessFixtureFile(t, dir, "service/owner/luxo/private_fixture.go", []byte(`package luxo

func ProjectionFixtureRow() *Ticket { return &Ticket{Id: 1, _rank: 7, _secret: 9} }
`))
	writeStatelessFixtureFile(t, dir, "service/reader/luxo/private_fixture.go", []byte(`package luxo

func ProjectionFixtureValues(t *Ticket) (int64, int64) { return t._rank, t._secret }
`))
	check := `package main

import (
	"testing"
	owner "FIXTURE_PATH/service/owner/luxo"
	reader "FIXTURE_PATH/service/reader/luxo"
)

func TestPrivateFieldCopy(t *testing.T) {
	got, err := copyEmbeddedModel0(owner.ProjectionFixtureRow(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rank, secret := reader.ProjectionFixtureValues(got); rank != 7 || secret != 0 {
		t.Fatalf("rank = %d and secret = %d", rank, secret)
	}
}
`
	writeStatelessFixtureFile(t, dir, "main_test.go", []byte(strings.ReplaceAll(check, "FIXTURE_PATH", modulePath)))
}
