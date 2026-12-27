package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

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

var projectMarkers = [...]string{"go.mod", contractLockFilename, cachepolicy.Filename}

func isProjectMarker(name string) bool {
	return slices.Contains(projectMarkers[:], name)
}

func documentOrigin(path string) string {
	path = filepath.Clean(path)
	origin := filepath.FromSlash(semantic.OriginDirectory(path))
	if origin == "" || !filepath.IsAbs(path) {
		return origin
	}
	// A project named origin has the same spelling as an origin module.
	// Inspect only the ambiguous directories, nearest project first.
	const child = string(filepath.Separator) + "origin"
	end := len(origin)
	for strings.HasPrefix(path[end:], child+string(filepath.Separator)) {
		end += len(child)
	}
	for ; end > len(origin); end -= len(child) {
		project := path[:end-len(child)]
		for _, marker := range projectMarkers {
			if info, err := os.Stat(filepath.Join(project, marker)); err == nil && info.Mode().IsRegular() {
				return path[:end]
			}
		}
	}
	return origin
}

type projectSource struct {
	file         *ast.File
	contractRoot string
}

type projectSourceGroup struct {
	root   string
	origin bool
}

// analyzeProjects uses the ownership resolved for the current source snapshot.
// Each pass reads the current policy catalog, including deletions.
func analyzeProjects(files []projectSource) map[*ast.File]*semantic.Result {
	projects := make(map[projectSourceGroup][]*ast.File)
	for _, source := range files {
		// A scratch file next to origin/ shares the policy catalog, but
		// the CLI never includes it in the application's declarations.
		group := projectSourceGroup{root: source.contractRoot, origin: source.contractRoot != ""}
		if !group.origin {
			group.root = filepath.Dir(source.file.Name)
		}
		projects[group] = append(projects[group], source.file)
	}
	results := make(map[*ast.File]*semantic.Result, len(files))
	for group, projectFiles := range projects {
		policies, err := cachepolicy.Load(filepath.Join(group.root, cachepolicy.Filename))
		options := semantic.Options{ModuleIsolation: true, CachePolicies: policies}
		if group.origin && filepath.Base(group.root) == "origin" {
			options.SourceRoot = filepath.Join(group.root, "origin")
		}
		result := semantic.AnalyzeWithOptions(projectFiles, options)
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
