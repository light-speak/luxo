package scripts_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func candidateVersion(t *testing.T) string {
	t.Helper()
	version := strings.TrimSpace(readQualityFile(t, "../VERSION"))
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-beta\.[1-9][0-9]*$`).MatchString(version) {
		t.Fatalf("invalid beta candidate version %q", version)
	}
	return version
}

func TestSDKCandidateVersions(t *testing.T) {
	version := candidateVersion(t)
	for _, name := range []string{"client", "react", "vite-plugin"} {
		t.Run(name, func(t *testing.T) {
			var manifest struct {
				Version          string
				PeerDependencies map[string]string
			}
			if err := json.Unmarshal([]byte(readQualityFile(t, "../packages/"+name+"/package.json")), &manifest); err != nil {
				t.Fatal(err)
			}
			if manifest.Version != version {
				t.Errorf("%s version = %s, want %s", name, manifest.Version, version)
			}
			if name != "client" && manifest.PeerDependencies["@luxojs/client"] != version {
				t.Error("companion packages must require the exact candidate client")
			}
		})
	}
	var dart struct {
		Version      string
		Dependencies map[string]string
	}
	if err := yaml.Unmarshal([]byte(readQualityFile(t, "../packages/dart/pubspec.yaml")), &dart); err != nil {
		t.Fatal(err)
	}
	if dart.Version != version {
		t.Errorf("Dart version = %s, want %s", dart.Version, version)
	}
	http2 := strings.TrimSpace(dart.Dependencies["http2"])
	if http2 == "" || regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?$`).MatchString(http2) {
		t.Errorf("Dart http2 requires a compatible version range for pub publication, got %q", http2)
	}
}

func TestGoAdapterCandidateBindings(t *testing.T) {
	version := "v" + candidateVersion(t)
	internalRequirements := regexp.MustCompile(`(?m)^\s*(?:require\s+)?(github\.com/light-speak/luxo(?:/[^\s]+)?)\s+(v[^\s]+)`)
	for _, path := range []string{"cmd/luxo", "pkg/lux/pg", "pkg/lux/nats", "pkg/lux/cache/redis", "pkg/lux/storage/s3"} {
		t.Run(path, func(t *testing.T) {
			manifest := readQualityFile(t, "../"+path+"/go.mod")
			if !strings.HasPrefix(manifest, "module github.com/light-speak/luxo/"+path+"\n") {
				t.Fatal("module identity does not match its release tag prefix")
			}
			if !strings.Contains(manifest, "github.com/light-speak/luxo "+version+"\n") {
				t.Fatal("adapter must require the exact core candidate")
			}
			if strings.Contains(manifest, "replace ") {
				t.Fatal("published module must not depend on workspace replacements")
			}
			// Local replacements bypass both checksums when testing inside go.work.
			sums := readQualityFile(t, "../"+path+"/go.sum")
			for _, dependency := range internalRequirements.FindAllStringSubmatch(manifest, -1) {
				if dependency[2] != version {
					t.Errorf("%s requires %s at %s, want %s", path, dependency[1], dependency[2], version)
				}
				for _, suffix := range []string{"", "/go.mod"} {
					key := dependency[1] + " " + dependency[2] + suffix
					if !regexp.MustCompile("(?m)^" + regexp.QuoteMeta(key) + " h1:[A-Za-z0-9+/]{43}=$").MatchString(sums) {
						t.Errorf("%s/go.sum needs a checksum for %s", path, key)
					}
				}
			}
		})
	}
}

