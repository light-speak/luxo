// list-codec runs the fixed generated codec matrix inside the benchmark image.
package main

import (
	"fmt"
	"os"
	"os/exec"
)

func arguments(args []string) ([]string, error) {
	if len(args) != 1 || (args[0] != "Luxo" && args[0] != "Proto") {
		return nil, fmt.Errorf("exactly one implementation (Luxo or Proto) required")
	}
	return []string{
		"^BenchmarkList$/fields=.*/value=.*/^" + args[0] + "(Read|Write)$",
		"^BenchmarkNarrow$/value=.*/^" + args[0] + "(Read|Write)$",
	}, nil
}
func run(args []string) error {
	patterns, err := arguments(args)
	if err != nil {
		return err
	}
	for _, pattern := range patterns {
		cmd := exec.Command("/codec.test", "-test.run=^$", "-test.bench="+pattern, "-test.benchmem", "-test.benchtime=500ms", "-test.cpu=2", "-test.count=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err = cmd.Run(); err != nil {
			return err
		}
	}
	return nil
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
