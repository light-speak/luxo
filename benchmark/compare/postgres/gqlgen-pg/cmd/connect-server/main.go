package main

import (
	"context"
	"log"
	"os"

	"connectrpc.com/connect"
	"luxo-benchmark-contract/serve"
	gqlfixture "luxo-benchmark-gqlgen"
	"luxo-benchmark-gqlgen/connectposts"
	"luxo-benchmark-gqlgen/connectposts/connectpostsconnect"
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
	_, handler := connectpostsconnect.NewPostsServiceHandler(connectposts.NewService(store),
		connect.WithCompressMinBytes(1<<30))
	return serve.Run(config, handler)
}
