package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"

	"github.com/light-speak/luxo/internal/benchlayout"
)

const (
	staticValueFixtureName     = "request_value_bench_test.go"
	staticValueSourceSHA       = "2ea96ad21f5f589de2c05897c969c1e6c7d21a854654f84b3d27b5a9b337406b"
	staticValueProjectionSHA   = "e18ce1b22bd7037e8d987cd61f82310f52c9fa583e85b04752c5bea3c67486c3"
	staticRequestFixtureName   = "request_value_test.go"
	staticRequestSourceSHA     = "f083ebc56e1533c19409b3e8794b2c4318012cc586174f932b69680dad2b4ae5"
	staticRequestProjectionSHA = "5e977cca9dd55aff5c1c5a02a6a862c5b6c8ac21d275dd055c23cd893394f769"
	staticLegacyFixtureName    = "request_legacy_reference_test.go"
	staticLegacyFixtureSHA     = "7b9c4f7403501466b38d166e0c52b986c214a0c6e1ee3b26c6efe7a49d6251e5"
	staticLegacyLookupSHA      = "4fd8f45179c83eab3733354a6ca96c843c8583c2eba86fc3f8ef236adc965fea"

	staticParamSlotProjectionSHA = "21c8c795c292baf7ef5447f4db33fb9d2df71e0732e7256b13b8560a29463320"
	staticParamSlotReferenceName = "request_value_reference_test.go"
	staticParamSlotReferenceSHA  = "4ef82704e6ff1bc55e7ceae464a6ba91ab7af2c238dcb6ca9e670fac1475a027"

	rpcFrameReuseProjectionSHA = "c7407c7b91bd9a0f352f7059b64df3a97274f4904563c12f7fde6a3e9a683ad5"

	pgDurationFixtureName   = "duration_bind_bench_test.go"
	pgDurationSourceSHA     = "7031d417acd72838433daa1d1d19dcd920e602af5a84153521516e54b3fbb810"
	pgDurationProjectionSHA = "549c6791300094dbf71c0c220bbd6a1bd86b6d0c1e7c7b7da97b90506ae2b322"

	pgDatabaseBindingProjectionSHA   = "8969f64e7d5a80f06b7bb2ab9f7900465de7e3ebcc3f09fd23a3996aad4ba862"
	pgSQLTraceFixtureName            = "trace_test.go"
	pgSQLTraceSourceSHA              = "c206a27d13c38ef936cba5c4303f60a7e7423006c18901629ca36da1795e7db2"
	pgSQLTraceProjectionSHA          = "d98430ae89a21da392e789cd682dfed19282c8f046b0e6abc8ba6e1b37bdcc3a"
	pgBoundQueryProjectionSHA        = "1a5c6700c1d3cf66b652ba4e747ddfb413bb6b6307f375758de264158799b9c3"
	pgBoundQueryMethodsName          = "query_methods_test.go"
	pgBoundQueryMethodsSourceSHA     = "40a0dc2975eccbe13111fca721e7443ae055be7de0221cc1ca3738c81eb4eee0"
	pgBoundQueryMethodsNoMutationSHA = "238a2d583d2b4d58b8065dceb209672e084ffaef704699a86adfa034cbe06710"
	pgBoundQueryMethodsProjectionSHA = "f52b588587f1b7ac49d8c825fc678d099384fd2025455972c8969963e137d175"
	pgUniqueAssignmentsFixtureName   = "query_methods_bench_test.go"
	pgUniqueAssignmentsSourceSHA     = "6349849dc666666600b4ea427f13856a6fea3250f0c2a7b611e1177ffe14fa4d"
	pgUniqueAssignmentsProjectionSHA = "529fc6ef0e47dd9c3251840ad286187bf9986d4b65055c9c13440f6534c91fce"

	apiStreamSourceReleaseFilename      = "stream_prepare_bench_test.go"
	apiStreamSourceReleaseSourceSHA     = "71d073fb21f01aa5ca1050846b66cab1ea7df608f83f3cda5cbd9f268d47297c"
	apiStreamSourceReleaseProjectionSHA = "cee24dfcfa86a19886246a63abe792d49a781778e0808002f0354d804911eb62"

	apiWSEnvelopeTextFixture            = "request_text_bench_test.go"
	apiWSEnvelopeTextSourceSHA          = "2ed059dc8ac149f4666b7e5a9323b258b360c69d1bec266554bd56706c3c62cd"
	apiWSEnvelopeTextProjectionSHA      = "599f41f20e340eb36a0f4809eb5dcce31bcd802cc2567a6946a819c9cac85852"
	apiWSEnvelopeBenchmarkFixture       = "request_unicode_bench_test.go"
	apiWSEnvelopeBenchmarkSourceSHA     = "19e7c0283fa89c679533f893b688eaacb345fd9bf01409017b15753759f7ddc4"
	apiWSEnvelopeBenchmarkProjectionSHA = "97df96fc9a10dc2b587318378e4fdd2d64c2718caa3648e0199eeb82a1af4cf8"
	apiWSEnvelopeReferenceFixture       = "request_unicode_reference_test.go"
	apiWSEnvelopeReferenceSourceSHA     = "1083df3cc04de3b7d37382f4ea9577616da8bd101d0d286892069f680da730eb"
	apiWSEnvelopeReferenceProjectionSHA = "2509aea04aec808f1dde1fd7cc36b514d1dce939753ecb0f532d173acca8cb72"

	semanticAnalyzerFixture                  = "analyzer_bench_test.go"
	semanticAnalyzerSourceSHA                = "ee8320cdca18a8700a37b504b8ee2f3ff05624c8e25a6ef35fe9ea8d4bad2a51"
	semanticAnalyzerSyntaxSHA                = "c73ef2d2dee92a153bc97fb4b057d1c5bd853d82e2b3fe5026a5cbf9fbc853d8"
	semanticEventEmitsProjectionSHA          = "3af6a58e64585f264d9ee4dfe3dde3eb0da738a26e6f4eaf3e62b0f762464c50"
	semanticIdentityFieldLookupProjectionSHA = "3296dba49d96e77441508efa15c0bf81a40ccfbb00ab956626ff1187f1e2b032"

	compactBenchmarkFingerprint = "\n" + benchlayout.APIStaticValueParamsProfile + "-overlay-v1 " +
		staticValueFixtureName + "=" + staticValueProjectionSHA + " " + staticValueSourceSHA + " " +
		staticRequestFixtureName + "=" + staticRequestProjectionSHA + " " + staticRequestSourceSHA + " " +
		staticLegacyFixtureName + "=" + staticLegacyFixtureSHA + " " +
		staticLegacyFixtureName + "=" + staticLegacyLookupSHA +
		"\n" + benchlayout.APIStaticParamSlotProfile + "-overlay-v1 " +
		staticValueFixtureName + "=" + staticParamSlotProjectionSHA + " " + staticValueSourceSHA + " " +
		staticParamSlotReferenceName + "=" + staticParamSlotReferenceSHA +
		"\n" + benchlayout.RPCFrameReuseProfile + "-overlay-v1 " +
		rpcPreparedFrameFilename + "=" + rpcFrameReuseProjectionSHA + " " + rpcPreparedFrameSourceSHA +
		"\n" + benchlayout.PGDurationWriteRejectProfile + "-overlay-v1 " +
		pgDurationFixtureName + "=" + pgDurationProjectionSHA + " " + pgDurationSourceSHA +
		"\n" + benchlayout.APIStreamSourceReleaseProfile + "-overlay-v1 " +
		apiStreamSourceReleaseFilename + "=" + apiStreamSourceReleaseProjectionSHA + " " + apiStreamSourceReleaseSourceSHA +
		"\n" + benchlayout.PGDatabaseBindingProfile + "-overlay-v1 " +
		pgDurationFixtureName + "=" + pgDatabaseBindingProjectionSHA + " " + pgDurationSourceSHA +
		"\n" + benchlayout.PGBoundQueryProfile + "-overlay-v1 " +
		pgDurationFixtureName + "=" + pgBoundQueryProjectionSHA + " " + pgDurationSourceSHA + " " +
		pgBoundQueryMethodsName + "=" + pgBoundQueryMethodsProjectionSHA + " " + pgBoundQueryMethodsSourceSHA + " " + pgBoundQueryMethodsNoMutationSHA +
		"\n" + benchlayout.PGUniqueAssignmentsProfile + "-overlay-v1 " +
		pgUniqueAssignmentsFixtureName + "=" + pgUniqueAssignmentsProjectionSHA + " " + pgUniqueAssignmentsSourceSHA +
		"\n" + benchlayout.PGSQLTraceProfile + "-overlay-v1 " +
		pgSQLTraceFixtureName + "=" + pgSQLTraceProjectionSHA + " " + pgSQLTraceSourceSHA +
		"\n" + benchlayout.APIWebSocketJSONEnvelopeProfile + "-overlay-v1 " +
		apiWSEnvelopeTextFixture + "=" + apiWSEnvelopeTextProjectionSHA + " " + apiWSEnvelopeTextSourceSHA + " " +
		apiWSEnvelopeBenchmarkFixture + "=" + apiWSEnvelopeBenchmarkProjectionSHA + " " + apiWSEnvelopeBenchmarkSourceSHA + " " +
		apiWSEnvelopeReferenceFixture + "=" + apiWSEnvelopeReferenceProjectionSHA + " " + apiWSEnvelopeReferenceSourceSHA +
		"\n" + benchlayout.SemanticIdentityFieldLookupProfile + "-overlay-v1 " +
		semanticAnalyzerFixture + "=" + semanticIdentityFieldLookupProjectionSHA + " " + semanticAnalyzerSourceSHA + " " + semanticAnalyzerSyntaxSHA +
		"\n" + benchlayout.SemanticEventEmitsProfile + "-overlay-v1 " +
		semanticAnalyzerFixture + "=" + semanticEventEmitsProjectionSHA + " " + semanticAnalyzerSourceSHA + " " + semanticAnalyzerSyntaxSHA
)

