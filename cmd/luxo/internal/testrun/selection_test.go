package testrun

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSelectGoFiles(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"internal_test.go": `package a
import "testing"
func TestMain(m *testing.M) {}
func TestOne(t *testing.T) {}
func Testé(t *testing.T) {}
func Test二(t *testing.T) {}
func FuzzOne(f *testing.F) {}
func Fuzzlower() {}
func (x local) TestMethod(t *testing.T) {}
func Example() {
 // Output: demo
}
func ExampleTwo() {
 // Output:
}
func ExampleNoOutput() {}
`,
		"external_test.go": `package a_test
import . "testing"
func TestMain(m *M) {}
func TestTwo(t *T) {}
`,
		"ignore_test.go": "package a\n// not selected by the build",
	}
	for file, source := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listing, _ := json.Marshal(testPackage{Root: dir, Dir: dir, ImportPath: "a", TestGoFiles: []string{"internal_test.go"}, XTestGoFiles: []string{"external_test.go"}})
	all, err := Select(listing, nil)
	want := []string{"a/Example", "a/ExampleTwo", "a/FuzzOne", "a/TestOne", "a/TestTwo", "a/Test二"}
	if err != nil || !slices.Equal(all.tests, want) || !slices.Equal(all.Packages, []string{"./..."}) {
		t.Fatalf("all: %+v, %v", all, err)
	}
	one, err := Select(listing, []string{"TestTwo"})
	if err != nil || !slices.Equal(one.Packages, []string{"."}) || !slices.Equal(one.tests, []string{"a/TestTwo"}) {
		t.Fatalf("one: %+v, %v", one, err)
	}
	many, err := Select(listing, []string{"TestTwo", "Test二", "TestOne"})
	if err != nil || !slices.Equal(many.Packages, []string{"."}) || !slices.Equal(many.tests, []string{"a/TestOne", "a/TestTwo", "a/Test二"}) {
		t.Fatalf("many: %+v, %v", many, err)
	}
	if _, err := Select(listing, []string{"TestFirstMissing", "TestTwo", "TestMain", "TestMethod"}); err == nil ||
		!strings.Contains(err.Error(), "no Go tests named TestFirstMissing, TestMain, TestMethod in this module") {
		t.Fatalf("missing names or non-tests accepted: %v", err)
	}
	if err := all.Verify(Summary{Passed: want[1:4], Failed: want[4:], Skipped: want[:1]}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectDoesNotTrustPartialListings(t *testing.T) {
	dir := t.TempDir()
	pkg := testPackage{Dir: dir, ImportPath: "other", Error: &struct{ Err string }{"bad package"}}
	check := func(message string, names ...string) {
		t.Helper()
		listing, _ := json.Marshal(pkg)
		if _, err := Select(listing, names); err == nil || !strings.Contains(err.Error(), message) {
			t.Fatalf("selection %q: want %q, got %v", names, message, err)
		}
	}
	check("bad package")
	if err := os.WriteFile(filepath.Join(dir, "other.go"), []byte("package other"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "price_test.go")
	if err := os.WriteFile(path, []byte("package other\nfunc TestPrice() {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("no Go test named", "TestQuote")
	check("bad package", "TestPrice")
	check("bad package", "TestQuote", "TestPrice")
	if err := os.Mkdir(filepath.Join(dir, "unreadable_test.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("bad package", "TestQuote")
	pkg.Dir = filepath.Join(dir, "missing")
	check("bad package", "TestQuote")
	pkg.Dir = ""
	check("bad package", "TestQuote")
}

func TestSelectRejectsInconsistentRuns(t *testing.T) {
	dir := t.TempDir()
	pkg := testPackage{ImportPath: "a", Root: dir, Dir: dir, TestGoFiles: []string{"a_test.go"}}
	data, _ := json.Marshal(pkg)
	source := filepath.Join(dir, "a_test.go")
	if _, err := Select([]byte("{"), nil); err == nil {
		t.Fatal("malformed go list result accepted")
	}
	for _, input := range []string{"", "package a\nfunc TestBad(", "package a\nfunc TestMain(m M){}"} {
		if input != "" {
			if err := os.WriteFile(source, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Select(data, []string{"TestBad"}); err == nil {
			t.Fatalf("missing test or invalid file accepted: %q", input)
		}
	}
	for _, param := range []string{"t *testing.T", "t T", "t *T", ""} {
		if err := os.WriteFile(source, []byte("package a\nfunc TestMain("+param+") {}"), 0o600); err != nil {
			t.Fatal(err)
		}
		main, err := Select(data, []string{"TestMain"})
		if err != nil || !slices.Equal(main.tests, []string{"a/TestMain"}) {
			t.Fatalf("ordinary or invalid test must reach the Go tool: %+v %v", main, err)
		}
	}
	selection := Selection{tests: []string{"a/TestOne", "b/TestOne"}}
	for _, got := range [][]string{{"a/TestOne"}, {"b/TestOne", "a/TestOne", "a/TestTwo"}, {"a/TestOne", "c/TestOne"}} {
		if err := selection.Verify(Summary{Passed: got}); err == nil || !strings.Contains(err.Error(), "Go test") {
			t.Fatalf("mismatch accepted: %v, %v", got, err)
		}
	}
}

func TestLocalPackageArguments(t *testing.T) {
	root := t.TempDir()
	sub := testPackage{Root: root, Dir: filepath.Join(root, "src", "engine"), ImportPath: "example.com/t...p/src/engine"}
	if arg, err := sub.localArgument(); err != nil || arg != "./src/engine" {
		t.Errorf("subdirectory selection: %q / %v", arg, err)
	}
	for _, dir := range []string{filepath.Dir(root), filepath.Join(root, "package...suffix"), "relative"} {
		pkg := testPackage{Root: root, Dir: dir, ImportPath: "app/target"}
		if _, err := pkg.localArgument(); err == nil || !strings.Contains(err.Error(), "app/target") {
			t.Errorf("unsafe directory %q accepted: %v", dir, err)
		}
	}
}

func TestSelectCannotExpandDirectoryPatterns(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "source...go")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package app\nfunc TestSave() {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(testPackage{Root: root, Dir: dir, ImportPath: "app/source...go", TestGoFiles: []string{"app_test.go"}})
	if found, err := Select(data, []string{"TestSave"}); err == nil || len(found.Packages) != 0 || !strings.Contains(err.Error(), "app/source...go") {
		t.Fatalf("ambiguous focused run: %+v / %v", found, err)
	}
	all, err := Select(data, nil)
	if err != nil || !slices.Equal(all.Packages, []string{"./..."}) || !slices.Equal(all.tests, []string{"app/source...go/TestSave"}) {
		t.Fatalf("full application run: %+v / %v", all, err)
	}
}

func TestSelectionMissingResultForRepeatedDeclaration(t *testing.T) {
	const id = "example/app/TestShared"
	selection := Selection{tests: []string{id, id}}
	err := selection.Verify(Summary{Failed: []string{id}, FailedSubtests: []string{id + "/external"}})
	if err == nil || !strings.Contains(err.Error(), "missing completed result for "+id) {
		t.Fatalf("a missing result does not imply a test never started: %v", err)
	}
}

func TestSelectSupplementalListings(t *testing.T) {
	root := t.TempDir()
	hidden := filepath.Join(root, "service", "_shop")
	const module = "example.com/app"
	const source = "package app\nimport \"testing\"\nfunc TestBoth(t *testing.T) {}\n"
	for _, dir := range []string{root, hidden} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := testPackage{Root: root, Dir: root, ImportPath: module, TestGoFiles: []string{"app_test.go"}}
	extra := testPackage{Root: root, Dir: hidden, ImportPath: module + "/service/_shop", TestGoFiles: main.TestGoFiles}
	library := testPackage{Root: root, Dir: filepath.Join(hidden, "policy"), ImportPath: extra.ImportPath + "/policy"}
	list := func(pkgs ...testPackage) []byte {
		t.Helper()
		var listing bytes.Buffer
		encoder := json.NewEncoder(&listing)
		for _, pkg := range pkgs {
			if err := encoder.Encode(pkg); err != nil {
				t.Fatal(err)
			}
		}
		return listing.Bytes()
	}
	wantIDs := []string{module + "/TestBoth", extra.ImportPath + "/TestBoth"}
	all, err := Select(list(main), nil, list(main, extra, library), list(extra))
	if err != nil || !slices.Equal(all.Packages, []string{"./...", "./service/_shop", "./service/_shop/policy"}) || !slices.Equal(all.tests, wantIDs) {
		t.Fatalf("full selection = %+v, %v", all, err)
	}
	named, err := Select(list(main), []string{"TestBoth"}, list(main, extra, library), list(extra))
	if err != nil || !slices.Equal(named.Packages, []string{".", "./service/_shop"}) || !slices.Equal(named.tests, wantIDs) {
		t.Fatalf("named selection = %+v, %v", named, err)
	}
	library.Error = &struct{ Err string }{"broken library"}
	if _, err := Select(list(main), nil, list(library)); err == nil || !strings.Contains(err.Error(), "broken library") {
		t.Fatalf("suppressed supplemental listing error: %v", err)
	}
}
