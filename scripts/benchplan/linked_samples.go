package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/benchlayout"
)

// Only these in-memory runs have all their fixtures in the executable.
// Recheck each root and its fixtures when their input sources change.
// File, network and service workloads must still be measured independently.
var inMemoryRoots = map[string][]string{
	"pkg/ast": {"BenchmarkCloneFiles"},
	// The seven environment-dependent semantic baselines stay in the plan.
	"pkg/semantic": {
		"BenchmarkAnalyze", "BenchmarkAnalyzeAsyncBoundary", "BenchmarkAnalyzeBulkSetterUniqueness",
		"BenchmarkAnalyzeCRUDAuthRoutes", "BenchmarkAnalyzeCheckedArithmetic",
		"BenchmarkAnalyzeCompoundInferredAPIs", "BenchmarkAnalyzeCreateMany", "BenchmarkAnalyzeDemoFile",
		"BenchmarkAnalyzeEncryptionDeclarations", "BenchmarkAnalyzeErrorGuards",
		"BenchmarkAnalyzeFloatDeclarationRange", "BenchmarkAnalyzeFloatLiteralRange",
		"BenchmarkAnalyzeGenericParameterScopes", "BenchmarkAnalyzeImplicitRelations",
		"BenchmarkAnalyzeImplicitRoleRelations", "BenchmarkAnalyzeIntegralLiterals", "BenchmarkAnalyzeLargeFile",
		"BenchmarkAnalyzeLengthMembers", "BenchmarkAnalyzeLoadPrimaryKeys",
		"BenchmarkAnalyzeLocalChannelBoundaries", "BenchmarkAnalyzeMutationSetters",
		"BenchmarkAnalyzeNativeResultShapes", "BenchmarkAnalyzeParameterizedScope",
		"BenchmarkAnalyzePredicateScope", "BenchmarkAnalyzeQueryValueScopes", "BenchmarkAnalyzeQueryWindows",
		"BenchmarkAnalyzeSameNameCalls", "BenchmarkAnalyzeScopeSubjects", "BenchmarkAnalyzeScopedQueries",
		"BenchmarkAnalyzeSealedPayloadFlow", "BenchmarkAnalyzeSealedPayloads",
		"BenchmarkAnalyzeSealedReachability", "BenchmarkAnalyzeServiceNameBoundary",
		"BenchmarkAnalyzeSoftDeleteModels", "BenchmarkAnalyzeStorageAndListenerContracts",
		"BenchmarkAnalyzeTransactionQueryBuilders", "BenchmarkAnalyzeTypeNameCalls",
		"BenchmarkAnalyzeWhereMembership", "BenchmarkCacheEffectAnalysis", benchlayout.SemanticEventEmitsBenchmark,
		"BenchmarkCommonGlobalAnalysis", "BenchmarkDeclaredFieldUniqueness", "BenchmarkEditDistance",
		"BenchmarkEnumSealedDeclarationControl", "BenchmarkErrorDeclarationValidation",
		benchlayout.SemanticEventSnapshotBenchmark, "BenchmarkFieldDefaultValidation",
		"BenchmarkFieldHelperContext", "BenchmarkFindClosestString", "BenchmarkFloatLiteralRange",
		"BenchmarkGenericCompilationView", benchlayout.SemanticIdentityFieldLookupBenchmark,
		"BenchmarkIntegralLiteralType", "BenchmarkNativeModelListWarning", "BenchmarkReachableEventEmits",
		"BenchmarkRejectedTypeDeclarations", benchlayout.SemanticScopeLookupBenchmark,
		benchlayout.SemanticScopeLookupReadOnlyBenchmark, "BenchmarkStringCallAnalysis",
	},
	"pkg/lux/schema": {
		"BenchmarkAsModelCopy", "BenchmarkColumnarJSONCapacity", "BenchmarkColumnarJSONCapacityRawControl",
		"BenchmarkComputedSourceRegistration", "BenchmarkJSONCompletionCheck", "BenchmarkNestedJSONBoundary",
		"BenchmarkPreparedLookup", "BenchmarkPreparedNestedJSON", "BenchmarkRawJSONValidation",
		"BenchmarkSchemaDepthErrors", "BenchmarkSchemaDepthInput", "BenchmarkSchemaDepthOutput",
		"BenchmarkSchemaErrorConsumption", "BenchmarkSchemaLateErrors", "BenchmarkSchemaProjection",
		"BenchmarkSchemaRegistration", "BenchmarkSelectionDependencies", "BenchmarkStructuredJSONInput",
		"BenchmarkTypeRegistration", "BenchmarkViaSelectionDependencies",
	},
	"pkg/lux/api": {
		benchlayout.APIStaticValueParams, benchlayout.APIStaticParamSlotBenchmark,
		benchlayout.APIBinaryParamLookupBenchmark, benchlayout.APIJSONQuoteCandidateBenchmark,
		benchlayout.APIJSONListMetadataBenchmark, "BenchmarkBinaryListPayload",
		"BenchmarkCanonicalJSONStructured", "BenchmarkCanonicalJSONTyped", "BenchmarkCanonicalJSONBytes",
		"BenchmarkCanonicalJSONFloat", "BenchmarkCanonicalJSONValue", "BenchmarkCanonicalJSONInteger",
	},
	"pkg/lux/rpc":         {benchlayout.RPCPreparedFrameBenchmark, benchlayout.RPCFrameReuseBenchmark},
	"pkg/lux/luvia":       {benchlayout.LuviaMergeDestinationBenchmark, benchlayout.LuviaResolvedFieldsBenchmark, benchlayout.LuviaLatencyPercentilesBenchmark},
	"pkg/lux/h2transport": {benchlayout.H2TaskDeadlineReplacementBenchmark, benchlayout.H2ReserveDataBenchmark},
}

