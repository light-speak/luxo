package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateDatabaseFixture(t *testing.T) {
	root, err := filepath.Abs("../../../../.tmp")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "generate-db-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	source := filepath.Join(dir, "fixture.luxo")
	if err := os.WriteFile(source, []byte("model Record @noTime { id: Int @id name: String }\napi listRecords(): [Record]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := generateFile(source, out, "main"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"model.gen.go", "handler.gen.go", "schema.gen.go", "db.gen.go", "luxo.lock"} {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.HasSuffix(name, ".go") && !strings.Contains(string(data), "package main") {
			t.Fatalf("incorrect package in %s", name)
		}
	}
}
