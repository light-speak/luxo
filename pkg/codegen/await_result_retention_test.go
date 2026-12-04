package codegen

import (
	"strings"
	"testing"
)

func TestAwaitRetainsEachResultOnce(t *testing.T) {
	input := analyzePermissionFixture(t, `
fn plain(input: Int): Int {
 val (first, second) = await { input + 1 input + 2 }
 return first
}
fn shared(): Int {
 val (saved, ignoredAlias) = await { 13 }
 return saved
}
fn shadows(input: Int): Int {
 if input >= 0 {
  val (input, next) = await { input + 2 19 }
  return input + next
 }
 return input
}
fn mixed(): Int {
 val (kept, _) = await { val first = 21 first 11 }
 return kept
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG})
	if err != nil {
		t.Fatal(err)
	}
	handler := string(output.Files["handler.gen.go"])
	for _, name := range []string{"first", "second", "saved", "ignoredAlias", "next", "kept"} {
		if count := strings.Count(handler, "_ = "+name+"\n"); count != 1 {
			t.Fatalf("result %q retained %d times", name, count)
		}
	}
	runGeneratedProtocolPackage(t, handler, `package generated

import "testing"

type App struct{}

func TestAwaitResults(t *testing.T) {
 app := &App{}
 ctx := t.Context()
 if result, err := app.plain(ctx, 6); err != nil || result != 7 {
  t.Fatal("plain", result, err)
 }
 if result, err := app.shared(ctx); err != nil || result != 13 {
  t.Fatal("shared", result, err)
 }
 if result, err := app.shadows(ctx, 3); err != nil || result != 24 {
  t.Fatal("shadowed", result, err)
 }
 if result, err := app.mixed(ctx); err != nil || result != 21 {
  t.Fatal("mixed", result, err)
 }
}
`)
}