func TestCLIDarwinPublicationDependency(t *testing.T) {
	// The independently installed CLI must retain the Darwin file publication
	// dependency when Go prunes the module graph outside the workspace.
	requirement := regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/ebitengine/purego\s+(v[^\s]+)`)
	core := requirement.FindStringSubmatch(readQualityFile(t, "../go.mod"))
	cli := requirement.FindStringSubmatch(readQualityFile(t, "../cmd/luxo/go.mod"))
	if len(core) != 2 || len(cli) != 2 || cli[1] != core[1] {
		t.Fatalf("Darwin publication requires the same purego version in core and CLI: core=%q, CLI=%q", core, cli)
	}
}

func TestGoModuleReleaseTagsDocumented(t *testing.T) {
	version := "v" + candidateVersion(t)
	for _, document := range []string{"../README.md", "../README_CN.md"} {
		source := readQualityFile(t, document)
		for _, module := range []string{"cmd/luxo", "pkg/lux/pg", "pkg/lux/nats", "pkg/lux/cache/redis", "pkg/lux/storage/s3"} {
			if !strings.Contains(source, "`"+module+"/"+version+"`") {
				t.Errorf("%s must document the independent module tag %s/%s", document, module, version)
			}
		}
	}
}

func TestQuickStartPreparesPostgresBeforeRunning(t *testing.T) {
	for _, guide := range []struct{ path, heading string }{
		{"../docs/reference.md", "## Quick Start\n"},
		{"../docs/reference.zh.md", "## 快速开始\n"},
	} {
		_, body, found := strings.Cut(readQualityFile(t, guide.path), guide.heading)
		if !found {
			t.Fatalf("missing Quick Start in %s", guide.path)
		}
		body, _, _ = strings.Cut(body, "\n### ")
		gen := strings.Index(body, "\nluxo gen\n")
		migrate := strings.Index(body, "\nluxo migrate diff ")
		tidy := strings.Index(body, "\ngo mod tidy\n")
		run := strings.Index(body, "\nluxo run\n")
		if gen < 0 || migrate <= gen || tidy <= gen || run <= max(migrate, tidy) {
			t.Errorf("%s must generate the first migration and resolve imports before starting the app", guide.path)
		}
	}
}

func TestReleaseLicenses(t *testing.T) {
	license := readQualityFile(t, "../LICENSE")
	// https://www.apache.org/licenses/LICENSE-2.0.txt
	const apacheSHA256 = "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"
	if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(license))); digest != apacheSHA256 {
		t.Errorf("root LICENSE must match the Apache Software Foundation text: SHA-256 %s", digest)
	}
	notice := readQualityFile(t, "../NOTICE")
	if !strings.Contains(notice, "Copyright 2026 light-speak") {
		t.Error("root NOTICE must preserve the repository copyright")
	}
	for _, dir := range []string{"packages/client", "packages/react", "packages/vite-plugin", "packages/dart", "editors/vscode"} {
		t.Run(dir, func(t *testing.T) {
			if readQualityFile(t, "../"+dir+"/LICENSE") != license {
				t.Error("packaged LICENSE differs from the repository LICENSE")
			}
			if readQualityFile(t, "../"+dir+"/NOTICE") != notice {
				t.Error("packaged NOTICE differs from the repository NOTICE")
			}
		})
	}
	for _, dir := range []string{"cmd/luxo", "pkg/lux/pg", "pkg/lux/nats", "pkg/lux/cache/redis", "pkg/lux/storage/s3"} {
		t.Run(dir, func(t *testing.T) {
			// Go copies the root LICENSE into nested module archives, while NOTICE must be local.
			if readQualityFile(t, "../"+dir+"/NOTICE") != notice {
				t.Error("nested module NOTICE differs from the repository NOTICE")
			}
		})
	}
}

func TestNPMPackagesIncludeNotice(t *testing.T) {
	for _, name := range []string{"client", "react", "vite-plugin"} {
		t.Run(name, func(t *testing.T) {
			var manifest struct{ Files []string }
			if err := json.Unmarshal([]byte(readQualityFile(t, "../packages/"+name+"/package.json")), &manifest); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(manifest.Files, "NOTICE") {
				t.Error("npm files must include NOTICE")
			}
		})
	}
}

func TestKotlinCandidateVersionBindings(t *testing.T) {
	version := candidateVersion(t)
	build := readQualityFile(t, "../packages/kotlin/build.gradle.kts")
	if !strings.Contains(build, `version = file("../../VERSION").readText().trim()`) {
		t.Fatal("Kotlin publishing must use the shared candidate version")
	}
	plugin := readQualityFile(t, "../packages/kotlin/gradle-plugin/build.gradle.kts")
	for _, required := range []string{"version = rootProject.version", `"luxoVersion" to version.toString()`} {
		if !strings.Contains(plugin, required) {
			t.Errorf("Gradle plugin lost candidate binding %q", required)
		}
	}
	for _, path := range []string{"../tests/kotlin-consumer/build.gradle.kts", "../tests/sdk-interop/kotlin/build.gradle.kts"} {
		if !strings.Contains(readQualityFile(t, path), `implementation("com.luxo:luxo-client:`+version+`")`) {
			t.Errorf("consumer %s must declare the candidate coordinate", path)
		}
	}
}

func TestCoreAndSwiftCandidateBindings(t *testing.T) {
	version := candidateVersion(t)
	if !strings.Contains(readQualityFile(t, "../cmd/luxo/root.go"), `var Version = "`+version+`"`) {
		t.Error("CLI default must identify the current candidate, not an unrelated dev build")
	}
	if !strings.Contains(readQualityFile(t, "../pkg/codegen/init.go"), `const generatedLuxoVersion = "`+version+`"`) {
		t.Error("generated projects must require the current candidate modules")
	}
	for _, versionsMatch := range []bool{true, false} {
		t.Run(fmt.Sprint(versionsMatch), func(t *testing.T) {
			fixture := newSwiftNativeFixture(t)
			fixture.write(t, "VERSION", version)
			sdkVersion := version
			if !versionsMatch {
				sdkVersion += "-different"
			}
			fixture.write(t, "swift/VERSION", sdkVersion)
			_, _, err := fixture.runSwift(t, "version")
			if (err == nil) != versionsMatch {
				t.Fatalf("unexpected Swift candidate version check result: %v", err)
			}
		})
	}
}

func TestEditorLanguageServerCandidateBinding(t *testing.T) {
	version := candidateVersion(t)
	var manifest struct {
		LuxoCoreVersion string
	}
	if err := json.Unmarshal([]byte(readQualityFile(t, "../editors/vscode/package.json")), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.LuxoCoreVersion != version {
		t.Errorf("editor language server version = %q, want %q", manifest.LuxoCoreVersion, version)
	}
}

func TestKotlinBuildPluginHasExplicitBytecodeTarget(t *testing.T) {
	build := readQualityFile(t, "../packages/kotlin/gradle-plugin/build.gradle.kts")
	for _, required := range []string{
		"sourceCompatibility = JavaVersion.VERSION_26",
		"targetCompatibility = JavaVersion.VERSION_26",
		"jvmTarget.set(JvmTarget.JVM_26)",
	} {
		if !strings.Contains(build, required) {
			t.Errorf("build plugin must not inherit its bytecode target from the host: missing %q", required)
		}
	}
}

func TestSwiftCandidateCheckoutIsPinned(t *testing.T) {
	job := readSwiftNativeWorkflow(t).Jobs[swiftNativeCIJob]
	core, swift, pin := -1, -1, -1
	for index, step := range job.Steps {
		if step.ID == "swift-pin" {
			pin = index
			if step.If != "" || !strings.Contains(step.Run, swiftNativeScript+" swift-revision") || !strings.Contains(step.Run, "$GITHUB_OUTPUT") {
				t.Error("Swift checkout must read the approved exact SDK revision from the same script used locally")
			}
		}
		if step.Uses != "actions/checkout@v7" {
			continue
		}
		if step.With["persist-credentials"] != "false" || step.If != "" {
			t.Error("checkout must fail closed and avoid persisting credentials")
		}
		switch step.With["repository"] {
		case "":
			if core >= 0 || step.With["ref"] != "${{ github.sha }}" || step.With["path"] != "" {
				t.Error("core checkout must use the dispatched revision")
			}
			core = index
		case "light-speak/luxo-swift":
			if swift >= 0 || step.With["ref"] != "${{ steps.swift-pin.outputs.sha }}" || step.With["path"] != ".tmp/luxo-swift" {
				t.Error("Swift checkout must use the approved exact SDK revision and isolated path")
			}
			swift = index
		default:
			t.Errorf("unexpected checkout: %v", step.With)
		}
	}
	if core < 0 || pin <= core || swift <= pin {
		t.Fatal("Swift workflow must check out the exact core revision, read its approved SDK revision, then check out the SDK")
	}
	if revision := swiftNativeRevision(t); revision != "06c549997b7805d03b95afc169e77fb50e6d6abe" {
		t.Errorf("Swift conformance must use the verified Swift rollout candidate, got %q", revision)
	}
}

func TestSwiftCICheckoutIsDocumented(t *testing.T) {
	revision := swiftNativeRevision(t)
	for _, path := range []string{"../README.md", "../README_CN.md", "../docs/reference.md", "../docs/reference.zh.md"} {
		t.Run(path, func(t *testing.T) {
			if !strings.Contains(readQualityFile(t, path), "`"+revision+"`") {
				t.Errorf("%s does not document configured Swift checkout %s", path, revision)
			}
		})
	}
}

func checkMobileWebSocketExamples(t *testing.T) {
	t.Helper()
	addresses := regexp.MustCompile("wss?://[^\\s\"'`]+")
	for _, path := range []string{
		"../packages/dart/README.md",
		"../packages/kotlin/README.md",
		"../packages/kotlin/src/main/kotlin/com/luxo/client/LuxoWebSocket.kt",
	} {
		examples := addresses.FindAllString(readQualityFile(t, path), -1)
		if len(examples) == 0 {
			t.Errorf("%s has no WebSocket connection example", path)
		}
		for _, address := range examples {
			endpoint, err := url.Parse(address)
			if err != nil || endpoint.Host == "" || endpoint.EscapedPath() != "/luvia" {
				t.Errorf("%s: WebSocket examples must use the default /luvia route, got %q", path, address)
			}
		}
	}
}

