package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func contractFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLockV3DeclaresOnlyRegisteredMethods(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"catalog/main": `model User @noTime { id: Int @id name: String }
model Project @noTime { id: Int @id ownerId: Int owner: User @by(ownerId -> id) }
api quantity(value: Int = 9): Int { return value }
fn internalPrice(qty: Int): Int @service { return qty }`,
		"billing/main": `extend Project { id: Int ownerId: Int owner: User @by(ownerId -> id) }
extend User { id: Int name: String }
api invoice(): Int { return 1 }`,
	})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Version int
		APIs    map[string]struct {
			ID                            int
			Access, Mode, Service, Result string
			Params                        map[string]struct {
				ID      int
				Type    string
				Missing struct{ Default string }
			}
		}
	}
	data := contractFile(t, "luxo.lock")
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	if _, ok := lock.APIs["svc:resolve:User:id"]; ok {
		t.Error("existing owner field created an unregistered resolver")
	}
	q := lock.APIs["quantity"]
	v := q.Params["value"]
	if lock.Version != 3 || q.Mode != "unary" || q.Service != "catalog" || q.Access != "public" || q.Result != "Int" || v.ID <= 0 || v.Type != "Int" || v.Missing.Default != "9" {
		t.Errorf("incomplete method: v%d %+v", lock.Version, q)
	}
	if a := lock.APIs["svc:internalPrice"]; a.Access != "internal" || a.Service != "catalog" {
		t.Errorf("wrong service method: %+v", a)
	}
	buildContractEntries(t, "catalog", "billing")
	var actual struct {
		Methods []struct {
			Name, Service string
			ID            int
		}
	}
	if err := json.Unmarshal(readRPCContract(t, "app"), &actual); err != nil {
		t.Fatal(err)
	}
	if len(actual.Methods) != len(lock.APIs) {
		t.Fatalf("runtime %d methods, lock %d", len(actual.Methods), len(lock.APIs))
	}
	for _, m := range actual.Methods {
		a := lock.APIs[m.Name]
		if a.ID != m.ID || a.Service != m.Service {
			t.Fatalf("compiled method %+v differs from %+v", m, a)
		}
	}
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, contractFile(t, "luxo.lock")) {
		t.Fatal("regeneration changed v3")
	}
}

func TestLocalExtensionCannotChangeStoredFields(t *testing.T) {
	for _, declaration := range []string{"code: String", "secret: String @hidden", "addedKey: Int @id", "id: Int @serial", "id: Int @id"} {
		t.Run(declaration, func(t *testing.T) {
			writeGlobalGenerationProject(t, map[string]string{
				"notes/main":  `model Note @noTime { key: String @id id: Int }`,
				"notes/extra": "extend Note { " + declaration + " }",
			})
			report := checkProject("", false)
			if report.OK || len(report.Diagnostics) == 0 || !strings.Contains(report.Diagnostics[0].Message, "owning model") {
				t.Errorf("check accepted a storage change through extend: %+v", report.Diagnostics)
			}
			output, err := captureCLIResponse(t, func() error {
				previous := os.Stderr
				os.Stderr = os.Stdout
				defer func() { os.Stderr = previous }()
				return runGen(nil, nil)
			})
			if err == nil || !strings.Contains(output, "notes/extra.luxo:1:") || !strings.Contains(output, "owning model") {
				t.Errorf("generation did not identify the invalid extension: %v, %s", err, output)
			}
			if _, err := os.Stat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid generation published a lock: %v", err)
			}
		})
	}
}

func TestLockV3PropagatesPlanAndOriginalReadErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	var plan generationPlan
	decl := &ast.File{Name: "shop.luxo", APIs: []*ast.ApiDecl{{Name: "total"}}}
	if _, _, err := plan.prepareUpdatedLockFile([]*ast.File{decl, decl}); err == nil || !strings.Contains(err.Error(), "duplicate wire method") {
		t.Fatalf("ambiguous declarations: %v", err)
	}
	root := openPublicationTestRoot(t)
	transaction := &generationTransaction{path: "publication"}
	entry := generationEntry{Backup: "missing"}
	if err := checkLockInput(root, transaction, entry, []byte("planned")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing backup: %v", err)
	}
}

