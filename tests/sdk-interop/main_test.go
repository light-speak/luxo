package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lockfile"
)

// The four SDK negative tests deliberately construct bytes without the Go
// encoder. Make any drift in the independent reference vectors explicit.
func TestNestedBoundaryWireVectors(t *testing.T) {
	lock := lockfile.New()
	if _, err := compileWithLock(fixtureSchema, "", lock); err != nil {
		t.Fatal(err)
	}
	ids := lock.IDs().ModelFields
	for name, want := range map[string]map[string]int{
		"NestedGroup": {"primary": 4, "optional": 2, "rows": 5, "optionalRows": 3, "tail": 6},
		"Precision":   {"value": 5, "label": 3},
	} {
		for field, id := range want {
			if got := ids[name][field]; got != id {
				t.Errorf("%s.%s: SDK wire vector uses %d, compiler assigned %d", name, field, id, got)
			}
		}
	}
}

func TestFixtureDeploymentChecksRegistrationErrors(t *testing.T) {
	for name, source := range map[string][]byte{
		"deployment.go":      fixtureDeploymentServer,
		"server.go":          fixtureServer,
		"gateway_failure.go": fixtureGatewayFailureTests,
		"gateway_nested.go":  fixtureGatewayNestedTests,
		"gateway_http.go":    fixtureGatewayHTTPTests,
		"gateway_bench.go":   fixtureGatewayBenchmarks,
	} {
		t.Run(name, func(t *testing.T) { checkFixtureRegistrationErrors(t, name, source) })
	}
}

func checkFixtureRegistrationErrors(t *testing.T, name string, source []byte) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		statement, ok := node.(*ast.ExprStmt)
		if !ok {
			return true
		}
		call, ok := statement.X.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch target := call.Fun.(type) {
		case *ast.Ident:
			name = target.Name
		case *ast.SelectorExpr:
			name = target.Sel.Name
		}
		switch name {
		case "RegisterSchema", "RegisterSchemaAPIs", "RegisterHandlers", "RegisterStreams",
			"RegisterModel", "RegisterType", "RegisterAPI", "RegisterParams", "Prepare":
			t.Errorf("fixture startup ignores %s error", name)
		}
		return true
	})
}

func TestGenerateFixtureOwnsOnlyEmptyProjectScratch(t *testing.T) {
	t.Chdir("../..")
	root, err := filepath.Abs(".tmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	out, err := os.MkdirTemp(root, "sdk-interop-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if filepath.Dir(out) != root {
			t.Fatal("refusing cleanup outside scratch")
		}
		if err := os.RemoveAll(out); err != nil {
			t.Error(err)
		}
	})
	for _, path := range []string{"", ".", root, filepath.Join(out, "missing")} {
		if err := generateFixture(path); err == nil {
			t.Errorf("accepted output %q", path)
		}
	}
	if err := generateFixture(out); err != nil {
		t.Fatal(err)
	}
	if err := generateFixture(out); err == nil {
		t.Fatal("overwrote generated files")
	}
	if data, err := os.ReadFile(filepath.Join(out, "main.go")); err != nil || !bytes.Equal(data, fixtureServer) {
		t.Fatalf("server template = %q, %v", data, err)
	}
}

func TestCompileFixture(t *testing.T) {
	files, err := compileFixture(fixtureSchema)
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range files {
		if _, err := parser.ParseFile(token.NewFileSet(), name, source, parser.AllErrors); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"model.gen.go", "app.gen.go", "handler.gen.go", "schema.gen.go", "stream.gen.go", "gateway_proxy.gen.go"} {
		if len(files[name]) == 0 {
			t.Errorf("missing generated %s", name)
		}
	}
	for _, name := range []string{"EchoPrecision", "RejectJSON"} {
		if bytes.Contains(files["native.gen.go"], []byte(name)) {
			t.Fatalf("%s must run a compiled Luxo body", name)
		}
	}
	if !bytes.Contains(files["handler.gen.go"], []byte("WriteColumnarPrecision")) {
		t.Fatal("list response must use the generated columnar writer")
	}
	if bytes.Contains(files["handler.gen.go"], []byte(`Type: "Model", TypeName: "FixtureState"`)) {
		t.Fatal("generated handlers must agree with schema enum parameter metadata")
	}
}

func TestFixtureEnumUpgradeUsesDistinctValidatedSchemas(t *testing.T) {
	source, server, err := fixtureEnumUpgrade(fixtureSchema, fixtureServer)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(fixtureSchema), []byte("\n  FUTURE\n")) {
		t.Fatal("the old SDK schema already contains FUTURE")
	}
	old, err := compileFixture(fixtureSchema)
	if err != nil {
		t.Fatal(err)
	}
	next, err := compileFixture(source)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(old["model.gen.go"], next["model.gen.go"]) || !bytes.Contains(next["model.gen.go"], []byte("FixtureStateFUTURE")) {
		t.Fatal("upgraded server does not have a genuinely extended enum")
	}
	for _, fragment := range []string{`FixtureState("FUTURE")`, `[]FixtureState{"OPEN", "FUTURE", "CLOSED"}`} {
		if !bytes.Contains(server, []byte(fragment)) {
			t.Fatalf("upgraded stream is missing %s", fragment)
		}
	}
	if _, _, err := fixtureEnumUpgrade("changed fixture", fixtureServer); err == nil {
		t.Fatal("accepted missing schema revision anchor")
	}
	if _, _, err := fixtureEnumUpgrade(fixtureSchema, []byte("changed server")); err == nil {
		t.Fatal("accepted missing stream revision anchor")
	}
}

