package changes

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestChangesReportExplicitPermissionAndUnboundClaim(t *testing.T) {
	const source = `api restricted(): Int @auth(permission: {
 my.role == "sensitive-role" && my.id == 9007199254740993
}) { return 42 }`
	base := compiledProject(t, source)
	target := compiledProject(t, strings.Replace(source, "==", "!=", 1))
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "behavior")
	if len(change.Details) != 1 {
		t.Fatal(change.Details)
	}
	detail := change.Details[0]
	if !strings.Contains(detail.Before, "my.role ==") || !strings.Contains(detail.After, "my.role !=") ||
		detail.Path != "origin/shop.luxo" || detail.Line != 2 || !slices.Contains(detail.Affected, "api:shop/restricted") {
		t.Fatalf("permission difference lost its source or affected entry: %+v", detail)
	}
	side := map[string]bool{}
	for _, ref := range change.Evidence {
		evidence := report.Evidence[ref]
		side[evidence.Side] = evidence.Line == 2
	}
	if !side["baseline"] || !side["target"] {
		t.Fatal(change.Evidence, report.Evidence)
	}
	unknown := slices.IndexFunc(report.Unknowns, func(item Unknown) bool {
		return item.ID == "behavior-permission-unverified"
	})
	if unknown < 0 || len(report.Unknowns[unknown].Evidence) != 2 {
		t.Fatal(report.Unknowns)
	}
	var output bytes.Buffer
	if err := Write(&output, report); err != nil || strings.Contains(output.String(), "sensitive-role") ||
		strings.Contains(output.String(), "9007199254740993") {
		t.Fatalf("permission literals escaped into report: %v", err)
	}
}
