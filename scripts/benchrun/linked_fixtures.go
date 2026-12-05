package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/benchlayout"
)

var apiIdentityFixtures = []string{
	"identity_reader_bench_test.go",
	"identity_reader_fuzz_test.go",
	"identity_reader_test.go",
	"identity_value_test.go",
}

const (
	apiBinaryListPayloadFixture       = "binary_payload_bench_test.go"
	apiBinaryListPayloadSourceSHA     = "c035ddd7a9784d8dc800b672e87c2547b841582eaaeeb2778f5d146a91cfd428"
	apiBinaryListPayloadProjectionSHA = "c6156066176bf4434082cb50189f404d513c58f09087f943b9f2e2b8aafc4325"
	apiBooleanArrayCorrectnessFixture = "binary_boolean_array_test.go"
	apiBooleanArrayCorrectnessSHA     = "f6de32358c9cb6ff62954e1904fb1b2bf4a372c090b87bf791d6b3556cc7d127"
)

const luviaObservationFixture = "metrics_retention_test.go"

var luviaPrimaryTraceFixtures = map[string]bool{
	"metrics_json_reference_test.go": true,
	"metrics_json_test.go":           true,
	luviaObservationFixture:          true,
	"primary_keys_baseline_test.go":  true,
	"primary_keys_bench_test.go":     true,
}

func writeAPIBenchmarkOverlay(pkg, workspace string) (string, error) {
	replacements, err := apiBenchmarkReplacements(pkg)
	if err != nil {
		return "", err
	}
	// Older source trees lack the correctness fixture. Exclude only the audited test-only source.
	correctness := filepath.Join(pkg, apiBooleanArrayCorrectnessFixture)
	data, err := readRegularTestFixture(correctness)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return "", fmt.Errorf("API Boolean array correctness fixture: %w", err)
	case fmt.Sprintf("%x", sha256.Sum256(data)) != apiBooleanArrayCorrectnessSHA:
		return "", errors.New("API Boolean array correctness fixture differs from the verified source")
	default:
		replacements[correctness] = ""
	}
	source := filepath.Join(pkg, apiBinaryListPayloadFixture)
	fixture := pairedBenchmarkFixture{
		name: apiBinaryListPayloadFixture, sourceSHA: apiBinaryListPayloadSourceSHA, projectionSHA: apiBinaryListPayloadProjectionSHA,
	}
	path, err := fixture.writeProjection(source, workspace, projectAPIBinaryListPayload)
	if err == nil {
		replacements[source] = path
	} else {
		// Earlier revisions can lack the entire collection benchmark.
		var sourceError *os.PathError
		if !errors.As(err, &sourceError) || sourceError.Path != source || !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("API binary list payload fixture: %w", err)
		}
	}
	return writeTestOverlay(workspace, replacements)
}

func projectAPIBinaryListPayload(_ string, data []byte, _ pairedBenchmarkFixture) ([]byte, error) {
	// Keep the original fixture checks and use the original dispatchers directly only in the timed loop.
	const stock = "\t\t\t\t\tfor b.Loop() {\n" +
		"\t\t\t\t\t\tpayloadListValue, _, payloadListError = read(data, 0, meta)\n" +
		"\t\t\t\t\t}\n"
	const direct = "\t\t\t\t\tif version == 0 {\n" +
		"\t\t\t\t\t\tfor b.Loop() {\n" +
		"\t\t\t\t\t\t\tpayloadListValue, _, payloadListError = readBinaryListParamBeforePayload(data, 0, meta)\n" +
		"\t\t\t\t\t\t}\n" +
		"\t\t\t\t\t\treturn\n" +
		"\t\t\t\t\t}\n" +
		"\t\t\t\t\tfor b.Loop() {\n" +
		"\t\t\t\t\t\tpayloadListValue, _, payloadListError = readBinaryListParam(data, 0, meta)\n" +
		"\t\t\t\t\t}\n"
	return bytes.Replace(data, []byte(stock), []byte(direct), 1), nil
}

func apiBenchmarkReplacements(pkg string) (map[string]string, error) {
	replacements := make(map[string]string, len(apiIdentityFixtures))
	for _, name := range apiIdentityFixtures {
		path := filepath.Join(pkg, name)
		if err := validateAPIFixture(path); err != nil {
			return nil, fmt.Errorf("API identity fixture %s: %w", name, err)
		}
		replacements[path] = ""
	}
	return replacements, nil
}

