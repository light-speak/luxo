package main

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"luxo-benchmark-contract/serve"
	gqlfixture "luxo-benchmark-gqlgen"
	"os"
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
	cfg, err := pgxpool.ParseConfig(config.DSN)
	if err != nil {
		return err
	}
	cfg.MaxConns = int32(config.Pool)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err = pool.Ping(context.Background()); err != nil {
		return err
	}
	return serve.Run(config, gqlfixture.NewHandler(&gqlfixture.PGStore{Pool: pool}))
}
