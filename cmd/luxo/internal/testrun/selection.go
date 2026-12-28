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

// Select uses the active files reported by go list so build tags, platforms and
// nested modules agree with go test without executing TestMain for discovery.
func Select(listing []byte, name string) (Selection, error) {
	var selection Selection
	decoder := json.NewDecoder(bytes.NewReader(listing))
	for {
		var pkg testPackage
		err := decoder.Decode(&pkg)
		if err == io.EOF {
			break
		}
		if err != nil {
			return Selection{}, fmt.Errorf("read Go package list: %w", err)
		}
		if pkg.Error != nil {
			if pkg.excludesTest(name) {
				continue
			}
			return Selection{}, fmt.Errorf("list Go package %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
		before := len(selection.tests)
		for _, file := range append(pkg.TestGoFiles, pkg.XTestGoFiles...) {
			if err := selection.addFile(pkg, file, name); err != nil {
				return Selection{}, err
			}
		}
		if name != "" && len(selection.tests) != before {
			pattern, err := pkg.localArgument()
			if err != nil {
				return Selection{}, err
			}
			selection.Packages = append(selection.Packages, pattern)
		}
	}
	if name == "" {
		// Cover compilation as well as tests in the unfiltered module check.
		selection.Packages = []string{"./..."}
	} else if len(selection.tests) == 0 {
		return Selection{}, fmt.Errorf("no Go test named %s in this module", name)
	}
	slices.Sort(selection.tests)
	return selection, nil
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
func (pkg testPackage) excludesTest(name string) bool {
	if name == "" || pkg.Dir == "" {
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
		if err != nil || bytes.Contains(src, []byte(name)) {
			return false
		}
	}
	return true
}

func (s *Selection) addFile(pkg testPackage, file, name string) error {
	path := filepath.Join(pkg.Dir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	mode := parser.SkipObjectResolution
	if name == "" {
		mode |= parser.ParseComments
	} else if !bytes.Contains(src, []byte(name)) {
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, mode)
	if err != nil {
		return err
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || name != "" && fn.Name.Name != name {
			continue
		}
		id := fn.Name.Name
		if (IsTestName(id) && !isMain(fn)) || matchesPrefix(id, "Fuzz") {
			s.tests = append(s.tests, pkg.ImportPath+"/"+id)
		}
	}
	if name == "" {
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
		return fmt.Errorf("Go test did not run %s", strings.Join(missing, ", "))
	}
	return errors.New("Go test ran more cases than selected")
}