var goInput = regexp.MustCompile(`^pkg/([a-zA-Z0-9_-]+/)*[a-zA-Z0-9_-]+\.go$`)

// The nested modules' sums are build inputs, not runtime data for these roots.
// Keep the original plan for fixture, tool, environment and module graph edits.
func eligiblePackages(changes []byte) map[string]bool {
	modified := map[string]bool{}
	for _, name := range strings.Split(strings.TrimSuffix(string(changes), "\n"), "\n") {
		switch name {
		case "cmd/luxo/go.sum", "pkg/lux/pg/go.sum", "pkg/lux/cache/redis/go.sum", "pkg/lux/nats/go.sum", "pkg/lux/storage/s3/go.sum":
			continue
		}
		if !goInput.MatchString(name) {
			return nil
		}
		modified[filepath.Dir(name)] = true
	}
	allowed := map[string]bool{}
	for pkg := range inMemoryRoots {
		allowed[pkg] = !modified[pkg]
	}
	return allowed
}

type imageReader func(string) (string, bool)

// Both test programs have just completed discovery. Compare stock content,
// including layout and debug data. Unreadable programs stay in the plan.
func linkedImageDigest(path string) (string, bool) {
	if os.Getenv("LD_LIBRARY_PATH") != "" || os.Getenv("LD_PRELOAD") != "" || os.Getenv("LD_AUDIT") != "" {
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 128<<20 {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) != info.Size() {
		return "", false
	}
	return stockImageDigest(data)
}

func equalProfileDigest(bin string, key benchmarkProfile, digest imageReader) string {
	stem := strings.ReplaceAll(key.pkg, "/", "-")
	if key.profile != benchlayout.DefaultProfile {
		stem += "-" + key.profile
	}
	a, ok := digest(filepath.Join(bin, "base", stem+".test"))
	if !ok {
		return ""
	}
	b, ok := digest(filepath.Join(bin, "head", stem+".test"))
	if !ok || a != b {
		return ""
	}
	return a
}

// Both inventories have already run. Omit repeated timing only for identical
// paired leaves in the actual linked profile, never by dependency name alone.
func reduceLinkedSamples(groups []benchGroup, inventoryDir string, digest imageReader) ([]benchGroup, error) {
	dir := filepath.Dir(inventoryDir)
	changes, err := os.ReadFile(filepath.Join(dir, "changed-files.txt"))
	if err != nil {
		return groups, nil
	}
	eligible := eligiblePackages(changes)
	cache := map[benchmarkProfile]string{}
	keep := make([]benchGroup, 0, len(groups))
	var proof []string
	for _, g := range groups {
		if !eligible[g.Package] || !g.Common || !slices.Equal(g.BaseNames, g.HeadNames) || !slices.Contains(inMemoryRoots[g.Package], g.Name) {
			keep = append(keep, g)
			continue
		}
		key := profileFor(g.Package, g.Name)
		hash, seen := cache[key]
		if !seen {
			hash = equalProfileDigest(filepath.Join(dir, "bin"), key, digest)
			cache[key] = hash
		}
		if hash == "" {
			keep = append(keep, g)
			continue
		}
		proof = append(proof, fmt.Sprintf("%s\t%s\t%s\t%d\t%s\n", g.Package, key.profile, g.Name, g.Base, hash))
	}
	if len(proof) == 0 || !slices.ContainsFunc(keep, func(g benchGroup) bool { return g.Common }) {
		return groups, nil
	}
	slices.Sort(proof)
	if err := os.WriteFile(filepath.Join(inventoryDir, "pr-identical.tsv"), []byte(strings.Join(proof, "")), 0644); err != nil {
		return nil, err
	}
	return keep, nil
}
