package changes

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
)

const behaviorSource = `fn qualifies(score: Int, minimum: Int): Boolean { return score >= minimum }
api enroll(score: Int): Boolean { if qualifies(score, 10) { return true } return false }
api unrelated(): Int { return 0 }`

func TestBehaviorInputDefaultDoesNotDuplicateWireChange(t *testing.T) {
	const old = `api bump(n: Int = 1): Int { return n }`
	base := compiledProject(t, old)
	next := compiledProject(t, strings.Replace(old, "= 1", "= 2", 1))
	report := compareFixtures(t, base, next)
	reportChange(t, report, "wire-contract")
	if slices.ContainsFunc(report.Changes, func(c Change) bool { return c.ID == "behavior" }) {
		t.Fatal("a default already reported at the wire declaration was duplicated")
	}
	const links = `{"version":1,"contracts":[{"id":"roundUp","source":"docs/math.md","subjects":["api:shop/bump"]}]}`
	for _, project := range []string{base, next} {
		writeArtifact(t, project, contractsPath, links)
	}
	change := reportChange(t, compareFixtures(t, base, next), "behavior")
	if len(change.Details) != 1 || !slices.Contains(change.Details[0].Affected, "contract:roundUp") {
		t.Fatal(change)
	}
}

func TestBehaviorDiffIncludesGeneratedStorageEffects(t *testing.T) {
	const source = `model Job @crud(only: [create]) @noTime {
 id: Int @id
 name: String
}`
	plain := compiledProject(t, source)
	timed := compiledProject(t, strings.Replace(source, "@noTime", "", 1))
	for _, check := range []struct {
		before, after string
		adding        bool
	}{{plain, timed, true}, {timed, plain, false}} {
		report := compareFixtures(t, check.before, check.after)
		change := reportChange(t, report, "behavior")
		if len(change.Details) != 1 || len(change.Evidence) != 1 {
			t.Fatalf("expected one generated action with source evidence: %+v", change)
		}
		d := change.Details[0]
		if d.Subject != "api:shop/createJob" || !slices.Equal(d.Affected, []string{d.Subject}) {
			t.Fatalf("wrong timestamp writer: %+v", d)
		}
		for _, field := range []string{"createdAt", "updatedAt"} {
			effect := "default field:shop/Job." + field + " database clock"
			if strings.Contains(d.Before, effect) == check.adding || strings.Contains(d.After, effect) != check.adding {
				t.Fatalf("wrong side for %s: %+v", field, d)
			}
		}
	}
}

func TestBehaviorEvidenceExcludesStepsWithoutVerifiedLocations(t *testing.T) {
	report := Report{Evidence: make(map[string]Evidence)}
	diff := behavior.Change{
		ID:     "api/items",
		Before: []behavior.Step{{Kind: "entry", At: behavior.Site{File: "origin/items.luxo"}}},
		After: []behavior.Step{
			{Kind: "entry", At: behavior.Site{Line: 1}},
			{Kind: "query", At: behavior.Site{File: "origin/items.luxo", Line: 4}},
			{Kind: "return", At: behavior.Site{File: "origin/items.luxo", Line: 4}},
		},
	}
	change := Change{}
	detail := report.behaviorDetail(diff, &change, make(map[string]bool))
	if detail.Path != "origin/items.luxo" || detail.Line != 4 ||
		!slices.Equal(change.Evidence, []string{"target:origin/items.luxo:4"}) || len(report.Evidence) != 1 {
		t.Fatalf("unexpected source evidence: %+v, %+v, %+v", detail, change, report.Evidence)
	}
}

func TestChangesReportDecisionAndCallersWithoutSourceText(t *testing.T) {
	base := compiledProject(t, behaviorSource)
	target := compiledProject(t, strings.Replace(behaviorSource, ">=", ">", 1))
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "behavior")
	if len(change.Details) != 1 {
		t.Fatal(change.Details)
	}
	d := change.Details[0]
	if !strings.Contains(d.Subject, "qualifies") || !strings.Contains(d.Before, "score >= minimum") || !strings.Contains(d.After, "score > minimum") || d.Line != 1 || len(d.Affected) != 1 || !strings.HasSuffix(d.Affected[0], "/enroll") {
		t.Fatal(d)
	}
	if len(change.Evidence) != 2 {
		t.Fatal(change)
	}
	if err := Write(&bytes.Buffer{}, report); err != nil {
		t.Fatal(err)
	}
	// A comment and whitespace change do not change the checked expression tree.
	same := compiledProject(t, "// changed notes\n"+strings.Replace(behaviorSource, ">= minimum", ">=   minimum", 1))
	r := compareFixtures(t, base, same)
	if slices.ContainsFunc(r.Changes, func(c Change) bool { return c.ID == "behavior" }) {
		t.Fatal(r)
	}
}