var compactBenchmarkFixtures = map[string][]pairedBenchmarkFixture{
	benchlayout.APIStaticValueParamsProfile: {
		{name: staticValueFixtureName, sourceSHA: staticValueSourceSHA, projectionSHA: staticValueProjectionSHA,
			functions: []string{benchlayout.APIStaticValueParams, "benchmarkStaticList", "benchmarkStaticValue"}},
		{name: staticRequestFixtureName, sourceSHA: staticRequestSourceSHA, projectionSHA: staticRequestProjectionSHA,
			imports: []string{`"encoding/json"`}, functions: []string{"staticValueRequest"}},
		// The typed request stores its legacy lookup with the frozen reader.
		{name: staticLegacyFixtureName, sourceSHA: staticLegacyFixtureSHA,
			alternateSourceSHAs: []string{staticLegacyLookupSHA}, wholeSource: true},
	},
	benchlayout.APIStaticParamSlotProfile: {
		// Preserve both slot setters and the original benchmark source positions.
		{name: staticValueFixtureName, sourceSHA: staticValueSourceSHA, projectionSHA: staticParamSlotProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 3}, {7, 7}, {12, 12}, {14, 31}}},
		{name: staticParamSlotReferenceName, sourceSHA: staticParamSlotReferenceSHA, projectionSHA: staticParamSlotReferenceSHA},
	},
	benchlayout.RPCFrameReuseProfile: {
		{name: rpcPreparedFrameFilename, sourceSHA: rpcPreparedFrameSourceSHA, projectionSHA: rpcFrameReuseProjectionSHA,
			functions: []string{"prepareReusedFrameCandidate", benchlayout.RPCFrameReuseBenchmark}},
	},
	benchlayout.PGDurationWriteRejectProfile: {
		{name: pgDurationFixtureName, sourceSHA: pgDurationSourceSHA, projectionSHA: pgDurationProjectionSHA,
			imports:   []string{`"errors"`, `"testing"`, `"time"`, `"github.com/shopspring/decimal"`},
			functions: []string{benchlayout.PGDurationWriteReject}},
	},
	benchlayout.APIWebSocketJSONEnvelopeProfile: {
		// Keep the same envelope fixtures and parser calls while removing unrelated benchmark roots.
		{name: apiWSEnvelopeTextFixture, sourceSHA: apiWSEnvelopeTextSourceSHA, projectionSHA: apiWSEnvelopeTextProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 3}, {6, 6}, {9, 9}, {11, 19}}},
		{name: apiWSEnvelopeBenchmarkFixture, sourceSHA: apiWSEnvelopeBenchmarkSourceSHA, projectionSHA: apiWSEnvelopeBenchmarkProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 5}, {9, 9}, {11, 12}, {14, 21}, {49, 82}}},
		{name: apiWSEnvelopeReferenceFixture, sourceSHA: apiWSEnvelopeReferenceSourceSHA, projectionSHA: apiWSEnvelopeReferenceProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 4}, {7, 8}, {38, 103}}},
	},
	benchlayout.APIStreamSourceReleaseProfile: {
		{name: apiStreamSourceReleaseFilename, sourceSHA: apiStreamSourceReleaseSourceSHA, projectionSHA: apiStreamSourceReleaseProjectionSHA,
			imports: []string{`"fmt"`, `"testing"`}, functions: []string{benchlayout.APIStreamSourceReleaseBenchmark}},
	},
	benchlayout.PGDatabaseBindingProfile: {
		{name: pgDurationFixtureName, sourceSHA: pgDurationSourceSHA, projectionSHA: pgDatabaseBindingProjectionSHA,
			imports:   []string{`"testing"`, `"time"`, `"github.com/jackc/pgx/v5"`, `"github.com/shopspring/decimal"`},
			functions: []string{"durationBindingSamples", benchlayout.PGDatabaseBindingBenchmark},
			variables: []string{"durationBindingSink"}},
	},
	benchlayout.PGBoundQueryProfile: {
		// Keep the native-verified benchmark and connection fixture at their original offsets.
		{name: pgDurationFixtureName, sourceSHA: pgDurationSourceSHA, projectionSHA: pgBoundQueryProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 3}, {5, 6}, {8, 10}, {14, 33}, {50, 63}}},
		{name: pgBoundQueryMethodsName, sourceSHA: pgBoundQueryMethodsSourceSHA, projectionSHA: pgBoundQueryMethodsProjectionSHA,
			// Only the FirstRequired assertion on discarded lines changed.
			alternateSourceSHAs: []string{pgBoundQueryMethodsNoMutationSHA},
			keepLines:           []benchmarkLineSpan{{1, 1}, {3, 4}, {8, 8}, {11, 11}, {13, 20}, {62, 98}}},
	},
	benchlayout.PGSQLTraceProfile: {
		// Keep both original trace benchmarks, their sink, semantic guards, and source positions.
		{name: pgSQLTraceFixtureName, sourceSHA: pgSQLTraceSourceSHA, projectionSHA: pgSQLTraceProjectionSHA,
			keepLines: []benchmarkLineSpan{{1, 1}, {3, 3}, {5, 5}, {9, 9}, {11, 12}, {14, 14}, {16, 16},
				{18, 38}, {121, 163}, {293, 316}}},
	},
	benchlayout.PGUniqueAssignmentsProfile: {
		{name: pgUniqueAssignmentsFixtureName, sourceSHA: pgUniqueAssignmentsSourceSHA, projectionSHA: pgUniqueAssignmentsProjectionSHA,
			imports:   []string{`"strconv"`, `"testing"`, `"github.com/light-speak/luxo/pkg/lux"`},
			functions: []string{benchlayout.PGUniqueAssignmentsBenchmark, "scanCreateAssignment", "scanUpdateAssignment"}},
	},
	// Unrelated guard examples precede these benchmarks. Project just their
	// verified imports and declarations for both source revisions.
	benchlayout.SemanticEventEmitsProfile: {
		{name: semanticAnalyzerFixture, sourceSHA: semanticAnalyzerSourceSHA, alternateSourceSHAs: []string{semanticAnalyzerSyntaxSHA}, projectionSHA: semanticEventEmitsProjectionSHA,
			imports:   []string{"\"fmt\"", "\"testing\"", "\"github.com/light-speak/luxo/pkg/ast\""},
			functions: []string{benchlayout.SemanticEventEmitsBenchmark}},
	},
	benchlayout.SemanticIdentityFieldLookupProfile: {
		{name: semanticAnalyzerFixture, sourceSHA: semanticAnalyzerSourceSHA, alternateSourceSHAs: []string{semanticAnalyzerSyntaxSHA}, projectionSHA: semanticIdentityFieldLookupProjectionSHA,
			imports: []string{`"testing"`}, functions: []string{benchlayout.SemanticIdentityFieldLookupBenchmark, "previousIdentityFieldLookup"}},
	},
}

