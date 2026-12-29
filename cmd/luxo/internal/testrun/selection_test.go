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

func groupPackagePaths(selection Selection) []string {
	var packages []string
	for _, group := range selection.Groups() {
		packages = append(packages, group.Packages...)
	}
	return packages
}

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
	if err != nil || !slices.Equal(all.tests, want) || !slices.Equal(groupPackagePaths(all), []string{"./..."}) {
		t.Fatalf("all: %+v, %v", all, err)
	}
	one, err := Select(listing, []string{"TestTwo"})
	if err != nil || !slices.Equal(groupPackagePaths(one), []string{"."}) || !slices.Equal(one.tests, []string{"a/TestTwo"}) {
		t.Fatalf("one: %+v, %v", one, err)
	}
	many, err := Select(listing, []string{"TestTwo", "Test二", "TestOne"})
	if err != nil || !slices.Equal(groupPackagePaths(many), []string{"."}) || !slices.Equal(many.tests, []string{"a/TestOne", "a/TestTwo", "a/Test二"}) {
		t.Fatalf("many: %+v, %v", many, err)
	}
	fullIDs, err := Select(listing, []string{"a/FuzzOne", "a/Example", "a/ExampleTwo"})
	if err != nil || !slices.Equal(fullIDs.tests, []string{"a/Example", "a/ExampleTwo", "a/FuzzOne"}) {
		t.Fatalf("full report IDs: %+v, %v", fullIDs, err)
	}
	singleExample, err := Select(listing, []string{"a/Example"})
	if err != nil || !slices.Equal(singleExample.tests, []string{"a/Example"}) {
		t.Fatalf("unrequested example selected: %+v, %v", singleExample, err)
	}
	if _, err := Select(listing, []string{"a/ExampleNoOutput"}); err == nil || !strings.Contains(err.Error(), "a/ExampleNoOutput") {
		t.Fatalf("example that Go does not run was accepted: %v", err)
	}
	if _, err := Select(listing, []string{"TestFirstMissing", "TestTwo", "TestMain", "TestMethod"}); err == nil ||
		!strings.Contains(err.Error(), "no Go tests named TestFirstMissing, TestMain, TestMethod in this module") {
		t.Fatalf("missing names or non-tests accepted: %v", err)
	}
	if err := all.Verify(Summary{Passed: want[1:4], Failed: want[4:], Skipped: want[:1]}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectQualifiedIDs(t *testing.T) {
	root := t.TempDir()
	var listing bytes.Buffer
	encoder := json.NewEncoder(&listing)
	for _, name := range []string{"first", "second", "third", "broken"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		source := "package " + name + "\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\nfunc TestCommon(t *testing.T) {}\n"
		pkg := testPackage{Root: root, Dir: dir, ImportPath: "example.com/app/" + name, TestGoFiles: []string{"app_test.go"}}
		if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if name == "first" {
			pkg.XTestGoFiles = []string{"external_test.go"}
			if err := os.WriteFile(filepath.Join(dir, "external_test.go"), []byte("package first_test\nfunc TestOne(t *testing.T) {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if name == "broken" {
			pkg.Error = &struct{ Err string }{"broken package"}
			if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package broken\nfunc TestOne(t *testing.T) {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := encoder.Encode(pkg); err != nil {
			t.Fatal(err)
		}
	}
	const first = "example.com/app/first/TestOne"
	const second = "example.com/app/second/TestTwo"
	const third = "example.com/app/third/TestOne"
	selection, err := Select(listing.Bytes(), []string{first, second, third, "TestCommon"})
	want := []string{"example.com/app/first/TestCommon", first, first, "example.com/app/second/TestCommon",
		second, "example.com/app/third/TestCommon", third}
	if err != nil || !slices.Equal(selection.tests, want) || len(selection.Groups()) != 2 {
		t.Fatalf("selected %+v, want %v, error %v", selection, want, err)
	}
	for i, group := range []TestGroup{
		{Names: []string{"TestCommon", "TestOne"}, Packages: []string{"./first", "./third"}},
		{Names: []string{"TestCommon", "TestTwo"}, Packages: []string{"./second"}},
	} {
		got := selection.Groups()[i]
		if !slices.Equal(got.Names, group.Names) || !slices.Equal(got.Packages, group.Packages) {
			t.Errorf("group %d: got %+v, want %+v", i, got, group)
		}
	}
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{first, "example.com/app/not-found/TestOne"}, "example.com/app/not-found/TestOne"},
		{[]string{first, first}, "duplicate"},
		{[]string{second, "TestTwo"}, "duplicate"},
		{[]string{"example.com/app/broken/TestOne"}, "broken package"},
		{[]string{"TestOne"}, "broken package"},
	} {
		if _, err := Select(listing.Bytes(), tc.names); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("selection %q: got %v, want %q", tc.names, err, tc.want)
		}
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
	if found, err := Select(data, []string{"TestSave"}); err == nil || len(found.Groups()) != 0 || !strings.Contains(err.Error(), "app/source...go") {
		t.Fatalf("ambiguous focused run: %+v / %v", found, err)
	}
	all, err := Select(data, nil)
	if err != nil || !slices.Equal(groupPackagePaths(all), []string{"./..."}) || !slices.Equal(all.tests, []string{"app/source...go/TestSave"}) {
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
	if err != nil || !slices.Equal(groupPackagePaths(all), []string{"./...", "./service/_shop", "./service/_shop/policy"}) || !slices.Equal(all.tests, wantIDs) {
		t.Fatalf("full selection = %+v, %v", all, err)
	}
	named, err := Select(list(main), []string{"TestBoth"}, list(main, extra, library), list(extra))
	if err != nil || !slices.Equal(groupPackagePaths(named), []string{".", "./service/_shop"}) || !slices.Equal(named.tests, wantIDs) {
		t.Fatalf("named selection = %+v, %v", named, err)
	}
	qualified, err := Select(list(main), []string{extra.ImportPath + "/TestBoth"}, list(main, extra, library), list(extra))
	if err != nil || !slices.Equal(groupPackagePaths(qualified), []string{"./service/_shop"}) ||
		!slices.Equal(qualified.tests, wantIDs[1:]) {
		t.Fatalf("qualified supplemental selection = %+v, %v", qualified, err)
	}
	library.Error = &struct{ Err string }{"broken library"}
	if _, err := Select(list(main), nil, list(library)); err == nil || !strings.Contains(err.Error(), "broken library") {
		t.Fatalf("suppressed supplemental listing error: %v", err)
	}
}

func TestIsTestSelector(t *testing.T) {
	for _, valid := range []string{
		"TestCheck", "app/TestCheck", "app/checks/Test语言", "app/Example",
		"app/ExamplePackage_case", "app/checks/FuzzSeed", "app/_shop/TestQuery",
	} {
		if !IsTestSelector(valid) {
			t.Errorf("rejected %q", valid)
		}
	}
	for _, invalid := range []string{
		"Example", "TestCheck/case", "FuzzSeed", "/TestCheck", "app//TestCheck",
		"app/foo//bar/TestCheck", "./app/TestCheck", "../app/TestCheck", "app/../other/TestCheck",
		"app/Examplelowercase", "app/Fuzzseed", "app/BenchmarkLoad", "app/*.Test",
	} {
		if IsTestSelector(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestMergeSummariesPreservesMultiplicityAndUnfinishedTests(t *testing.T) {
	a := Summary{Packages: 1, Passed: []string{"z/TestA", "z/TestA"}, Skipped: []string{"z/TestB"},
		FailedSubtests: []string{"z/TestC/sub"}, PackageFailures: []string{"z"}, BuildFailures: []string{"common/dependency"}}
	b := Summary{Packages: 1, Passed: []string{"a/TestX"}, Failed: []string{"a/TestY"},
		BuildFailures: []string{"common/dependency", "a/dependency"}, unverified: []string{"a/TestZ"}}
	got := MergeSummaries([]Summary{a, b})
	if got.Packages != 2 || !slices.Equal(got.Passed, []string{"a/TestX", "z/TestA", "z/TestA"}) ||
		!slices.Equal(got.Failed, b.Failed) || !slices.Equal(got.Skipped, a.Skipped) ||
		!slices.Equal(got.FailedSubtests, a.FailedSubtests) || !slices.Equal(got.PackageFailures, a.PackageFailures) ||
		!slices.Equal(got.unverified, b.unverified) ||
		!slices.Equal(got.BuildFailures, []string{"a/dependency", "common/dependency"}) {
		t.Fatalf("combined results lost or duplicated observations: %+v", got)
	}
}
