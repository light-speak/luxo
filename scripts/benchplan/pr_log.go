package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type prPlatform struct{ os, arch, cpu string }

type prRow struct {
	key   sampleKey
	value reading
	extra bool
}

type prMetrics struct {
	observed []reading
	extra    bool
}

const pairMarker = "# luxo-pair "

type prLog struct {
	keys    []sampleKey
	metrics map[sampleKey]*prMetrics
	rounds  [][]prRow
	lines   []string
}

func prSide(i int) string {
	if i == 0 {
		return "base"
	}
	return "head"
}

func readPRLog(dir string, side int, keys []sampleKey, platform *prPlatform) (*prLog, error) {
	data, err := os.ReadFile(filepath.Join(dir, "benchmark-raw-primary-"+prSide(side)+".txt"))
	if err != nil {
		return nil, err
	}
	var norm strings.Builder
	if err := normalize(bytes.NewReader(data), &norm); err != nil {
		return nil, err
	}
	log := &prLog{lines: strings.Split(norm.String(), "\n"), keys: keys, metrics: make(map[sampleKey]*prMetrics)}
	for _, k := range keys {
		log.metrics[k] = &prMetrics{}
	}
	if err := log.parse(platform); err != nil {
		return nil, err
	}
	return log, nil
}

func (l *prLog) parse(platform *prPlatform) error {
	var completion benchmarkCompletion
	var rows []prRow
	var observed prPlatform
	var pkg string
	for _, line := range l.lines {
		if err := completion.observe(line); err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(line, pairMarker):
			// One round can contain many package/profile runs, including PASS-only runs.
			n := len(l.rounds) + 1
			if line != pairMarker+strconv.Itoa(n) || completion.finish() != nil {
				return fmt.Errorf("invalid PR benchmark boundary for pair %d", n)
			}
			l.rounds = append(l.rounds, rows)
			rows = nil
			completion = benchmarkCompletion{}
		case strings.HasPrefix(line, "Unit ") || strings.HasPrefix(line, "Unit\t"):
			return errors.New("PR screening requires benchstat's default median estimator")
		case strings.HasPrefix(line, "goos: "):
			observed.os = line[6:]
		case strings.HasPrefix(line, "goarch: "):
			observed.arch = line[8:]
		case strings.HasPrefix(line, "cpu: "):
			observed.cpu = line[5:]
		case strings.HasPrefix(line, "pkg: "):
			pkg = strings.TrimPrefix(line, "pkg: github.com/light-speak/luxo/")
		case line == "PASS":
			observed = prPlatform{}
			pkg = ""
		case strings.HasPrefix(line, "Benchmark"):
			if observed.os == "" || observed.arch == "" || observed.cpu == "" {
				return errors.New("incomplete benchmark platform")
			}
			if *platform == (prPlatform{}) {
				*platform = observed
			}
			if *platform != observed {
				return errors.New("mixed PR benchmark platforms")
			}
			row, err := parsePRMeasurement(pkg, strings.Fields(line))
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
	}
	if len(rows) != 0 || completion.passed {
		return errors.New("missing final PR benchmark boundary")
	}
	return nil
}

// Input has already passed normalize's iteration, name and finite-value checks.
func parsePRMeasurement(pkg string, fields []string) (prRow, error) {
	r := prRow{key: sampleKey{pkg, fields[0]}}
	if err := requireStandardMetrics(fields); err != nil {
		return r, err
	}
	for i := 3; i < len(fields); i += 2 {
		v, _ := strconv.ParseFloat(fields[i-1], 64)
		switch fields[i] {
		case "ns/op":
			r.value[0] = v
		case "B/op":
			r.value[1] = v
		case "allocs/op":
			r.value[2] = v
		default:
			r.extra = true
		}
	}
	return r, nil
}

func (l *prLog) consume(n int, stopped map[sampleKey]bool) error {
	// Only paired leaves can retire, so each side loses the same number.
	count := len(l.keys) - len(stopped)
	if len(l.rounds) < n || len(l.rounds[n-1]) != count {
		return fmt.Errorf("unexpected PR measurement count in pair %d", n)
	}
	for _, row := range l.rounds[n-1] {
		m := l.metrics[row.key]
		if m == nil || stopped[row.key] || len(m.observed) != n-1 {
			return fmt.Errorf("unexpected or repeated PR measurement in pair %d: %+v", n, row.key)
		}
		m.observed = append(m.observed, row.value)
		m.extra = m.extra || row.extra
	}
	return nil
}

func (l *prLog) filter(stopped map[sampleKey]bool) []byte {
	var pkg string
	var kept bytes.Buffer
	for _, line := range l.lines {
		if strings.HasPrefix(line, "pkg: ") {
			pkg = strings.TrimPrefix(line, "pkg: github.com/light-speak/luxo/")
		}
		if strings.HasPrefix(line, "Benchmark") && stopped[sampleKey{pkg, strings.Fields(line)[0]}] {
			continue
		}
		if line != "" && !strings.HasPrefix(line, pairMarker) {
			kept.WriteString(line)
			kept.WriteByte('\n')
		}
	}
	return kept.Bytes()
}
