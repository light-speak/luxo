package lsp

import (
	"path/filepath"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/semantic"
)

// documentProjectRoot follows the same project/origin layout as the CLI. A
// standalone document uses its own directory, never the language server's cwd.
func documentProjectRoot(path string) string {
	if origin := documentOrigin(path); origin != "" {
		return filepath.Dir(origin)
	}
	return filepath.Dir(path)
}

func documentOrigin(path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "origin" {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			return ""
		}
	}
}

// analyzeProjects keeps catalogs, symbols and dependency analysis isolated
// across projects. Each pass reads the current catalog, including deletions.
func analyzeProjects(files []*ast.File) map[*ast.File]*semantic.Result {
	projects := make(map[string][]*ast.File)
	for _, file := range files {
		// A scratch file next to origin/ shares the policy catalog, but
		// the CLI never includes it in the application's declarations.
		group := documentOrigin(file.Name)
		if group == "" {
			group = filepath.Dir(file.Name)
		}
		projects[group] = append(projects[group], file)
	}
	results := make(map[*ast.File]*semantic.Result, len(files))
	for _, projectFiles := range projects {
		root := documentProjectRoot(projectFiles[0].Name)
		policies, err := cachepolicy.Load(filepath.Join(root, cachepolicy.Filename))
		result := semantic.AnalyzeWithOptions(projectFiles, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
		if err != nil {
			// Empty position makes the project configuration error visible in
			// each affected source document, not in unrelated projects.
			result.Errors = append(result.Errors, semantic.Error{Message: err.Error()})
		}
		for _, file := range projectFiles {
			results[file] = result
		}
	}
	return results
}
