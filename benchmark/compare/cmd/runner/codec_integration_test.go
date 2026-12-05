package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodecContainerIntegration(t *testing.T) {
	image := os.Getenv("LUXO_CODEC_TEST_IMAGE")
	if image == "" {
		t.Skip("requires explicitly prepared codec image")
	}
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := runCodecCase(ctx, config{Image: image, Timeout: 2 * time.Minute}, root, 0, "Luxo"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "01-Luxo")
	raw, err := os.ReadFile(filepath.Join(path, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record runRecord
	if err = json.Unmarshal(raw, &record); err != nil || !record.Valid {
		t.Fatal(string(raw), err)
	}
	raw, err = os.ReadFile(filepath.Join(path, "container.json"))
	if err != nil {
		t.Fatal(err)
	}
	var containers []struct {
		ID string `json:"Id"`
	}
	if err = json.Unmarshal(raw, &containers); err != nil || len(containers) != 1 || containers[0].ID == "" {
		t.Fatal(string(raw), err)
	}
	if _, err = docker(ctx, "inspect", containers[0].ID); err == nil {
		t.Fatal("owned codec container leaked after successful measurement")
	}
}
