package testplan

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

func evidenceDigest(content string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))
}

func evidenceInputs() Inputs {
	return Inputs{
		Test:          evidenceDigest("test"),
		Fixtures:      evidenceDigest(""),
		Dependencies:  evidenceDigest("dependencies"),
		Generator:     evidenceDigest("generator"),
		Migrations:    evidenceDigest("migrations"),
		Configuration: evidenceDigest("configuration"),
		Toolchain:     evidenceDigest("toolchain"),
		Environment:   evidenceDigest("environment"),
	}
}

func TestEvidenceKey(t *testing.T) {
	input := evidenceInputs()
	key, err := input.Key("orders/inventory")
	if err != nil || !strings.HasPrefix(key, "sha256:") || len(key) != len("sha256:")+64 {
		t.Fatalf("Key = %q, %v", key, err)
	}
	encoded := "luxo:testplan:evidence:v1\x00" + "\x00\x00\x00\x00\x00\x00\x00\x10orders/inventory" +
		"test\x00" + input.Test +
		"fixtures\x00" + input.Fixtures +
		"dependencies\x00" + input.Dependencies +
		"generator\x00" + input.Generator +
		"migrations\x00" + input.Migrations +
		"configuration\x00" + input.Configuration +
		"toolchain\x00" + input.Toolchain +
		"environment\x00" + input.Environment
	if want := evidenceDigest(encoded); key != want {
		t.Fatalf("version 1 key = %q, want %q", key, want)
	}
	if repeated, err := input.Key("orders/inventory"); err != nil || repeated != key {
		t.Fatalf("same inputs gave %q, %v, want %q", repeated, err, key)
	}
	if other, err := input.Key("orders/inventory\x00"); err != nil || other == key {
		t.Fatalf("distinct test ID gave %q, %v", other, err)
	}
	input.Test, input.Fixtures = input.Fixtures, input.Test
	if swapped, err := input.Key("orders/inventory"); err != nil || swapped == key {
		t.Fatalf("swapped components gave %q, %v", swapped, err)
	}
	if key, err := input.Key(" \t"); err == nil || key != "" {
		t.Fatalf("blank test ID gave %q, %v", key, err)
	}
}

func matchingReceipt(t *testing.T, revision, testID string, input Inputs) Receipt {
	t.Helper()
	key, err := input.Key(testID)
	if err != nil {
		t.Fatal(err)
	}
	return Receipt{Revision: revision, TestID: testID, RunID: "run-144", Key: key, Passed: true}
}

func TestEvidenceInputReasons(t *testing.T) {
	const revision, testID = "base-tree", "orders/inventory"
	before := evidenceInputs()
	receipt := matchingReceipt(t, revision, testID, before)
	for _, field := range []struct {
		name string
		get  func(*Inputs) *string
	}{
		{"test", func(in *Inputs) *string { return &in.Test }},
		{"fixtures", func(in *Inputs) *string { return &in.Fixtures }},
		{"dependencies", func(in *Inputs) *string { return &in.Dependencies }},
		{"generator", func(in *Inputs) *string { return &in.Generator }},
		{"migrations", func(in *Inputs) *string { return &in.Migrations }},
		{"configuration", func(in *Inputs) *string { return &in.Configuration }},
		{"toolchain", func(in *Inputs) *string { return &in.Toolchain }},
		{"environment", func(in *Inputs) *string { return &in.Environment }},
	} {
		t.Run(field.name, func(t *testing.T) {
			for _, sample := range []struct {
				value, suffix string
			}{
				{"", "missing"},
				{strings.ToUpper(evidenceDigest("uppercase")), "invalid"},
				{evidenceDigest("changed"), "changed"},
			} {
				after := before
				*field.get(&after) = sample.value
				targetReason := field.name + "-" + sample.suffix
				if sample.suffix == "changed" {
					key, err := after.Key(testID)
					if err != nil || key == receipt.Key {
						t.Fatalf("changing %s gave key %q, %v", field.name, key, err)
					}
				} else {
					targetReason = "target-" + targetReason
					key, err := after.Key(testID)
					if err == nil || key != "" {
						t.Fatalf("invalid %s gave key %q, %v", field.name, key, err)
					}
					want := "baseline-" + field.name + "-" + sample.suffix
					if got := EvidenceReason(revision, testID, after, before, receipt); got != want {
						t.Fatalf("baseline reason = %q, want %q", got, want)
					}
				}
				if got := EvidenceReason(revision, testID, before, after, receipt); got != targetReason {
					t.Fatalf("target reason = %q, want %q", got, targetReason)
				}
			}
		})
	}
}

