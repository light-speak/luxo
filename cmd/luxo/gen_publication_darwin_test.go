package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenNewArtifactInheritsDestinationACL(t *testing.T) {
	prepareCoverageGeneration(t)
	dir := filepath.Join("service", "user", "luxo")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	setACL := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone allow readattr,file_inherit", dir)
	if output, err := setACL.CombinedOutput(); err != nil {
		t.Fatalf("set destination ACL: %v\n%s", err, output)
	}
	reference := filepath.Join(dir, "reference")
	writeCoverageFile(t, reference, "reference")
	if !strings.Contains(generationArtifactACL(t, reference), "readattr") {
		t.Fatal("fixture did not create a file with inherited ACL")
	}
	if _, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); err != nil {
		t.Fatal(err)
	}
	generated := filepath.Join(dir, "model.gen.go")
	if !strings.Contains(generationArtifactACL(t, generated), "readattr") {
		t.Error("new generated file missed the destination directory's inherited ACL")
	}
}

func generationArtifactACL(t *testing.T, path string) string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "/bin/ls", "-le", path).CombinedOutput()
	if err != nil {
		t.Fatalf("read ACL for %s: %v\n%s", path, err, output)
	}
	return string(output)
}
