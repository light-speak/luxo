package changes

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestImpactUsesGeneratedPublicMetadata(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	path := filepath.Join(dir, schemaPath)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, data, "", "  "); err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, dir, schemaPath, formatted.String())
	a := testInventory(t, dir)
	makePlan(t, dir, dir, a, a)
	editPublicModelSchema(t, dir, func(doc *schema.Schema) {
		doc.APIs["enroll"].Directives = []string{"auth"}
	})
	a = testInventory(t, dir)
	_, err = PlanTests(t.Context(), Input{Directory: dir}, Input{Directory: dir}, bytes.NewReader(selectionJSON(t, a, a)))
	if err == nil || !strings.Contains(err.Error(), "public Schema does not match source") {
		t.Fatalf("accepted stale API metadata: %v", err)
	}
}

func TestImpactRejectsStaleComputedSources(t *testing.T) {
	const source = behaviorSource + `
model PurchaseLine @noTime {
 id: Int @id
 purchaseRef: String
 qty: Int
}
model OtherLine @noTime {
 id: Int @id
}
model Purchase @noTime @crud(only: [get]) {
 id: Int @id
 ref: String @unique
 lines: [PurchaseLine] @by(ref -> purchaseRef) @hidden
 val total: Int get @sum(lines.qty)
}
`
	want := schema.ComputedSource{Model: "PurchaseLine", Module: "shop"}
	wrong := schema.ComputedSource{Model: "OtherLine", Module: "shop"}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]schema.ComputedSource)
	}{
		{"missing", func(sources map[string]schema.ComputedSource) { delete(sources, "total") }},
		{"wrong model", func(sources map[string]schema.ComputedSource) { sources["total"] = wrong }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := compiledProject(t, source)
			input := Input{Directory: dir}
			a := testInventory(t, dir)
			if _, err := PlanTests(t.Context(), input, input, bytes.NewReader(selectionJSON(t, a, a))); err != nil {
				t.Fatalf("generated Schema rejected: %v", err)
			}
			editPublicModelSchema(t, dir, func(doc *schema.Schema) {
				sources := doc.Models["Purchase"].ComputedSources
				if got := sources["total"]; got != want {
					t.Fatalf("generated Purchase.total source = %+v, want %+v", got, want)
				}
				tc.mutate(sources)
			})
			// Refresh the inventory so the modified artifact passes the snapshot digest check.
			a = testInventory(t, dir)
			_, err := PlanTests(t.Context(), input, input, bytes.NewReader(selectionJSON(t, a, a)))
			if err == nil || !strings.Contains(err.Error(), "public Schema does not match source") {
				t.Fatalf("expected inconsistent Schema, got %v", err)
			}
		})
	}
}

func TestMatchesTestSchemaRejectsInvalidStableIDs(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	app, err := readSnapshot(t.Context(), Input{Directory: dir}, true)
	if err != nil {
		t.Fatal(err)
	}
	var src snapshotSource
	if src.verify(app) == nil || !src.matchesTestSchema(app) {
		t.Fatal("generated Schema did not match the verified snapshot")
	}
	app.lock.APIs["enroll"].ID = 0
	if _, err := src.compiled.Schema(); err == nil {
		t.Fatal("compiler accepted the damaged API ID")
	}
	if src.matchesTestSchema(app) {
		t.Fatal("accepted a snapshot whose public Schema could not be regenerated")
	}
}

func TestMatchesPublishedSchemaRejectsUnserializableMetadata(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	app, err := readSnapshot(t.Context(), Input{Directory: dir}, true)
	if err != nil {
		t.Fatal(err)
	}
	var src snapshotSource
	compiled := src.verify(app)
	if compiled == nil {
		t.Fatal("could not verify source and lock")
	}
	expected, err := compiled.Schema()
	if err != nil {
		t.Fatal(err)
	}
	// Force normalization of the loaded metadata independently of the stored digest.
	delete(app.files, schemaPath)
	if !app.matchesPublishedSchema(expected) {
		t.Fatal("normalized Schema did not match the generated Schema")
	}
	invalid := schema.FieldType(-1)
	published := &app.schema.APIs["enroll"].Params[0]
	original := published.Type
	published.Type = invalid
	if app.matchesPublishedSchema(expected) {
		t.Fatal("accepted unserializable published Schema")
	}
	published.Type = original
	expected.APIs["enroll"].Params[0].Type = invalid
	if app.matchesPublishedSchema(expected) {
		t.Fatal("accepted unserializable generated Schema")
	}
}