func TestEvidenceRejectsNoncanonicalDigests(t *testing.T) {
	for _, digest := range []string{
		"SHA256:" + strings.Repeat("a", 64),
		"sha256:" + strings.Repeat("a", 63),
		"sha256:" + strings.Repeat("a", 65),
		"sha256:" + strings.Repeat("A", 64),
		"sha256:" + strings.Repeat("g", 64),
		evidenceDigest("") + "\n",
	} {
		in := evidenceInputs()
		in.Fixtures = digest
		if key, err := in.Key("orders/inventory"); err == nil || key != "" {
			t.Errorf("digest %q gave %q, %v", digest, key, err)
		}
	}
}

func TestEvidenceReceiptReasons(t *testing.T) {
	const revision, testID = "base-tree", "orders/inventory"
	in := evidenceInputs()
	valid := matchingReceipt(t, revision, testID, in)
	if got := EvidenceReason(revision, testID, in, in, valid); got != "" {
		t.Fatalf("matching receipt gave reason %q", got)
	}
	if got := EvidenceReason(" ", testID, in, in, valid); got != "base-revision-missing" {
		t.Errorf("missing base revision gave reason %q", got)
	}
	if got := EvidenceReason(revision, " ", in, in, valid); got != "test-id-missing" {
		t.Errorf("missing test ID gave reason %q", got)
	}
	for _, sample := range []struct {
		reason string
		edit   func(*Receipt)
	}{
		{"receipt-revision-missing", func(r *Receipt) { r.Revision = "" }},
		{"receipt-revision-mismatch", func(r *Receipt) { r.Revision = "another-tree" }},
		{"receipt-test-id-missing", func(r *Receipt) { r.TestID = "" }},
		{"receipt-test-id-mismatch", func(r *Receipt) { r.TestID = "another-test" }},
		{"receipt-run-id-missing", func(r *Receipt) { r.RunID = " \t" }},
		{"receipt-not-passed", func(r *Receipt) { r.Passed = false }},
		{"receipt-key-missing", func(r *Receipt) { r.Key = "" }},
		{"receipt-key-invalid", func(r *Receipt) { r.Key = "sha256:abc" }},
		{"receipt-key-mismatch", func(r *Receipt) { r.Key = evidenceDigest("different input") }},
	} {
		t.Run(sample.reason, func(t *testing.T) {
			receipt := valid
			sample.edit(&receipt)
			if got := EvidenceReason(revision, testID, in, in, receipt); got != sample.reason {
				t.Fatalf("reason = %q, want %q", got, sample.reason)
			}
		})
	}
}

func TestEvidenceKeyPreservesBoundFramingForLongIDs(t *testing.T) {
	in := evidenceInputs()
	in.binding = evidenceDigest("contract binding")
	for _, id := range []string{"stock/check", strings.Repeat("长", 400)} {
		frame := binary.BigEndian.AppendUint64([]byte(evidenceDomain), uint64(len(id)))
		frame = append(frame, id...)
		for _, field := range in.evidenceFields() {
			frame = append(frame, field.name...)
			frame = append(frame, 0)
			frame = append(frame, field.digest...)
		}
		frame = append(frame, "binding\x00"...)
		frame = append(frame, in.binding...)
		key, err := in.Key(id)
		if want := evidenceDigest(string(frame)); err != nil || key != want {
			t.Fatalf("key for %d bytes = %q, %v, want %q", len(id), key, err, want)
		}
	}
}

func TestEvidenceKeyAllocatesOnlyTheResultForTypicalInput(t *testing.T) {
	in := evidenceInputs()
	in.binding = evidenceDigest("contract binding")
	var key string
	allocs := testing.AllocsPerRun(50, func() { key, _ = in.Key("stock/check") })
	if key == "" || allocs > 1 {
		t.Fatalf("expected a canonical key with at most one allocation, got %q in %.0f", key, allocs)
	}
}
