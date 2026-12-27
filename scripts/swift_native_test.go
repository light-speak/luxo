package scripts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const swiftNativeScriptPath = "verify-swift-native.sh"

type swiftNativeFixture struct{ qualityFixture }

func newSwiftNativeFixture(t *testing.T) swiftNativeFixture {
	t.Helper()
	fixture := newQualityFixture(t)
	fixture.write(t, "scripts/"+swiftNativeScriptPath, readQualityFile(t, swiftNativeScriptPath))
	for _, tool := range []string{"awk", "bash", "cmp", "dirname", "mkdir", "mktemp", "rm", "tar", "tr"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(string(fixture), "bin", tool)); err != nil {
			t.Fatal(err)
		}
	}
	return swiftNativeFixture{fixture}
}

func (fixture swiftNativeFixture) runSwift(t *testing.T, args string) (string, string, error) {
	t.Helper()
	sdkPath := filepath.Join(string(fixture.qualityFixture), "swift")
	return fixture.run(t, "export LUXO_SWIFT_PATH="+shellQualityQuote(sdkPath)+"\n"+swiftNativeScript+" "+args)
}

func swiftNativeRevision(t *testing.T) string {
	t.Helper()
	output, _, err := newSwiftNativeFixture(t).runSwift(t, "swift-revision")
	if err != nil {
		t.Fatalf("cannot read the Swift revision: %v\n%s", err, output)
	}
	return strings.TrimSpace(output)
}

func TestSwiftNativeSharedWireCheck(t *testing.T) {
	fixture := newSwiftNativeFixture(t)
	fixture.tool(t, "swift", `printf 'corpus %s\n' "$LUXO_PROTOCOL_FIXTURE" >> "$QUALITY_LOG"
exit 42`, false)
	output, log, err := fixture.runSwift(t, "wire")
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 42 {
		t.Fatalf("wire failure must retain exit status: %v\n%s", err, output)
	}
	root := string(fixture.qualityFixture)
	want := []string{
		"swift test --package-path " + filepath.Join(root, "swift") + " --filter ProtocolConformanceTests",
		"corpus " + filepath.Join(root, "pkg/lux/codec/testdata/protocol-v1.json"),
	}
	if calls := strings.Split(strings.TrimSpace(log), "\n"); !slices.Equal(calls, want) {
		t.Fatalf("unexpected wire check: %q, want %q", calls, want)
	}
}

func TestSwiftNativeSharedInteropMatrix(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			fixture := newSwiftNativeFixture(t)
			if fail {
				fixture.tool(t, "go", `if [ "$4" = -- ]; then exit 37; fi`, false)
			}
			output, log, err := fixture.runSwift(t, "interop")
			if (err != nil) != fail {
				t.Fatalf("unexpected interop outcome: %v\n%s", err, output)
			}
			if fail {
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 37 {
					t.Fatalf("interop must retain the test failure status: %v", err)
				}
			}
			var want []string
			for _, options := range []string{"", " -gateway", " -enum-upgrade", " -enum-upgrade -gateway"} {
				want = append(want, "go run ./tests/sdk-interop -run"+options+" -- bash tests/sdk-interop/swift/run.sh")
			}
			if calls := strings.Split(strings.TrimSpace(log), "\n"); !slices.Equal(calls, want) {
				t.Fatalf("unexpected Swift interop matrix: %q, want %q", calls, want)
			}
		})
	}
}

