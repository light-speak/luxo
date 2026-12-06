package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	contract "luxo-benchmark-contract"
	"luxo-benchmark/internal/load"
	"luxo-benchmark/internal/queryload"
)

type report struct {
	WarmupStarted, MeasurementStarted    time.Time
	Mode, Case, Protocol, ManifestSHA256 string
	Workers, RequestBytes, ResponseBytes int
	Warmup, Measurement                  load.Result
	Valid                                bool
	Error                                string
	PreflightResponse                    []byte `json:",omitempty"`
}

func main() {
	startFile := flag.String("start-file", "", "wait for coordinator")
	manifest := flag.String("cases", "", "semantically verified exchange manifest")
	name := flag.String("case", "stable page", "fixture case name")
	address := flag.String("address", "", "server HTTP origin")
	protocol := flag.String("protocol", "h2", "h1 or h2 (prior-knowledge h2c)")
	workers := flag.Int("concurrency", 8, "closed-loop workers")
	warmup := flag.Duration("warmup", 5*time.Second, "warmup duration")
	duration := flag.Duration("duration", 10*time.Second, "measurement duration")
	bindJSON := flag.Bool("bind-json-response", false, "bind byte-exact checks to verified JSON before warmup")
	flag.Parse()
	if err := load.WaitStart(context.Background(), *startFile); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	r, err := run(*manifest, *name, *address, *protocol, *workers, *warmup, *duration, *bindJSON)
	r.Valid = err == nil
	if err != nil {
		r.Error = err.Error()
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !r.Valid {
		os.Exit(1)
	}
}

func run(path, name, address, protocol string, workers int, warmup, duration time.Duration, bindJSON bool) (report, error) {
	r := report{Mode: "server/transport replay; preencoded body; byte-exact verification; no SDK decode, TLS or compression", Case: name, Protocol: protocol, Workers: workers}
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	r.ManifestSHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	exchange, err := selectExchange(raw, name)
	if err != nil {
		return r, err
	}
	r.RequestBytes, r.ResponseBytes = len(exchange.Request), len(exchange.Response)
	client, err := queryload.New(address, protocol, exchange, workers)
	if err != nil {
		return r, err
	}
	defer client.Close()
	if bindJSON {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		r.PreflightResponse, err = client.BindJSONResponse(ctx)
		cancel()
		if err != nil {
			return r, err
		}
		r.ResponseBytes = len(r.PreflightResponse)
	}
	r.WarmupStarted = time.Now()
	r.Warmup, err = load.Run(context.Background(), client.Call, exchange.Request, workers, warmup)
	if err != nil {
		return r, err
	}
	r.MeasurementStarted = time.Now()
	r.Measurement, err = load.Run(context.Background(), client.Call, exchange.Request, workers, duration)
	return r, err
}

func selectExchange(raw []byte, name string) (contract.Exchange, error) {
	var exchanges []contract.Exchange
	if err := json.Unmarshal(raw, &exchanges); err != nil {
		return contract.Exchange{}, err
	}
	var selected contract.Exchange
	found := false
	for _, exchange := range exchanges {
		if exchange.Name != name {
			continue
		}
		if found {
			return selected, fmt.Errorf("duplicate case %q", name)
		}
		selected, found = exchange, true
	}
	if !found {
		return selected, fmt.Errorf("missing case %q", name)
	}
	return selected, nil
}
