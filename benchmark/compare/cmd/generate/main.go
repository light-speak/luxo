// generate builds the benchmark's actual Luxo handlers, never a hand-written substitute.
package main

import (
	"flag"
	"fmt"
	"github.com/light-speak/luxo/pkg/lockfile"
	"os"
	"path/filepath"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func main() {
	source := flag.String("source", "fixture/echo.luxo", "Luxo source")
	destination := flag.String("out", "internal/generated", "Generated output directory")
	packageName := flag.String("package", "generated", "Generated package")
	flag.Parse()
	if err := generateFile(*source, *destination, *packageName); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generateFile(source, destination, packageName string) error {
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
	lock := lockfile.New()
	if err := lock.Update(result.Files); err != nil {
		return err
	}
	g, err := codegen.NewGenerator(codegen.GeneratorConfig{Driver: codegen.DriverPG, IDs: stableIDs(lock)})
	if err != nil {
		return err
	}
	generated, err := g.Generate(result, packageName, nil)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(destination, 0755); err != nil {
		return err
	}
	for name, data := range generated.Files {
		if name != filepath.Base(name) {
			return fmt.Errorf("invalid generated path %q", name)
		}
		if err = os.WriteFile(filepath.Join(destination, name), data, 0644); err != nil {
			return err
		}
	}
	return lock.Save(filepath.Join(destination, "luxo.lock"))
}

func stableIDs(lock *lockfile.LockFile) codegen.StableIDs {
	ids := codegen.StableIDs{ModelFields: map[string]map[string]int{}, APIs: map[string]int{}, APIParams: map[string]map[string]int{}}
	for name, model := range lock.Models {
		ids.ModelFields[name] = model.Fields
	}
	for name, model := range lock.Types {
		ids.ModelFields[name] = model.Fields
	}
	for name, api := range lock.APIs {
		ids.APIs[name], ids.APIParams[name] = api.ID, api.Params
	}
	return ids
}