func TestSwiftNativeLocalUsesCommittedSnapshots(t *testing.T) {
	const coreSHA = "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name, argument, version, xcode, swiftBody, goBody string
		wantExit                                          int
		override, wantWire, wantInterop                   bool
	}{
		{"selected Xcode 26.6", coreSHA, "candidate", "26.6", "", "", 0, false, true, true},
		{"override Xcode 27.3", coreSHA, "candidate", "27.3", "", "", 0, true, true, true},
		{"reject unknown Xcode", coreSHA, "candidate", "27.31", "", "", 1, false, false, false},
		{"reject abbreviated core", "1111111", "candidate", "26.6", "", "", 1, false, false, false},
		{"reject missing core", strings.Repeat("9", 40), "candidate", "26.6", "", "", -1, false, false, false},
		{"reject mismatch", coreSHA, "other candidate", "26.6", "", "", 1, false, false, false},
		{"continue after wire failure", coreSHA, "candidate", "26.6", "exit 42", "", 42, false, true, true},
		{"stop after module setup failure", coreSHA, "candidate", "26.6", "", "exit 43", 43, false, true, false},
		{"continue after interop failure", coreSHA, "candidate", "26.6", "", `if [ "$1 $4" = "run --" ]; then exit 37; fi`, 37, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSwiftNativeFixture(t)
			root := string(fixture.qualityFixture)
			fixture.write(t, "VERSION", "dirty source")
			fixture.write(t, "swift/VERSION", "dirty Swift")
			fixture.write(t, "core-snapshot/VERSION", "candidate")
			fixture.write(t, "core-snapshot/go.mod", "go 1.27.4\n")
			fixture.write(t, "core-snapshot/scripts/"+swiftNativeScriptPath, readQualityFile(t, swiftNativeScriptPath))
			fixture.write(t, "core-snapshot/scripts/setup-modules.sh", readQualityFile(t, "setup-modules.sh"))
			fixture.write(t, "swift-snapshot/VERSION", tc.version)

			swiftSHA := swiftNativeRevision(t)
			fixture.tool(t, "git", "set -eu\n"+
				`[ "$1" = --no-replace-objects ] && [ "$2" = -C ] && [ "$4" = archive ] && [ "$5" = --format=tar ] || exit 31`+
				"\ncase \"$3:$6\" in\n"+
				shellQualityQuote(root+":"+coreSHA+"^{commit}")+") exec tar -C "+shellQualityQuote(filepath.Join(root, "core-snapshot"))+" -cf - . ;;\n"+
				shellQualityQuote(filepath.Join(root, "swift")+":"+swiftSHA+"^{commit}")+") exec tar -C "+shellQualityQuote(filepath.Join(root, "swift-snapshot"))+" -cf - . ;;\n"+
				"*) exit 32 ;;\nesac", false)
			developerDir := filepath.Join(root, "selected developer directory")
			if tc.override {
				developerDir = filepath.Join(root, "overridden developer directory")
			}
			fixture.tool(t, "xcode-select", `test "$1" = -p || exit 34
printf '%s\n' `+shellQualityQuote(developerDir), false)
			fixture.tool(t, "xcodebuild", `test "$DEVELOPER_DIR" = `+shellQualityQuote(developerDir)+` || exit 35
printf 'Xcode %s\nBuild version fixture\n' `+shellQualityQuote(tc.xcode), false)
			fixture.tool(t, "xcrun", `test "$1 $2" = '--find swift' && test "$DEVELOPER_DIR" = `+
				shellQualityQuote(developerDir)+` || exit 36
printf '%s\n' `+shellQualityQuote(filepath.Join(developerDir, "bin", "swift")), false)
			fixture.tool(t, "swift", "exit 38", false)
			fixture.write(t, filepath.Join(filepath.Base(developerDir), "bin", "swift"), `#!/bin/sh
printf 'swift %s\n' "$*" >> "$QUALITY_LOG"
if [ "$1" = --version ]; then
  printf 'Apple Swift version fixture\n'
  exit 0
fi
test "$(pwd -P)/VERSION" != `+shellQualityQuote(filepath.Join(root, "VERSION"))+"\n"+tc.swiftBody)
			fixture.tool(t, "go", `case "$1 $2" in
  "env GOVERSION") printf 'go1.27.4\n'; exit 0 ;;
  "run ./tests/sdk-interop")
    test "$GOWORK" = "$PWD/go.work" || exit 33
    # SwiftPM uses directory names for package identity, including the consumer.
    test "${LUXO_SWIFT_PATH##*/}" = luxo-swift || exit 39 ;;
esac
`+tc.goBody, false)

			command := swiftNativeScript + " local " + tc.argument + " " + shellQualityQuote(filepath.Join(root, "swift"))
			if tc.override {
				command = "DEVELOPER_DIR=" + shellQualityQuote(developerDir) + " " + command
			}
			output, log, err := fixture.run(t, command)
			exitCode := 0
			if err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("cannot start local acceptance: %v", err)
				}
				exitCode = exit.ExitCode()
			}
			unexpectedExit := tc.wantExit >= 0 && exitCode != tc.wantExit || tc.wantExit < 0 && exitCode == 0
			if unexpectedExit ||
				strings.Contains(log, "\nswift test ") != tc.wantWire ||
				strings.Contains(log, "\ngo run ") != tc.wantInterop {
				t.Fatalf("unexpected local result: %v\n%s\n%s", err, output, log)
			}
			if tc.wantWire && (!strings.Contains(output, "Xcode "+tc.xcode+"\nBuild version fixture") ||
				!strings.Contains(output, "Apple Swift version fixture") ||
				strings.Contains(log, "xcode-select -p") == tc.override) {
				t.Fatalf("unexpected toolchain selection: %s\n%s", output, log)
			}
			if tc.name == "reject unknown Xcode" && (!strings.Contains(output, "Xcode 27.31") || strings.Contains(log, "xcrun ")) {
				t.Fatalf("unexpected unsupported toolchain diagnostic: %s\n%s", output, log)
			}
			matches, err := filepath.Glob(filepath.Join(root, ".tmp", "swift-native.*"))
			if err != nil || len(matches) != 0 {
				t.Fatalf("isolated source directory remained after acceptance: %v %v", matches, err)
			}
			if version := readQualityFile(t, filepath.Join(root, "VERSION")); version != "dirty source" {
				t.Fatal("local acceptance changed the core source")
			}
			if version := readQualityFile(t, filepath.Join(root, "swift", "VERSION")); version != "dirty Swift" {
				t.Fatal("local acceptance changed the Swift source")
			}
		})
	}
}
