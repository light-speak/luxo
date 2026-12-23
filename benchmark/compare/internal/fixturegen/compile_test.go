package fixturegen

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestFixtureGenerationRejectsAmbiguousInputs(t *testing.T) {
	decl := &ast.File{Name: "origin/shop.luxo", APIs: []*ast.ApiDecl{{Name: "total"}}}
	input := &semantic.Result{Files: []*ast.File{decl, decl}}
	if _, err := compileModule(input, "shop", "generated", lockfile.New()); err == nil || !strings.Contains(err.Error(), "duplicate wire method") {
		t.Fatalf("overlapping declarations: %v", err)
	}
	input.Files = input.Files[:1]
	plan, err := codegen.CompileWire(input.Files)
	if err != nil {
		t.Fatal(err)
	}
	ids := codegen.StableIDs{APIs: map[string]int{"total": 1, "order": 1}}
	if _, err := generateGo(input, plan, ids, "generated"); err == nil || !strings.Contains(err.Error(), "ID") {
		t.Fatalf("duplicate method slot: %v", err)
	}
}

func TestCompileCommitsIDsOnlyForExecutableFixtures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.luxo")
	lock := lockfile.New()
	if _, err := Compile(path, "generated", lock); !os.IsNotExist(err) {
		t.Fatalf("missing fixture: %v", err)
	}
	write := func(source string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("api original(): Int {return 1}")
	if _, err := Compile(path, "generated", nil); err == nil {
		t.Fatal("fixture has no lock")
	}
	if _, err := Compile(path, "generated", lock); err != nil {
		t.Fatal(err)
	}
	before, err := lock.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ source, pkg, want string }{
		{"`", "generated", "lex:"},
		{"api", "generated", "parse:"},
		{"api total(): Missing {return 1}", "generated", "analyze:"},
		{"api total(): Int {return 1}", "bad-name", "format"},
		{"api total(price: Int): Int", "generated", "handler registrations"},
	} {
		write(tc.source)
		if result, err := Compile(path, tc.pkg, lock); result != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%q: %v", tc.source, err)
		}
		after, err := lock.Encode()
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("%q changed the fixture lock on failure: %v", tc.source, err)
		}
	}
	lock.Version = 2
	if _, err := Compile(path, "generated", lock); err == nil || !strings.Contains(err.Error(), "version") || lock.Version != 2 {
		t.Fatalf("accepted an obsolete lock: %v", err)
	}
}
