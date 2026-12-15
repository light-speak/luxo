package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

type costKey struct {
	Package   string
	Benchmark string
}

type approvedCost struct {
	ID                  string             `json:"id"`
	BaseSHA             string             `json:"baseSHA"`
	Package             string             `json:"package"`
	Benchmark           string             `json:"benchmark"`
	Platform            string             `json:"platform,omitempty"`
	MaxBytes            int64              `json:"maxBytes"`
	MaxAllocs           int64              `json:"maxAllocs"`
	MaxNanoseconds      float64            `json:"maxNanoseconds,omitempty"`
	Reason              string             `json:"reason"`
	PlatformNanoseconds map[string]float64 `json:"platformNanoseconds,omitempty"`
}

type costPolicy struct {
	Version   int            `json:"version"`
	Approvals []approvedCost `json:"approvals"`
}

type gateOptions struct {
	confirmation         bool
	confirmationTargets  bool
	targetedConfirmation bool
	advisoryTiming       bool
	costs                map[costKey]approvedCost
}

func parseGateOptions(args []string) (gateOptions, []string, error) {
	var options gateOptions
	var path, base string
	flags := flag.NewFlagSet("benchgate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&options.confirmation, strings.TrimPrefix(confirmationFlag, "--"), false, "require a second sample group")
	flags.BoolVar(&options.confirmationTargets, strings.TrimPrefix(confirmationTargetsFlag, "--"), false, "list benchmark cases requiring confirmation")
	flags.BoolVar(&options.targetedConfirmation, strings.TrimPrefix(targetedConfirmationFlag, "--"), false, "validate confirmation of flagged benchmark cases and their fixture context")
	flags.BoolVar(&options.advisoryTiming, "advisory-timing", false, "report timing regressions and require confirmation for allocation regressions")
	flags.StringVar(&path, "approved-costs", "", "reviewed sample cost policy")
	flags.StringVar(&base, "base-sha", "", "exact benchmark baseline commit")
	if err := flags.Parse(args); err != nil {
		return options, nil, fmt.Errorf("%w: %v", usageError(), err)
	}
	if (options.confirmation && options.confirmationTargets) ||
		(options.targetedConfirmation && (options.confirmation || options.confirmationTargets)) {
		return options, nil, usageError()
	}
	if path == "" && base == "" {
		return options, flags.Args(), nil
	}
	if path == "" || !validCommitSHA(base) {
		return options, nil, errors.New("approved costs require a policy path and an exact 40-character baseline SHA")
	}
	costs, err := loadApprovedCosts(path, base)
	options.costs = costs
	return options, flags.Args(), err
}

func validCommitSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func loadApprovedCosts(path, base string) (map[costKey]approvedCost, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var policy costPolicy
	if err := decoder.Decode(&policy); err != nil {
		return nil, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("approved cost policy contains trailing content")
	}
	return policy.forBaseline(base)
}

func (policy costPolicy) forBaseline(base string) (map[costKey]approvedCost, error) {
	if policy.Version != 1 {
		return nil, fmt.Errorf("unsupported approved cost policy version %d", policy.Version)
	}
	costs := make(map[costKey]approvedCost)
	ids := make(map[string]bool)
	keys := make(map[string]bool)
	for _, cost := range policy.Approvals {
		if err := cost.validate(); err != nil {
			return nil, err
		}
		identity := cost.BaseSHA + "/" + cost.Package + "/" + cost.Benchmark
		if ids[cost.ID] || keys[identity] {
			return nil, fmt.Errorf("duplicate approved cost %q", cost.ID)
		}
		ids[cost.ID], keys[identity] = true, true
		if cost.BaseSHA == base {
			costs[costKey{cost.Package, cost.Benchmark}] = cost
		}
	}
	return costs, nil
}

func (cost approvedCost) validate() error {
	if strings.TrimSpace(cost.ID) == "" || strings.TrimSpace(cost.Reason) == "" || !validCommitSHA(cost.BaseSHA) {
		return errors.New("approved cost requires an ID, reason and exact baseline SHA")
	}
	if err := cost.validateSample(); err != nil {
		return err
	}
	if cost.MaxBytes < 0 || cost.MaxAllocs < 0 || cost.MaxBytes == 0 && cost.MaxAllocs == 0 && cost.MaxNanoseconds == 0 && len(cost.PlatformNanoseconds) == 0 {
		return errors.New("approved cost requires nonnegative allocation limits and at least one positive limit")
	}
	if math.IsNaN(cost.MaxNanoseconds) || math.IsInf(cost.MaxNanoseconds, 0) || cost.MaxNanoseconds < 0 || cost.MaxNanoseconds > 0 && !cost.permitsTimeBudget() {
		return errors.New("time approval requires a finite nonnegative limit and an exact reviewed sample")
	}
	return cost.validatePlatformBudgets()
}

func (cost approvedCost) validateSample() error {
	switch cost.Package {
	case "github.com/light-speak/luxo/pkg/semantic", "github.com/light-speak/luxo/pkg/codegen":
	case "github.com/light-speak/luxo/pkg/lux/pg":
		if cost.Benchmark != "TransactionRollbackBoundary/savepoint-with-outer-commit-2" || cost.Platform != "linux/amd64" {
			return fmt.Errorf("PostgreSQL approval requires the reviewed Linux amd64 nested rollback sample, got %q on %q", cost.Benchmark, cost.Platform)
		}
	case "github.com/light-speak/luxo/pkg/lockfile":
		if cost.Benchmark != "Update-2" && cost.Benchmark != "SaveLoad-2" {
			return fmt.Errorf("lockfile approval requires a reviewed sample, got %q", cost.Benchmark)
		}
	case "github.com/light-speak/luxo/pkg/lux/auth":
		if cost.Benchmark != "VerifyUncached-2" {
			return fmt.Errorf("runtime approval is limited to the reviewed VerifyUncached-2 sample, got %q", cost.Benchmark)
		}
	case "github.com/light-speak/luxo/pkg/lux/luvia", "github.com/light-speak/luxo/pkg/lux/api", "github.com/light-speak/luxo/pkg/lux/codec", "github.com/light-speak/luxo/pkg/lux/event":
		if !cost.permitsRuntimeTimeBudget() && !cost.permitsGatewayStartupBytes() {
			return fmt.Errorf("runtime approval requires an exact reviewed sample, got %q", cost.Benchmark)
		}
	default:
		return fmt.Errorf("approved costs cannot exempt unreviewed package %q", cost.Package)
	}
	if cost.Benchmark == "" || strings.ContainsAny(cost.Benchmark, "*?[] \t\r\n") {
		return errors.New("approved cost requires an exact benchmark name, without wildcards")
	}
	return nil
}

// Limit the listener's drain state to the measured startup allocation.
// This grant cannot authorize additional allocations or a time budget.
func (cost approvedCost) permitsGatewayStartupBytes() bool {
	return cost.Package == "github.com/light-speak/luxo/pkg/lux/luvia" &&
		cost.Benchmark == "GatewayStandardStartStop-2" &&
		cost.Platform == "linux/amd64" && cost.MaxBytes == 32 && cost.MaxAllocs == 0
}

func (cost approvedCost) permitsTimeBudget() bool {
	switch cost.Package {
	case "github.com/light-speak/luxo/pkg/codegen":
		return cost.Benchmark == "Generate-2" || cost.Benchmark == "GenerateModelFile-2"
	case "github.com/light-speak/luxo/pkg/semantic":
		return cost.Benchmark == "Analyze-2"
	case "github.com/light-speak/luxo/pkg/lockfile":
		return cost.Benchmark == "Update-2"
	default:
		return cost.permitsRuntimeTimeBudget()
	}
}

func (cost approvedCost) permitsRuntimeTimeBudget() bool {
	if cost.Package == "github.com/light-speak/luxo/pkg/lux/luvia" {
		return cost.Benchmark == "MetricsCollectorRecord-2"
	}
	if cost.Package == "github.com/light-speak/luxo/pkg/lux/event" {
		return cost.Benchmark == "ChanBusEmit-2"
	}
	if cost.Package == "github.com/light-speak/luxo/pkg/lux/api" {
		return cost.Benchmark == "ParseBinaryRequestPaginatedDefaults-2"
	}
	if cost.Package != "github.com/light-speak/luxo/pkg/lux/codec" {
		return false
	}
	switch cost.Benchmark {
	case "ReadStringVsArena/Arena-2", "ReadStringVsArena/NoArena-2",
		"ColumnarStringArena-2", "ColumnarStringNoArena-2", "RowWrite10-2", "EncodeEvent-2", "DecodeEvent-2":
		return true
	default:
		return false
	}
}

// An approval applies only after both complete sample groups have been compared.
func applyApprovedCosts(result *evaluation, primary, confirmation evaluation, costs map[costKey]approvedCost, output io.Writer) error {
	remaining := result.Regressions[:0]
	for _, item := range result.Regressions {
		cost, exists := costs[costKey{item.Key.Package, item.Key.Benchmark}]
		cost = cost.forPlatform(primary.platform())
		platformMatches := cost.Platform == "" || cost.Platform == primary.platform() && cost.Platform == confirmation.platform()
		if !exists || !platformMatches || item.Key.Unit == "sec/op" && cost.MaxNanoseconds == 0 {
			remaining = append(remaining, item)
			continue
		}
		failure, err := cost.budgetFailure(primary, confirmation)
		if err != nil {
			return err
		}
		if failure != "" {
			item.Description += fmt.Sprintf("; sample approval blocked by %s; approved limits: %s (%s)", failure, cost.limits(), cost.ID)
			remaining = append(remaining, item)
			continue
		}
		label := "allocation"
		if item.Key.Unit == "sec/op" {
			label = "time"
		}
		if _, err := fmt.Fprintf(output, "approved %s cost: %s; %s; limits %s; baseline %s; %s\n", label, cost.ID, item.Description, cost.limits(), cost.BaseSHA, cost.Reason); err != nil {
			return err
		}
	}
	result.Regressions = remaining
	return nil
}

func (cost approvedCost) limits() string {
	text := fmt.Sprintf("+%d B/op, +%d allocs/op", cost.MaxBytes, cost.MaxAllocs)
	if cost.MaxNanoseconds > 0 {
		text += fmt.Sprintf(", +%g ns/op", cost.MaxNanoseconds)
	}
	return text
}

func (cost approvedCost) accepts(groups ...evaluation) (bool, error) {
	failure, err := cost.budgetFailure(groups...)
	return err == nil && failure == "", err
}

func (cost approvedCost) budgetFailure(groups ...evaluation) (string, error) {
	for index, group := range groups {
		if cost.MaxNanoseconds > 0 {
			values, exists := group.Measurements[comparisonKey{cost.Package, cost.Benchmark, "sec/op"}]
			if !exists {
				return "", fmt.Errorf("approved cost %q requires sec/op measurements", cost.ID)
			}
			// Unit conversion and addition can differ by one floating-point representation step.
			// This is not a percentage tolerance or an extra nanosecond budget.
			ceiling := math.Nextafter(values.Base+cost.MaxNanoseconds/1e9, math.Inf(1))
			if values.Head > ceiling {
				return fmt.Sprintf("group %d sec/op delta=%g ns exceeds %g ns", index+1, (values.Head-values.Base)*1e9, cost.MaxNanoseconds), nil
			}
		}
		for _, limit := range []struct {
			unit    string
			maximum int64
		}{{"B/op", cost.MaxBytes}, {"allocs/op", cost.MaxAllocs}} {
			key := comparisonKey{cost.Package, cost.Benchmark, limit.unit}
			values, exists := group.Measurements[key]
			if !exists {
				return "", fmt.Errorf("approved cost %q requires both B/op and allocs/op measurements", cost.ID)
			}
			if values.Head-values.Base > float64(limit.maximum) {
				return fmt.Sprintf("group %d %s delta=%g exceeds %d", index+1, limit.unit, values.Head-values.Base, limit.maximum), nil
			}
		}
	}
	return "", nil
}

// Platform overrides are selected from benchmark evidence, never the gate host.
func (cost approvedCost) forPlatform(platform string) approvedCost {
	if limit, ok := cost.PlatformNanoseconds[platform]; ok {
		cost.MaxNanoseconds = limit
	}
	return cost
}

func (cost approvedCost) validatePlatformBudgets() error {
	if cost.Platform != "" && cost.Platform != "linux/amd64" {
		return fmt.Errorf("invalid or unreviewed approval platform %q", cost.Platform)
	}
	for platform, limit := range cost.PlatformNanoseconds {
		// Only this platform has a separately reviewed budget so far.
		if platform != "linux/amd64" || math.IsNaN(limit) || math.IsInf(limit, 0) || limit <= 0 || !cost.permitsTimeBudget() {
			return fmt.Errorf("invalid or unreviewed platform time budget %q", platform)
		}
	}
	return nil
}
