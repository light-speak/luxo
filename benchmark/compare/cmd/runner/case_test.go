package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLogsPreservesClientDiagnosticStream(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
  'logs client') printf '%s\n' 'WARNING: startup diagnostic' >&2; printf '%s\n' '{"Valid":true}' ;;
  'logs server') printf '%s\n' 'server diagnostic' >&2 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := saveLogs(context.Background(), "client", "server", dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil || !json.Valid(raw) || string(raw) != "{\"Valid\":true}\n" {
		t.Fatalf("expected an intact JSON report, got %q, %v", raw, err)
	}
	for filename, want := range map[string]string{
		"client.log": "WARNING: startup diagnostic\n",
		"server.log": "server diagnostic\n",
	} {
		raw, err := os.ReadFile(filepath.Join(dir, filename))
		if err != nil || string(raw) != want {
			t.Errorf("%s = %q, %v", filename, raw, err)
		}
	}
}
