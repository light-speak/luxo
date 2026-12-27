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
	if revision := swiftNativeRevision(t); revision != "5c68b88e9ce9b91fbfabf55ea9212e5c3c37550a" {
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
