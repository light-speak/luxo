package scripts_test

import (
	"bytes"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestCIScopeRequiresOrdinaryFilesWithKnownConsumers(t *testing.T) {
	record := func(mode, status, path string) string {
		const object = " 0123456789abcdef0123456789abcdef01234567"
		return ":" + mode + object + object + " " + status + "\x00" + path + "\x00"
	}
	modified := func(path string) string { return record("100644 100644", "M", path) }
	const applicationGuide = ".agents/skills/luxo/references/application.md"
	const quickStart = ".agents/skills/luxo/references/quick-start.md"
	const dartFixture = "packages/dart/test/fixtures/go_consumer.dart.txt"
	const viteFixture = "packages/vite-plugin/src/fixtures/go-consumer.ts.txt"
	dartSource := modified("packages/dart/test/transport_test.dart")
	kotlinSource := modified("packages/kotlin/src/test/kotlin/com/luxo/client/SelectionPluginTest.kt")
	mobileSources := dartSource + kotlinSource
	localChecker := record("100755 100755", "M", "scripts/check")
	benchmarkFiles := modified("scripts/benchplan/inventory.go") + modified("scripts/performance_test.go")
	transportBenchmarkFiles := modified("internal/benchlayout/layout_test.go") +
		modified("internal/benchlayout/profile.go") +
		modified("scripts/benchplan/inventory.go") +
		modified("scripts/benchplan/profiles_test.go") +
		modified("scripts/benchrun/compact_fixtures.go") +
		modified("scripts/benchrun/compact_fixtures_test.go") +
		modified("scripts/benchrun/linked_fixtures_test.go") +
		modified("scripts/benchrun/rpc_fixture.go")
	for _, test := range []struct {
		name, changes, want string
	}{
		{"tool edits", benchmarkFiles, "benchmark-only"},
		{"tool add", record("000000 100644", "A", "scripts/benchrun/example_test.go"), "benchmark-only"},
		{"tool delete", record("100644 000000", "D", "scripts/benchgate/obsolete.go"), "benchmark-only"},
		{"benchmark layout", modified("internal/benchlayout/layout.go"), "benchmark-only"},
		{"benchmark layout tests", modified("internal/benchlayout/layout_test.go"), "benchmark-only"},
		{"benchmark profiles", modified("internal/benchlayout/profile.go"), "benchmark-only"},
		{"HTTP transport benchmark tools", transportBenchmarkFiles, "benchmark-only"},
		{"comparison Go sources", modified("benchmark/compare/cmd/generate/main.go") + modified("benchmark/compare/postgres/gqlgen-pg/handler.go"), "comparison-only"},
		{"comparison embedded schema", modified("benchmark/compare/postgres/gqlgen-pg/schema.graphqls"), "comparison-only"},
		{"comparison echo fixture", modified("benchmark/compare/fixture/echo.luxo"), "comparison-only"},
		{"comparison list fixture deletion", record("100644 000000", "D", "benchmark/compare/fixture/list/rows.luxo"), "comparison-only"},
		{"comparison list codec template", modified("benchmark/compare/fixture/list/compare_test.go.txt"), "comparison-only"},
		{"comparison list narrow template deletion", record("100644 000000", "D", "benchmark/compare/fixture/list/narrow_test.go.txt"), "comparison-only"},
		{"unknown comparison list template", modified("benchmark/compare/fixture/list/unrelated.go.txt"), "full"},
		{"comparison Go source added", record("000000 100644", "A", "benchmark/compare/microservices/kitex/new.go"), "comparison-only"},
		{"comparison Go source deleted", record("100644 000000", "D", "benchmark/compare/postgres/contract/old.go"), "comparison-only"},
		{"comparison plus core module", modified("benchmark/compare/cmd/generate/main.go") + modified("pkg/lux/pg/db.go"), "full"},
		{"comparison plus Go workspace", modified("benchmark/compare/cmd/generate/main.go") + modified("go.work"), "full"},
		{"comparison plus root module", modified("benchmark/compare/cmd/generate/main.go") + modified("go.mod"), "full"},
		{"comparison plus CI workflow", modified("benchmark/compare/cmd/generate/main.go") + modified(".github/workflows/test.yml"), "full"},
		{"comparison plus Go fixture", modified("benchmark/compare/cmd/generate/main.go") + modified("tests/go-consumer/origin/account.luxo"), "full"},
		{"comparison plus core benchmark tool", modified("benchmark/compare/cmd/generate/main.go") + benchmarkFiles, "full"},
		{"comparison plus SDK", modified("benchmark/compare/cmd/generate/main.go") + modified("packages/dart/lib/src/transport.dart"), "full"},
		{"comparison metadata", modified("benchmark/compare/go.mod"), "full"},
		{"comparison unknown module", modified("benchmark/compare/internal/next/go.mod"), "full"},
		{"comparison staging tooling", modified("benchmark/compare/stage_release.py"), "comparison-only"},
		{"removed comparison staging tooling", record("100644 000000", "D", "benchmark/compare/stage_release.py"), "comparison-only"},
		{"comparison container tooling", modified("benchmark/compare/Dockerfile"), "full"},
		{"comparison public protocol fixture", modified("benchmark/compare/fixture/echo.proto"), "full"},
		{"comparison SQL fixture", modified("benchmark/compare/fixture/posts.luxo"), "comparison-only"},
		{"comparison SQL template", modified("benchmark/compare/fixture/posts_test.go.txt"), "comparison-only"},
		{"comparison SQL runner", modified("benchmark/compare/postgres/contract/check/run.py"), "comparison-only"},
		{"comparison generated staging output", modified("benchmark/compare/internal/generated/echo.gen.go"), "full"},
		{"comparison schema changed to a symlink", record("100644 120000", "T", "benchmark/compare/postgres/gqlgen-pg/schema.graphqls"), "full"},
		{"application guide", modified(applicationGuide), "docs-only"},
		{"quick start and guide", modified(quickStart) + modified(applicationGuide), "docs-only"},
		{"guide and compiler", modified(applicationGuide) + modified("pkg/codegen/query.go"), "go-interop"},
		{"guide and wire generator", modified(applicationGuide) + modified("pkg/codegen/write.go"), "full"},
		{"CLI and quick start", modified("cmd/luxo/gen.go") + modified(quickStart), "go-interop"},
		{"guide and SDK", modified(applicationGuide) + modified("packages/client/src/client.ts"), "full"},
		{"unknown guide", modified(".agents/skills/luxo/references/other.md"), "full"},
		{"guide with fixture", modified(applicationGuide) + modified(".agents/skills/luxo/assets/supportdesk/support.luxo"), "full"},
		{"added guide", record("000000 100644", "A", applicationGuide), "full"},
		{"removed guide", record("100644 000000", "D", applicationGuide), "full"},
		{"executable guide", record("100644 100755", "M", applicationGuide), "full"},
		{"symlink guide", record("100644 120000", "T", applicationGuide), "full"},
		{"README and reference edits", modified("README.md") + modified("docs/reference.zh.md"), "docs-only"},
		{"React hook and test", modified("packages/react/src/use-mutation.ts") + modified("packages/react/src/use-mutation.test.ts"), "react-only"},
		{"new React source", record("000000 100644", "A", "packages/react/src/feature/view.tsx"), "react-only"},
		{"deleted React test", record("100644 000000", "D", "packages/react/src/use-query.test.ts"), "react-only"},
		{"client affects consumers", modified("packages/client/src/client.ts"), "typescript-only"},
		{"generator affects consumers", modified("packages/vite-plugin/src/generator.ts"), "typescript-only"},
		{"mixed TypeScript", modified("packages/react/src/test.ts") + modified("packages/client/src/client.ts"), "typescript-only"},
		{"Dart SDK", modified("packages/dart/lib/src/transport.dart") + modified("packages/dart/test/transport_test.dart"), "dart-only"},
		{"Dart consumer", modified(dartFixture) + modified("packages/dart/test/go_interop_test.dart"), "dart-only"},
		{"Vite consumer", modified(viteFixture), "typescript-only"},
		{"React plus Vite consumer", modified("packages/react/src/use-query.ts") + modified(viteFixture), "typescript-only"},
		{"different consumers", modified(dartFixture) + modified(viteFixture), "full"},
		{"unknown consumer", modified("packages/dart/test/fixtures/other.dart.txt"), "full"},
		{"removed documented consumer", record("100644 000000", "D", dartFixture), "full"},
		{"new consumer file", record("000000 100644", "A", viteFixture), "full"},
		{"Kotlin SDK", modified("packages/kotlin/src/main/kotlin/com/luxo/client/Transport.kt") + modified("packages/kotlin/gradle-plugin/src/main/kotlin/Generate.kt"), "kotlin-only"},
		{"changed package metadata", modified("packages/react/package.json"), "full"},
		{"lock", modified("packages/react/pnpm-lock.yaml"), "full"},
		{"SDK and backend", modified("packages/react/src/use-query.ts") + modified("pkg/lux/api/binary.go"), "full"},
		{"different SDK families", modified("packages/dart/bin/test.dart") + modified("packages/client/src/client.ts"), "full"},
		{"script among sources", modified("packages/react/src/build.sh"), "full"},
		{"unexpected source path", modified("packages/react/src/../client.ts"), "full"},
		{"ambiguous content", modified("packages/react/src/file.ts\nother.ts"), "full"},
		{"SDK mode change", record("100644 100755", "M", "packages/react/src/client.ts"), "full"},
		{"symlink", record("000000 120000", "A", "packages/dart/lib/user.dart"), "full"},
		{"benchmark report prose", modified("docs/benchmarks/native-rpc.md"), "docs-only"},
		{"benchmark report data", modified("docs/benchmarks/4891d13-postgresql.json"), "full"},
		{"docs and production", modified("README.md") + modified("pkg/lux/pg/db.go"), "go-interop"},
		{"docs and benchmark code", modified("README_CN.md") + benchmarkFiles, "full"},
		{"deleted public reference", record("100644 000000", "D", "docs/reference.md"), "full"},
		{"Dart install docs", modified("packages/dart/README.md"), "checks-dart"},
		{"Kotlin install docs", modified("packages/kotlin/README.md"), "checks-kotlin"},
		{"local checker", record("100755 100755", "M", "scripts/check") + modified("scripts/check_test.py"), "checks-only"},
		{"Dart web metadata", modified("scripts/changed_sdk.py") + modified("scripts/changed_sdk_test.py"), "checks-dart"},
		{"plugin and checks", modified("scripts/quality_test.go") + modified("packages/kotlin/gradle-plugin/build.gradle.kts") +
			modified("packages/kotlin/gradle-plugin/src/test/kotlin/com/luxo/gradle/BuildEnvironmentTest.kt"), "checks-kotlin"},
		{"mobile and checks", modified("scripts/changed_sdk.py") + modified("packages/kotlin/gradle-plugin/build.gradle.kts") +
			modified("packages/dart/README.md") + record("100755 100755", "M", "scripts/check") +
			modified("packages/kotlin/gradle-plugin/src/test/kotlin/com/luxo/gradle/BuildEnvironmentTest.kt") +
			modified("scripts/quality_test.go") + modified("scripts/check_test.py") + modified("scripts/changed_sdk_test.py"), "checks-mobile"},
		{"reverse mobile union", modified("packages/kotlin/src/test/Test.kt") + modified("scripts/changed_sdk.py"), "checks-mobile"},
		{"mobile sources without guides", mobileSources, "checks-mobile"},
		{"mobile source union in reverse order", kotlinSource + dartSource, "checks-mobile"},
		{"mobile sources with a later checker edit", mobileSources + localChecker, "checks-mobile"},
		{"mobile sources with an earlier checker edit", localChecker + mobileSources, "checks-mobile"},
		{"mobile with another SDK family", mobileSources + modified("packages/client/src/client.ts"), "full"},
		{"mobile with shared platform input", mobileSources + modified(".node-version"), "full"},
		{"mobile with shared protocol corpus", mobileSources + modified("pkg/lux/codec/testdata/protocol-v1.json"), "full"},
		{"mobile with wrapper input", mobileSources + modified("packages/kotlin/gradle/wrapper/gradle-wrapper.properties"), "full"},
		{"mobile with unknown input", mobileSources + modified("packages/dart/test/fixtures/other.dart.txt"), "full"},
		{"checker mode changed", record("100755 100644", "M", "scripts/check"), "full"},
		{"unexpected executable", record("100755 100755", "M", "scripts/check_test.py"), "full"},
		{"unexpected regular file", modified("scripts/check"), "full"},
		{"deleted checker", record("100644 000000", "D", "scripts/changed_sdk.py"), "full"},
		{"deleted mobile guide", record("100644 000000", "D", "packages/dart/README.md"), "full"},
		{"checker with production", modified("scripts/changed_go.py") + modified("pkg/codegen/types.go"), "full"},
		{"checker with module", modified("scripts/check_test.py") + modified("pkg/lux/pg/go.sum"), "full"},
		{"checker with proof", modified("scripts/check_test.py") + modified("scripts/verified_merge.py"), "full"},
		{"checker with benchmark", benchmarkFiles + modified("scripts/check_test.py"), "full"},
		{"checker with docs", modified("README.md") + modified("scripts/check_test.py"), "full"},
		{"checker with Node", modified("packages/client/src/request.ts") + modified("scripts/check_test.py"), "full"},
		{"symlink in public docs", record("100644 120000", "T", "docs/reference.md"), "full"},
		{"empty", "", "full"},
		{"Go runtime", benchmarkFiles + modified("pkg/lux/codec/wire.go"), "full"},
		{"HTTP runtime and benchmark tools", transportBenchmarkFiles + modified("pkg/lux/api/stream_prepare.go"), "full"},
		{"RPC contract", modified("pkg/lux/rpc/header.go"), "full"},
		{"shared wire helpers", modified("internal/wire/check.go"), "full"},
		{"embedded test data", modified("pkg/codegen/testdata/fixture.go"), "full"},
		{"SDK and benchmark tools", transportBenchmarkFiles + modified("packages/client/src/transport.ts"), "full"},
		{"shared compiler", modified("pkg/codegen/compile.go"), "go-interop"},
		{"only Go and reference", modified("cmd/luxo/gen.go") + modified("docs/reference.zh.md") + modified("internal/builtin/member.go"), "go-interop"},
		{"test and production", modified("pkg/semantic/foo_test.go") + modified("pkg/semantic/analyzer.go"), "go-interop"},
		{"new Go source", record("000000 100644", "A", "pkg/semantic/branch.go"), "go-interop"},
		{"new API transport", record("000000 100644", "A", "pkg/lux/api/handler.go"), "full"},
		{"shared error and frame identifiers", modified("pkg/lux/api/protocol.go"), "full"},
		{"binary selection and compiler", modified("pkg/lux/api/binary.go") + modified("pkg/semantic/analyzer.go"), "go-interop"},
		{"binary selection with SDK", modified("pkg/lux/api/binary_selection_test.go") + modified("packages/react/src/use-query.ts"), "full"},
		{"new binary implementation", record("000000 100644", "A", "pkg/lux/api/binary.go"), "full"},
		{"deleted conversion", record("100644 000000", "D", "pkg/lux/schema/convert.go"), "full"},
		{"other schema file", modified("pkg/lux/schema/json_encode_extra.go"), "full"},
		{"nested dependency list", modified("pkg/lux/pg/go.sum") + modified("pkg/lux/pg/go.mod"), "full"},
		{"new nested checksum file", record("000000 100644", "A", "cmd/luxo/go.sum"), "full"},
		{"unlisted nested checksum file", modified("pkg/lux/new/go.sum"), "full"},
		{"nested checksums and SDK", modified("pkg/lux/nats/go.sum") + modified("packages/dart/lib/client.dart"), "full"},
		{"nested checksums and wire", modified("pkg/lux/api/protocol.go") + modified("cmd/luxo/go.sum"), "full"},
		{"deleted transport", record("100644 000000", "D", "pkg/lux/luvia/http_transport.go"), "full"},
		{"shared selection", modified("pkg/lux/selection/selection.go"), "full"},
		{"schema conversion and docs", modified("pkg/lux/schema/convert.go") + modified("README.md"), "go-interop"},
		{"selection and new wire fixture", modified("pkg/lux/api/binary.go") + modified("pkg/lux/codec/testdata/protocol-v1.json"), "full"},
		{"wire fixture before conversion", modified("pkg/lux/codec/testdata/sealed-v1.json") + modified("pkg/lux/schema/json_encode.go"), "full"},
		{"shared wire generation", modified("pkg/codegen/wire_contract.go"), "full"},
		{"generated handlers", modified("pkg/codegen/handler.go"), "full"},
		{"generated binary", modified("pkg/codegen/binary_write.go"), "full"},
		{"catalog", modified("pkg/lockfile/lock.go"), "full"},
		{"wire contract test", modified("internal/wire/contract_test.go"), "go-interop"},
		{"lock validation test", modified("pkg/lockfile/validation_test.go"), "go-interop"},
		{"lock benchmark", modified("pkg/lockfile/lockfile_bench_test.go"), "go-interop"},
		{"lock fuzz test", modified("pkg/lockfile/read_fuzz_test.go"), "go-interop"},
		{"added lock test", record("000000 100644", "A", "pkg/lockfile/new_test.go"), "full"},
		{"deleted lock test", record("100644 000000", "D", "pkg/lockfile/lockfile_test.go"), "full"},
		{"lock test fixture", modified("pkg/lockfile/testdata/lockfile_test.go"), "full"},
		{"lock test and SDK", modified("pkg/lockfile/lockfile_test.go") + modified("packages/client/src/request.ts"), "full"},
		{"lock test and unreviewed source", modified("pkg/lockfile/read_members.go") + modified("pkg/lockfile/lockfile_bench_test.go"), "full"},
		{"new wire contract file", record("000000 100644", "A", "internal/wire/contract.go"), "full"},
		{"removed lock reader", record("100644 000000", "D", "pkg/lockfile/read.go"), "full"},
		{"unreviewed wire source", modified("internal/wire/labels.go") + modified("internal/wire/contract.go"), "full"},
		{"unreviewed lock source", modified("pkg/lockfile/update.go") + modified("pkg/lockfile/read_members.go"), "full"},
		{"wire contract with runtime", modified("internal/wire/contract.go") + modified("pkg/lux/codec/wire.go"), "full"},
		{"wire contract with SDK", modified("packages/dart/lib/src/transport.dart") + modified("internal/wire/contract.go"), "full"},
		{"lock reader with protocol corpus", modified("pkg/lockfile/read.go") + modified("pkg/lux/codec/testdata/protocol-v1.json"), "full"},
		{"corpus with lock reader", modified("pkg/lux/codec/testdata/sealed-v1.json") + modified("pkg/lockfile/read.go"), "full"},
		{"benchmark fixture and generator", modified("scripts/benchrun/fixture.go") + modified("pkg/codegen/model.go"), "go-interop"},
		{"reference before benchmark", modified("docs/reference.md") + modified("scripts/benchrun/sealed_fixture.go") + modified("pkg/codegen/query.go"), "go-interop"},
		{"reference after benchmark", modified("pkg/codegen/query.go") + modified("scripts/benchrun/sealed_fixture.go") + modified("docs/reference.md"), "go-interop"},
		{"Go and benchmark layout", modified("pkg/codegen/model.go") + modified("internal/benchlayout/profile.go"), "full"},
		{"Go and benchmark plan", modified("scripts/benchplan/inventory.go") + modified("pkg/codegen/model.go"), "full"},
		{"Go and benchmark docs", modified("docs/benchmarks/native-rpc.md") + modified("pkg/codegen/model.go"), "full"},
		{"Go test only", modified("pkg/semantic/analyzer_test.go"), "go-only"},
		{"tests with benchmark fixture", modified("cmd/luxo/gen_rpc_test.go") + modified("scripts/benchrun/sealed_fixture.go") + record("000000 100644", "A", "pkg/codegen/batch_test.go"), "go-only"},
		{"removed test", record("100644 000000", "D", "internal/inferred/name_test.go"), "go-only"},
		{"testdata with test suffix", modified("pkg/codegen/testdata/contract_test.go"), "full"},
		{"interop fixture", modified("tests/sdk-interop/main_test.go"), "full"},
		{"transport test and compiler", modified("pkg/lux/api/request_test.go") + modified("pkg/semantic/name.go"), "full"},
		{"test and SDK", modified("pkg/semantic/name_test.go") + modified("packages/client/src/client.ts"), "full"},
		{"test and reference", modified("docs/reference.md") + modified("pkg/semantic/name_test.go"), "go-interop"},
		{"CLI before test", modified("cmd/luxo/gen.go") + modified("cmd/luxo/gen_test.go"), "go-only"},
		{"CLI internal change", modified("cmd/luxo/internal/changes/contracts.go"), "go-only"},
		{"language server", modified("cmd/luxo-lsp/main.go") + modified("pkg/lsp/completion.go"), "go-only"},
		{"CLI with server", modified("cmd/luxo/gen.go") + modified("pkg/lsp/server.go"), "go-only"},
		{"not the CLI", modified("cmd/luxo-dev/main.go"), "go-interop"},
		{"not the LSP", modified("pkg/lspgen/emit.go"), "go-interop"},
		{"shared production before CLI", modified("pkg/semantic/member.go") + modified("cmd/luxo/gen.go"), "go-interop"},
		{"LSP before shared production", modified("pkg/lsp/server.go") + modified("pkg/lux/pg/db.go"), "go-interop"},
		{"LSP with SDK", modified("pkg/lsp/server.go") + modified("packages/react/src/index.ts"), "full"},
		{"CLI with audited lock", modified("cmd/luxo/gen.go") + modified("pkg/lockfile/lockfile.go"), "go-interop"},
		{"CLI fixture", modified("cmd/luxo/testdata/example.go"), "full"},
		{"mixed third party files", benchmarkFiles + modified("README.md") + modified("packages/dart/lib/foo.dart"), "full"},
		{"Go and SDK test", modified("pkg/codegen/model.go") + modified("packages/dart/test/example_test.dart"), "full"},
		{"Go and package metadata", modified("pkg/lux/example.go") + modified("packages/kotlin/gradle.properties"), "full"},
		{"Go and protocol corpus", modified("pkg/lux/example.go") + modified("pkg/lux/codec/testdata/protocol-v1.json"), "full"},
		{"Go and module", modified("pkg/lux/example.go") + modified("cmd/luxo/go.mod"), "full"},
		{"Go and release", modified("pkg/lux/example.go") + modified("VERSION"), "full"},
		{"Go and Kotlin fixture", modified("pkg/lux/example.go") + modified("tests/sdk-interop/kotlin/build.gradle.kts"), "full"},
		{"Go and interop", modified("pkg/lux/example.go") + modified("tests/sdk-interop/main.go"), "full"},
		{"interop subpackage", modified("tests/sdk-interop/ws-codable/main.go"), "full"},
		{"SDK with interop subpackage", modified("packages/react/src/use-query.ts") + modified("tests/sdk-interop/ws-codable/main_test.go"), "full"},
		{"Go and workflow", modified("pkg/lux/example.go") + modified(".github/workflows/test.yml"), "full"},
		{"Go and ambiguous path", modified("pkg/lux/example.go") + modified("pkg/src/../change.go"), "full"},
		{"Go and truncated record", modified("pkg/lux/example.go") + "missing", "full"},
		{"Go and symlink", modified("pkg/lux/example.go") + record("000000 120000", "A", "pkg/lux/alias.go"), "full"},
		{"unlisted layout file", transportBenchmarkFiles + modified("internal/benchlayout/new.go"), "full"},
		{"nested layout file", modified("internal/benchlayout/testdata/profile.go"), "full"},
		{"other internal package", modified("internal/inferred/inferred.go"), "go-interop"},
		{"Go dependency", modified("go.sum"), "full"},
		{"nested module", modified("scripts/benchrun/go.mod"), "full"},
		{"layout module", modified("internal/benchlayout/go.mod"), "full"},
		{"workflow", benchmarkFiles + modified(".github/workflows/test.yml"), "full"},
		{"classifier", modified("scripts/classify-ci-scope.sh"), "full"},
		{"approved limits", modified("scripts/benchgate/approved-costs.json"), "full"},
		{"symlink", benchmarkFiles + record("100644 120000", "T", "scripts/benchrun/linked.go"), "full"},
		{"layout mode", record("100644 100755", "M", "internal/benchlayout/profile.go"), "full"},
		{"renamed runtime file", record("100644 100644", "R100", "scripts/benchrun/wire.go"), "full"},
		{"malformed header", "unknown\x00scripts/benchrun/run.go\x00", "full"},
		{"truncated path", strings.TrimSuffix(benchmarkFiles, "\x00"), "full"},
		{"truncated header", benchmarkFiles + "truncated", "full"},
		{"odd path", modified("scripts/benchrun/odd\nfile.go"), "full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), "bash", "classify-ci-scope.sh")
			command.Stdin = strings.NewReader(test.changes)
			got, err := command.CombinedOutput()
			if err != nil || !bytes.Equal(got, []byte(test.want+"\n")) {
				t.Fatalf("scope = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

func TestCIRaceScopeRequiresKnownSourceDirectories(t *testing.T) {
	const object = " 0123456789abcdef0123456789abcdef01234567"
	for _, test := range []struct {
		name, files, want string
	}{
		{"CLI and language server", "cmd/luxo/internal/changes/contracts.go cmd/luxo-lsp/main.go pkg/lsp/completion.go", "go-only none"},
		{"compiler test", "pkg/semantic/analyzer_test.go", "go-only compiler"},
		{"CLI and compiler sources", "cmd/luxo/gen.go pkg/ast/ast.go pkg/semantic/analyzer.go pkg/parser/parser.go pkg/lexer/lexer.go pkg/codegen/codegen.go pkg/token/token.go pkg/formatter/formatter.go", "go-interop compiler"},
		{"compiler then CLI", "pkg/lexer/lexer.go cmd/luxo/gen.go", "go-interop compiler"},
		{"runtime test and CLI", "pkg/lux/queue/memory_test.go cmd/luxo/gen.go", "go-only"},
		{"unknown test and compiler", "internal/other/other_test.go pkg/lexer/lexer.go", "go-interop"},
		{"CLI and benchrun", "cmd/luxo/gen.go scripts/benchrun/sealed_fixture.go", "go-only"},
		{"CLI and docs", "cmd/luxo/gen.go README.md", "go-interop"},
		{"wire contract alone", "internal/wire/contract.go", "go-interop"},
		{"selection and generator", "pkg/lux/api/binary.go pkg/lux/api/binary_selection_test.go pkg/codegen/compile_debug_test.go", "go-interop"},
		{"nested sums after CLI", "cmd/luxo/gen.go cmd/luxo/go.sum", "go-interop"},
		{"only nested adapters", "pkg/lux/pg/go.sum pkg/lux/storage/s3/go.sum pkg/lux/nats/go.sum pkg/lux/cache/redis/go.sum", "go-interop"},
		{"conversion before compiler", "pkg/lux/schema/json_encode.go pkg/lexer/lexer.go", "go-interop"},
		{"binary selection tests", "pkg/lux/api/binary_test.go pkg/lux/api/binary_selection_test.go", "go-interop"},
		{"schema conversion tests", "pkg/lux/schema/convert_test.go pkg/lux/schema/convert_json_test.go pkg/lux/schema/convert_nested_test.go pkg/lux/schema/json_encode_test.go pkg/lux/schema/json_encode_depth_test.go", "go-interop"},
		{"lock contract alone", "pkg/lockfile/contract_test.go", "go-interop"},
		{"lock benchmark and archive checksums", "cmd/luxo/go.sum pkg/lockfile/lockfile_bench_test.go pkg/lux/cache/redis/go.sum pkg/lux/nats/go.sum pkg/lux/pg/go.sum pkg/lux/storage/s3/go.sum", "go-interop"},
		{"lock test after compiler", "pkg/semantic/analyzer.go pkg/lockfile/direct_json_test.go", "go-interop"},
		{"compiler embeds a Go fixture", "pkg/codegen/testdata/encryption/contract_test.go", "full"},
		{"Go fixture beside CLI", "cmd/luxo/fixtures/input.go", "go-only"},
		{"protocol file", "pkg/codegen/wire.go", "full"},
		{"workflow", ".github/workflows/test.yml cmd/luxo/gen.go", "full"},
		{"proof checker", "scripts/verified_merge.py cmd/luxo/gen.go", "full"},
		{"module file", "cmd/luxo/go.mod", "full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var changes strings.Builder
			for _, name := range strings.Fields(test.files) {
				changes.WriteString(":100644 100644" + object + object + " M\x00" + name + "\x00")
			}
			command := exec.CommandContext(t.Context(), "bash", "classify-ci-scope.sh", "--with-race")
			command.Stdin = strings.NewReader(changes.String())
			if output, err := command.CombinedOutput(); err != nil || string(output) != test.want+"\n" {
				t.Fatalf("race scope = %q, %v, want %q", output, err, test.want)
			}
		})
	}
}

func TestCISnapshotChangesKeepGoInteropWithBothRaceSuites(t *testing.T) {
	paths := strings.Fields(`
		cmd/luxo/internal/changes/contracts.go cmd/luxo/internal/changes/contracts_test.go
		cmd/luxo/internal/changes/facts.go cmd/luxo/internal/changes/relations.go
		cmd/luxo/internal/changes/relations_test.go cmd/luxo/internal/changes/report.go
		cmd/luxo/internal/changes/report_bench_test.go cmd/luxo/internal/changes/schema_types.go
		cmd/luxo/internal/changes/snapshot.go cmd/luxo/internal/changes/snapshot_test.go
		docs/reference.md docs/reference.zh.md internal/wire/contract.go internal/wire/contract_test.go
		pkg/codegen/identifiers.go pkg/lockfile/compatibility.go pkg/lockfile/contract_test.go
		pkg/lockfile/lockfile.go pkg/lockfile/read.go pkg/lockfile/read_test.go pkg/lockfile/update.go
		pkg/lockfile/update_test.go pkg/lockfile/validation.go pkg/lockfile/validation_test.go
	`)
	for _, order := range []string{"forward", "reverse"} {
		t.Run(order, func(t *testing.T) {
			const object = " 0123456789abcdef0123456789abcdef01234567"
			var changes strings.Builder
			for _, path := range paths {
				changes.WriteString(":100644 100644" + object + object + " M\x00" + path + "\x00")
			}
			command := exec.CommandContext(t.Context(), "bash", "classify-ci-scope.sh", "--with-race")
			command.Stdin = strings.NewReader(changes.String())
			if output, err := command.CombinedOutput(); err != nil || string(output) != "go-interop\n" {
				t.Fatalf("scope = %q, %v, want go-interop with full race coverage", output, err)
			}
		})
		slices.Reverse(paths)
	}
}

func TestCIScopeRunsProductChecksForUnclassifiedRevisions(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["pr-test-scope"]
	if job.If != "" || len(job.Steps) != 2 {
		t.Fatal("scope must classify the verified PR merge before running tests")
	}
	step := job.Steps[1]
	if job.Outputs["kind"] != "${{ steps.classification.outputs.kind }}" || step.If != "" || step.ContinueOnError {
		t.Fatal("missing the classification output used by the test jobs")
	}
	for _, test := range []struct {
		name, adjustment, want string
	}{
		{"matching benchmark changes", "", "benchmark-only"},
		{"unrecognized checker group", "export CLASSIFIER_OUTPUT=checks-unknown\n", "full"},
		{"checker failure", "export DIFF_PATH=scripts/check_test.py DIFF_FAILED=1\n", "full"},
		{"main checker without proof", "export EVENT_NAME=push ONLY_PARENT=1 EVENT_HEAD_SHA= CI_READ_TOKEN=fixture DIFF_PATH=scripts/check_test.py\n", "checks-only"},
		{"matching benchmark layout", "export DIFF_PATH=internal/benchlayout/profile.go\n", "benchmark-only"},
		{"trusted React source", "export DIFF_PATH=packages/react/src/use-query.ts\n", "react-only"},
		{"trusted main push", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 DIFF_PATH=packages/react/src/use-query.ts\n", "react-only"},
		{"comparison main push needs its own check", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture MATCH=1 DIFF_PATH=benchmark/compare/fixture/echo.luxo\n", "comparison-only"},
		{"non-contiguous comparison push", "export EVENT_NAME=push EVENT_BASE_SHA=$EVENT_HEAD_SHA ONLY_PARENT=1 DIFF_PATH=benchmark/compare/fixture/echo.luxo\n", "full"},
		{"identical tested merge", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture MATCH=1\n", "verified-merge"},
		{"changed CI implementation", "export EVENT_NAME=push ONLY_PARENT=1 CI_READ_TOKEN=fixture MATCH=1 CI_CHANGED=1 DIFF_PATH=.github/workflows/test.yml\n", "full"},
		{"unknown prior checks", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/query.go\n", "full"},
		{"tests with no merge proof", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/query_test.go\n", "full"},
		{"tools without merge proof", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/lsp/token.go\n", "full"},
		{"tested CLI", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=cmd/luxo/gen.go REQUIRE_SCOPE=go-only MATCH=1\n", "verified-merge"},
		{"tested Go tests", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/query_test.go REQUIRE_SCOPE=go-only MATCH=1\n", "verified-merge"},
		{"eligible tested merge", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/query.go REQUIRE_SCOPE=go-interop MATCH=1\n", "verified-merge"},
		{"selection needs proof on main", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/lux/api/binary.go\n", "full"},
		{"selection with interop proof", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/lux/api/binary.go REQUIRE_SCOPE=go-interop MATCH=1\n", "verified-merge"},
		{"wire change rejects interop proof", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/lux/api/protocol.go REQUIRE_SCOPE=go-interop MATCH=1\n", "full"},
		{"unrelated SDK proof", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=VERSION REQUIRE_SCOPE=go-interop MATCH=1\n", "full"},
		{"classification failed", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/handler.go DIFF_FAILED=1 REQUIRE_SCOPE=go-interop MATCH=1\n", "full"},
		{"PR cannot reuse a run", "export MATCH=1 CI_READ_TOKEN=fixture DIFF_PATH=pkg/codegen/query.go\n", "go-interop"},
		{"main merge", "export EVENT_NAME=push EVENT_HEAD_SHA= DIFF_PATH=packages/dart/lib/src/client.dart\n", "dart-only"},
		{"non-contiguous push", "export EVENT_NAME=push EVENT_BASE_SHA=$EVENT_HEAD_SHA ONLY_PARENT=1\n", "full"},
		{"invalid PR parent count", "export ONLY_PARENT=1\n", "full"},
		{"other event", "export EVENT_NAME=workflow_dispatch\n", "full"},
		{"matching docs", "export DIFF_PATH=docs/reference.md\n", "docs-only"},
		{"unavailable checkout", "export CHECKOUT_OUTCOME=failure\n", "full"},
		{"unavailable baseline helper", "export MISSING_HELPER=1\n", "full"},
		{"invalid tested revision", "export TESTED_SHA=unexpected\n", "full"},
		{"different tested base", "export EVENT_BASE_SHA=$EVENT_HEAD_SHA\n", "full"},
		{"different tested head", "export EVENT_HEAD_SHA=$EVENT_BASE_SHA\n", "full"},
		{"incomplete diff", "export DIFF_FAILED=1\n", "full"},
		{"product path", "export DIFF_PATH=pkg/lux/codec/wire.go\n", "full"},
		{"unlisted layout path", "export DIFF_PATH=internal/benchlayout/new.go\n", "full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := runCIScopeWorkflowStep(t, step.Run, test.adjustment); !strings.HasPrefix(got, "kind="+test.want+"\n") {
				t.Fatalf("classification output = %q, want %q", got, test.want)
			}
		})
	}
}

func runCIScopeWorkflowStep(t *testing.T, step, adjustment string) string {
	t.Helper()
	fixture := newQualityFixture(t)
	fixture.write(t, "trusted-classifier.sh", readQualityFile(t, "classify-ci-scope.sh"))
	fixture.tool(t, "python3", `
  [ "${MATCH:-}" = 1 ] && [ "$1" = -I ] && [ "$2" = scripts/verified_merge.py ] || exit 1
  [ -z "${REQUIRE_SCOPE:-}" ] || [ "${CI_TEST_SCOPE:-}" = "$REQUIRE_SCOPE" ] || exit 1
  [ -z "${REQUIRE_RACE_SCOPE:-}" ] || [ "${CI_RACE_SCOPE:-}" = "$REQUIRE_RACE_SCOPE" ] || exit 1
  printf '42 %s-7-%s\n' "${PROOF_TYPE:-coverage}" "$ACTUAL_HEAD_SHA"`, false)
	fixture.tool(t, "bash", "exec /bin/bash \"$@\"", false)
	fixture.tool(t, "git", `
case "$1" in
  diff-index) [ "${CI_CHANGED:-}" != 1 ] ;;
  rev-parse) printf '%s\n' eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee ;;
  rev-list) if [ "${ONLY_PARENT:-}" = 1 ]; then printf '%s %s\n' "$TESTED_SHA" "$ACTUAL_BASE_SHA"; exit 0;fi
    printf '%s %s %s\n' "$TESTED_SHA" "$ACTUAL_BASE_SHA" "$ACTUAL_HEAD_SHA" ;;
  show)
    [ "${MISSING_HELPER:-}" != 1 ] || exit 128
    [ "$2" = "$ACTUAL_BASE_SHA:scripts/classify-ci-scope.sh" ] || exit 2
    if [ -n "${CLASSIFIER_OUTPUT:-}" ]; then
      # Drain the diff before exiting so pipefail sees the actual git status.
      printf '%s\n' '/bin/cat >/dev/null' 'printf "%s\n" "$CLASSIFIER_OUTPUT"'
      exit 0
    fi
    /bin/cat trusted-classifier.sh ;;
  diff)
    # Exercise the pipe when the diff exceeds its buffer.
    count=${DIFF_RECORDS:-1}
    while [ "$count" -gt 0 ]; do
      printf ':100644 100644 %s %s M\000%s\000' "$ACTUAL_BASE_SHA" "$ACTUAL_HEAD_SHA" "$DIFF_PATH"
      count=$((count - 1))
    done
    [ "${DIFF_FAILED:-}" != 1 ] ;;
  *) exit 2 ;;
esac`, false)
	const setup = `
export EVENT_NAME=pull_request GITHUB_OUTPUT=output
export CHECKOUT_OUTCOME=success
export TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export EVENT_BASE_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export EVENT_HEAD_SHA=cccccccccccccccccccccccccccccccccccccccc
export ACTUAL_BASE_SHA=$EVENT_BASE_SHA ACTUAL_HEAD_SHA=$EVENT_HEAD_SHA
export DIFF_PATH=scripts/benchplan/inventory.go
`
	if output, log, err := fixture.run(t, setup+adjustment+step); err != nil {
		t.Fatalf("scope resolver failed: %v\n%s\n%s", err, output, log)
	}
	return readQualityFile(t, string(fixture)+"/output")
}

func TestCIRaceScopeWorkflowFallsBackWithoutTrustedEvidence(t *testing.T) {
	step := readQualityWorkflow(t).Jobs["pr-test-scope"].Steps[1]
	const push = "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture DIFF_PATH=cmd/luxo/gen.go\n"
	for _, test := range []struct{ name, adjustment, want string }{
		{"old classifier", "export CLASSIFIER_OUTPUT=go-only DIFF_RECORDS=4096\n", "kind=go-only\nts=skip\ndart=skip\nkotlin=skip\n"},
		{"unrecognized plan", "export CLASSIFIER_OUTPUT='go-interop none'\n", "kind=full\n"},
		{"extra output", "export CLASSIFIER_OUTPUT='go-only none extra'\n", "kind=full\n"},
		{"incomplete CLI diff", "export DIFF_PATH=cmd/luxo/gen.go DIFF_FAILED=1\n", "kind=full\n"},
		{"push without proof", push, "kind=full\n"},
		{"push with unmatched proof", push + "export MATCH=1 REQUIRE_RACE_SCOPE=compiler\n", "kind=full\n"},
		{"push with matching proof", push + "export MATCH=1 REQUIRE_RACE_SCOPE=none\n",
			"kind=verified-merge\nproof=42 coverage-7-cccccccccccccccccccccccccccccccccccccccc\ngo=skip\nlint=skip\nperformance=skip\nts=skip\ndart=skip\nkotlin=skip\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := runCIScopeWorkflowStep(t, step.Run, test.adjustment); got != test.want {
				t.Fatalf("classification output = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCISelectsOnlyIndependentChecks(t *testing.T) {
	workflow := readQualityWorkflow(t)
	scope := workflow.Jobs["pr-test-scope"]
	step := scope.Steps[1]
	for _, tc := range []struct{ path, kind, skip string }{
		{"packages/react/src/use-mutation.ts", "react-only", "go lint performance dart kotlin"},
		{"packages/client/src/client.ts", "typescript-only", "go lint performance dart kotlin"},
		{"packages/vite-plugin/src/plugin.ts", "typescript-only", "go lint performance dart kotlin"},
		{"packages/vite-plugin/src/fixtures/go-consumer.ts.txt", "typescript-only", "go lint performance dart kotlin"},
		{"packages/dart/test/fixtures/go_consumer.dart.txt", "dart-only", "go lint performance ts kotlin"},
		{"packages/dart/test/client_test.dart", "dart-only", "go lint performance ts kotlin"},
		{"packages/kotlin/src/test/Auth.kt", "kotlin-only", "go lint performance ts dart"},
		{"README_CN.md", "docs-only", "go lint performance ts dart kotlin"},
		{"scripts/benchgate/report.go", "benchmark-only", "go ts dart kotlin"},
		{"scripts/changed_go.py", "checks-only", "go performance ts dart kotlin"},
		{"scripts/quality_test.go", "checks-only", "go performance ts dart kotlin"},
		{"scripts/changed_sdk.py", "checks-dart", "go performance ts kotlin"},
		{"packages/kotlin/gradle-plugin/build.gradle.kts", "checks-kotlin", "go performance ts dart"},
		{"benchmark/compare/postgres/gqlgen-pg/schema.graphqls", "comparison-only", "go performance ts dart kotlin"},
		{"benchmark/compare/internal/load/request.go", "comparison-only", "go performance ts dart kotlin"},
		{"benchmark/compare/postgres/gqlgen-pg/go.mod", "full", ""},
		{"benchmark/compare/fixture/posts.luxo", "comparison-only", "go performance ts dart kotlin"},
		{"benchmark/compare/fixture/list/compare_test.go.txt", "comparison-only", "go performance ts dart kotlin"},
		{"benchmark/compare/stage_release.py", "comparison-only", "go performance ts dart kotlin"},
		{"go.work.sum", "full", ""},
		{"scripts/setup-modules.sh", "full", ""},
		{"pkg/lsp/server.go", "go-only", "ts dart kotlin compiler_race runtime_race fuzz"},
		{"cmd/luxo/gen.go", "go-only", "ts dart kotlin compiler_race runtime_race fuzz"},
		{"pkg/codegen/query_test.go", "go-only", "ts dart kotlin runtime_race"},
		{"pkg/lexer/lexer.go", "go-interop", "runtime_race"},
		{"pkg/lux/queue/memory_test.go", "go-only", "ts dart kotlin"},
		{"pkg/codegen/query.go", "go-interop", "runtime_race"},
		{"internal/wire/contract.go", "go-interop", ""},
		{"pkg/lockfile/read.go", "go-interop", ""},
		{"pkg/lux/api/protocol.go", "full", ""},
		{"scripts/classify-ci-scope.sh", "full", ""},
		{".github/workflows/test.yml", "full", ""},
	} {
		t.Run(tc.kind+"/"+tc.path, func(t *testing.T) {
			result := runCIScopeWorkflowStep(t, step.Run, "export DIFF_PATH="+tc.path+"\n")
			want := "kind=" + tc.kind + "\n"
			for _, group := range strings.Fields(tc.skip) {
				want += group + "=skip\n"
				if scope.Outputs[group] != "${{ steps.classification.outputs."+group+" }}" {
					t.Errorf("missing %s output", group)
				}
			}
			if result != want {
				t.Fatalf("check routing = %q, want %q", result, want)
			}
		})
	}
	for name, group := range map[string]string{
		"go-coverage": "go", "codegen-coverage": "go", "race": "go", "runtime-race": "go", "external-go-consumer": "go", "fuzz": "go", "lint": "lint",
		"sdk-ts": "ts", "sdk-dart": "dart", "sdk-kotlin": "kotlin",
	} {
		job := workflow.Jobs[name]
		guard := scopeGuard(group)
		if extra := map[string]string{"race": "compiler_race", "runtime-race": "runtime_race", "fuzz": "fuzz"}[name]; extra != "" {
			guard += " && " + scopeGuard(extra)
		}
		if job.Needs.Value != "pr-test-scope" || job.ContinueOnError || job.If != "${{ !cancelled() && github.event_name != 'workflow_dispatch' && "+guard+" }}" {
			t.Errorf("%s must run unless its scope was explicitly excluded", name)
		}
	}
	if _, ok := workflow.Jobs["sdk-swift-native"]; ok {
		t.Fatal("regular CI must not acquire a Mac")
	}
	body := readQualityFile(t, "../.github/workflows/test.yml")
	for _, part := range []string{
		"EVENT_NAME: ${{ github.event_name }}",
		"EVENT_BASE_SHA: ${{ github.event.pull_request.base.sha || github.event.before }}",
		`package: ${{ fromJSON(needs.pr-test-scope.result == 'success' && (needs.pr-test-scope.outputs.kind == 'react-only' && '["react"]' || github.event_name == 'pull_request' && needs.pr-test-scope.outputs.kind == 'go-interop' && '["vite-plugin"]') || '["client","react","vite-plugin"]') }}`,
	} {
		if !strings.Contains(body, part) {
			t.Errorf("missing workflow binding %q", part)
		}
	}
}

func TestCIGoInteropViteBuildsClientAndRunsTheFullPackageSuite(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["sdk-ts"]
	want := map[string]struct{ condition, directory, run string }{
		"Build client dependency for SDK consumers": {"matrix.package != 'client'", "packages/client", "pnpm install --frozen-lockfile\npnpm build"},
		"Test and build package":                    {"", "packages/${{ matrix.package }}", "pnpm test\npnpm build"},
	}
	for _, step := range job.Steps {
		if expected, ok := want[step.Name]; ok {
			if step.ContinueOnError || step.If != expected.condition || step.WorkingDirectory != expected.directory ||
				strings.TrimSpace(step.Run) != expected.run {
				t.Errorf("unexpected Vite prerequisite or test step: %+v", step)
			}
			delete(want, step.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing Vite prerequisites or tests: %v", want)
	}
}

func TestCIChecksIndependentChangedModules(t *testing.T) {
	lint := readQualityWorkflow(t).Jobs["lint"]
	if lint.Steps[0].With["fetch-depth"] != "2" {
		t.Fatal("lint must have the tested merge and its first parent without fetching history")
	}
	const name = "Check independent Go modules"
	if run := performanceStep(t, "lint", name); run != `./scripts/check --independent --base "$EVENT_BASE_SHA"` {
		t.Fatalf("independent module checks = %q", run)
	}
	installedComplexityChecker := false
	for _, step := range lint.Steps {
		if step.Name == "Install Go complexity checker" {
			installedComplexityChecker = strings.Contains(step.Run, "go install github.com/fzipp/gocyclo/cmd/gocyclo@")
		}
		if step.Name == name {
			if !installedComplexityChecker {
				t.Fatal("independent module checks require gocyclo before checking handwritten comparison files")
			}
			if step.If != "" || step.Env["EVENT_BASE_SHA"] != "${{ github.event.pull_request.base.sha || github.event.before }}" {
				t.Fatal("independent module checks must compare with the event baseline, including multi-commit pushes")
			}
		}
	}
}

func scopeGuard(group string) string {
	return "(needs.pr-test-scope.result != 'success' || needs.pr-test-scope.outputs." + group + " != 'skip')"
}

const coreLintGuard = "${{ needs.pr-test-scope.result != 'success' || needs.pr-test-scope.outputs.kind != 'comparison-only' }}"

func TestCIComparisonOnlyRunsIndependentLint(t *testing.T) {
	lint := readQualityWorkflow(t).Jobs["lint"]
	coreSteps := map[string]bool{
		"Configure local module graph": true, "Vet": true, "Gofmt check": true, "Gocyclo check": true, "Build": true,
	}
	if lint.Steps[0].With["ref"] != "${{ github.sha }}" || len(lint.Services) != 0 {
		t.Fatal("the isolated checks must use the same tested revision and require no services")
	}
	for _, step := range lint.Steps {
		if coreSteps[step.Name] {
			if step.If != coreLintGuard || step.ContinueOnError {
				t.Errorf("lint/%s must run unless a successful classification checks only the comparison", step.Name)
			}
			delete(coreSteps, step.Name)
		} else if step.If != "" || step.ContinueOnError {
			t.Errorf("lint/%s must also run for comparison changes", step.Name)
		}
	}
	if len(coreSteps) != 0 {
		t.Fatalf("missing core lint steps: %v", coreSteps)
	}
}

func TestCIOnlySupersedesOlderRunsOnTheSamePullRequest(t *testing.T) {
	concurrency := readQualityWorkflow(t).Concurrency
	// A shared group can replace a pending push even with cancellation off.
	const group = "${{ github.workflow }}-${{ github.event_name }}-${{ github.event.pull_request.number || github.run_id }}"
	if concurrency.Group != group || concurrency.Cancel != "${{ github.event_name == 'pull_request' }}" {
		t.Fatalf("preserve every main and qualification run: %+v", concurrency)
	}
}

func TestBackendPRRetainsSDKInterop(t *testing.T) {
	const own = "${{ needs.pr-test-scope.result != 'success' || needs.pr-test-scope.outputs.kind != 'go-interop' }}"
	workflow := readQualityWorkflow(t)
	required := map[string]string{
		"Test SDK": own,
		"Test JavaScript and Wasm precision and WebSocket adapter": own,
		"Test Kotlin SDK and Gradle plugin":                        own,
		"Test external Kotlin consumer":                            own,
		"Test Go interoperability":                                 "${{ needs.pr-test-scope.result == 'success' && needs.pr-test-scope.outputs.kind == 'go-interop' }}",
	}
	for _, job := range []string{"sdk-dart", "sdk-kotlin"} {
		for _, step := range workflow.Jobs[job].Steps {
			if when, ok := required[step.Name]; ok {
				if step.If != when || step.ContinueOnError {
					t.Errorf("unexpected condition or non-blocking check %s: %s", step.Name, step.If)
				}
				delete(required, step.Name)
			}
			if strings.Contains(step.Run, "./tests/sdk-interop") && step.If != "" {
				t.Errorf("real Kotlin consumer must run in both modes: %s", step.Name)
			}
			if step.Name == "Test Go interoperability" && (job != "sdk-dart" ||
				step.Run != "dart test --concurrency=1 test/go_interop_test.dart") {
				t.Errorf("Dart must exercise the real Go consumer: %s", step.Run)
			}
		}
	}
	if len(required) > 0 {
		t.Fatalf("missing required SDK test steps: %v", required)
	}
}

func TestCICheckerScopeRunsProjectRules(t *testing.T) {
	for _, step := range readQualityWorkflow(t).Jobs["project-checks"].Steps {
		if step.Name == "Test local checkers and project rules" && !step.ContinueOnError &&
			step.If == "startsWith(needs.pr-test-scope.outputs.kind, 'checks-')" &&
			step.Run == "GOWORK=off go test ./scripts -count=1" {
			return
		}
	}
	t.Fatal("checker changes must run the actual local checks and release tests")
}

func TestCIScopeRetainsLightweightChecks(t *testing.T) {
	workflow := readQualityWorkflow(t)
	job := workflow.Jobs["project-checks"]
	if job.Needs.Value != "pr-test-scope" || job.If != "${{ needs.pr-test-scope.outputs.kind == 'docs-only' || needs.pr-test-scope.outputs.kind == 'benchmark-only' || startsWith(needs.pr-test-scope.outputs.kind, 'checks-') }}" || job.ContinueOnError || len(job.Services) != 0 {
		t.Fatal("documentation, checker and benchmark changes must run isolated checks")
	}
	if job.Steps[0].With["fetch-depth"] != "2" {
		t.Fatal("document checks need the same verified first parent as the scope decision")
	}
	checks := map[string]string{"docs-only": "./scripts/check --base HEAD^1", "benchmark-only": "go test ./scripts/... ./internal/benchlayout"}
	for _, step := range job.Steps {
		for kind, command := range checks {
			if strings.Contains(step.Run, command) && !step.ContinueOnError && step.If == "needs.pr-test-scope.outputs.kind == '"+kind+"'" {
				delete(checks, kind)
			}
		}
	}
	if len(checks) != 0 {
		t.Fatalf("missing scoped checks %v", checks)
	}
	for _, job := range []string{"go-coverage", "codegen-coverage", "test"} {
		for _, step := range workflow.Jobs[job].Steps {
			if step.Name == "Save the tested profiles for main" && step.If == "github.event_name == 'pull_request'" && !step.ContinueOnError {
				continue
			}
			if step.ContinueOnError || step.If != "" && step.If != "always()" {
				t.Errorf("mandatory test step %s/%q may be skipped", job, step.Name)
			}
		}
	}
}

func TestCIMergeProof(t *testing.T) {
	if out, err := exec.Command("python3", "-B", "verified_merge_test.py").CombinedOutput(); err != nil {
		t.Fatalf("merge verification: %v\n%s", err, out)
	}
	job := readQualityWorkflow(t).Jobs["pr-test-scope"]
	if job.Steps[1].Env["CI_READ_TOKEN"] != "${{ github.event_name == 'push' && github.token || '' }}" {
		t.Fatal("only main pushes can look up completed pull request runs")
	}
	workflow := readQualityWorkflow(t)
	saved, uploaded := false, false
	for _, step := range workflow.Jobs["test"].Steps {
		if step.Name == "Save the tested profiles for main" {
			saved = step.With["name"] == "coverage-${{ github.event.number }}-${{ github.sha }}" && step.With["include-hidden-files"] == "true" && step.With["overwrite"] == "true"
		}
	}
	restore := workflow.Jobs["main-coverage"]
	for _, step := range restore.Steps {
		if step.Uses == "codecov/codecov-action@v7" && step.With["fail_ci_if_error"] == "true" && step.With["use_oidc"] == "true" {
			uploaded = true
		}
	}
	if !saved || !uploaded || restore.If != "github.event_name == 'push' && needs.pr-test-scope.outputs.kind == 'verified-merge'" {
		t.Fatal("main must publish the verified PR coverage for the merged commit")
	}
	result := runCIScopeWorkflowStep(t, job.Steps[1].Run, "export EVENT_NAME=push ONLY_PARENT=1 CI_READ_TOKEN=fixture MATCH=1\n")
	if result != "kind=verified-merge\nproof=42 coverage-7-"+strings.Repeat("c", 40)+"\ngo=skip\nlint=skip\nperformance=skip\nts=skip\ndart=skip\nkotlin=skip\n" {
		t.Errorf("expected just the merge proof, got %q", result)
	}
}

func TestCIReusedCoverageIsComplete(t *testing.T) {
	step := performanceStep(t, "main-coverage", "Restore only the six verified coverage profiles")
	const setup = `
set -euo pipefail
export RUNNER_TEMP="$PWD" PROOF='42 coverage-7-cccccccccccccccccccccccccccccccccccccccc'
export PATH="$PATH:/usr/bin:/bin"
gh() {
  [[ "$*" == "run download 42 --name coverage-7-cccccccccccccccccccccccccccccccccccccccc --dir "* ]] || return 2
  mkdir -p "$7/.tmp"
  for file in coverage.out .tmp/decimal-386-coverage.out {s3,redis,nats,pg}-coverage.out; do
    printf 'mode: set\n' > "$7/$file"
  done
  printf 'ignored' > "$7/extra"
  case "$SCENARIO" in
    incomplete) rm "$7/pg-coverage.out" ;;
    malformed) printf 'invalid\nmode: set\n' > "$7/coverage.out" ;;
    symlink) ln -sf coverage.out "$7/s3-coverage.out" ;;
    unavailable) return 7 ;;
  esac
}
`
	for _, mode := range []string{"complete", "incomplete", "malformed", "symlink", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newQualityFixture(t)
			out, _, err := fixture.run(t, "SCENARIO="+mode+"\n"+setup+step+"\ntest ! -e extra\n")
			if (err == nil) != (mode == "complete") {
				t.Fatalf("unexpected profile restore result: %v\n%s", err, out)
			}
		})
	}
}

func TestCISDKMergeProof(t *testing.T) {
	step := readQualityWorkflow(t).Jobs["pr-test-scope"].Steps[1]
	if step.Name != "Classify ${{ github.event.pull_request.number || 'push' }} at ${{ github.sha }}" {
		t.Fatal("the PR classification step must record the actual tested merge")
	}
	const verified = "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 CI_READ_TOKEN=fixture MATCH=1 PROOF_TYPE=sdk\n"
	for _, file := range []string{
		"packages/react/src/use-query.ts", "packages/client/src/transport.ts",
		"packages/dart/lib/src/transport.dart", "packages/kotlin/src/main/kotlin/com/luxo/client/Codegen.kt",
		"scripts/changed_go.py", "scripts/changed_sdk.py", "packages/kotlin/gradle-plugin/build.gradle.kts",
	} {
		adjustment := verified + "export DIFF_PATH=" + file + "\n"
		if got := runCIScopeWorkflowStep(t, step.Run, adjustment); got != "kind=verified-sdk\ngo=skip\nlint=skip\nperformance=skip\nts=skip\ndart=skip\nkotlin=skip\n" {
			t.Errorf("expected an SDK merge without coverage upload for %s, got %q", file, got)
		}
	}
	for _, file := range []string{"pkg/semantic/query.go", "pkg/lux/codec/wire.go", "VERSION"} {
		if got := runCIScopeWorkflowStep(t, step.Run, verified+"export DIFF_PATH="+file+"\n"); got != "kind=full\n" {
			t.Errorf("SDK evidence cannot skip Go checks for %s: %q", file, got)
		}
	}
}

func TestMobileScopesIncludePublicSDKExamples(t *testing.T) {
	for job, condition := range map[string]string{
		"sdk-kotlin": "needs.pr-test-scope.outputs.kind == 'kotlin-only'",
		"sdk-dart":   "needs.pr-test-scope.outputs.kind == 'dart-only' && matrix.dart == '3.13.4'",
	} {
		found := false
		for _, step := range readQualityWorkflow(t).Jobs[job].Steps {
			if step.Name == "Check mobile SDK examples" && step.If == condition && !step.ContinueOnError &&
				step.Run == "GOWORK=off go test ./scripts -run '^Test(SDKInstallationExamplesMatchCandidate|SDKLocalEndpointsMatchScaffold|DartREADMEGeneratedClientQuickStart)$' -count=1" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s must check the scaffold and SDK examples on a scoped run", job)
		}
	}
}

func TestEditorRunsNativeMacChecksOnRequest(t *testing.T) {
	body := readQualityFile(t, "../.github/workflows/vscode.yml")
	if !strings.Contains(body, "  workflow_dispatch:") || !strings.Contains(body, `os: ${{ fromJSON(github.event_name == 'workflow_dispatch' && '["ubuntu-latest","windows-latest","macos-latest"]' || '["ubuntu-latest","windows-latest"]') }}`) {
		t.Fatal("macOS editor validation must be available without blocking automatic checks")
	}
}

// Use real Git trees so a narrow list of paths alone cannot authorize the
// stand-alone SDK cut. The workflow loads the base revision's classifier.
func sdkInputFixture(t *testing.T) qualityFixture {
	t.Helper()
	f := performanceGitFixture(t)
	f.write(t, "scripts/classify-ci-scope.sh", readQualityFile(t, "classify-ci-scope.sh"))
	f.write(t, "bin/bash", "#!/bin/sh\nexec /bin/bash \"$@\"\n")
	out, _, err := f.run(t, `set -euo pipefail
mkdir -p .github/workflows packages/client tests/sdk-interop pkg/lux/codec/testdata \
  pkg/lux/api pkg/lockfile internal/wire pkg/codegen pkg/semantic
for file in .github/workflows/test.yml .node-version VERSION LICENSE NOTICE go.mod go.sum \
  packages/client/sdk.ts tests/sdk-interop/main.go pkg/lux/codec/testdata/protocol-v1.json \
  scripts/changed_sdk.py scripts/check-node.sh scripts/setup-modules.sh pkg/lux/api/binary_plan.go pkg/codegen/handler.go; do
  echo first > "$file"
done
git add .github .node-version VERSION LICENSE NOTICE go.mod go.sum packages tests pkg internal scripts
git write-tree > .git/sdk-base
`)
	if err != nil {
		t.Fatalf("prepare SDK inputs: %v\n%s", err, out)
	}
	return f
}

const sdkTreeEnv = `set -euo pipefail
export EVENT_NAME=pull_request CHECKOUT_OUTCOME=success GITHUB_OUTPUT=outputs
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
base=$(cat .git/sdk-base)
export EVENT_BASE_SHA=$(git commit-tree "$base" -m base)
git read-tree "$base"
`

func TestCIScopeChecksStandaloneSDKInputs(t *testing.T) {
	f := sdkInputFixture(t)
	step := readQualityWorkflow(t).Jobs["pr-test-scope"].Steps[1]
	for _, tc := range []struct{ change, want string }{
		{"pkg/lux/api/binary_plan.go pkg/lux/api/wide_test.go pkg/semantic/analyzer.go", "go-interop"},
		{"pkg/lux/codec/array.go", "go-interop"},
		{"pkg/codegen/handler.go", "go-interop"},
		{"pkg/lockfile/snapshot.go internal/wire/public.go", "go-interop"},
		{"pkg/lux/api/wide.go packages/client/sdk.ts", "full"},
		{"pkg/lux/api/wide.go pkg/lux/codec/testdata/protocol-v1.json", "full"},
		{"pkg/lux/codec/testdata/fake.go", "full"},
		{"pkg/lux/api/wide.go tests/sdk-interop/main.go", "full"},
		{"pkg/lux/api/wide.go go.mod", "full"},
		{"pkg/lux/api/wide.go .github/workflows/test.yml", "full"},
		{"pkg/lux/api/wide.go scripts/changed_sdk.py", "full"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			prepare := sdkTreeEnv + "for file in " + tc.change + `; do
  printf '%s\n' "$file" >> "$file"
  git add "$file"
done
tree=$(git write-tree)
export EVENT_HEAD_SHA=$(git commit-tree "$tree" -p "$EVENT_BASE_SHA" -m head)
export TESTED_SHA=$(git commit-tree "$tree" -p "$EVENT_BASE_SHA" -p "$EVENT_HEAD_SHA" -m merge)
git update-ref --no-deref HEAD "$TESTED_SHA"
: > "$GITHUB_OUTPUT"
`
			out, _, err := f.run(t, prepare+step.Run+"\ncat \"$GITHUB_OUTPUT\"")
			if err != nil || !strings.HasSuffix(out, "kind="+tc.want+"\n") {
				t.Fatalf("expected %s with all backend jobs enabled: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestCIScopeCannotTrustPartialTransportDiff(t *testing.T) {
	f := sdkInputFixture(t)
	const probe = `git diff --raw -z --no-renames --no-abbrev "$base" "$go_tree" -- |
  bash scripts/classify-ci-scope.sh --with-race
`
	for _, tc := range []struct{ setup, want string }{
		{"", "go-interop"},
		{"export EVENT_NAME=push", "go-interop"},
		{"unset EVENT_BASE_SHA", "full"},
		{"export TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "full"},
		{"export TESTED_SHA=HEAD", "full"},
		{"export EVENT_NAME=workflow_dispatch", "full"},
		{"git update-index --force-remove VERSION\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"git update-index --force-remove VERSION\nexport TESTED_SHA=$(git write-tree) EVENT_BASE_SHA=$(git write-tree)", "full"},
		{"echo changed >> LICENSE\ngit add LICENSE\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"git update-index --force-remove NOTICE\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"echo changed >> scripts/check-node.sh\ngit add scripts\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"echo changed >> scripts/setup-modules.sh\ngit add scripts\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"echo changed >> packages/client/sdk.ts\ngit add packages\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"echo changed >> pkg/lux/codec/testdata/protocol-v1.json\ngit add pkg\nexport TESTED_SHA=$(git write-tree)", "full"},
		{"git update-index --force-remove pkg/lux/api/binary_plan.go\ngo_tree=$(git write-tree)\nexport TESTED_SHA=$go_tree", "full"},
	} {
		out, _, err := f.run(t, sdkTreeEnv+`echo transport >> pkg/lux/api/binary_plan.go
git add pkg/lux/api/binary_plan.go
go_tree=$(git write-tree)
export TESTED_SHA=$go_tree
`+tc.setup+"\n"+probe)
		if err != nil || out != tc.want+"\n" {
			t.Fatalf("setup %q: got %q, %v, want %s", tc.setup, out, err, tc.want)
		}
	}
}