func TestBehaviorChangesSeparateOpaqueCallersFromConfirmedPaths(t *testing.T) {
	const pending = `
api externalQuote(): Int @native
api duplicateQuote(): Int @native
`
	const explicit = `
api externalQuote(): Int { return 42 }
api duplicateQuote(): Int { return 42 }
`
	base := compiledProject(t, behaviorSource+pending)
	revised := strings.Replace(behaviorSource, ">=", ">", 1)
	next := compiledProject(t, revised+pending)
	clear := compiledProject(t, revised+explicit)
	for _, tc := range []struct {
		from, to string
		old, now bool
	}{
		{base, next, true, true},
		{base, clear, true, false},
		{clear, base, false, true},
	} {
		report := compareFixtures(t, tc.from, tc.to)
		var gaps []Unknown
		for _, u := range report.Unknowns {
			if u.ID == "behavior-unresolved-entries" {
				gaps = append(gaps, u)
			}
		}
		if len(gaps) != 1 || len(gaps[0].Evidence) == 0 {
			t.Fatalf("opaque entry evidence: %+v", gaps)
		}
		var want []string
		if tc.old {
			want = append(want, "baseline:origin/shop.luxo:4", "baseline:origin/shop.luxo:5")
		}
		if tc.now {
			want = append(want, "target:origin/shop.luxo:4", "target:origin/shop.luxo:5")
		}
		if !slices.Equal(gaps[0].Evidence, want) {
			t.Fatalf("expected the unverified entry declarations, got %v", gaps[0].Evidence)
		}
		msg := gaps[0].Summary
		const entries = "api:shop/duplicateQuote、api:shop/externalQuote"
		if strings.Contains(msg, "基线 "+entries) != tc.old || strings.Contains(msg, "候选 "+entries) != tc.now {
			t.Fatal(msg)
		}
		change := reportChange(t, report, "behavior")
		idx := slices.IndexFunc(change.Details, func(d Detail) bool { return strings.HasSuffix(d.Subject, "/qualifies") })
		if idx < 0 || !slices.Equal(change.Details[idx].Affected, []string{"api:shop/enroll"}) {
			t.Fatalf("proven and unknown paths were mixed: %+v", change.Details)
		}
	}
	for _, pair := range [][2]string{{base, base}, {clear, compiledProject(t, behaviorSource+explicit)}} {
		for _, u := range compareFixtures(t, pair[0], pair[1]).Unknowns {
			if u.ID == "behavior-unresolved-entries" {
				t.Fatal(u)
			}
		}
	}
}

func TestChangesReportRedactsChangedSensitiveLiterals(t *testing.T) {
	const src = `api canJoin(key: String): Boolean { return key == "confidential-before" }`
	base := compiledProject(t, src)
	target := compiledProject(t, strings.Replace(src, "before", "after", 1))
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "behavior")
	if len(change.Details) != 1 {
		t.Fatal(change)
	}
	var out bytes.Buffer
	if err := Write(&out, report); err != nil || strings.Contains(out.String(), "confidential") {
		t.Fatal(err, "sensitive value exported")
	}
}

func TestChangesReportDistinguishesMovedEffectFromLiteralChange(t *testing.T) {
	const before = `event Updated(id: Int)
api edit(id: Int, confirm: Boolean): Boolean {
  if confirm {
    val accepted = id
    emit Updated(id: id)
  }
  return true
}`
	const after = `event Updated(id: Int)
api edit(id: Int, confirm: Boolean): Boolean {
  if confirm {
    val accepted = id
  }
  emit Updated(id: id)
  return true
}`
	report := compareFixtures(t, compiledProject(t, before), compiledProject(t, after))
	change := reportChange(t, report, "behavior")
	if len(change.Details) != 1 {
		t.Fatal(change.Details)
	}
	detail := change.Details[0]
	if detail.Subject != "api:shop/edit" || !strings.Contains(detail.Before, "emit") ||
		!strings.Contains(detail.Before, "branch confirm") || strings.Contains(detail.After, "branch confirm") ||
		!strings.Contains(detail.After, "emit") || strings.Contains(detail.After, "字面量") || detail.Line != 6 {
		t.Fatalf("moving an event out of a branch is not a changed literal: %+v", detail)
	}
}

func TestChangesIgnoreFormattingOnlyContractReferences(t *testing.T) {
	base := compiledProject(t, behaviorSource)
	current := compiledProject(t, behaviorSource)
	writeArtifact(t, base, contractsPath, enrollmentRule)
	writeArtifact(t, current, contractsPath, "\n"+enrollmentRule+"\n")
	report := compareFixtures(t, base, current)
	if slices.ContainsFunc(report.Changes, func(c Change) bool { return c.ID == "business-contract" || c.ID == "behavior" }) {
		t.Fatal(report.Changes)
	}
}

