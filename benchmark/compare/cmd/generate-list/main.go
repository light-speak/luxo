// generate-list prepares formal Luxo and Protobuf output for codec-only comparisons.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	destination := flag.String("out", "", "existing empty output directory")
	plugin := flag.String("plugin", "", "path to pinned protoc-gen-go executable")
	flag.Parse()
	if err := generate(*destination, *plugin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(destination, plugin string) error {
	if destination == "" || plugin == "" {
		return fmt.Errorf("out and plugin are required")
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("output directory must be empty")
	}
	raw, err := generateProto(plugin)
	if err != nil {
		return err
	}
	if err = generateLuxo(destination); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(destination, "rows.pb.go"), raw, 0644); err != nil {
		return err
	}
	for _, name := range []string{"compare_test.go", "narrow_test.go"} {
		source, err := os.ReadFile(filepath.Join("fixture/list", name+".txt"))
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(destination, name), source, 0644); err != nil {
			return err
		}
	}
	return nil
}
