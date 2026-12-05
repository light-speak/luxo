package main

import (
	"math"
	"testing"
	"time"

	"luxo-benchmark/internal/environment"
)

func TestPairHostIdleFloor(t *testing.T) {
	c := config{TLS: true, BaselineFramework: "luxo-h2-prototype", CandidateFramework: "luxo-h2-prototype", Rounds: 2, Size: 4096, Concurrency: 8, Timeout: time.Minute}
	if c.environmentPolicy() != environment.DefaultPolicy() {
		t.Fatal("default paired environment policy changed")
	}
	c.MinHostIdle = 85
	if err := validatePaired(c); err != nil {
		t.Fatal(err)
	}
	if err := validatePairEnvironmentMode(c, "fixture-image", false); err != nil {
		t.Fatal(err)
	}
	if validatePairEnvironmentMode(c, "", false) == nil || validatePairEnvironmentMode(c, "fixture-image", true) == nil {
		t.Fatal("accepted a paired diagnostic option outside paired transport mode")
	}
	query := c
	query.QueryAssets = "fixture"
	if validatePairEnvironmentMode(query, "fixture-image", false) == nil {
		t.Fatal("accepted a paired diagnostic option in query mode")
	}
	policy := c.environmentPolicy()
	sample := environment.Sample{HostIdle: 84.99, DockerCPUs: 4, DockerPing: time.Millisecond, ThermalOK: true}
	if policy.MinHostIdle != 85 || sample.Reject(policy) != "host CPU busy or unavailable" {
		t.Fatal("requested host idle floor was not applied", policy)
	}
	sample.HostIdle = 85
	if reason := sample.Reject(policy); reason != "" {
		t.Fatal(reason)
	}
	for _, floor := range []float64{-1, 101, math.Inf(1), math.NaN()} {
		c.MinHostIdle = floor
		if err := validatePaired(c); err == nil {
			t.Fatalf("accepted invalid host idle floor %v", floor)
		}
	}
}

func TestPairRequestLogging(t *testing.T) {
	c := config{RequestLogs: "sampled", BaselineFramework: "luxo-h2-prototype", CandidateFramework: "luxo-h2-prototype", Rounds: 2, Size: 4096, Concurrency: 8, Timeout: time.Minute}
	if err := validatePaired(c); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*config){
		func(c *config) { c.RequestLogs = "bad" },
		func(c *config) { c.TLS = true },
		func(c *config) { c.BaselineFramework = "grpc" },
		func(c *config) { c.CandidateFramework = "luxo" },
	} {
		bad := c
		change(&bad)
		if err := validatePaired(bad); err == nil {
			t.Fatal("accepted incomparable logging run", bad)
		}
	}
}

func TestPairPrototypeTLS(t *testing.T) {
	c := config{TLS: true, BaselineFramework: "luxo-h2-prototype", CandidateFramework: "luxo-h2-prototype", Rounds: 2, Size: 4096, Concurrency: 8, Timeout: time.Minute}
	if err := validatePaired(c); err != nil {
		t.Fatal(err)
	}
}

func TestPairFramework(t *testing.T) {
	for _, candidate := range []string{"", "luxo", "luxo-buffered", "luxo-server-buffered", "luxo-client-buffered", "luxo-server-buffered-8k", "luxo-server-buffered-16k", "luxo-static-sized-h2single", "luxo-h2-engine", "luxo-rpc", "grpc", "luxo-h2-prototype"} {
		for side := range 2 {
			want := "luxo"
			if side == 1 && candidate != "" {
				want = candidate
			}
			got, err := pairFramework(candidate, side)
			if err != nil || got != want {
				t.Fatalf("%q side %d: %q, %v", candidate, side, got, err)
			}
		}
	}
	if _, err := pairFramework("invalid", 1); err == nil {
		t.Fatal("accepted unrelated candidate")
	}
}

func TestPairOrder(t *testing.T) {
	for round := range 4 {
		got := pairOrder(round)
		if got[0] != round%2 || got[1] != 1-round%2 {
			t.Fatalf("round %d: %v", round, got)
		}
	}
}

func TestPairStaticBuffered(t *testing.T) {
	kind := "luxo-static-sized-h2single-buffered-8k"
	got, err := pairFramework(kind, 1)
	if err != nil || got != kind {
		t.Fatalf("%q: %v", got, err)
	}
}

func TestPairGRPCTLS(t *testing.T) {
	for _, pair := range [][2]string{{"grpc", "luxo-h2-prototype"}, {"luxo-h2-prototype", "grpc"}} {
		c := config{TLS: true, BaselineFramework: pair[0], CandidateFramework: pair[1], Rounds: 2, Size: 4096, Concurrency: 8, Timeout: time.Minute}
		if err := validatePaired(c); err != nil {
			t.Fatalf("%v: %v", pair, err)
		}
	}
}

func TestPairTLSRejectsUnsupportedTransports(t *testing.T) {
	for _, kind := range []string{"luxo-rpc", "luxo-h2-engine", "luxo-sized"} {
		for side := range 2 {
			c := config{TLS: true, BaselineFramework: "grpc", CandidateFramework: "luxo", Rounds: 2, Size: 4096, Concurrency: 8, Timeout: time.Minute}
			if side == 0 {
				c.BaselineFramework = kind
			} else {
				c.CandidateFramework = kind
			}
			if err := validatePaired(c); err == nil {
				t.Fatalf("accepted %s on side %d", kind, side)
			}
		}
	}
}
