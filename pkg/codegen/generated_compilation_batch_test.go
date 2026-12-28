package codegen

import (
	"os"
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
		t.Fatalf("generated fixture batch (%s): %v\n%s", strings.Join(batch.names, ", "), err, output)
	} else if testing.Verbose() || os.Getenv("LUXO_TRANSACTION_BENCHMARK") == "1" {
		t.Logf("%s", output)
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