func compileCompactBenchmarkOverlay(root, pkg string, baseline bool, profile string) (string, func() error, error) {
	fixtures, isolated := compactBenchmarkFixtures[profile]
	if !isolated {
		return performanceOverlay(root, pkg, baseline)
	}
	return packageTestOverlay(root, pkg, "bench-"+profile+"-*", func(pkg, workspace string) (string, error) {
		names := make([]string, 0, len(fixtures))
		byName := make(map[string]pairedBenchmarkFixture, len(fixtures))
		for _, fixture := range fixtures {
			names = append(names, fixture.name)
			byName[fixture.name] = fixture
		}
		project := func(path, output string) (string, error) {
			return byName[filepath.Base(path)].writeProjection(path, output, projectCompactBenchmark)
		}
		return writeProjectedBenchmarkOverlay(pkg, workspace, profile, project, names...)
	})
}

func projectCompactBenchmark(path string, source []byte, fixture pairedBenchmarkFixture) ([]byte, error) {
	if len(fixture.keepLines) != 0 {
		return keepBenchmarkLines(source, fixture.keepLines), nil
	}
	if len(fixture.functions) == 0 {
		return source, nil
	}
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	offsets := positions.File(file.Package)
	var out bytes.Buffer
	// Reproduce the verified native fixture's import and declaration bytes.
	fmt.Fprintf(&out, "package %s\n\nimport (\n", file.Name.Name)
	for _, item := range file.Imports {
		if fixture.imports == nil || slices.Contains(fixture.imports, item.Path.Value) {
			fmt.Fprintf(&out, "\t%s\n", source[offsets.Offset(item.Pos()):offsets.Offset(item.End())])
		}
	}
	out.WriteString(")\n")
	keep := func(first, last token.Pos) {
		fmt.Fprintf(&out, "\n%s\n", source[offsets.Offset(first):offsets.Offset(last)])
	}
	for _, node := range file.Decls {
		switch declaration := node.(type) {
		case *ast.GenDecl:
			keepPairedVariable(declaration, fixture.variables, keep)
		case *ast.FuncDecl:
			if declaration.Recv != nil || !slices.Contains(fixture.functions, declaration.Name.Name) {
				continue
			}
			first := declaration.Pos()
			if declaration.Doc != nil {
				first = declaration.Doc.Pos()
			}
			keep(first, declaration.End())
		}
	}
	return out.Bytes(), nil
}

func keepBenchmarkLines(source []byte, keep []benchmarkLineSpan) []byte {
	projected := bytes.Clone(source)
	number := 0
	for line := range bytes.Lines(projected) {
		number++
		if slices.ContainsFunc(keep, func(span benchmarkLineSpan) bool {
			return span.first <= number && number <= span.last
		}) {
			continue
		}
		for i, ch := range line {
			if ch != '\n' && ch != '\r' {
				line[i] = ' '
			}
		}
	}
	return projected
}
