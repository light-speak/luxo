package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

func codecNames(implementation string) []string {
	var names []string
	for _, value := range []string{"0", "42", "9223372036854775807"} {
		for _, action := range []string{"Write", "Read"} {
			for _, fields := range []int{2, 64} {
				names = append(names, fmt.Sprintf("BenchmarkList/fields=%d/value=%s/%s%s", fields, value, implementation, action))
			}
			names = append(names, fmt.Sprintf("BenchmarkNarrow/value=%s/%s%s", value, implementation, action))
		}
	}
	return names
}
func validateCodecOutput(raw []byte, implementation string) error {
	remaining := make(map[string]bool)
	for _, name := range codecNames(implementation) {
		remaining[name+"-2"] = true
	}
	passes := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "PASS" {
			passes++
			continue
		}
		if !strings.HasPrefix(line, "Benchmark") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 8 || !remaining[parts[0]] || parts[3] != "ns/op" || parts[5] != "B/op" || parts[7] != "allocs/op" {
			return fmt.Errorf("unexpected codec benchmark: %s", line)
		}
		if err := validateCodecNumbers(parts); err != nil {
			return err
		}
		delete(remaining, parts[0])
	}
	if len(remaining) != 0 || passes != 2 {
		return fmt.Errorf("incomplete codec output: %d missing samples, %d passes", len(remaining), passes)
	}
	return nil
}
func validateCodecNumbers(parts []string) error {
	for _, index := range []int{1, 4, 6} {
		n, err := strconv.ParseUint(parts[index], 10, 64)
		if err != nil || (index == 1 && n == 0) {
			return fmt.Errorf("invalid codec count %q", parts[index])
		}
	}
	ns, err := strconv.ParseFloat(parts[2], 64)
	if err != nil || ns <= 0 || math.IsNaN(ns) || math.IsInf(ns, 0) {
		return fmt.Errorf("invalid codec duration %q", parts[2])
	}
	return nil
}
