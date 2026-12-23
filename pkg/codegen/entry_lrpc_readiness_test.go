package codegen

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestGeneratedReadinessKeepsRemoteLoaderPeersAtGateway(t *testing.T) {
	result := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/alpha/main.luxo", `model Alpha @noTime { id: Int @id }
extend Beta { id: Int }
api readBeta(id: Int): Int {
  val row = (Beta.load(id) ?: throw error.NotFound)
  return row.id
}`),
		parseStreamEnumSource(t, "origin/beta/main.luxo", `model Beta @noTime { id: Int @id }
extend Alpha { id: Int }
api readAlpha(id: Int): Int {
  val row = (Alpha.load(id) ?: throw error.NotFound)
  return row.id
}`),
	})
	if len(result.Errors) != 0 {
		t.Fatalf("mutually dependent loaders are valid: %v", result.Errors)
	}
	modules := compileEntryContracts(t, result)
	options := EntryBackends{}.WithRPCModules(modules)
	entries, err := GenerateModuleEntryFilesChecked(result, "example.com/readiness", options)
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ module, peer string }{{"alpha", "beta"}, {"beta", "alpha"}} {
		source := string(entries[sample.module])
		assertGeneratedRPCShutdown(t, source)
		peer := "rpcClients[\"" + sample.peer + "\"]"
		if !strings.Contains(source, peer+" = rpc.NewMethodClient(") || !strings.Contains(source, ".NewRemoteLoaders(") {
			t.Errorf("%s lost its remote loader", sample.module)
		}
		method := "svc:batchLoad:" + strings.ToUpper(sample.peer[:1]) + sample.peer[1:]
		provider := modules[sample.peer]
		signature := provider.rpcMethods[method].signature
		literal := strconv.QuoteToASCII(signature)
		unrelated := provider.rpcMethods["read"+strings.ToUpper(sample.module[:1])+sample.module[1:]]
		if len(signature) != 32 || !bytes.Contains(provider.Files["schema.gen.go"], []byte(literal)) ||
			!strings.Contains(source, literal) || strings.Contains(source, strconv.QuoteToASCII(unrelated.signature)) {
			t.Errorf("%s must bind exactly its remote batch method to %s's compiled layout", sample.module, sample.peer)
		}
		if !strings.Contains(source, "gw.ServeWithReadiness(Version, rpcServer.CheckReady, app.DB.CheckReady)") || strings.Contains(source, rpcReadinessImport) {
			t.Errorf("%s readiness must check its own RPC and DB", sample.module)
		}
	}
	assertGeneratedCombinedReadiness(t, result)
	assertGeneratedGatewayReadiness(t, result)
	delete(modules, "beta")
	if _, err := GenerateModuleEntryFilesChecked(result, "example.com/readiness", EntryBackends{}.WithRPCModules(modules)); err == nil || !strings.Contains(err.Error(), "svc:batchLoad:Beta") {
		t.Fatalf("missing provider did not fail linking: %v", err)
	}
}

func compileEntryContracts(t *testing.T, result *semantic.Result) map[string]*GenerateResult {
	t.Helper()
	lock := lockfile.New()
	if err := lock.Update(mustWireCatalog(t, result.Files)); err != nil {
		t.Fatal(err)
	}
	ids := lock.IDs()
	g := mustNewGenerator(t, GeneratorConfig{IDs: ids, Events: BuildEventContext(result.Files, "example.com/app/service")})
	out := make(map[string]*GenerateResult)
	files := make(map[string][]*ast.File)
	for _, file := range result.Files {
		name := moduleNameFromFile(file.Name)
		files[name] = append(files[name], file)
	}
	for name, decls := range files {
		input := *result
		input.Files = decls
		module, err := g.Generate(&input, "luxo", nil)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = module
	}
	return out
}

func assertGeneratedRPCShutdown(t *testing.T, source string) {
	t.Helper()
	install := strings.Index(source, "gw.RegisterShutdown(rpcServer.Shutdown)")
	serve := strings.Index(source, "gw.ServeWithReadiness(Version, rpcServer.CheckReady")
	if install < 0 || install > serve {
		t.Error("the RPC listener must drain with Luvia in cluster mode")
	}
}

func assertGeneratedCombinedReadiness(t *testing.T, result *semantic.Result) {
	t.Helper()
	combined, err := GenerateEntryFileChecked(result, "example.com/readiness")
	if err != nil {
		t.Fatal(err)
	}
	source := string(combined)
	assertGeneratedRPCShutdown(t, source)
	if !strings.Contains(source, "\t\terr = gw.ServeWithReadiness(Version, rpcServer.CheckReady, db.CheckReady)") ||
		!strings.Contains(source, "gw.ServeWithReadiness(Version, db.CheckReady)") ||
		strings.Contains(source, rpcReadinessImport) {
		t.Error("combined entry must retain local checks in both deployment modes")
	}
}

const rpcReadinessImport = "github.com/light-speak/luxo/pkg/lux/rpc/readiness"

func assertGeneratedGatewayReadiness(t *testing.T, result *semantic.Result) {
	t.Helper()
	gateway, err := GenerateGatewayEntryChecked(result, "example.com/readiness")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gateway), "gw.ServeWithReadiness(Version,") || !strings.Contains(string(gateway), rpcReadinessImport) {
		t.Fatal("gateway did not expose readiness")
	}
	callbacks := strings.Index(string(gateway), "}, alpha_luxo.RegisterSchema, beta_luxo.RegisterSchema)")
	bind := strings.Index(string(gateway), "startup.RegisterSchema(gw.Router)")
	if callbacks < 0 || bind <= callbacks || bind > strings.Index(string(gateway), "gw.ServeWithReadiness(") {
		t.Fatal("gateway must bind the caller's schema before opening connections")
	}
	for _, module := range []string{"alpha", "beta"} {
		if strings.Count(string(gateway), "readiness.ClientProbe(rpcClients[\""+module+"\"])") != 1 {
			t.Errorf("gateway must probe %s once", module)
		}
	}
}
