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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Selection is the list of tests requested before TestMain can change the run.
type Selection struct {
	single TestGroup
	groups []TestGroup
	tests  []string
}

// Groups returns the invocations for this selection. Full runs and bare
// names always share one filter, so discovery stores that group inline.
func (s Selection) Groups() []TestGroup {
	if s.groups != nil || len(s.single.Packages) == 0 {
		return s.groups
	}
	return []TestGroup{s.single}
}

// TestGroup contains packages that can share one Go test name filter.
type TestGroup struct {
	Names    []string
	Packages []string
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

type testRequests struct {
	bare  requestedTests
	exact map[string]requestedTests
}

type packageRequests struct {
	bare, exact requestedTests
	all         bool
}

// Select uses the active files reported by go list so build tags, platforms and
// nested modules agree with go test without executing TestMain for discovery.
func Select(listing []byte, names []string, supplemental ...[]byte) (Selection, error) {
	requested := testRequests{bare: make(requestedTests, len(names))}
	if err := requested.collect(names); err != nil {
		return Selection{}, err
	}
	var selection Selection
	var groups map[string]int
	if len(names) == 0 {
		selection.single.Packages = []string{"./..."}
	} else if len(requested.exact) == 0 {
		selection.single.Names = names
	} else {
		groups = make(map[string]int)
	}
	var seen map[string]bool
	if len(supplemental) > 0 {
		seen = make(map[string]bool)
	}
	if err := selection.readListing(listing, requested, groups, seen, false); err != nil {
		return Selection{}, err
	}
	for _, extra := range supplemental {
		if err := selection.readListing(extra, requested, groups, seen, true); err != nil {
			return Selection{}, err
		}
	}
	if err := requested.verifyNames(names); err != nil {
		return Selection{}, err
	}
	slices.Sort(selection.tests)
	return selection, nil
}

func (s *Selection) readListing(listing []byte, requested testRequests, groups map[string]int, seen map[string]bool, supplemental bool) error {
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
		wanted := requested.forPackage(pkg.ImportPath)
		if !wanted.all && len(wanted.bare)+len(wanted.exact) == 0 {
			continue
		}
		if pkg.Error != nil {
			if pkg.excludesTests(wanted) {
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
			if err := s.addFile(pkg, file, wanted); err != nil {
				return err
			}
		}
		if !wanted.all && len(s.tests) != before || wanted.all && supplemental {
			pattern, err := pkg.localArgument()
			if err != nil {
				return err
			}
			s.addPackage(pattern, s.tests[before:], groups)
		}
	}
}

func (s *Selection) addPackage(pattern string, ids []string, groups map[string]int) {
	if groups == nil {
		s.single.Packages = append(s.single.Packages, pattern)
		return
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		_, name := splitTestSelector(id)
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	key := strings.Join(names, "\x00")
	index, exists := groups[key]
	if !exists {
		index = len(s.groups)
		groups[key] = index
		s.groups = append(s.groups, TestGroup{Names: names})
	}
	s.groups[index].Packages = append(s.groups[index].Packages, pattern)
}

func (requested *testRequests) collect(names []string) error {
	for _, id := range names {
		pkg, name := splitTestSelector(id)
		if pkg != "" && requested.exact[pkg] == nil {
			if requested.exact == nil {
				requested.exact = make(map[string]requestedTests)
			}
			requested.exact[pkg] = make(requestedTests)
		}
		tests := requested.tests(pkg)
		if _, duplicate := tests[name]; duplicate {
			return fmt.Errorf("duplicate Go test selection %q", id)
		}
		tests[name] = false
	}
	return nil
}

func (r testRequests) tests(pkg string) requestedTests {
	if pkg == "" {
		return r.bare
	}
	return r.exact[pkg]
}

func (r testRequests) forPackage(pkg string) packageRequests {
	return packageRequests{bare: r.bare, exact: r.exact[pkg], all: len(r.bare)+len(r.exact) == 0}
}

func (requested testRequests) verifyNames(names []string) error {
	var missing []string
	for _, id := range names {
		pkg, name := splitTestSelector(id)
		if !requested.tests(pkg)[name] {
			missing = append(missing, id)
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

func (r packageRequests) mayMatch(source []byte) bool {
	return r.bare.mayMatch(source) || r.exact.mayMatch(source)
}

func (r packageRequests) wantsExamples() bool {
	if r.all {
		return true
	}
	for name := range r.exact {
		if matchesPrefix(name, "Example") {
			return true
		}
	}
	return false
}

func (r packageRequests) observeExample(name string) bool {
	if _, selected := r.exact[name]; selected {
		r.exact[name] = true
		return true
	}
	return r.all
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
func (pkg testPackage) excludesTests(requested packageRequests) bool {
	if requested.all || pkg.Dir == "" {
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

func (s *Selection) addFile(pkg testPackage, file string, requested packageRequests) error {
	path := filepath.Join(pkg.Dir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	mode := parser.SkipObjectResolution
	if !requested.all && !requested.mayMatch(src) {
		return nil
	}
	examples := requested.wantsExamples()
	if examples {
		mode |= parser.ParseComments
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
		name := fn.Name.Name
		if (IsTestName(name) && !isMain(fn)) || matchesPrefix(name, "Fuzz") {
			if err := s.addTest(pkg.ImportPath, name, requested); err != nil {
				return err
			}
		}
	}
	if examples {
		for _, example := range doc.Examples(f) {
			name := "Example" + example.Name
			if (example.Output != "" || example.EmptyOutput) && requested.observeExample(name) {
				s.tests = append(s.tests, pkg.ImportPath+"/"+name)
			}
		}
	}
	return nil
}

func (s *Selection) addTest(pkg, name string, requested packageRequests) error {
	_, bare := requested.bare[name]
	_, exact := requested.exact[name]
	if bare && exact {
		return fmt.Errorf("duplicate Go test selection %q is also selected by %q", pkg+"/"+name, name)
	}
	if bare {
		requested.bare[name] = true
	}
	if exact {
		requested.exact[name] = true
	}
	if requested.all || bare || exact {
		s.tests = append(s.tests, pkg+"/"+name)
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

// IsTestSelector checks an argument's shape. Select verifies it against go list.
func IsTestSelector(selector string) bool {
	pkg, name := splitTestSelector(selector)
	if pkg == "" {
		return IsTestName(selector)
	}
	if !token.IsIdentifier(name) || strings.HasPrefix(pkg, "/") || path.Clean(pkg) != pkg ||
		pkg == "." || pkg == ".." || strings.HasPrefix(pkg, "../") ||
		strings.ContainsAny(pkg, " \t\n\r\\*?[]") {
		return false
	}
	return matchesPrefix(name, "Test") || matchesPrefix(name, "Fuzz") || matchesPrefix(name, "Example")
}

func splitTestSelector(selector string) (string, string) {
	if slash := strings.LastIndexByte(selector, '/'); slash >= 0 {
		return selector[:slash], selector[slash+1:]
	}
	return "", selector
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
