// generate builds the benchmark's actual Luxo handlers, never a hand-written substitute.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"luxo-benchmark/internal/fixturegen"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/rpc"
)

func main() {
	source := flag.String("source", "fixture/echo.luxo", "Luxo source")
	destination := flag.String("out", "internal/generated", "Generated output directory")
	packageName := flag.String("package", "generated", "Generated package")
	flag.Parse()
	if err := generateFile(*source, *destination, *packageName, rpc.ProtocolVersion); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generateFile(source, destination, packageName string, protocol uint32) error {
	lock, err := lockfile.Load(filepath.Join(destination, "luxo.lock"))
	if err != nil {
		return err
	}
	generated, err := fixturegen.Compile(source, packageName, lock)
	if err != nil {
		return err
	}
	if packageName == "generated" && lock.APIs["echo"] != nil {
		bindings, err := echoRPCBindings(protocol)
		if err != nil {
			return err
		}
		generated.Files["echo_rpc.gen.go"] = bindings
	}
	if err = os.MkdirAll(destination, 0755); err != nil {
		return err
	}
	for name, data := range generated.Files {
		if name != filepath.Base(name) {
			return fmt.Errorf("invalid generated path %q", name)
		}
		if err = os.WriteFile(filepath.Join(destination, name), data, 0644); err != nil {
			return err
		}
	}
	return lock.Save(filepath.Join(destination, "luxo.lock"))
}
