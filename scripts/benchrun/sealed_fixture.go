package main

import "github.com/light-speak/luxo/internal/benchlayout"

const semanticScopeLookupFilename = "scope_bench_test.go"
const semanticScopeLookupSHA = "c22d40bd6eac17128ac0bc65bfb8bc055548f5567599826d1cb204ad8bb38976"

// Changes to tests after newCompiler must preserve the projected helper.
const codegenCompileSourceSHA = "4a5fdb53694d84132be177cf1abc478dd572eef99989eef32d52c13c19003584"
const codegenCompileEncryptionSHA = "0a41b1e8281cb98200f261e51ba5eaa2296816a48b835418b3e9be17ed3a8a3c"
const codegenCompileSyntaxSHA = "f05f5a55250f5c2226228c79d1ec872b1b093164bbfee350428d63a84b1bc539"
const codegenCompilePaginationSHA = "6215ad36505fbd04856be2fdeef6e42b0f2dff980a8f1124d5d28e03274fcb1b"
const codegenCompileScopeSHA = "5b5e61781640bb7397cd792b9de9890f4bc2da055263ffefb94892df16899a85"
const codegenCompileAutomaticColumnsSHA = "cb107fe52ff20c03c30856fb55f09711855dcdffdf08e8227b38e1983fdb43ee"
const codegenCompileExplicitKeysSHA = "77e1068f3f21a9efe89f96507fc985563e6738be4a120d6bbc5ad2758734812b"
const codegenCompileScopeBlocksSHA = "bb5347d3f989ae78a5ce83dc1a5d8c5a1c8fbc249ea3f8e52e063ac5e0d1d26f"
const codegenCompileTimeNamespaceSHA = "751cf5a29feadf68a9b6266ee937472cc91f9dff3fdb3971cb80246d9e5854df"
const codegenCompileProjectionSHA = "ef72763ae65c312f522718994f5c3011ecd6f1e6b06fb1a50716ea36f8598981"

// Source revisions may move the retained helpers. The compact projection
// keeps their declaration bytes identical across both benchmark inputs.
const codegenHandlerSourceSHA = "b06a2a88624ded2d7579555bd540ac773c24deb97dbe307bc589e5507785b3f0"
const codegenHandlerLocalLimitSHA = "898db0c8bbe0b59c070468586ac6bd91ec040ed5a7af38b145739ab1cfbe3082"
const codegenHandlerWireSHA = "26365649dd5602fdaa9769d40cf5f23e9c9a44932a9cb07cb73897f7d3a19e6f"
const codegenHandlerSyntaxSHA = "76fbbc90d06b7a71a1f555e7fea38cab5bbb821e7d43154cb64ec6ab7a024d46"
const codegenHandlerAutomaticColumnsSHA = "f66190f05e1c0c7eaa9d462fb5990683df0f32d06e64558fc02c030702bd0912"
const codegenHandlerWriteValidationSHA = "c203b3032b71f978afaef6aa4e981b52933f521b0da05c3806398644d9b09be0"
const codegenHandlerExplicitKeysSHA = "5fe92c9df708f7e3fcee347408e65baa0df09633e6a8665305ef93afd0e950c5"
const codegenHandlerTransactionCallsSHA = "5f37e7f2b788bb29158f3eca038ef9f57efa13e770c595dfbfb38a1857a25e95"
const codegenHandlerQueryContractsSHA = "c6afcdfac64cca300ca2c8092d9d855a47bfb73248c1dce3ddd2a47c9addbd51"
const codegenHandlerAggregateLoadSHA = "3739c5b296fa68f2eeadfcc1da16a70d298c955975da62dea14be8c44eb9405b"
const codegenHandlerExtendedResolverSHA = "e197840c3b0ee934f96e5d0d24ef0636e77466b31a504edb2a8f4d82e058e252"
const codegenHandlerProjectionIndexSHA = "636747e9f3602c0f5785895d20f3ac43d4f922850d389d7683a95ca58b3f1026"
const codegenHandlerKeyBatchSHA = "5bbeac05b1227e7d7599d62c8fa3bc6f988319878ba8345790217eeab37276c5"
const codegenHandlerProjectionSHA = "3f09b46520e282f1c7b0b88864b43413767f02457e85a8ed7919034af2ebac73"
const codegenAuthSourceSHA = "aabfc4d4e76aa8a7e69721b62ce9c278f52b5f73404b958c77ffa6ba245a5758"
const codegenAuthWireSHA = "e372bc6f0bdda1eb10c9eb19ed827eebdc76455494bdff4de4e089e47f06ab45"
const codegenAuthSyntaxSHA = "94e0a66b004ed6f93d544bfe374c92e80fe29c036c906fde28e7fa242097b3a4"
const codegenAuthFixtureBatchSHA = "a6f722546a0438072a27e5f2a196633f9648777f3733c58c14ea6b7c111ce55d"
const codegenAuthProjectionSHA = "d1820367c0d22379726407530f5fbc171957069f40f2d7d09ba60cbb705b741e"

