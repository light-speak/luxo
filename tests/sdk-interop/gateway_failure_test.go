package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed gateway_failure.go.txt
var fixtureGatewayFailureTests []byte

//go:embed gateway_bench.go.txt
var fixtureGatewayBenchmarks []byte

//go:embed gateway_nested.go.txt
var fixtureGatewayNestedTests []byte

//go:embed gateway_http.go.txt
var fixtureGatewayHTTPTests []byte

func TestGeneratedGatewayHTTP(t *testing.T) {
	t.Chdir("../..")
	err := withBuiltFixture(func(_ string, scratch string) error {
		if err := writeGatewayTestSources(scratch, map[string][]byte{
			"gateway_failure_test.go": fixtureGatewayFailureTests,
			"gateway_http_test.go":    fixtureGatewayHTTPTests,
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		args := []string{"test", "-race", "-run", "^TestProxyHTTP", "-count=1", scratch}
		if os.Getenv("LUXO_PROXY_HTTP_BENCHMARK") == "1" {
			args = []string{"test", "-run", "^TestProxyHTTP", "-bench", "^BenchmarkProxyHTTP(Wide)?$", "-benchmem", "-benchtime=300ms", "-count=1", scratch}
		}
		if os.Getenv("LUXO_PROXY_HTTP2_BENCHMARK") == "1" {
			args = []string{"test", "-run", "^TestProxyHTTP", "-bench", "^BenchmarkProxyHTTP2$", "-benchmem", "-benchtime=300ms", "-count=1", scratch}
		}
		command := exec.Command("go", args...)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		return runOwnedFixtureCommand(ctx, command)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedGatewayExtensionFailures(t *testing.T) {
	t.Chdir("../..")
	err := withBuiltFixture(func(_ string, scratch string) error {
		if err := writeGatewayTestSources(scratch, map[string][]byte{"gateway_failure_test.go": fixtureGatewayFailureTests}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		command := exec.Command("go", "test", "-race", "-count=1", "-run", "^TestProxy", scratch)
		if os.Getenv("LUXO_PROXY_REPORT") == "1" {
			command.Args = append(command.Args[:len(command.Args)-1], "-coverprofile="+filepath.Join(scratch, "coverage.out"), "-shuffle=on", "-count=20", scratch)
		}
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		if err := runOwnedFixtureCommand(ctx, command); err != nil {
			return err
		}
		if os.Getenv("LUXO_PROXY_REPORT") == "1" {
			return reportGatewayProxy(ctx, scratch)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedGatewayHTTPProfile(t *testing.T) {
	if os.Getenv("LUXO_PROXY_HTTP_PROFILE") != "1" {
		t.Skip("opt-in isolated HTTP gateway CPU/allocation profile")
	}
	t.Chdir("../..")
	err := withBuiltFixture(func(_ string, scratch string) error {
		if err := writeGatewayTestSources(scratch, map[string][]byte{
			"gateway_failure_test.go": fixtureGatewayFailureTests,
			"gateway_http_test.go":    fixtureGatewayHTTPTests,
		}); err != nil {
			return err
		}
		for _, name := range []string{"BenchmarkProxyHTTPWide", "BenchmarkProxyHTTP2"} {
			if err := profileGatewayHTTP(t.Context(), scratch, name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func profileGatewayHTTP(parent context.Context, scratch, name string) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	executable := filepath.Join(scratch, "profile.test")
	cpu, memory := filepath.Join(scratch, "cpu.pprof"), filepath.Join(scratch, "memory.pprof")
	pattern := "^" + name + "$/fields=128$/rows=128$/branches=2$/binary=false$"
	command := exec.Command("go", "test", "-run=^$", "-bench="+pattern, "-benchmem", "-benchtime=3s",
		"-cpuprofile="+cpu, "-memprofile="+memory, "-o", executable, scratch)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := runOwnedFixtureCommand(ctx, command); err != nil {
		return err
	}
	for _, report := range []struct{ mode, path string }{{"-cpu", cpu}, {"-alloc_space", memory}} {
		fmt.Printf("%s %s profile\n", name, report.mode)
		args := []string{"tool", "pprof", "-top", "-nodecount=15"}
		if report.mode != "-cpu" {
			args = append(args, report.mode)
		}
		command := exec.Command("go", append(args, executable, report.path)...)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		if err := runOwnedFixtureCommand(ctx, command); err != nil {
			return err
		}
	}
	return nil
}

func reportGatewayProxy(ctx context.Context, scratch string) error {
	var report bytes.Buffer
	command := exec.Command("go", "tool", "cover", "-func="+filepath.Join(scratch, "coverage.out"))
	command.Stdout, command.Stderr = &report, os.Stderr
	err := runOwnedFixtureCommand(ctx, command)
	if err != nil {
		return err
	}
	for _, line := range bytes.Split(report.Bytes(), []byte{'\n'}) {
		if bytes.Contains(line, []byte("/gateway_proxy.gen.go:")) {
			fmt.Println(string(line))
		}
	}
	command = exec.Command("gocyclo", "-over", "25", filepath.Join(scratch, "gateway_proxy.gen.go"))
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	return runOwnedFixtureCommand(ctx, command)
}

func TestGatewayValidationBenchmarkSharesDeclarations(t *testing.T) {
	const source = `package main
import "example.com/luvia"
type proxyState struct{}
const maxFields = 2
var resolver proxyState
func (proxyState) resolverCall() bool { return true }
func proxyHandler() bool { return resolver.resolverCall() && resolverCall(maxFields) }
func resolverCall(n int) bool { return n > 0 && luvia.ValidateResolvedFields() }
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gateway_proxy.gen.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline, err := gatewayValidationBenchmarkSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"type proxyState", "const maxFields", "var resolver", "func (proxyState)"} {
		if strings.Contains(string(baseline), fragment) {
			t.Errorf("benchmark redeclared %q", fragment)
		}
	}
	for _, fragment := range []string{"resolver.resolverCall() && resolverCallBenchmark(maxFields)", "n > 0 && benchmarkAcceptResolvedFields()"} {
		if !strings.Contains(string(baseline), fragment) {
			t.Errorf("benchmark did not preserve %q", fragment)
		}
	}
}

func TestGeneratedGatewayBenchmark(t *testing.T) {
	if os.Getenv("LUXO_PROXY_BENCHMARK") != "1" {
		t.Skip("opt-in isolated gateway benchmark")
	}
	t.Chdir("../..")
	err := withBuiltFixture(func(_ string, scratch string) error {
		baseline, err := gatewayValidationBenchmarkSource(scratch)
		if err != nil {
			return err
		}
		if err := writeGatewayTestSources(scratch, map[string][]byte{
			"gateway_failure_test.go":  fixtureGatewayFailureTests,
			"gateway_bench_test.go":    fixtureGatewayBenchmarks,
			"gateway_baseline_test.go": baseline,
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		command := exec.Command("go", "test", "-run", "^$", "-bench", "^BenchmarkProxy$", "-benchtime=200ms", "-count=3", scratch)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		return runOwnedFixtureCommand(ctx, command)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// This synthetic baseline changes only child validation, not the wire format,
// primary checks, RPC scheduling, cancellation or merge code.
func gatewayValidationBenchmarkSource(scratch string) ([]byte, error) {
	source, err := os.ReadFile(filepath.Join(scratch, "gateway_proxy.gen.go"))
	if err != nil {
		return nil, err
	}
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "benchmark.go", source, 0)
	if err != nil {
		return nil, err
	}
	names := make(map[*ast.Object]string)
	declarations := file.Decls[:0]
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			if decl.Tok != token.IMPORT {
				continue
			}
		case *ast.FuncDecl:
			if decl.Recv != nil || decl.Name.Obj == nil {
				continue
			}
			names[decl.Name.Obj] = decl.Name.Name + "Benchmark"
		}
		declarations = append(declarations, decl)
	}
	// Share types, values, and methods with the generated gateway.
	file.Decls = declarations
	replacements := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && names[id.Obj] != "" {
			id.Name = names[id.Obj]
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "ValidateResolvedFields" {
				call.Fun = ast.NewIdent("benchmarkAcceptResolvedFields")
				replacements++
			}
		}
		return true
	})
	if replacements != 1 {
		return nil, fmt.Errorf("expected one child validation site, found %d", replacements)
	}
	var output bytes.Buffer
	if err := format.Node(&output, positions, file); err != nil {
		return nil, err
	}
	output.WriteString("\nfunc benchmarkAcceptResolvedFields(_ [][]byte, _ luvia.ExtendStep, _ *schema.Schema) bool { return true }\n")
	return output.Bytes(), nil
}

func TestGeneratedGatewayExtensionProtocol(t *testing.T) {
	runGeneratedGatewayNestedTests(t, "^TestGatewayNestedGeneratedProtocol$")
}

func TestGeneratedGatewayPrimaryKeys(t *testing.T) {
	runGeneratedGatewayNestedTests(t, "^TestGatewayPrimaryKeys")
}

func runGeneratedGatewayNestedTests(t *testing.T, pattern string) {
	t.Helper()
	t.Chdir("../..")
	err := withBuiltFixture(func(_ string, scratch string) error {
		if err := writeGatewayTestSources(scratch, map[string][]byte{
			"gateway_failure_test.go": fixtureGatewayFailureTests,
			"gateway_nested_test.go":  fixtureGatewayNestedTests,
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		command := exec.Command("go", "test", "-race", "-run", pattern, "-count=1", scratch)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		return runOwnedFixtureCommand(ctx, command)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeGatewayTestSources(scratch string, sources map[string][]byte) error {
	for name, source := range sources {
		if err := os.WriteFile(filepath.Join(scratch, name), source, 0600); err != nil {
			return err
		}
	}
	return nil
}