func TestSDKLocalEndpointsMatchScaffold(t *testing.T) {
	env := readQualityFile(t, "../pkg/codegen/init.go")
	port := regexp.MustCompile(`(?m)^APP_PORT=([0-9]+)\b`).FindStringSubmatch(env)
	if len(port) != 2 {
		t.Fatal("missing scaffold APP_PORT")
	}
	local := regexp.MustCompile(`(?:https?|wss?)://localhost:[0-9]+/luvia\b`)
	for _, file := range []string{
		"client/README.md", "react/README.md", "dart/README.md", "kotlin/README.md",
		"dart/bin/generate.dart", "dart/lib/src/codegen.dart",
		"kotlin/build.gradle.kts", "kotlin/gradle-plugin/src/main/kotlin/com/luxo/gradle/LuxoExtension.kt",
		"kotlin/src/main/kotlin/com/luxo/client/Codegen.kt",
		"kotlin/src/main/kotlin/com/luxo/client/LuxoWebSocket.kt",
	} {
		source := readQualityFile(t, "../packages/"+file)
		addresses := local.FindAllString(source, -1)
		if len(addresses) == 0 {
			t.Errorf("%s has no local endpoint", file)
		}
		for _, address := range addresses {
			if !strings.HasSuffix(address, ":"+port[1]+"/luvia") {
				t.Errorf("%s uses %s, scaffold APP_PORT is %s", file, address, port[1])
			}
		}
	}
}