const (
	apiRequestLogFixture       = "request_log_async_test.go"
	apiRequestLogProjectionSHA = "ce47aebb7d132885536fe9eb2fb4a12b1f08d7b0d68ecc3b5f24b10b4dd720dc"
	apiRequestLogSourceSHA     = "18953d4af73fe0cdc9d8cbced337215e73f2eade18d892a31322534ca3a9c022"
)

func writeAPIRequestLogOverlay(pkg, workspace, projectionSHA, sourceSHA string) (string, error) {
	replacements, err := apiBenchmarkReplacements(pkg)
	if err != nil {
		return "", err
	}
	source := filepath.Join(pkg, apiRequestLogFixture)
	data, err := readRegularTestFixture(source)
	if err != nil {
		return "", err
	}
	projected, err := apiRequestLogProjection(data, projectionSHA, sourceSHA)
	if err != nil {
		return "", err
	}
	if projected != nil {
		path := filepath.Join(workspace, apiRequestLogFixture)
		if err := os.WriteFile(path, projected, 0o600); err != nil {
			return "", err
		}
		replacements[source] = path
	}
	return writeTestOverlay(workspace, replacements)
}

func apiRequestLogProjection(data []byte, projectionSHA, sourceSHA string) ([]byte, error) {
	switch fmt.Sprintf("%x", sha256.Sum256(data)) {
	case projectionSHA:
		return nil, nil
	case sourceSHA:
		// The two worker correctness tests and their helpers were appended together.
		// Keep the verified benchmark bodies and every other test, including HTTP completion sampling.
		prefix, _, _ := bytes.Cut(data, []byte("\ntype interruptedRequestLogWriter struct {\n"))
		projected := bytes.Replace(prefix, []byte("\t\"runtime\"\n"), nil, 1)
		if fmt.Sprintf("%x", sha256.Sum256(projected)) != projectionSHA {
			return nil, errors.New("API request-log fixture does not match the verified projection")
		}
		return projected, nil
	default:
		return nil, errors.New("unsupported API request-log fixture; use api-non-identity for stock diagnosis")
	}
}

func validateAPIFixture(path string) error {
	data, err := readRegularTestFixture(path)
	if err != nil {
		return err
	}
	file, err := parseBenchmarkFixture(token.NewFileSet(), path, data)
	if err != nil {
		return err
	}
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Benchmark") &&
			!benchlayout.IsAPIIdentityBenchmark(fn.Name.Name) {
			return fmt.Errorf("non-identity benchmark %s uses the ordinary identity fixture", fn.Name.Name)
		}
	}
	return nil
}

func writeLuviaBenchmarkOverlay(pkg, workspace string) (string, error) {
	entries, err := os.ReadDir(pkg)
	if err != nil {
		return "", err
	}
	replacements := make(map[string]string)
	retained := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(pkg, name)
		replacement, err := projectLuviaFixture(path, workspace)
		if err != nil {
			return "", fmt.Errorf("Luvia primary and trace fixture %s: %w", name, err)
		}
		if luviaPrimaryTraceFixtures[name] {
			retained++
			if replacement == "" {
				continue
			}
		}
		replacements[path] = replacement
	}
	if retained != len(luviaPrimaryTraceFixtures) {
		return "", errors.New("missing Luvia primary and trace test fixture")
	}
	return writeTestOverlay(workspace, replacements)
}

const apiBinaryParamLookupFixture = "binary_param_lookup_test.go"

