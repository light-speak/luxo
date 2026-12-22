package main

import (
	"bytes"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEchoRPCBindings(t *testing.T) {
	source, err := echoRPCBindings(5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := format.Source(source); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"RegisterSchema(", "RPCSignature", "options, local)"} {
		if !strings.Contains(string(source), marker) {
			t.Fatalf("LRPC v5: missing binding for %q", marker)
		}
	}
	for _, version := range []uint32{4, 6} {
		if _, err := echoRPCBindings(version); err == nil {
			t.Fatalf("wrong protocol v%d accepted by current runner", version)
		}
	}
}

func newGenerateDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../../.tmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "generate-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func TestGenerateEchoFixture(t *testing.T) {
	source, err := filepath.Abs("../../fixture/echo.luxo")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(newGenerateDir(t), "out")
	if err := generateFile(source, out, "generated", 6); err == nil {
		t.Fatal("accepted unsupported protocol")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("unsupported protocol must leave the output untouched: %v", err)
	}
	if err := generateFile(source, out, "generated", 5); err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile(filepath.Join(out, "luxo.lock"))
	if err != nil || !bytes.Contains(lock, []byte(`"service": "echo"`)) || !bytes.Contains(lock, []byte(`"version": 3`)) {
		t.Fatalf("source location changed the echo contract: %s %v", lock, err)
	}
	data, err := os.ReadFile(filepath.Join(out, "echo_rpc.gen.go"))
	if err != nil || !strings.Contains(string(data), "func NewEchoClient(") {
		t.Fatalf("missing echo RPC driver for absolute source path: %v", err)
	}
}

func TestGenerateLeavesAnOldFixtureUntouched(t *testing.T) {
	out := newGenerateDir(t)
	for _, name := range []string{"luxo.lock", "schema.gen.go"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(`{"version":2}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := generateFile("../../fixture/echo.luxo", out, "generated", 5); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatal(err)
	}
	for _, name := range []string{"luxo.lock", "schema.gen.go"} {
		if data, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(data) != `{"version":2}` {
			t.Fatal("overwrote existing fixture", name, err)
		}
	}
}

func TestGenerateDatabaseFixture(t *testing.T) {
	dir := newGenerateDir(t)
	source := filepath.Join(dir, "fixture.luxo")
	if err := os.WriteFile(source, []byte("model Record @noTime { id: Int @id name: String }\napi listRecords(): [Record]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := generateFile(source, out, "main", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "echo_rpc.gen.go")); !os.IsNotExist(err) {
		t.Fatal("the PostgreSQL fixture must not include the echo driver", err)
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