func TestSkillQuickStartSelectsInstalledCLI(t *testing.T) {
	guide := readQualityFile(t, "../.agents/skills/luxo/references/quick-start.md")
	install, _, _ := strings.Cut(guide, "For an untagged build")
	_, commands, _ := strings.Cut(install, "\n```sh\n")
	commands, _, _ = strings.Cut(commands, "\n```")
	for _, file := range []string{"../README.md", "../README_CN.md", "../docs/reference.md", "../docs/reference.zh.md"} {
		beforeInit, _, found := strings.Cut(readQualityFile(t, file), "\nluxo init ")
		if !found || commands == "" || !strings.Contains(beforeInit, "\n"+commands+"\n") {
			t.Errorf("%s must select and check the installed CLI before creating a project", file)
		}
	}
	for _, step := range []string{
		"go install github.com/light-speak/luxo/cmd/luxo@v" + candidateVersion(t),
		`luxo_bin="$(go env GOBIN)"`,
		`if [ -z "$luxo_bin" ]; then`,
		`gopath="$(go env GOPATH)"`,
		`luxo_bin="${gopath%%:*}/bin"`,
		`export PATH="$luxo_bin:$PATH"`,
		"luxo --version",
	} {
		_, rest, ok := strings.Cut(install, step)
		if !ok {
			t.Fatalf("published CLI setup is missing %q or lists it out of order", step)
		}
		install = rest
	}
}

