package main

import (
	"context"
	"log"
	"os"

	"luxo-benchmark-contract/serve"
	gqlfixture "luxo-benchmark-gqlgen"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	config, err := serve.Parse(os.Args[1:])
	if err != nil {
		return err
	}
	store, err := gqlfixture.OpenPGStore(context.Background(), config.DSN, config.Pool)
	if err != nil {
		return err
	}
	defer store.Pool.Close()
	return serve.Run(config, gqlfixture.NewHandler(store))
}