const sealedCompilerFixtureBindings = "\ncodegen-find-read-overlay-v1 codegen_bench_test.go=e78e8f6209b54ea83f55f336b46451625877d09e3017c0467caf25c852461a73 bca2f8c336051736ebb635ab0217f9c865e8551cd2126c1af5e706ffee2243d7" +
	"\ncodegen-find-read-overlay-v1 compile_test.go=" + codegenCompileProjectionSHA + " " + codegenCompileSourceSHA + " " + codegenCompileEncryptionSHA + " " + codegenCompileSyntaxSHA + " " + codegenCompilePaginationSHA + " " + codegenCompileScopeSHA + " " + codegenCompileAutomaticColumnsSHA + " " + codegenCompileExplicitKeysSHA + " " + codegenCompileScopeBlocksSHA + " " + codegenCompileTimeNamespaceSHA +
	"\ncodegen-find-read-overlay-v1 handler_test.go=" + codegenHandlerProjectionSHA + " " + codegenHandlerSourceSHA + " " + codegenHandlerLocalLimitSHA + " " + codegenHandlerWireSHA + " " + codegenHandlerSyntaxSHA + " " + codegenHandlerAutomaticColumnsSHA + " " + codegenHandlerWriteValidationSHA + " " + codegenHandlerExplicitKeysSHA + " " + codegenHandlerTransactionCallsSHA + " " + codegenHandlerQueryContractsSHA + " " + codegenHandlerAggregateLoadSHA + " " + codegenHandlerExtendedResolverSHA + " " + codegenHandlerProjectionIndexSHA + " " + codegenHandlerKeyBatchSHA +
	"\ncodegen-numeric-range-overlay-v1 compile_auth_test.go=" + codegenAuthProjectionSHA + " " + codegenAuthSourceSHA + " " + codegenAuthWireSHA + " " + codegenAuthSyntaxSHA + " " + codegenAuthFixtureBatchSHA +
	"\ncodegen-numeric-range-overlay-v1 numeric_literal_bench_test.go=7e978e414df41e93ff919b0396f81cdbd83ff3adaa4623881b40aff156762129 8f95bd3b1454ad4f190459b2a3184722ef7eef6717e53723ca8be5935e4ce05a" +
	"\ncodegen-numeric-range-overlay-v1 numeric_range_bench_test.go=e9c98c6cbdda0c1470ee30911b8825c935de96058689a30dfbdfe7350ac168ed e5068c469e3d1a2dd2472dc048ed2a6b19f2cfbecb7a351677e34229a2bda666" +
	"\nsemantic-event-snapshot-overlay-v1 event_contract_test.go=07f8dad5b54ebc212c0afcd207a96aca629cc4d6c9ca7093739f37b227fe6dda ac3fd6cf95db8f4ac2a51333c78aafeb8d319ab892f0b778b5f1c6d50a066f74" +
	"\n" + benchlayout.SemanticScopeLookupProfile + "-overlay-v1 " + semanticScopeLookupFilename + "=" + semanticScopeLookupSHA