func TestTypeScriptQuickStartCompilesGeneratedSources(t *testing.T) {
	for _, file := range []string{"../README.md", "../README_CN.md"} {
		doc := readQualityFile(t, file)
		for _, line := range []string{
			"import { LuxoClient } from './generated/client.js'",
			"console.log(todo)",
			"node generate.mjs",
			"pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir .tmp/luxo-example main.mts",
			"node .tmp/luxo-example/main.mjs",
		} {
			if !strings.Contains(doc, "\n"+line+"\n") {
				t.Errorf("%s is missing %q", file, line)
			}
		}
		if !strings.Contains(doc, "`../demo/luxo.schema.json`") {
			t.Errorf("%s must resolve the schema from the sibling client directory", file)
		}
	}
	guide := readQualityFile(t, "../.agents/skills/luxo/references/quick-start.md")
	const compile = "pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir dist generated/client.ts"
	if strings.Count(guide, compile) != 2 {
		t.Error("compile both generated SDK revisions independently of the consumer's tsconfig.json")
	}
}

func TestDartREADMEGeneratedClientQuickStart(t *testing.T) {
	readme := readQualityFile(t, "../packages/dart/README.md")
	codegen := readQualityFile(t, "../packages/dart/lib/src/codegen.dart")
	output := regexp.MustCompile(`String outDir = '(lib/[^']+)'`).FindStringSubmatch(codegen)
	if len(output) != 2 {
		t.Fatal("the Dart generator has no default library output directory")
	}
	_, generation, found := strings.Cut(readme, "\n## Code Generation\n")
	if !found {
		t.Fatal("missing Dart Code Generation section")
	}
	generation, _, _ = strings.Cut(generation, "\n## ")
	for _, command := range []string{
		"dart create --no-pub your_app",
		"dart pub add luxo_client:" + candidateVersion(t),
		"dart run luxo_client:generate",
		"--out " + output[1],
		"dart run bin/your_app.dart",
	} {
		if !strings.Contains(generation, command) {
			t.Errorf("Dart quick start must show %q", command)
		}
	}
	_, tracking, _ := strings.Cut(readme, "\n## Compile-time Field Tracking\n")
	tracking, _, _ = strings.Cut(tracking, "\n## ")
	for _, suffix := range []string{"", " --compile exe --output .tmp/release/app"} {
		command := "dart run luxo_client:build --entry bin/your_app.dart" + suffix
		if !strings.Contains(tracking, "\n"+command+"\n") {
			t.Errorf("use the Dart project entry point in %q", command)
		}
	}
	files := regexp.MustCompile(`File\('\$outDir/([^']+)'\)\.writeAsStringSync`).FindAllStringSubmatch(codegen, -1)
	if len(files) == 0 {
		t.Fatal("the Dart generator writes no source files")
	}
	for _, file := range files {
		if !strings.Contains(generation, "**"+file[1]+"**") {
			t.Errorf("Dart quick start omits the generated file %q", file[1])
		}
	}
	for _, file := range []string{"client.dart", "queries.dart"} {
		path := "package:your_app/" + strings.TrimPrefix(output[1], "lib/") + "/" + file
		if !strings.Contains(readme, "import '"+path+"';") {
			t.Errorf("Dart example must import %q from the generated package path", path)
		}
	}
}