func TestFixtureUpgradeIncludesAdditiveContractChanges(t *testing.T) {
	source, _, err := fixtureEnumUpgrade(fixtureSchema, fixtureServer)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"api aFutureInteger(", "echoInteger(value: Int, delta: Int = 0)",
		"model PageRecord {\n  future: String?",
	} {
		if !strings.Contains(source, fragment) || strings.Contains(fixtureSchema, fragment) {
			t.Fatalf("missing distinct additive revision: %s", fragment)
		}
	}
}

func TestFixtureUpgradeRejectsBaselineAndAnchorDrift(t *testing.T) {
	for _, anchor := range []string{"api echoInteger(value: Int): Int", "model PageRecord {"} {
		if _, err := fixtureAdditiveUpgrade(strings.Replace(fixtureSchema, anchor, "changed", 1)); err == nil {
			t.Fatalf("ignored missing anchor %s", anchor)
		}
	}
	for _, broken := range []string{"`", "api", "api bad(): MissingType { return 1 }"} {
		if _, err := compileFixtureRevision(fixtureSchema, broken); err == nil {
			t.Fatalf("ignored invalid baseline %q", broken)
		}
		if _, err := compileFixtureRevision(broken, fixtureSchema); err == nil {
			t.Fatalf("ignored invalid new revision %q", broken)
		}
	}
}

func TestFixtureGatewayRequiresActualGeneratedProxies(t *testing.T) {
	for _, source := range []string{
		"package main\nfunc main() {}",
		"package main\nfunc proxyHandler() {}",
		"package main\nfunc rpcStreamProxy() {}",
		"not Go",
	} {
		if _, err := fixtureGatewayProxies([]byte(source)); err == nil {
			t.Errorf("accepted missing or invalid generated proxies: %s", source)
		}
	}
	files, err := compileFixture(fixtureSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"func proxyHandler(", "func rpcStreamProxy(",
		"client.AppendCall(ctx, dst,", "clients[ext.Module].AppendCall(ctx, dst,",
		"client.SubscribeForwardedStream(",
	} {
		if !bytes.Contains(files["gateway_proxy.gen.go"], []byte(fragment)) {
			t.Errorf("missing real generated proxy: %s", fragment)
		}
	}
	if bytes.Contains(files["gateway_proxy.gen.go"], []byte("func main(")) {
		t.Fatal("fixture must own process startup, not run the deployment entry point")
	}
}

func TestFixtureGatewayFollowsGeneratedHelpers(t *testing.T) {
	source := []byte(`package main
import "fmt"
import "net"
type proxyConfig struct { state proxyState }
type proxyState struct { apiID int }
type unusedType struct { conn net.Conn }
func proxyHandler() { proxyFirst(proxyConfig{}); proxyFirst(proxyConfig{}) }
func proxyFirst(config proxyConfig) { proxySecond() }
func proxySecond() { fmt.Print("helper"); proxyFirst() }
func rpcStreamProxy() {}
func unused() { net.Listen("tcp", "") }
func main() { unused() }
`)
	generated, err := fixtureGatewayProxies(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, included := range []string{"func proxyFirst(", "func proxySecond(", "type proxyConfig struct", "type proxyState struct", `"fmt"`} {
		if !bytes.Contains(generated, []byte(included)) {
			t.Errorf("missing reachable helper dependency %q", included)
		}
	}
	for _, excluded := range []string{"func main(", "func unused(", "type unusedType struct", `"net"`} {
		if bytes.Contains(generated, []byte(excluded)) {
			t.Errorf("included unrelated deployment code %q", excluded)
		}
	}
}

func TestFixtureGatewayCanSelectUnaryRoot(t *testing.T) {
	source := []byte("package main\nfunc proxyHandler() { helper() }; func helper() {}; func unused() {}")
	generated, err := fixtureGatewayProxies(source, "proxyHandler")
	if err != nil || !bytes.Contains(generated, []byte("func helper(")) || bytes.Contains(generated, []byte("func unused(")) {
		t.Fatalf("unary gateway dependencies: %v\n%s", err, generated)
	}
}

func TestCompileFixtureRejectsInvalidSource(t *testing.T) {
	for _, source := range []string{
		"`", "type Broken {", "api broken(value: Missing): Missing { return value }",
	} {
		if _, err := compileFixture(source); err == nil {
			t.Errorf("accepted invalid source %q", source)
		}
	}
}

func TestFixtureRefusesMismatchedNumberingAndMissingHandlers(t *testing.T) {
	const source = "api total(price: Int): Int { return price }"
	if _, err := compileWithLock(source, "", nil); err == nil {
		t.Fatal("missing fixture lock was accepted")
	}
	result, err := analyzeFixture(source)
	if err != nil {
		t.Fatal(err)
	}
	result.Files = append(result.Files, result.Files...)
	if _, err := numberFixture(result, lockfile.New()); err == nil || !strings.Contains(err.Error(), "duplicate wire method") {
		t.Fatalf("repeated declaration was accepted: %v", err)
	}
	for _, baseline := range []string{"", source} {
		lock := lockfile.New()
		lock.Version = 2
		files, err := compileWithLock(source, baseline, lock)
		if err == nil || !strings.Contains(err.Error(), "version") || files != nil || lock.Version != 2 {
			t.Fatalf("fixture accepted a different lock format: %v", err)
		}
	}
	for _, baseline := range []string{"", "api price(): Int {return 1}"} {
		lock := lockfile.New()
		files, err := compileWithLock("api total(price: Int): Int", baseline, lock)
		if err == nil || !strings.Contains(err.Error(), "handler registrations") || files != nil {
			t.Fatalf("advertised an unimplemented method: %v", err)
		}
		if len(lock.APIs) != 0 || lock.NextAPIID != 1 {
			t.Fatal("failed SDK fixture consumed method IDs")
		}
	}
}