const (
	apiIdentityConditionFixture       = "identity_reader_bench_test.go"
	apiIdentityConditionSHA           = "20d45a1c2a71419d6c2c44e33b49e691cf15f3522f6e1041541dbce5097a3c5f"
	apiHandlerPanicFixture            = "handler_panic_bench_test.go"
	apiHandlerPanicSHA                = "01122e4a09e5c6d6a20018f47566fb801ad4888db504fd9d2c932be56146e302"
	apiWSRegistrationsFixture         = "websocket_subscriptions_bench_test.go"
	apiWSRegistrationsSHA             = "5abe6b7846bb541fa73512dd924d2eec3b4a66c1ed64f5839ee658f43492b584"
	apiResponseOriginBenchmarkFixture = "response_origin_bench_test.go"
	apiResponseOriginBenchmarkSHA     = "73022ebed1b57a2f54344199b406cbc20028063819f634c74eab84a867feb1e0"
	apiResponseOriginHelperFixture    = "response_origin_test.go"
	apiResponseOriginHelperSHA        = "42fb8c4bf2d07d23138b27c10302a54e42ab5de674b0ff890c55894e06cc5973"
	apiResponseOriginProjectionSHA    = "386e2dd6bc21b04dd35e49a9201ca0df47bf727288b9e6aa2301828336cf8683"
	apiBodyReadFixture                = "request_body_test.go"
	apiBodyReadSHA                    = "05511ef9477759d0ca01ed76634fc3a38537626ccf4db79c5dfcce0e2ac13336"
	apiJSONQuoteFixture               = "buf_quote_test.go"
	apiJSONQuoteSHA                   = "f6f5f6869a72a6fd35c54b9ddff66dd341e9962d209a451cd3cc219193e274b9"
	apiJSONQuoteReferenceFixture      = "buf_quote_reference_test.go"
	apiJSONQuoteReferenceSHA          = "1c12228639bcf3cf6506c93f24772dc12bc93512ee3fb300079ef93b045a439d"
)

var apiBenchmarkFileFixtures = map[string][]struct{ name, sourceSHA string }{
	benchlayout.APIIdentityConditionProfile:      {{apiIdentityConditionFixture, apiIdentityConditionSHA}},
	benchlayout.APIHandlerPanicProfile:           {{apiHandlerPanicFixture, apiHandlerPanicSHA}},
	benchlayout.APIWebSocketRegistrationsProfile: {{apiWSRegistrationsFixture, apiWSRegistrationsSHA}},
	benchlayout.APIBodyReadProfile:               {{apiBodyReadFixture, apiBodyReadSHA}},
	benchlayout.APIJSONQuoteCandidateProfile: {
		{apiJSONQuoteFixture, apiJSONQuoteSHA},
		{apiJSONQuoteReferenceFixture, apiJSONQuoteReferenceSHA},
	},
}

func writeAPIBenchmarkFileOverlay(pkg, workspace, profile string) (string, error) {
	fixtures := apiBenchmarkFileFixtures[profile]
	retained := make([]string, 0, len(fixtures))
	for _, fixture := range fixtures {
		if err := verifyAPIBenchmarkFixture(pkg, profile, fixture.name, fixture.sourceSHA); err != nil {
			return "", err
		}
		retained = append(retained, fixture.name)
	}
	// Keep the native witness's complete benchmark files and their companion declarations.
	return retainBenchmarkTestFiles(pkg, workspace, profile, retained...)
}

