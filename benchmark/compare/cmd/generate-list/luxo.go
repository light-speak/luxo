package main

import (
	"fmt"
	"os"
	"path/filepath"

	"luxo-benchmark/internal/fixturegen"

	"github.com/light-speak/luxo/pkg/lockfile"
)

func generateLuxo(destination string) error {
	const source = "fixture/list/rows.luxo"
	generated, err := fixturegen.Compile(source, "main", lockfile.New())
	if err != nil {
		return err
	}
	return writeGenerated(destination, generated.Files)
}

func writeGenerated(destination string, files map[string][]byte) error {
	if err := os.MkdirAll(destination, 0755); err != nil {
		return err
	}
	for name, data := range files {
		if name != filepath.Base(name) {
			return fmt.Errorf("invalid generated path %q", name)
		}
		if err := os.WriteFile(filepath.Join(destination, name), data, 0644); err != nil {
			return err
		}
	}
	return nil
}