func TestLockAndPublicSchemaDescribeDeleteCounts(t *testing.T) {
	const declaration = "model Ticket @crud(only: [delete]) @noTime { id: Int @id }\n"
	writeGlobalGenerationProject(t, map[string]string{"shop/main": declaration + "api deleteTicketsById"})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	locked, err := lockfile.Load("luxo.lock")
	if err != nil {
		t.Fatal(err)
	}
	var public schema.Schema
	if err := json.Unmarshal(contractFile(t, "luxo.schema.json"), &public); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deleteTicket", "deleteTicketsById"} {
		call, api := locked.APIs[name], public.APIs[name]
		if call == nil || api == nil || call.ID != api.ID || call.Result != "Int" || api.ReturnType != "Int" || api.ReturnList || api.ReturnNullable {
			t.Fatalf("%s: lock=%+v schema=%+v", name, call, api)
		}
		if len(api.Params) != 1 || api.Params[0].Name != "id" || api.Params[0].ID <= 0 || api.Params[0].ID != call.Params["id"].ID {
			t.Fatalf("%s: lock parameters=%+v schema=%+v", name, call.Params, api.Params)
		}
	}
	// A model-level CRUD handler must not be overridden by an unfiltered deletion.
	writeCoverageFile(t, "origin/shop/main.luxo", declaration+"api deleteTicket")
	report := checkProject("", false)
	if report.OK || len(report.Diagnostics) != 1 || !strings.Contains(report.Diagnostics[0].Message, "unbounded inferred delete") {
		t.Fatalf("expected a diagnostic before generation: %+v", report)
	}
	assertContractFailure(t, []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}, "1 error(s)")
}

func TestLockV3CannotPublishAnAPIWithoutAHandler(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api total(price: Int): Int {return price}"})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "origin/shop/main.luxo", "api total(price: Int): Int")
	paths := []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}
	assertContractFailure(t, paths, "shop.total")
	setGenerationFlag(t, "allow-breaking", "true")
	assertContractFailure(t, paths, "handler")
	writeCoverageFile(t, "origin/shop/main.luxo", "api total(price: Int): Int @native")
	if err := runGen(nil, nil); err != nil {
		t.Fatal("explicit native route was rejected", err)
	}
}

func TestLockV3RejectsOldVersionsWithoutPublishing(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 9}"})
	paths := []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go", "lucis/app/main.gen.go"}
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("origin/shop/main.luxo", []byte("api price(): Int {return 0}"), 0600); err != nil {
		t.Fatal(err)
	}
	previous := allowBreaking
	t.Cleanup(func() { allowBreaking = previous })
	allowBreaking = true
	for _, version := range []int{1, 2, 4} {
		old := fmt.Sprintf(`{"version":%d,"models":{},"apis":{}}`, version)
		if err := os.WriteFile("luxo.lock", []byte(old), 0600); err != nil {
			t.Fatal(err)
		}
		assertContractFailure(t, paths, "version")
	}
}

func TestGenerationDoesNotReassignIDsAfterLosingLock(t *testing.T) {
	for _, evidence := range []string{"schema", "generated entries"} {
		t.Run(evidence, func(t *testing.T) {
			const first = "api quote(): Int { return 1 }"
			writeGlobalGenerationProject(t, map[string]string{"shop/main": first})
			if err := runGen(nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename("luxo.lock", "saved.lock"); err != nil {
				t.Fatal(err)
			}
			paths := []string{"saved.lock"}
			if evidence == "generated entries" {
				if err := os.Remove("luxo.schema.json"); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, "service/shop/luxo/handler.gen.go", "lucis/app/main.gen.go")
			} else {
				for _, dir := range []string{"service", "lucis"} {
					if err := os.Rename(dir, "saved-"+dir); err != nil {
						t.Fatal(err)
					}
				}
				paths = append(paths, "luxo.schema.json")
			}
			// A fresh lexical allocation would silently transfer ID 1 to charge.
			writeCoverageFile(t, "origin/shop/main.luxo", first+"\napi charge(): Int { return 2 }\n")
			for _, flags := range []struct{ check, allow string }{{"true", "false"}, {"false", "false"}, {"false", "true"}} {
				setGenerationFlag(t, "check", flags.check)
				setGenerationFlag(t, "allow-breaking", flags.allow)
				assertContractFailure(t, paths, "restore the project's lock")
				if _, err := os.Lstat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("lost lock was recreated: %v", err)
				}
			}
			if err := os.Rename("saved.lock", "luxo.lock"); err != nil {
				t.Fatal(err)
			}
			if err := runGen(nil, nil); err != nil {
				t.Fatal(err)
			}
			lf, err := lockfile.LoadExisting("luxo.lock")
			if err != nil || lf.APIID("quote") != 1 || lf.APIID("charge") != 2 {
				t.Fatalf("restored IDs: %v %v", lf, err)
			}
		})
	}
}