func TestSDKInstallationExamplesMatchCandidate(t *testing.T) {
	checkMobileWebSocketExamples(t)
	version := candidateVersion(t)
	for path, coordinate := range map[string]string{
		"../packages/dart/README.md":   "luxo_client: " + version,
		"../packages/kotlin/README.md": `implementation("com.luxo:luxo-client:` + version + `")`,
	} {
		if !strings.Contains(readQualityFile(t, path), coordinate) {
			t.Errorf("%s must document the exact candidate coordinate %q", path, coordinate)
		}
	}
	var vitePlugin struct {
		PeerDependencies map[string]string
	}
	if err := json.Unmarshal([]byte(readQualityFile(t, "../packages/vite-plugin/package.json")), &vitePlugin); err != nil {
		t.Fatal(err)
	}
	compiler := "typescript@" + vitePlugin.PeerDependencies["typescript"]
	for name, expected := range map[string][]string{
		"client":      {"client"},
		"react":       {"client", "react", "vite-plugin"},
		"vite-plugin": {"client", "vite-plugin"},
	} {
		path := "../packages/" + name + "/README.md"
		var installed []string
		for line := range strings.Lines(readQualityFile(t, path)) {
			if !strings.HasPrefix(strings.TrimSpace(line), "pnpm add ") {
				continue
			}
			args := strings.Fields(line)
			if slices.Contains(args, "@luxojs/vite-plugin@"+version) && !slices.Contains(args, compiler) {
				t.Errorf("%s must install %s with the Vite plugin", path, compiler)
			}
			for _, arg := range args {
				dep, ok := strings.CutPrefix(arg, "@luxojs/")
				if !ok {
					continue
				}
				pkg, pin, _ := strings.Cut(dep, "@")
				if pin != version {
					t.Errorf("%s installs %s, want @luxojs/%s@%s", path, arg, pkg, version)
				}
				installed = append(installed, pkg)
			}
		}
		for _, pkg := range expected {
			if !slices.Contains(installed, pkg) {
				t.Errorf("%s must show how to install @luxojs/%s", path, pkg)
			}
		}
	}
}

func TestQuickStartChecksCLIInBothTerminals(t *testing.T) {
	for _, file := range []string{"../README.md", "../README_CN.md"} {
		body := readQualityFile(t, file)
		for _, step := range []string{
			"\ncommand -v luxo\nDEBUG_SQL=true luxo run\n",
			"\ncommand -v luxo\nluxo --version\n",
			"\nluxo call createTodo ",
		} {
			_, rest, found := strings.Cut(body, step)
			if !found {
				t.Errorf("%s should check the same CLI before running and calling the service, missing %q", file, step)
				break
			}
			body = rest
		}
	}
}

func TestReleaseChecksMigrationScopeBeforeApplying(t *testing.T) {
	for _, file := range []string{"../docs/releases/1.0.0-beta.3.md", "../docs/releases/1.0.0-beta.3.zh.md"} {
		body := readQualityFile(t, file)
		scope, _, preview := strings.Cut(body, "`luxo migrate up --dry-run`")
		for _, input := range []string{"`DATABASE_PREFIX`", "`origin/`", "`migrations/`", "`migrations/.state.json`"} {
			if !preview || !strings.Contains(scope, input) {
				t.Errorf("%s must identify %s before previewing a target database", file, input)
			}
		}
	}
}
