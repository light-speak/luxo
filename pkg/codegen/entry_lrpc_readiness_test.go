package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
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
	entries, err := GenerateModuleEntryFilesChecked(result, "example.com/readiness")
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ module, peer string }{{"alpha", "beta"}, {"beta", "alpha"}} {
		source := string(entries[sample.module])
		assertGeneratedRPCShutdown(t, source)
		peer := "rpcClients[\"" + sample.peer + "\"]"
		if !strings.Contains(source, peer+" = rpc.NewNamedClient(") || !strings.Contains(source, ".NewRemoteLoaders(") {
			t.Errorf("%s lost its remote loader", sample.module)
		}
		if !strings.Contains(source, "gw.ServeWithReadiness(Version, rpcServer.CheckReady, app.DB.CheckReady)") || strings.Contains(source, rpcReadinessImport) {
			t.Errorf("%s readiness must check its own RPC and DB", sample.module)
		}
	}
	assertGeneratedCombinedReadiness(t, result)
	assertGeneratedGatewayReadiness(t, result)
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
	for _, module := range []string{"alpha", "beta"} {
		if strings.Count(string(gateway), "readiness.ClientProbe(rpcClients[\""+module+"\"])") != 1 {
			t.Errorf("gateway must probe %s once", module)
		}
	}
}
