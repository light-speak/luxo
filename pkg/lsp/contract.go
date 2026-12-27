package lsp

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/internal/projectfiles"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

const contractLockFilename = "luxo.lock"

type contractDiagnostics map[string][]compilerdiag.Issue

func sourceContractRoot(path string) string {
	if origin := documentOrigin(path); origin != "" {
		return filepath.Dir(origin)
	}
	return ""
}

// These methods are called with the document-store mutex held.
func (s *DocumentStore) refreshContract(root string) {
	if root != "" {
		delete(s.contracts, root)
		s.contractRefresh[root] = true
	}
}

func (s *DocumentStore) hasContractProject(root string) bool {
	if root == "" {
		return false
	}
	for _, doc := range s.docs {
		if doc.contractRoot == root {
			return true
		}
	}
	return false
}

func checkProjectContracts(roots, unreadableRoots map[string]bool, docs []*Document, siblings []siblingSource) map[string]contractDiagnostics {
	if len(roots) == 0 {
		return nil
	}
	results := make(map[string]contractDiagnostics, len(roots))
	for root := range roots {
		results[root] = checkProjectContract(root, unreadableRoots[root], docs, siblings)
	}
	return results
}

func checkProjectContract(root string, unreadable bool, docs []*Document, siblings []siblingSource) contractDiagnostics {
	lockPath := filepath.Join(root, contractLockFilename)
	baseline, err := lockfile.LoadExisting(lockPath)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(lockPath); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return contractUnavailable("Cannot compare luxo.lock: " + err.Error())
	}

	if unreadable {
		return contractUnavailable("Cannot compare luxo.lock while a project source file is unreadable.")
	}
	sources := contractSources(root, docs, siblings)
	result := analyzeContractSources(root, sources)
	if result == nil || len(result.Errors) != 0 {
		return nil
	}
	issues, err := compilerdiag.Contract(result, sources, baseline)
	if err != nil {
		return contractUnavailable("Cannot compare luxo.lock: " + err.Error())
	}
	return mapContractDiagnostics(root, issues)
}

func contractUnavailable(message string) contractDiagnostics {
	return contractDiagnostics{"": {{Code: "contract.baseline_unavailable", Severity: "warning", Source: "luxo/contract", Message: message}}}
}

func contractSources(root string, docs []*Document, siblings []siblingSource) map[string]string {
	sources := make(map[string]string)
	for _, sibling := range siblings {
		if sibling.contractRoot == root {
			addContractSource(sources, root, sibling.path, sibling.content)
		}
	}
	for _, doc := range docs {
		if doc.contractRoot == root {
			addContractSource(sources, root, doc.sourcePath(), doc.Content)
		}
	}
	return sources
}

func addContractSource(sources map[string]string, root, filename, content string) {
	if relative, err := filepath.Rel(root, filename); err == nil {
		name := filepath.ToSlash(relative)
		if projectfiles.IsSource(name) {
			sources[name] = content
		}
	}
}

// The wire compiler uses CLI-relative module paths. Keep this pass separate
// from editor ASTs so their absolute source locations and annotations stay intact.
func analyzeContractSources(root string, sources map[string]string) *semantic.Result {
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	slices.Sort(names)
	files := make([]*ast.File, 0, len(names))
	for _, name := range names {
		analysis := parseDocument(sources[name], name)
		if len(analysis.lexErrors) != 0 || len(analysis.parseErrors) != 0 {
			return nil
		}
		files = append(files, analysis.file)
	}
	policies, err := cachepolicy.Load(filepath.Join(root, cachepolicy.Filename))
	if err != nil {
		return nil // The source analysis already reports the policy error.
	}
	return semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
}

func mapContractDiagnostics(root string, issues []compilerdiag.Issue) contractDiagnostics {
	if len(issues) == 0 {
		return nil
	}
	result := make(contractDiagnostics)
	for _, issue := range issues {
		if issue.File != "" {
			issue.File = filepath.Join(root, filepath.FromSlash(issue.File))
		}
		result[issue.File] = append(result[issue.File], issue)
	}
	return result
}
