package codegen

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

//go:embed testdata/encryption/projection_test.go
var projectionEncryptionAssertions string

func TestEncryptedOwnerProjection(t *testing.T) {
	files := []*ast.File{
		parseStreamEnumSource(t, "origin/owner/vault.luxo", `model Vault @noTime {
			id: Int @id
			secretCode: String @encrypt
			note: String? @encrypt
			label: String
		}`),
		parseStreamEnumSource(t, "origin/reader/label.luxo", `extend Vault { label: String }`),
		parseStreamEnumSource(t, "origin/reader/code.luxo", `extend Vault { secretCode: String note: String? }
fn byLabel(label: String): [Vault] { return Vault.load(label: label) }`),
	}
	project := semantic.AnalyzeModules(files)
	if len(project.Errors) > 0 {
		t.Fatal(project.Errors)
	}
	plan, err := CompileWire(files)
	if err != nil {
		t.Fatal(err)
	}
	lock := lockfile.New()
	if err := lock.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	ids := lock.IDs()
	g, err := plan.NewGenerator(ids, DriverPG, "")
	if err != nil {
		t.Fatal(err)
	}
	assertProjectedKeyScope(t, project)
	consumer := *project
	consumer.Files = files[1:]
	output, err := g.Generate(&consumer, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files[2].Extends[0].Fields {
		if len(f.Directives) > 0 {
			t.Fatal("projected storage metadata changed the source declaration")
		}
	}
	runGeneratedCompilation(t, output, projectionEncryptionAssertions)
	g = mustNewGenerator(t, GeneratorConfig{IDs: ids, Events: BuildEventContext(files, "")})
	consumer.Files = files[1:2]
	plain, err := g.Generate(&consumer, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain.Files["db.gen.go"]), "luxocrypto") {
		t.Fatal("an unrelated projection must not need encryption")
	}
}

func assertProjectedKeyScope(t *testing.T, project *semantic.Result) {
	t.Helper()
	backends := EntryBackends{}.WithRPCModules(compileEntryContracts(t, project))
	embedded, err := GenerateEntryFileChecked(project, "example.com/app", backends)
	if err != nil {
		t.Fatal(err)
	}
	modules, err := GenerateModuleEntryFilesChecked(project, "example.com/app", backends)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(embedded), "CheckFieldEncryption()") || !strings.Contains(string(modules["owner"]), "CheckFieldEncryption()") {
		t.Fatal("local database readers must check the key before serving requests")
	}
	reader := string(modules["reader"])
	if !strings.Contains(reader, "NewRemoteLoaders(") || strings.Contains(reader, "CheckFieldEncryption()") {
		t.Fatal("an RPC reader must not require the owner's encryption key")
	}
}