var codegenFindReadFixtures = []pairedBenchmarkFixture{
	{name: "codegen_bench_test.go", sourceSHA: "bca2f8c336051736ebb635ab0217f9c865e8551cd2126c1af5e706ffee2243d7", projectionSHA: "e78e8f6209b54ea83f55f336b46451625877d09e3017c0467caf25c852461a73",
		imports: []string{"\"testing\"", "\"github.com/light-speak/luxo/pkg/ast\""}, functions: []string{"BenchmarkFindRead"}},
	{name: "compile_test.go", sourceSHA: codegenCompileSourceSHA, alternateSourceSHAs: []string{codegenCompileEncryptionSHA, codegenCompileSyntaxSHA, codegenCompilePaginationSHA, codegenCompileScopeSHA, codegenCompileAutomaticColumnsSHA, codegenCompileExplicitKeysSHA, codegenCompileScopeBlocksSHA, codegenCompileTimeNamespaceSHA}, projectionSHA: codegenCompileProjectionSHA,
		imports: []string{"\"strings\"", "\"github.com/light-speak/luxo/pkg/ast\""}, functions: []string{"newCompiler"}},
	{name: "handler_test.go", sourceSHA: codegenHandlerSourceSHA, alternateSourceSHAs: []string{codegenHandlerLocalLimitSHA, codegenHandlerWireSHA, codegenHandlerSyntaxSHA, codegenHandlerAutomaticColumnsSHA, codegenHandlerWriteValidationSHA, codegenHandlerExplicitKeysSHA, codegenHandlerTransactionCallsSHA, codegenHandlerQueryContractsSHA, codegenHandlerAggregateLoadSHA, codegenHandlerExtendedResolverSHA, codegenHandlerProjectionIndexSHA, codegenHandlerKeyBatchSHA},
		projectionSHA: codegenHandlerProjectionSHA, compactProjection: true,
		imports: []string{"\"github.com/light-speak/luxo/pkg/ast\"", "\"github.com/light-speak/luxo/pkg/token\""}, functions: []string{"testModel", "testField", "directive"}},
}

var codegenNumericRangeFixtures = []pairedBenchmarkFixture{
	{name: "compile_auth_test.go", sourceSHA: codegenAuthSourceSHA, alternateSourceSHAs: []string{codegenAuthWireSHA, codegenAuthSyntaxSHA, codegenAuthFixtureBatchSHA}, projectionSHA: codegenAuthProjectionSHA,
		imports: []string{"\"testing\"", "\"github.com/light-speak/luxo/pkg/ast\"", "\"github.com/light-speak/luxo/pkg/lexer\"", "\"github.com/light-speak/luxo/pkg/parser\"", "\"github.com/light-speak/luxo/pkg/semantic\""}, functions: []string{"analyzePermissionFixture"}},
	{name: "numeric_literal_bench_test.go", sourceSHA: "8f95bd3b1454ad4f190459b2a3184722ef7eef6717e53723ca8be5935e4ce05a", projectionSHA: "7e978e414df41e93ff919b0396f81cdbd83ff3adaa4623881b40aff156762129",
		imports: []string{}, functions: []string{}, variables: []string{"numericLiteralSourceSink"}},
	{name: "numeric_range_bench_test.go", sourceSHA: "e5068c469e3d1a2dd2472dc048ed2a6b19f2cfbecb7a351677e34229a2bda666", projectionSHA: "e9c98c6cbdda0c1470ee30911b8825c935de96058689a30dfbdfe7350ac168ed",
		imports: []string{"\"strings\"", "\"testing\""}, functions: []string{"BenchmarkNumericRangeValidation"}},
}

var semanticEventSnapshotFixtures = []pairedBenchmarkFixture{
	{name: "event_contract_test.go", sourceSHA: "ac3fd6cf95db8f4ac2a51333c78aafeb8d319ab892f0b778b5f1c6d50a066f74", projectionSHA: "07f8dad5b54ebc212c0afcd207a96aca629cc4d6c9ca7093739f37b227fe6dda",
		imports: []string{"\"fmt\"", "\"testing\"", "\"github.com/light-speak/luxo/pkg/ast\""}, functions: []string{"BenchmarkEventSnapshotContract"}},
}

func compilerProfileOverlay(root, pkg string, baseline bool, profile string) (string, func() error, error) {
	switch profile {
	case benchlayout.CodegenRelationLoaderProfile:
		return pairedBenchmarkOverlay(root, pkg, profile, codegenRelationLoaderFixture)
	case benchlayout.CodegenFindReadProfile:
		return pairedBenchmarkGroupOverlay(root, pkg, profile, codegenFindReadFixtures)
	case benchlayout.CodegenNumericRangeProfile:
		return pairedBenchmarkGroupOverlay(root, pkg, profile, codegenNumericRangeFixtures)
	case benchlayout.SemanticEventSnapshotProfile:
		return pairedBenchmarkGroupOverlay(root, pkg, profile, semanticEventSnapshotFixtures)
	case benchlayout.SemanticScopeLookupProfile:
		return signedBenchmarkTestOverlay(root, pkg, profile, map[string]signedBenchmarkTestFile{
			semanticScopeLookupFilename: {sourceSHA: semanticScopeLookupSHA},
		})
	default:
		return compileCompactBenchmarkOverlay(root, pkg, baseline, profile)
	}
}
