package testrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Selection is the list of tests requested before TestMain can change the run.
type Selection struct {
	Packages []string
	tests    []string
}

type testPackage struct {
	Root           string
	Dir            string
	ImportPath     string
	TestGoFiles    []string
	XTestGoFiles   []string
	IgnoredGoFiles []string
	Error          *struct{ Err string }
}

// requestedTests records whether each requested name was found in an active Go file.
type requestedTests map[string]bool

// Select uses the active files reported by go list so build tags, platforms and
// nested modules agree with go test without executing TestMain for discovery.
func Select(listing []byte, names []string, supplemental ...[]byte) (Selection, error) {
	requested := make(requestedTests, len(names))
	for _, name := range names {
		requested[name] = false
	}
	var selection Selection
	if len(requested) == 0 {
		// Cover compilation as well as tests in the unfiltered module check.
		selection.Packages = []string{"./..."}
	}
	var seen map[string]bool
	if len(supplemental) > 0 {
		seen = make(map[string]bool)
	}
	if err := selection.readListing(listing, requested, seen, false); err != nil {
		return Selection{}, err
	}
	for _, extra := range supplemental {
		if err := selection.readListing(extra, requested, seen, true); err != nil {
			return Selection{}, err
		}
	}
	if err := requested.verifyNames(names); err != nil {
		return Selection{}, err
	}
	slices.Sort(selection.tests)
	return selection, nil
}

func (s *Selection) readListing(listing []byte, requested requestedTests, seen map[string]bool, supplemental bool) error {
	decoder := json.NewDecoder(bytes.NewReader(listing))
	for {
		var pkg testPackage
		err := decoder.Decode(&pkg)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Go package list: %w", err)
		}
		if pkg.Error != nil {
			if pkg.excludesTests(requested) {
				continue
			}
			return fmt.Errorf("list Go package %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
		if seen != nil {
			if seen[pkg.ImportPath] {
				continue
			}
			seen[pkg.ImportPath] = true
		}
		before := len(s.tests)
		for _, file := range append(pkg.TestGoFiles, pkg.XTestGoFiles...) {
			if err := s.addFile(pkg, file, requested); err != nil {
				return err
			}
		}
		if len(requested) > 0 && len(s.tests) != before || len(requested) == 0 && supplemental {
			pattern, err := pkg.localArgument()
			if err != nil {
				return err
			}
			s.Packages = append(s.Packages, pattern)
		}
	}
}

func (requested requestedTests) verifyNames(names []string) error {
	var missing []string
	for _, name := range names {
		if !requested[name] {
			missing = append(missing, name)
		}
	}
	switch len(missing) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("no Go test named %s in this module", missing[0])
	default:
		return fmt.Errorf("no Go tests named %s in this module", strings.Join(missing, ", "))
	}
}

func (requested requestedTests) mayMatch(source []byte) bool {
	for name := range requested {
		if bytes.Contains(source, []byte(name)) {
			return true
		}
	}
	return false
}

// Go expands "..." in module paths as a package pattern.
// Select the directory while retaining the import path for test event IDs.
func (pkg testPackage) localArgument() (string, error) {
	rel, err := filepath.Rel(pkg.Root, pkg.Dir)
	if err != nil || !filepath.IsLocal(rel) || strings.Contains(rel, "...") {
		return "", fmt.Errorf("cannot select Go package %s by directory %q from %q", pkg.ImportPath, pkg.Dir, pkg.Root)
	}
	if rel == "." {
		return rel, nil
	}
	return "./" + filepath.ToSlash(rel), nil
}

// A broken package may have an incomplete file list. Search its directory,
// except for files Go explicitly excluded from this build. Go still checks
// dependencies when building the selected packages.
func (pkg testPackage) excludesTests(requested requestedTests) bool {
	if len(requested) == 0 || pkg.Dir == "" {
		return false
	}
	entries, err := os.ReadDir(pkg.Dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		// Go omits files starting with . or _ even from IgnoredGoFiles.
		file := entry.Name()
		if !strings.HasSuffix(file, "_test.go") || file[0] == '.' || file[0] == '_' || slices.Contains(pkg.IgnoredGoFiles, file) {
			continue
		}
		if !entry.Type().IsRegular() {
			return false
		}
		src, err := os.ReadFile(filepath.Join(pkg.Dir, file))
		if err != nil || requested.mayMatch(src) {
			return false
		}
	}
	return true
}

func (s *Selection) addFile(pkg testPackage, file string, requested requestedTests) error {
	path := filepath.Join(pkg.Dir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	mode := parser.SkipObjectResolution
	all := len(requested) == 0
	if all {
		mode |= parser.ParseComments
	} else if !requested.mayMatch(src) {
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, mode)
	if err != nil {
		return err
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		id := fn.Name.Name
		if !all {
			if _, wanted := requested[id]; !wanted {
				continue
			}
		}
		if (IsTestName(id) && !isMain(fn)) || matchesPrefix(id, "Fuzz") {
			s.tests = append(s.tests, pkg.ImportPath+"/"+id)
			if !all {
				requested[id] = true
			}
		}
	}
	if all {
		for _, example := range doc.Examples(f) {
			if example.Output != "" || example.EmptyOutput {
				s.tests = append(s.tests, pkg.ImportPath+"/Example"+example.Name)
			}
		}
	}
	return nil
}

func isMain(fn *ast.FuncDecl) bool {
	if fn.Name.Name != "TestMain" || len(fn.Type.Params.List) != 1 {
		return false
	}
	// TestMain(*testing.T) is an ordinary test. Only *M runs the suite.
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	arg := ptr.X
	if sel, ok := arg.(*ast.SelectorExpr); ok {
		arg = sel.Sel
	}
	id, ok := arg.(*ast.Ident)
	return ok && id.Name == "M"
}

// IsTestName follows the Go command's top-level test naming convention.
func IsTestName(name string) bool {
	return token.IsIdentifier(name) && matchesPrefix(name, "Test")
}

func matchesPrefix(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	first, _ := utf8.DecodeRuneInString(suffix)
	return ok && !unicode.IsLower(first)
}

// Verify checks the actual test IDs, including their packages. A successful
// exit from a custom TestMain does not prove that the requested tests ran.
// A completed event with an unverified outcome still counts as observed.
func (s Selection) Verify(result Summary) error {
	actual := slices.Concat(result.Passed, result.Failed, result.Skipped, result.unverified)
	slices.Sort(actual)
	if slices.Equal(actual, s.tests) {
		return nil
	}
	var missing []string
	for _, id := range s.tests {
		for len(actual) != 0 && actual[0] < id {
			actual = actual[1:]
		}
		if len(actual) == 0 || actual[0] != id {
			missing = append(missing, id)
		} else {
			actual = actual[1:]
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("Go test missing completed result for %s", strings.Join(missing, ", "))
	}
	return errors.New("Go test ran more cases than selected")
}
