// sdk-schema exports the same generated schema used by the benchmark server.
package main

import (
	"fmt"
	"os"

	"github.com/light-speak/luxo/pkg/lux/schema"
	"luxo-benchmark/internal/generated"
)

func exportSchema() ([]byte, error) {
	s := schema.New()
	if err := generated.RegisterSchema(s); err != nil {
		return nil, err
	}
	if err := s.Prepare(); err != nil {
		return nil, err
	}
	return s.ToJSON()
}

func main() {
	data, err := exportSchema()
	if err == nil {
		_, err = os.Stdout.Write(data)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
