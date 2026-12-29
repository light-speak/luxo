package testrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Include parsing the active test files. An exact ID lets discovery ignore
// unrelated packages even when many packages define the same test name.
func BenchmarkAppTestSelection(b *testing.B) {
	const count = 32
	root := b.TempDir()
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	source := []byte("package app\nimport \"testing\"\nfunc TestCommon(t *testing.T) {}\nfunc TestOther(t *testing.T) {}\n")
	for i := range count {
		name := fmt.Sprintf("p%02d", i)
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app_test.go"), source, 0o600); err != nil {
			b.Fatal(err)
		}
		pkg := testPackage{Root: root, Dir: dir, ImportPath: "example.org/app/" + name, TestGoFiles: []string{"app_test.go"}}
		if err := encoder.Encode(pkg); err != nil {
			b.Fatal(err)
		}
	}
	for _, test := range []struct {
		name      string
		selectors []string
		want      int
	}{
		{"all", nil, 2 * count},
		{"bare", []string{"TestCommon"}, count},
		{"id", []string{"example.org/app/p07/TestCommon"}, 1},
		{"mixed", []string{"TestCommon", "example.org/app/p07/TestOther"}, count + 1},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				selection, err := Select(data.Bytes(), test.selectors)
				if err != nil || len(selection.tests) != test.want {
					b.Fatalf("selected %d tests, want %d, error %v", len(selection.tests), test.want, err)
				}
			}
		})
	}
}
