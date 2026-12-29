package codegen

import (
	"bytes"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestServiceLayoutValidationAndOwnership(t *testing.T) {
	empty, err := NewServiceLayout(nil)
	if err != nil || empty != nil || empty.Directory("Post") != "Post" {
		t.Fatalf("empty service layout = %v, %v", empty, err)
	}
	for _, overrides := range []map[string]string{
		{"Post": "Post"},
		{"Post": "feed"},
		{"Post/Feed": "post/feed"},
		{`Post\Feed`: `post\feed`},
		{".Post": ".post"},
		{"": "post"},
		{"Post": ""},
		{"2Post": "2post"},
		{"Öst": "öst"},
		{"Con": "con"},
		{"Aux": "aux"},
		{"COM1": "com1"},
		{"Lpt9": "lpt9"},
		{"Post": "post", "POST": "post"},
	} {
		if layout, err := NewServiceLayout(overrides); err == nil || layout != nil {
			t.Errorf("accepted invalid service layout %v", overrides)
		}
	}
	overrides := map[string]string{"Post": "post", "Type": "type"}
	layout, err := NewServiceLayout(overrides)
	if err != nil {
		t.Fatal(err)
	}
	overrides["Post"] = "elsewhere"
	delete(overrides, "Type")
	if layout.Directory("Post") != "post" || layout.Directory("Type") != "type" || layout.Directory("Other") != "Other" {
		t.Fatal("different or unmapped service directory changed")
	}
}

func TestServiceLayoutEntryImports(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/Post/main.luxo", "api postValue(): Int { return 2 }")
	result := semantic.AnalyzeModules([]*ast.File{file})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	layout := serviceLayoutFixture(t, "Post", "post")
	var original EntryBackends
	mapped := original.WithServiceLayout(layout)
	embedded, err := GenerateEntryFileChecked(result, "example.com/app", mapped)
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := GenerateModuleEntryFilesChecked(result, "example.com/app", mapped)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := GenerateGatewayEntryChecked(result, "example.com/app", mapped)
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string][]byte{"embedded": embedded, "cluster": cluster["Post"], "gateway": gateway} {
		code := string(source)
		if !strings.Contains(code, `Post_luxo "example.com/app/service/post/luxo"`) ||
			!strings.Contains(code, `gw.AddModule("Post")`) || strings.Contains(code, "/service/Post/") {
			t.Errorf("%s entry changed the logical service name or used its spelling in a Go import", name)
		}
		if name != "gateway" && !strings.Contains(code, `Post_resolver "example.com/app/service/post/resolver"`) {
			t.Errorf("%s entry imported the wrong resolver", name)
		}
	}
	unmapped, err := GenerateEntryFileChecked(result, "example.com/app", original)
	if err != nil || !bytes.Contains(unmapped, []byte(`Post_luxo "example.com/app/service/Post/luxo"`)) {
		t.Fatalf("deriving the entry layout changed the original configuration: %v", err)
	}
}

func TestServiceLayoutCrossModuleImports(t *testing.T) {
	view, files := analyzeValueAliasModules(t, valueAliasCommon+"\nevent Ready(value: Int)", valueAliasConsumer+`
event Seen(value: Int)
on Ready { emit Seen(value: it.value) }
api watch(): Int @stream(Ready) { true }
api relay(): Int { emit Ready(value: 1) return 1 }
`)
	ids := valueAliasIDs(view)
	ids.EventFields = map[string]map[string]int{"Ready": {"value": 1}, "Seen": {"value": 1}}
	ids = completeFixtureAPIIDs(view, ids)
	consumer := *view
	consumer.Files = view.Files[:1]
	original := mustNewGenerator(t, GeneratorConfig{IDs: ids, Events: BuildEventContext(files, "example.com/app/service")})
	if original.WithServiceLayout(nil) != original {
		t.Fatal("empty layout copied the default generator")
	}
	layout := serviceLayoutFixture(t, "common", "Common")
	mapped, err := original.WithServiceLayout(layout).Generate(&consumer, "luxo", nil)
	if err != nil {
		t.Fatal(err)
	}
	unmapped, err := original.Generate(&consumer, "luxo", nil)
	if err != nil {
		t.Fatal(err)
	}
	from, to := []byte(`"example.com/app/service/common/luxo"`), []byte(`"example.com/app/service/Common/luxo"`)
	for _, file := range []string{"handler.gen.go", "event.gen.go", "stream.gen.go", "sealed.gen.go", "value_alias.gen.go"} {
		before, after := unmapped.Files[file], mapped.Files[file]
		if !bytes.Contains(before, from) || !bytes.Equal(bytes.ReplaceAll(before, from, to), after) {
			t.Errorf("%s did not change only the service package import", file)
		}
	}
}

func serviceLayoutFixture(t *testing.T, logical, directory string) *ServiceLayout {
	t.Helper()
	layout, err := NewServiceLayout(map[string]string{logical: directory})
	if err != nil {
		t.Fatal(err)
	}
	return layout
}

func TestServiceLayoutKeepsGeneratorTargetIndependent(t *testing.T) {
	layout := serviceLayoutFixture(t, "Post", "post")
	custom := &GeneratorContext{target: &generatorTarget{sqlDialect: namedTestDialect{}}}
	mapped := custom.WithServiceLayout(layout)
	reset := mapped.WithServiceLayout(nil)
	if custom.ServiceDirectory("Post") != "Post" || mapped.ServiceDirectory("Post") != "post" ||
		mapped.ServiceDirectory("Users") != "Users" || reset.ServiceDirectory("Post") != "Post" {
		t.Fatal("mapped package escaped its compilation")
	}
	if mapped.WithServiceLayout(layout) != mapped || mapped.databaseDriver() != DriverSQLite || reset.databaseDriver() != DriverSQLite {
		t.Fatal("service directory mapping must preserve the configured dialect and reuse identical targets")
	}
	var empty GeneratorContext
	if empty.ServiceDirectory("Post") != "Post" || empty.WithServiceLayout(layout).databaseDriver() != DriverPG || defaultGenerator().ServiceDirectory("Post") != "Post" {
		t.Fatal("unbound generators must keep the default dialect and directory")
	}
}