const enrollmentRule = `{"version":1,"contracts":[{"id":"signup.score","source":"docs/rules.md#score","subjects":["api:shop/enroll"],"tests":["TestThreshold"]}]}`

func TestCompareBehaviorBindingsRemainVisibleAcrossRemoval(t *testing.T) {
	base := compiledProject(t, behaviorSource)
	next := compiledProject(t, strings.Replace(behaviorSource, ">=", ">", 1))
	writeArtifact(t, base, contractsPath, enrollmentRule)
	report := compareFixtures(t, base, next)
	d := reportChange(t, report, "behavior").Details[0]
	if !slices.Contains(d.Affected, "contract:signup.score") {
		t.Fatal(d)
	}
	link := reportChange(t, report, "business-contract").Details[0]
	if !strings.Contains(link.Before, "TestThreshold") || !strings.Contains(link.Before, "docs/rules.md#score") || link.After != "无" {
		t.Fatal(link)
	}
	if r, err := InspectBehavior(t.Context(), Input{Directory: base}, "contract:signup.score"); err != nil || len(r.Behavior.Contracts) != 1 || r.Behavior.TestsRun {
		t.Fatal(r, err)
	}
	if _, err := InspectBehavior(t.Context(), Input{Directory: next}, "contract:signup.score"); err == nil {
		t.Fatal("unexpected implicit baseline")
	}
	writeArtifact(t, next, contractsPath, strings.Replace(enrollmentRule, "TestThreshold", "TestEqual", 1))
	report = compareFixtures(t, base, next)
	if got := reportChange(t, report, "business-contract").Details[0].After; !strings.Contains(got, "TestEqual") {
		t.Fatal(got)
	}
	writeArtifact(t, next, contractsPath, `{"version":1,"contracts":"secret-do-not-emit"}`)
	report = compareFixtures(t, base, next)
	if !slices.ContainsFunc(report.Unknowns, func(u Unknown) bool { return u.ID == "behavior-references" }) {
		t.Fatal(report)
	}
	if _, err := InspectBehavior(t.Context(), Input{Directory: next}, "enroll"); err == nil {
		t.Fatal("illegal references accepted")
	}
	var output bytes.Buffer
	if err := Write(&output, report); err != nil || strings.Contains(output.String(), "secret-do-not-emit") {
		t.Fatal(err)
	}
}

func TestCompareBehaviorUnverifiedInputDoesNotInventFacts(t *testing.T) {
	base := compiledProject(t, behaviorSource)
	next := compiledProject(t, behaviorSource)
	writeArtifact(t, next, "origin/shop.luxo", "malformed")
	report := compareFixtures(t, base, next)
	if slices.ContainsFunc(report.Changes, func(c Change) bool { return c.ID == "behavior" }) || !slices.ContainsFunc(report.Unknowns, func(u Unknown) bool { return u.ID == "behavior-unverified" }) {
		t.Fatal(report)
	}
	for _, sample := range []struct{ from, to, side string }{{base, next, "候选"}, {next, base, "基线"}} {
		got := compareFixtures(t, sample.from, sample.to)
		if !slices.ContainsFunc(got.Unknowns, func(u Unknown) bool {
			return u.ID == "behavior-unverified" && strings.Contains(u.Summary, "当前编译器") &&
				strings.Contains(u.Summary, sample.side+"源码") && strings.Contains(u.Summary, "origin/shop.luxo:1:")
		}) {
			t.Fatal(got.Unknowns)
		}
	}
}

func TestCompareBehaviorDistinguishesRejectedLocksFromSourceErrors(t *testing.T) {
	base := compiledProject(t, behaviorSource)
	next := compiledProject(t, behaviorSource)
	writeArtifact(t, next, "origin/shop.luxo", behaviorSource+"\napi extra(): Int { return 1 }")
	report := compareFixtures(t, base, next)
	if !slices.ContainsFunc(report.Unknowns, func(u Unknown) bool {
		return u.ID == "behavior-unverified" && strings.Contains(u.Summary, "候选") && strings.Contains(u.Summary, "锁")
	}) || slices.ContainsFunc(report.Changes, func(c Change) bool { return c.ID == "behavior" }) {
		t.Fatal(report.Unknowns)
	}
}

func BenchmarkChangesBehavior(b *testing.B) {
	base := compiledProject(b, behaviorSource)
	target := compiledProject(b, strings.Replace(behaviorSource, ">=", ">", 1))
	b.ReportAllocs()
	for b.Loop() {
		r, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(r.Changes) != 2 {
			b.Fatal(err)
		}
		var out bytes.Buffer
		if err := Write(&out, r); err != nil {
			b.Fatal(err)
		}
	}
}
