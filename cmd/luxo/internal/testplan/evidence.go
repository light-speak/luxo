package testplan

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	evidenceDomain       = "luxo:testplan:evidence:v1\x00"
	evidenceDigestPrefix = "sha256:"
)

// Inputs contains the canonical content digests for a test run.
type Inputs struct {
	Test          string `json:"test"`
	Fixtures      string `json:"fixtures"`
	Dependencies  string `json:"dependencies"`
	Generator     string `json:"generator"`
	Migrations    string `json:"migrations"`
	Configuration string `json:"configuration"`
	Toolchain     string `json:"toolchain"`
	Environment   string `json:"environment"`

	binding string
}

// Receipt describes a test result for a specific revision and input key.
type Receipt struct {
	Revision string `json:"revision"`
	TestID   string `json:"testId"`
	RunID    string `json:"runId"`
	Key      string `json:"key"`
	Passed   bool   `json:"passed"`
}

type evidenceInput struct {
	name   string
	digest string
}

func (in Inputs) evidenceFields() [8]evidenceInput {
	return [...]evidenceInput{
		{"test", in.Test},
		{"fixtures", in.Fixtures},
		{"dependencies", in.Dependencies},
		{"generator", in.Generator},
		{"migrations", in.Migrations},
		{"configuration", in.Configuration},
		{"toolchain", in.Toolchain},
		{"environment", in.Environment},
	}
}

// Key returns the versioned input key for the exact test ID.
func (in Inputs) Key(testID string) (string, error) {
	if strings.TrimSpace(testID) == "" {
		return "", errors.New("test-id-missing")
	}
	fields := in.evidenceFields()
	if reason := inputDigestIssue(fields[:]); reason != "" {
		return "", errors.New(reason)
	}
	return evidenceKey(testID, fields[:], in.binding), nil
}

// EvidenceReason returns the first reason a baseline result cannot be reused.
func EvidenceReason(baseRevision, testID string, before, after Inputs, receipt Receipt) string {
	if strings.TrimSpace(baseRevision) == "" {
		return "base-revision-missing"
	}
	if strings.TrimSpace(testID) == "" {
		return "test-id-missing"
	}
	baseline, target := before.evidenceFields(), after.evidenceFields()
	if reason := inputDigestIssue(baseline[:]); reason != "" {
		return "baseline-" + reason
	}
	if baseline != target {
		if reason := inputDigestIssue(target[:]); reason != "" {
			return "target-" + reason
		}
		for i, field := range baseline {
			if field.digest != target[i].digest {
				return field.name + "-changed"
			}
		}
	}
	if reason := receipt.bindingIssue(baseRevision, testID); reason != "" {
		return reason
	}
	if receipt.Key != evidenceKey(testID, baseline[:], before.binding) {
		return "receipt-key-mismatch"
	}
	return ""
}

func (r Receipt) bindingIssue(baseRevision, testID string) string {
	switch {
	case strings.TrimSpace(r.Revision) == "":
		return "receipt-revision-missing"
	case r.Revision != baseRevision:
		return "receipt-revision-mismatch"
	case strings.TrimSpace(r.TestID) == "":
		return "receipt-test-id-missing"
	case r.TestID != testID:
		return "receipt-test-id-mismatch"
	case strings.TrimSpace(r.RunID) == "":
		return "receipt-run-id-missing"
	case !r.Passed:
		return "receipt-not-passed"
	}
	if reason := evidenceDigestIssue(r.Key); reason != "" {
		return "receipt-key-" + reason
	}
	return ""
}

func inputDigestIssue(fields []evidenceInput) string {
	for _, field := range fields {
		if reason := evidenceDigestIssue(field.digest); reason != "" {
			return field.name + "-" + reason
		}
	}
	return ""
}

func evidenceDigestIssue(digest string) string {
	if digest == "" {
		return "missing"
	}
	encoded, prefixed := strings.CutPrefix(digest, evidenceDigestPrefix)
	if !prefixed || len(encoded) != sha256.Size*2 {
		return "invalid"
	}
	for i := range len(encoded) {
		c := encoded[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "invalid"
		}
	}
	return ""
}

func evidenceKey(testID string, fields []evidenceInput, binding string) string {
	// Keep the common input on the stack while allowing longer test IDs.
	var storage [1024]byte
	encoded := append(storage[:0], evidenceDomain...)
	encoded = binary.BigEndian.AppendUint64(encoded, uint64(len(testID)))
	encoded = append(encoded, testID...)
	for _, field := range fields {
		encoded = append(encoded, field.name...)
		encoded = append(encoded, 0)
		encoded = append(encoded, field.digest...)
	}
	if binding != "" {
		encoded = append(encoded, "binding\x00"...)
		encoded = append(encoded, binding...)
	}
	return formatEvidenceDigest(sha256.Sum256(encoded))
}

func formatEvidenceDigest(digest [sha256.Size]byte) string {
	var encoded [len(evidenceDigestPrefix) + sha256.Size*2]byte
	prefix := copy(encoded[:], evidenceDigestPrefix)
	hex.Encode(encoded[prefix:], digest[:])
	return string(encoded[:])
}

func receiptRuns(receipts map[string]Receipt) map[string]struct{} {
	if len(receipts) == 0 {
		return nil
	}
	// A complete suite normally has a single run ID, regardless of test count.
	runs := make(map[string]struct{})
	for _, receipt := range receipts {
		if id := strings.TrimSpace(receipt.RunID); id != "" {
			runs[id] = struct{}{}
		}
	}
	return runs
}
