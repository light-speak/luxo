package codegen

import (
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Run independent packages with one Go invocation so their builds share the
// package graph. Each package still runs its own test binary.
type generatedCompilationBatch struct {
	dir      string
	packages []string
	names    []string
}

func newGeneratedCompilationBatch(t *testing.T) *generatedCompilationBatch {
	t.Helper()
	return &generatedCompilationBatch{dir: newGeneratedFixtureDir(t)}
}

func (batch *generatedCompilationBatch) add(t *testing.T, generated *GenerateResult, assertions string, additional ...string) string {
	t.Helper()
	name := "case_" + strconv.Itoa(len(batch.packages)+1)
	dir := filepath.Join(batch.dir, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeGeneratedCompilation(t, dir, generated, assertions, additional)
	batch.packages = append(batch.packages, "./"+name)
	batch.names = append(batch.names, name+" = "+t.Name())
	return dir
}

func (batch *generatedCompilationBatch) run(t *testing.T) {
	t.Helper()
	if len(batch.packages) == 0 {
		return
	}
	command := generatedCompilationCommand(batch.dir, batch.packages, false)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated fixture batch (%s): %v\n%s", strings.Join(batch.failureNames(string(output)), ", "), err, output)
	} else if testing.Verbose() || os.Getenv("LUXO_TRANSACTION_BENCHMARK") == "1" {
		t.Logf("%s", output)
	}
}

func (batch *generatedCompilationBatch) failureNames(output string) []string {
	failed := make(map[string]bool)
	for line := range strings.Lines(output) {
		summary, ok := strings.CutPrefix(line, "FAIL\t")
		if !ok {
			continue
		}
		fields := strings.Fields(summary)
		if len(fields) < 2 {
			return batch.names
		}
		dir, name := path.Split(fields[0])
		if path.Base(dir) != filepath.Base(batch.dir) {
			return batch.names
		}
		failed["./"+name] = true
	}
	names := make([]string, 0, len(failed))
	for i, pkg := range batch.packages {
		if failed[pkg] {
			names = append(names, batch.names[i])
		}
	}
	if len(names) == 0 || len(names) != len(failed) {
		return batch.names
	}
	return names
}

func TestGeneratedCompilationBatchFailureNames(t *testing.T) {
	const root = "example.com/generated/.tmp/generated-protocol-123/"
	batch := generatedCompilationBatch{
		dir:      filepath.Join("scratch", "generated-protocol-123"),
		packages: []string{"./case_1", "./case_2", "./case_10"},
		names:    []string{"case_1 = TestBatch/first", "case_2 = TestBatch/second", "case_10 = TestBatch/tenth"},
	}
	for _, tc := range []struct {
		name, output, want string
	}{
		{"exact package", "ok\t" + root + "case_1\t0.1s\nFAIL\t" + root + "case_10 [build failed]\nFAIL\n", batch.names[2]},
		{"multiple failures", "FAIL\t" + root + "case_10 [build failed]\nFAIL\t" + root + "case_1\t0.1s\nFAIL\n", batch.names[0] + ", " + batch.names[2]},
		{"no package", "go: build interrupted\n", strings.Join(batch.names, ", ")},
		{"truncated summary", "FAIL\t" + root + "case_1\n", strings.Join(batch.names, ", ")},
		{"unknown package", "FAIL\t" + root + "case_1 [build failed]\nFAIL\tother/case_10 [setup failed]\nFAIL\n", strings.Join(batch.names, ", ")},
		{"unregistered case", "FAIL\t" + root + "case_1 [build failed]\nFAIL\t" + root + "case_3 [setup failed]\nFAIL\n", strings.Join(batch.names, ", ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(batch.failureNames(tc.output), ", "); got != tc.want {
				t.Errorf("failure names = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGeneratedCompilationBatchKeepsFixturesIndependent(t *testing.T) {
	t.Setenv("LUXO_TRANSACTION_BENCHMARK", "")
	t.Setenv("LUXO_AUTH_HTTP_BENCHMARK", "")
	t.Setenv("LUXO_GENERATED_BENCHMARK", "")
	batch := newGeneratedCompilationBatch(t)
	type fixture struct {
		label    string
		dir      string
		selected bool
	}
	fixtures := []fixture{{label: "first"}, {label: "second"}}
	for i := range fixtures {
		fixture := &fixtures[i]
		t.Run(fixture.label, func(t *testing.T) {
			fixture.selected = true
			generated := &GenerateResult{Files: map[string][]byte{
				"model.gen.go": []byte("package generated\nconst value = " + strconv.Quote(fixture.label) + "\n"),
			}}
			fixture.dir = batch.add(t, generated, `package generated
import ("os"; "testing")
func TestFixture(t *testing.T) {
    if err := os.WriteFile("ran", []byte(value), 0600); err != nil { t.Fatal(err) }
}
`, `package generated
import ("os"; "testing")
func TestAdditionalFixture(t *testing.T) {
    if err := os.WriteFile("additional-ran", []byte(value), 0600); err != nil { t.Fatal(err) }
}
`)
		})
	}
	batch.run(t)
	for _, fixture := range fixtures {
		if !fixture.selected {
			continue
		}
		for _, name := range []string{"ran", "additional-ran"} {
			got, err := os.ReadFile(filepath.Join(fixture.dir, name))
			if err != nil || string(got) != fixture.label {
				t.Errorf("%s package assertion %s wrote %q, error %v", fixture.label, name, got, err)
			}
		}
	}
}
