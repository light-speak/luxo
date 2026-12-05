package report

import (
	"time"

	"luxo-benchmark/internal/environment"
	"luxo-benchmark/internal/load"
)

var Frameworks = []string{"luxo", "grpc", "rest", "connect"}

type Configuration struct {
	Image, Output             string
	Rounds, Size, Concurrency int
	Timeout                   time.Duration
}

type Manifest struct {
	Config            Configuration
	EnvironmentPolicy environment.Policy
}

type Status struct {
	Round     int
	Framework string
	Valid     bool
	Error     string
}

type Result struct {
	Framework, PayloadSHA256, Error string
	Size, Concurrency               int
	Valid                           bool
	Warmup, Measurement             load.Result
}

type Observation struct {
	Sample environment.Sample
	Ready  bool
	Reason string
}

type Distribution struct{ Min, Median, Max float64 }

type Row struct {
	Framework                string
	Rounds                   int
	RPS, P50Ns, P95Ns, P99Ns Distribution
}

type Summary struct {
	Complete bool
	Config   Configuration
	Rows     []Row
	Issues   []string
}
