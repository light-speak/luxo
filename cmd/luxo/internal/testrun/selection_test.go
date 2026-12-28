package testrun

import (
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
	listing, _ := json.Marshal(testPackage{Dir: dir, ImportPath: "a", TestGoFiles: []string{"internal_test.go"}, XTestGoFiles: []string{"external_test.go"}})
	all, err := Select(listing, "")
	want := []string{"a/Example", "a/ExampleTwo", "a/FuzzOne", "a/TestOne", "a/TestTwo", "a/Test二"}
	if err != nil || !slices.Equal(all.tests, want) || !slices.Equal(all.Packages, []string{"./..."}) {
		t.Fatalf("all: %+v, %v", all, err)
	}
	one, err := Select(listing, "TestTwo")
	if err != nil || !slices.Equal(one.Packages, []string{"a"}) || !slices.Equal(one.tests, []string{"a/TestTwo"}) {
		t.Fatalf("one: %+v, %v", one, err)
	}
	if err := all.Verify(Summary{Passed: want[1:4], Failed: want[4:], Skipped: want[:1]}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectDoesNotTrustPartialListings(t *testing.T) {
	dir := t.TempDir()
	pkg := testPackage{Dir: dir, ImportPath: "other", Error: &struct{ Err string }{"bad package"}}
	check := func(name, message string) {
		t.Helper()
		listing, _ := json.Marshal(pkg)
		if _, err := Select(listing, name); err == nil || !strings.Contains(err.Error(), message) {
			t.Fatalf("selection %q: want %q, got %v", name, message, err)
		}
	}
	check("", "bad package")
	if err := os.WriteFile(filepath.Join(dir, "other.go"), []byte("package other"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "price_test.go")
	if err := os.WriteFile(path, []byte("package other\nfunc TestPrice() {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("TestQuote", "no Go test named")
	check("TestPrice", "bad package")
	if err := os.Mkdir(filepath.Join(dir, "unreadable_test.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("TestQuote", "bad package")
	pkg.Dir = filepath.Join(dir, "missing")
	check("TestQuote", "bad package")
	pkg.Dir = ""
	check("TestQuote", "bad package")
}

func TestSelectRejectsInconsistentRuns(t *testing.T) {
	dir := t.TempDir()
	pkg := testPackage{ImportPath: "a", Dir: dir, TestGoFiles: []string{"a_test.go"}}
	data, _ := json.Marshal(pkg)
	source := filepath.Join(dir, "a_test.go")
	if _, err := Select([]byte("{"), ""); err == nil {
		t.Fatal("malformed go list result accepted")
	}
	for _, input := range []string{"", "package a\nfunc TestBad(", "package a\nfunc TestMain(m M){}"} {
		if input != "" {
			if err := os.WriteFile(source, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Select(data, "TestBad"); err == nil {
			t.Fatalf("missing test or invalid file accepted: %q", input)
		}
	}
	for _, param := range []string{"t *testing.T", "t T", "t *T", ""} {
		if err := os.WriteFile(source, []byte("package a\nfunc TestMain("+param+") {}"), 0o600); err != nil {
			t.Fatal(err)
		}
		main, err := Select(data, "TestMain")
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
