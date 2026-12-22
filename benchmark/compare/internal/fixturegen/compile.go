// Package fixturegen compiles the single-module benchmark inputs.
package fixturegen

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Compile keeps the logical module independent of the checkout location.
func Compile(source, packageName string, lock *lockfile.LockFile) (*codegen.GenerateResult, error) {
	raw, err := os.ReadFile(source)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(source)
	tokens, errs := lexer.New(string(raw), source).Tokenize()
	if len(errs) > 0 {
		return nil, fmt.Errorf("lex: %v", errs)
	}
	file, parseErrors := parser.New(tokens).Parse("origin/" + name)
	if len(parseErrors) > 0 {
		return nil, fmt.Errorf("parse: %v", parseErrors)
	}
	result := semantic.AnalyzeModules([]*ast.File{file})
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("analyze: %v", result.Errors)
	}
	return compileModule(result, strings.TrimSuffix(name, ".luxo"), packageName, lock)
}

func compileModule(result *semantic.Result, module, packageName string, lock *lockfile.LockFile) (*codegen.GenerateResult, error) {
	plan, err := codegen.CompileWire(result.Files)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, fmt.Errorf("missing benchmark fixture lock")
	}
	// Update constructs a fresh snapshot. Publish its IDs only after checking
	// the handlers so that a failed build cannot consume slots on a retry.
	next := *lock
	if err := next.Update(plan.Catalog); err != nil {
		return nil, err
	}
	ids := next.IDs()
	generated, err := generateGo(result, plan, ids, packageName)
	if err != nil {
		return nil, err
	}
	if err := plan.CheckModules(map[string]*codegen.GenerateResult{module: generated}, ids); err != nil {
		return nil, err
	}
	*lock = next
	return generated, nil
}

func generateGo(result *semantic.Result, plan *codegen.WirePlan, ids codegen.StableIDs, packageName string) (*codegen.GenerateResult, error) {
	g, err := plan.NewGenerator(ids, codegen.DriverPG, "")
	if err != nil {
		return nil, err
	}
	return g.Generate(result, packageName, nil)
}