func TestGenerationPreservesLastStaleEntryAfterLosingLock(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api charge(): Int { return 2 }"})
	const entry = "lucis/retired/main.gen.go"
	writeCoverageFile(t, entry, publicationTestGeneratedHeader+"package main\n")
	assertContractFailure(t, []string{entry}, "restore the project's lock")
	if _, err := os.Lstat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected lock file after failed generation: %v", err)
	}
}

func TestGenRefusesAReplacedLockBetweenPlanningAndPublication(t *testing.T) {
	for _, scenario := range []string{"appeared", "replaced", "removed", "edited"} {
		t.Run(scenario, func(t *testing.T) {
			writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 9}"})
			if scenario != "appeared" {
				if err := runGen(nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			schema, _ := os.ReadFile("luxo.schema.json")
			writeCoverageFile(t, "origin/shop/main.luxo", "api quantity(): Int {return 9} api price(): Int {return 1}")
			other := []byte(`{"version":2}`)
			err := executeGenerationPlanWithOutput(t.Context(), os.Stdout, func(root *os.Root, plan *generationPlan) error {
				if _, _, err := planGeneration(root, plan); err != nil {
					return err
				}
				switch scenario {
				case "removed":
					other = nil
					return os.Remove("luxo.lock")
				case "edited":
					other = bytes.Replace(contractFile(t, "luxo.lock"), []byte("quantity"), []byte("discount"), 1)
				}
				return os.WriteFile("luxo.lock", other, 0600)
			})
			if err == nil || !strings.Contains(err.Error(), "luxo.lock") {
				t.Fatalf("changed generation input: %v", err)
			}
			for path, want := range map[string][]byte{"luxo.lock": other, "luxo.schema.json": schema} {
				got, err := os.ReadFile(path)
				if want == nil && os.IsNotExist(err) {
					continue
				}
				if err != nil || want == nil || !bytes.Equal(got, want) {
					t.Fatalf("generation changed %s: %v", path, err)
				}
			}
		})
	}
}

func assertContractFailure(t *testing.T, paths []string, reason string) {
	t.Helper()
	saved := make(map[string][]byte)
	for _, path := range paths {
		saved[path] = contractFile(t, path)
	}
	if err := runGen(nil, nil); err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("expected %q, got %v", reason, err)
	}
	for _, path := range paths {
		if !bytes.Equal(saved[path], contractFile(t, path)) {
			t.Errorf("%s overwritten after rejected generation", path)
		}
	}
}

func TestLockV3DefaultChangeAndFailureAtomicity(t *testing.T) {
	const original = "api quantity(value: Int = 1): Int {return value}"
	writeGlobalGenerationProject(t, map[string]string{"shop/main": original})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("origin/shop/main.luxo", []byte(strings.Replace(original, "= 1", "= 9", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}
	assertContractFailure(t, paths, "quantity.value")
	previous := allowBreaking
	t.Cleanup(func() { allowBreaking = previous })
	allowBreaking = true
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(contractFile(t, "luxo.lock"), []byte(`"default": "9"`)) {
		t.Fatal("new default missing from lock")
	}
}

func TestMigrationDiffRejectsUnreadableLockBeforeWriting(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "model Product @noTime { id: Int @id name: String }"})
	for _, old := range []string{`{"version":2,"models":{},"apis":{}}`, "broken"} {
		writeCoverageFile(t, "luxo.lock", old)
		err := runMigrateDiff(nil, nil)
		if err == nil || !strings.Contains(err.Error(), "luxo.lock") {
			t.Fatalf("invalid lock did not stop diff: %v", err)
		}
		if string(contractFile(t, "luxo.lock")) != old {
			t.Fatal("diff overwrote original lock")
		}
		if entries, err := os.ReadDir("migrations"); !os.IsNotExist(err) && (err != nil || len(entries) != 0) {
			t.Fatalf("partial migration: %v %v", entries, err)
		}
	}
}

func mustWireContract(t testing.TB, files []*ast.File) lockfile.Contract {
	t.Helper()
	plan, err := codegen.CompileWire(files)
	if err != nil {
		t.Fatal(err)
	}
	return plan.Catalog
}

func buildProjectGenerator(lf *lockfile.LockFile, files []*ast.File) (*codegen.GeneratorContext, error) {
	path, err := goModulePath()
	if err != nil {
		return nil, err
	}
	plan, err := codegen.CompileWire(files)
	if err != nil {
		return nil, err
	}
	return plan.NewGenerator(lf.IDs(), codegen.DBDriver(os.Getenv("DATABASE_DRIVER")), path)
}