func verifyAPIBenchmarkFixture(pkg, profile, name, sourceSHA string) error {
	data, err := readRegularTestFixture(filepath.Join(pkg, name))
	if err != nil {
		return fmt.Errorf("%s fixture: %w", profile, err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != sourceSHA {
		return fmt.Errorf("%s fixture does not match the verified source", profile)
	}
	return nil
}

var apiResponseOriginHelper = pairedBenchmarkFixture{
	name: apiResponseOriginHelperFixture, sourceSHA: apiResponseOriginHelperSHA, projectionSHA: apiResponseOriginProjectionSHA,
	imports: []string{`"testing"`, `"time"`}, functions: []string{"testResponseOrigin"},
}

func writeAPIResponseOriginOverlay(pkg, workspace string) (string, error) {
	const profile = benchlayout.APIResponseOriginRunProfile
	if err := verifyAPIBenchmarkFixture(pkg, profile, apiResponseOriginBenchmarkFixture, apiResponseOriginBenchmarkSHA); err != nil {
		return "", err
	}
	replacements, err := retainedBenchmarkTestReplacements(pkg, profile, apiResponseOriginBenchmarkFixture, apiResponseOriginHelperFixture)
	if err != nil {
		return "", err
	}
	// The native witness retains the whole benchmark file and only its exact domain helper.
	helper := filepath.Join(pkg, apiResponseOriginHelperFixture)
	projection, err := apiResponseOriginHelper.projectFile(helper, workspace)
	if err != nil {
		return "", fmt.Errorf("%s fixture %s: %w", profile, apiResponseOriginHelperFixture, err)
	}
	replacements[helper] = projection
	return writeTestOverlay(workspace, replacements)
}

func writeAPIBinaryParamLookupOverlay(pkg, workspace string) (string, error) {
	return retainBenchmarkTestFiles(pkg, workspace, "API binary parameter lookup", apiBinaryParamLookupFixture)
}

const (
	apiLocalRouteExportFixture    = "local_input_bench_test.go"
	apiLocalRouteExportFixtureSHA = "f74d52661f6a68721b35e02fe92aceb9ea6ca583fd64a539b5d76539cec1227d"
)

func writeAPILocalRouteExportOverlay(pkg, workspace string) (string, error) {
	const profile = benchlayout.APILocalRouteExportProfile
	if err := verifyAPIBenchmarkFixture(pkg, profile, apiLocalRouteExportFixture, apiLocalRouteExportFixtureSHA); err != nil {
		return "", err
	}
	return retainBenchmarkTestFiles(pkg, workspace, profile, apiLocalRouteExportFixture)
}

func writeLuviaMergeDestinationOverlay(pkg, workspace string) (string, error) {
	// The merge benchmark shares the primary-key input builder and its baseline fixture.
	return retainBenchmarkTestFiles(pkg, workspace, "Luvia merge destination",
		"merger_bench_test.go", "primary_keys_bench_test.go", "primary_keys_baseline_test.go")
}

func writeLuviaResolvedFieldsOverlay(pkg, workspace string) (string, error) {
	// grouped_response_test.go provides the fixture used by the retained
	// benchmark file. The remaining files keep the verified isolated link layout.
	return retainBenchmarkTestFiles(pkg, workspace, "Luvia resolved fields",
		"grouped_response_bench_test.go", "grouped_response_test.go",
		"merger_bench_test.go", "primary_keys_bench_test.go", "primary_keys_baseline_test.go")
}

func writeLuviaConvenienceKeysOverlay(pkg, workspace string) (string, error) {
	// Retain the same benchmark and input helpers as the native isolation comparison.
	return retainBenchmarkTestFiles(pkg, workspace, "Luvia convenience keys",
		"convenience_keys_bench_test.go", "primary_keys_bench_test.go", "primary_keys_baseline_test.go")
}

func retainBenchmarkTestFiles(pkg, workspace, description string, fixtures ...string) (string, error) {
	replacements, err := retainedBenchmarkTestReplacements(pkg, description, fixtures...)
	if err != nil {
		return "", err
	}
	return writeTestOverlay(workspace, replacements)
}

func retainedBenchmarkTestReplacements(pkg, description string, fixtures ...string) (map[string]string, error) {
	entries, err := os.ReadDir(pkg)
	if err != nil {
		return nil, err
	}
	replacements := make(map[string]string)
	retained := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(pkg, name)
		data, err := readRegularTestFixture(path)
		if err != nil {
			return nil, fmt.Errorf("%s fixture %s: %w", description, name, err)
		}
		if _, err := parseBenchmarkFixture(token.NewFileSet(), path, data); err != nil {
			return nil, err
		}
		if slices.Contains(fixtures, name) {
			retained++
			continue
		}
		replacements[path] = ""
	}
	if retained != len(fixtures) {
		return nil, fmt.Errorf("missing %s test fixture", description)
	}
	return replacements, nil
}

func projectLuviaFixture(path, workspace string) (string, error) {
	data, err := readRegularTestFixture(path)
	if err != nil {
		return "", err
	}
	positions := token.NewFileSet()
	file, err := parseBenchmarkFixture(positions, path, data)
	if err != nil || filepath.Base(path) != luviaObservationFixture {
		return "", err
	}
	for _, declaration := range file.Decls {
		if isFunction(declaration, "observationTestTrace") {
			return writeLuviaObservation(workspace, positions, declaration, data)
		}
	}
	return "", errors.New("missing observationTestTrace declaration")
}

func writeLuviaObservation(workspace string, positions *token.FileSet, declaration ast.Decl, data []byte) (string, error) {
	const header = "package luvia\n\nimport (\n\t\"net/http\"\n\t\"time\"\n\n\t\"github.com/light-speak/luxo/pkg/lux/api\"\n)\n\n"
	file := positions.File(declaration.Pos())
	projected := append([]byte(header), data[file.Offset(declaration.Pos()):file.Offset(declaration.End())]...)
	path := filepath.Join(workspace, luviaObservationFixture)
	return path, os.WriteFile(path, append(projected, '\n'), 0o600)
}

func readRegularTestFixture(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("fixture must be a regular file")
	}
	return os.ReadFile(path)
}
