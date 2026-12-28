// Command testfocus finds edited top-level tests for a local feedback run.
// Go still compiles the package and decides which declarations are runnable.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var exitFocus = os.Exit

func main() {
	if err := compare(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitFocus(1)
	}
}

func compare(input io.Reader, output io.Writer) error {
	var files map[string][2]string
	if err := json.NewDecoder(input).Decode(&files); err != nil {
		return err
	}
	matches := make(map[string][]string)
	for path, pair := range files {
		names, err := changed(path, pair)
		if err != nil {
			return err
		}
		if len(names) != 0 {
			matches[path] = names
		}
	}
	return json.NewEncoder(output).Encode(matches)
}

func changed(path string, pair [2]string) ([]string, error) {
	previous := make(map[string]string)
	var oldContext []string
	var names []string
	for i, source := range pair {
		if source == "" {
			continue
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			oldContext = buildContext(file)
		} else if !slices.Equal(oldContext, buildContext(file)) {
			clear(previous)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !isTest(fn) {
				continue
			}
			name := fn.Name.Name
			positions := files.File(fn.Pos())
			text := source[positions.Offset(fn.Pos()):positions.Offset(fn.End())]
			if i == 0 {
				previous[name] = text
			} else if previous[name] != text {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// Go has already selected the current file. An unchanged declaration may
// be newly active when its package or build constraints change.
func buildContext(file *ast.File) []string {
	context := []string{file.Name.Name}
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, line := range group.List {
			if constraint.IsGoBuild(line.Text) || constraint.IsPlusBuild(line.Text) {
				context = append(context, line.Text)
			}
		}
	}
	return context
}

func isTest(fn *ast.FuncDecl) bool {
	// TestMain(*testing.T) is runnable. Only the *testing.M form
	// sets up the test runner, including aliased and dot imports.
	if fn.Name.Name == "TestMain" && len(fn.Type.Params.List) == 1 {
		if ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); ok {
			switch t := ptr.X.(type) {
			case *ast.Ident:
				return t.Name != "M"
			case *ast.SelectorExpr:
				return t.Sel.Name != "M"
			}
		}
	}
	suffix, ok := strings.CutPrefix(fn.Name.Name, "Test")
	r, _ := utf8.DecodeRuneInString(suffix)
	return ok && !unicode.IsLower(r)
}
