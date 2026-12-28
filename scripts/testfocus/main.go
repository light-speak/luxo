// Command testfocus finds edited top-level tests for a local feedback run.
// Go still compiles the package and decides which declarations are runnable.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

func main() {
	if err := compare(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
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
	var names []string
	for i, source := range pair {
		if source == "" {
			continue
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !isTest(fn.Name.Name) {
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

func isTest(name string) bool {
	suffix, ok := strings.CutPrefix(name, "Test")
	r, _ := utf8.DecodeRuneInString(suffix)
	return ok && name != "TestMain" && !unicode.IsLower(r)
}
