package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func generateLuxo(destination string) error {
	const source = "fixture/list/rows.luxo"
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	tokens, lexErr := lexer.New(string(raw), source).Tokenize()
	if len(lexErr) > 0 {
		return fmt.Errorf("lex: %v", lexErr)
	}
	file, parseErr := parser.New(tokens).Parse(source)
	if len(parseErr) > 0 {
		return fmt.Errorf("parse: %v", parseErr)
	}
	result := semantic.Analyze([]*ast.File{file})
	if len(result.Errors) > 0 {
		return fmt.Errorf("analyze: %v", result.Errors)
	}
	lf := lockfile.New()
	if err := lf.Update(result.Files); err != nil {
		return err
	}
	ids := codegen.StableIDs{ModelFields: map[string]map[string]int{}, APIs: map[string]int{}, APIParams: map[string]map[string]int{}}
	for name, model := range lf.Models {
		ids.ModelFields[name] = model.Fields
	}
	for name, model := range lf.Types {
		ids.ModelFields[name] = model.Fields
	}
	for name, api := range lf.APIs {
		ids.APIs[name], ids.APIParams[name] = api.ID, api.Params
	}
	g, err := codegen.NewGenerator(codegen.GeneratorConfig{Driver: codegen.DriverPG, IDs: ids})
	if err != nil {
		return err
	}
	generated, err := g.Generate(result, "main", nil)
	if err != nil {
		return err
	}
	return writeGenerated(destination, generated.Files)
}

func writeGenerated(destination string, files map[string][]byte) error {
	if err := os.MkdirAll(destination, 0755); err != nil {
		return err
	}
	for name, data := range files {
		if name != filepath.Base(name) {
			return fmt.Errorf("invalid generated path %q", name)
		}
		if err := os.WriteFile(filepath.Join(destination, name), data, 0644); err != nil {
			return err
		}
	}
	return nil
}
