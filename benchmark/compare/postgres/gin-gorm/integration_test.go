package main

import (
	"context"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"luxo-benchmark-contract/check"
	"os"
	"testing"
	"time"
)

func TestPostgresContract(t *testing.T) {
	dsn := os.Getenv("BENCH_TEST_DSN")
	if dsn == "" {
		t.Skip("BENCH_TEST_DSN requires an independently seeded benchmark database")
	}
	gin.SetMode(gin.TestMode)
	observation := new(check.Observation)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: queryLogger{Interface: logger.Discard, observation: observation}})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(2)
	check.Verify(t, check.Network(t, newRouter(db)), observation)
}

type queryLogger struct {
	logger.Interface
	observation *check.Observation
}

func (l queryLogger) Trace(_ context.Context, _ time.Time, query func() (string, int64), _ error) {
	sql, _ := query()
	l.observation.Query(sql)
}
