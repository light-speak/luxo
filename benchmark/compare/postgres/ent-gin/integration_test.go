package main

import (
	"bench-ent/ent"
	"context"
	"entgo.io/ent/dialect"
	"github.com/gin-gonic/gin"
	"luxo-benchmark-contract/check"
	"os"
	"testing"
)

func TestPostgresContract(t *testing.T) {
	dsn := os.Getenv("BENCH_TEST_DSN")
	if dsn == "" {
		t.Skip("BENCH_TEST_DSN requires an independently seeded benchmark database")
	}
	gin.SetMode(gin.TestMode)
	driver, err := openDriver(dsn)
	if err != nil {
		t.Fatal(err)
	}
	driver.DB().SetMaxOpenConns(2)
	observation := new(check.Observation)
	client := ent.NewClient(ent.Driver(queryDriver{Driver: driver, observation: observation}))
	defer client.Close()
	check.Verify(t, check.Network(t, newRouter(client)), observation)
}

type queryDriver struct {
	dialect.Driver
	observation *check.Observation
}

func (d queryDriver) Query(ctx context.Context, query string, args, value any) error {
	d.observation.Query(query)
	return d.Driver.Query(ctx, query, args, value)
}
