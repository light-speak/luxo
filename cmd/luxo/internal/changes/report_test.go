package changes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lockfile"
)

type fixtureAPI struct {
	declared, defaultJSON, schemaFlags string
}

func changesProject(t testing.TB, api fixtureAPI) string {
	t.Helper()
	dir := t.TempDir()
	writeArtifact(t, dir, "origin/shop.luxo", api.declared)
	writeArtifact(t, dir, lockPath, `{"version":3,"next_api_id":2,"models":{},"apis":{"listOrders":{"id":1,"service":"shop","access":"public","mode":"unary","next":2,"params":{"limit":{"id":1,"type":"Int"`+api.defaultJSON+`}},"result":"Int"}}}`)
	writeArtifact(t, dir, schemaPath, `{"models":{},"apis":{"listOrders":{"id":1,"name":"listOrders","module":"shop","returnType":"Int","params":[{"id":1,"name":"limit","type":"Int","typeName":"Int"`+api.schemaFlags+`}]}}}`)
	return dir
}

func oldFixture() fixtureAPI {
	return fixtureAPI{`api listOrders(limit: Int = 20): Int { return limit }`, `,"missing":{"default":"20"}`, `,"hasDefault":true`}
}

func requiredFixture() fixtureAPI {
	return fixtureAPI{declared: `api listOrders(limit: Int): Int { return limit }`}
}

func writeArtifact(t testing.TB, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func editArtifact(t testing.TB, dir, name, before, after string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	newContent := strings.Replace(string(data), before, after, 1)
	if newContent == string(data) {
		t.Fatalf("fixture %s did not contain expected text", path)
	}
	writeArtifact(t, dir, name, newContent)
}

func compareFixtures(t testing.TB, base, target string) Report {
	t.Helper()
	report, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func reportChange(t testing.TB, report Report, id string) Change {
	t.Helper()
	for _, change := range report.Changes {
		if change.ID == id {
			return change
		}
	}
	t.Fatalf("expected change %s in %+v", id, report.Changes)
	return Change{}
}

func TestComparePreservesNoChangeAndScope(t *testing.T) {
	base, target := changesProject(t, oldFixture()), changesProject(t, oldFixture())
	for path, data := range map[string]string{
		".env": "PRIVATE_KEY=do-not-export", "origin/.hidden/shop.txt": "secret",
		"origin/shop/deeper/ignored.luxo": "ignored", "service/shop/controller_test.go": "ignored",
		"service/shop/luxo/handler.gen.go": "ignored", "migrations/ignored.md": "ignored",
	} {
		writeArtifact(t, target, path, data)
	}
	report := compareFixtures(t, base, target)
	if len(report.Changes) != 0 || report.Sources["application"].Baseline.Digest != report.Sources["application"].Target.Digest {
		t.Fatalf("ignored files changed the report: %+v", report)
	}
	for path, data := range map[string]string{
		"service/shop/controller.go": "package shop", "migrations/first.sql": "SELECT 1", "go.mod": "module app",
		"origin/.hidden/shop.luxo": "// do-not-export",
	} {
		writeArtifact(t, target, path, data)
	}
	report = compareFixtures(t, base, target)
	change := reportChange(t, report, "implementation")
	if len(report.Changes) != 1 || len(change.Details) != 4 {
		t.Fatalf("wrong implementation scope: %+v", change)
	}
	var out bytes.Buffer
	if err := Write(&out, report); err != nil || !strings.Contains(out.String(), "origin/.hidden/shop.luxo") ||
		strings.Contains(out.String(), "do-not-export") {
		t.Fatalf("expected the compiler input path without its contents: %v", err)
	}
	removed := reportChange(t, compareFixtures(t, target, base), "implementation")
	for _, detail := range removed.Details {
		if detail.After != "缺少" {
			t.Fatalf("removed file was not reported: %+v", detail)
		}
	}
	writeArtifact(t, target, "origin/.hidden/shop.luxo", `fn label(): String { return "do-not-export" }`)
	for _, reverse := range []bool{false, true} {
		from, to := base, target
		before, after := "无", "return <string>"
		if reverse {
			from, to = to, from
			before, after = after, before
		}
		report := compareFixtures(t, from, to)
		behavior := reportChange(t, report, "behavior")
		if len(report.Changes) != 2 || len(reportChange(t, report, "implementation").Details) != 4 || len(behavior.Details) != 1 {
			t.Fatalf("wrong hidden module scope: %+v", report.Changes)
		}
		d := behavior.Details[0]
		if d.Code != "behavior.changed" || d.Subject != "fn:.hidden/label" || len(d.Affected) != 0 || d.Before != before || d.After != after {
			t.Fatalf("unexpected behavior: %+v", d)
		}
		out.Reset()
		if err := Write(&out, report); err != nil || strings.Contains(out.String(), "do-not-export") || !strings.Contains(out.String(), "origin/.hidden/shop.luxo") {
			t.Fatalf("expected the source path and a redacted change: %v", err)
		}
	}
}

func TestCompareSeparatesNumberingFromSchemaMetadata(t *testing.T) {
	base, target := changesProject(t, oldFixture()), changesProject(t, oldFixture())
	editArtifact(t, target, lockPath, `"next_api_id":2`, `"next_api_id":3`)
	editArtifact(t, target, lockPath, `"listOrders":{"id":1`, `"listOrders":{"id":2`)
	editArtifact(t, target, schemaPath, `"listOrders":{"id":1`, `"listOrders":{"id":2,"deprecated":true`)
	report := compareFixtures(t, base, target)
	if len(report.Changes) != 2 {
		t.Fatalf("numbering-only wire changes appeared as contract changes: %+v", report.Changes)
	}
	numbers := reportChange(t, report, "numbering")
	if numbers.Impact != "编号历史与基线冲突" || numbers.Details[0].Subject != "API listOrders" {
		t.Fatalf("method numbering conflict was not found: %+v", numbers)
	}
	change := reportChange(t, report, "sdk-contract")
	if len(change.Details) != 1 || change.Details[0].Subject != "API listOrders · 已弃用" {
		t.Fatalf("wrong Schema metadata: %+v", change)
	}
}

func TestCompareReusesSameSnapshotForCachePolicyAndSource(t *testing.T) {
	base, target := changesProject(t, oldFixture()), changesProject(t, requiredFixture())
	const cacheFile = "luxo.cache.json"
	for _, tc := range []struct {
		name string
		text string
	}{
		{"invalid cache policy", `{"secret":"do-not-export"}`},
		{"empty cache policy", `{"version":1,"policies":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeArtifact(t, target, cacheFile, tc.text)
			report := compareFixtures(t, base, target)
			change := reportChange(t, report, "wire-contract")
			wantLine := tc.name == "empty cache policy"
			if (change.Details[0].Line > 0) != wantLine {
				t.Fatalf("unexpected annotation with %s: %+v", tc.name, change)
			}
			var encoded bytes.Buffer
			if err := Write(&encoded, report); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(encoded.Bytes(), []byte("do-not-export")) {
				t.Fatal("cache policy contents were disclosed")
			}
		})
	}
}

func TestCompareReportsSourceSyntaxAndMissingSourceAsUnknown(t *testing.T) {
	base := changesProject(t, oldFixture())
	for _, tc := range []struct{ name, text string }{
		{"no origin", ""},
		{"lexer error", "@" + string(rune(0xFF1A))},
		{"parser error", "api listOrders("},
		{"semantic error", "api listOrders(limit: Int): Int { return undocumented }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := changesProject(t, requiredFixture())
			if tc.text == "" {
				if err := os.Remove(filepath.Join(target, "origin", "shop.luxo")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeArtifact(t, target, "origin/shop.luxo", tc.text)
			}
			report := compareFixtures(t, base, target)
			change := reportChange(t, report, "wire-contract")
			if change.Details[0].Line != 0 || !slices.ContainsFunc(report.Unknowns, func(unknown Unknown) bool { return unknown.ID == "source-unverified" }) {
				t.Fatalf("invalid source was attributed: %+v", report)
			}
		})
	}
}

func TestCompareMasksStringDefaultsAndKeepsRealChange(t *testing.T) {
	makeString := func(t *testing.T, key string) string {
		dir := changesProject(t, oldFixture())
		writeArtifact(t, dir, "origin/shop.luxo", `api listOrders(limit: String = "`+key+`"): Int { return 1 }`)
		editArtifact(t, dir, lockPath, `"limit":{"id":1,"type":"Int","missing":{"default":"20"}`, `"limit":{"id":1,"type":"String","missing":{"default":"\"`+key+`\""}`)
		editArtifact(t, dir, schemaPath, `"limit","type":"Int","typeName":"Int"`, `"limit","type":"String","typeName":"String"`)
		return dir
	}
	before := makeString(t, "private-left")
	unchanged := compareFixtures(t, before, makeString(t, "private-left"))
	for _, c := range unchanged.Changes {
		if c.ID == "wire-contract" {
			t.Fatalf("invented a change to an identical string default: %s", c.ID)
		}
	}
	report := compareFixtures(t, before, makeString(t, "private-right"))
	var out bytes.Buffer
	if err := Write(&out, report); err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	change := reportChange(t, decoded, "wire-contract")
	if len(change.Details) != 1 || change.Details[0].Line == 0 || strings.Contains(out.String(), "private-") {
		t.Fatalf("default was missed or leaked: %s", out.String())
	}
}

func TestCompareRejectsUnknownOrInconsistentSnapshots(t *testing.T) {
	base := changesProject(t, oldFixture())
	for _, tc := range []struct{ name, file, before, after, want string }{
		{"outdated", lockPath, `"version":3`, `"version":2`, "unsupported lock version 2"},
		{"unparseable", lockPath, `"version":3`, `"version":invalid`, "cannot read luxo.lock"},
		{"unknown member", lockPath, `"version":3`, `"version":3,"bad":"do-not-export"`, "cannot read luxo.lock"},
		{"invalid numbering", lockPath, `"next_api_id":2`, `"next_api_id":1`, "invalid luxo.lock"},
		{"invalid schema", schemaPath, `"models":{}`, `"unknown":"do-not-export"`, "cannot read luxo.schema.json"},
		{"schema API ID", schemaPath, `"listOrders":{"id":1`, `"listOrders":{"id":2`, "does not match the lock"},
		{"missing schema API", schemaPath, `"listOrders":{"id":1`, `"different":{"id":1`, "does not match the lock"},
		{"schema param", schemaPath, `"limit","type":"Int"`, `"other","type":"Int"`, "does not match the lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := changesProject(t, oldFixture())
			editArtifact(t, target, tc.file, tc.before, tc.after)
			_, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "do-not-export") {
				t.Fatalf("unexpected snapshot error: %v", err)
			}
		})
	}
	if _, err := Compare(t.Context(), Input{Directory: t.TempDir()}, Input{Directory: base}); err == nil || !strings.Contains(err.Error(), "missing luxo.lock") {
		t.Fatalf("missing baseline lock accepted: %v", err)
	}
}

func TestCompareCancellationAndWriteFailure(t *testing.T) {
	dir := changesProject(t, oldFixture())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Compare(ctx, Input{Directory: dir}, Input{Directory: dir})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled comparison, got %v", err)
	}
	if err := Write(shortWriter{}, Report{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("expected short write, got %v", err)
	}
}

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }

func TestCompareUsesCurrentRenamedFileAndPreservesCRLFOffset(t *testing.T) {
	const earlier = "origin/shop/earlier.luxo"
	const current = "origin/shop/current.luxo"
	base := compiledProject(t, "// first\napi listOrders(prefix: String = \"😀\", limit: Int = 20): Int { return limit }\n")
	working, err := lockfile.LoadExisting(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	target := compiledProjectWithLock(t, "// first\r\napi listOrders(prefix: String = \"😀\", limit: Int): Int { return limit }\r\n", working)
	for app, path := range map[string]string{base: earlier, target: current} {
		destination := filepath.Join(app, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(app, "origin", "shop.luxo"), destination); err != nil {
			t.Fatal(err)
		}
	}
	report := compareFixtures(t, base, target)
	detail := reportChange(t, report, "wire-contract").Details[0]
	if detail.Path != current || detail.Line != 2 || detail.Range == nil ||
		detail.Range.Start.Line != 1 || detail.Range.Start.Character != 38 || detail.Range.End.Character != 43 {
		t.Fatalf("rename or CRLF/UTF-16 produced a stale range: %+v", detail)
	}
	impl := reportChange(t, report, "implementation").Details
	if len(impl) != 2 || impl[0].Subject != current || impl[0].Before != "缺少" || impl[1].Subject != earlier || impl[1].After != "缺少" {
		t.Fatalf("file evidence must describe actual added and removed paths: %+v", impl)
	}
	for _, evidence := range report.Evidence {
		if evidence.Path == earlier && evidence.Line != 0 {
			t.Fatalf("baseline-only path acquired a candidate location: %+v", evidence)
		}
	}
}

func TestCompareReportsOnlyFileChangeForLineEndings(t *testing.T) {
	base, target := changesProject(t, oldFixture()), changesProject(t, oldFixture())
	writeArtifact(t, base, "origin/shop.luxo", oldFixture().declared+"\n")
	writeArtifact(t, target, "origin/shop.luxo", oldFixture().declared+"\r\n")
	report := compareFixtures(t, base, target)
	if len(report.Changes) != 1 || report.Changes[0].ID != "implementation" || len(report.Changes[0].Details) != 1 {
		t.Fatalf("source byte difference was treated as a wire difference: %+v", report)
	}
}

func TestCompareDoesNotGiveRemovedMethodANewLocation(t *testing.T) {
	const previous = `api listOrders(limit: Int): Int { return limit }
api other(): Int { return 1 }`
	const replacement = `api replacement(limit: Int): Int { return limit }
api other(): Int { return 1 }`
	base := compiledProject(t, previous)
	working, err := lockfile.LoadExisting(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	target := compiledProjectWithLock(t, replacement, working)
	report := compareFixtures(t, base, target)
	wire := reportChange(t, report, "wire-contract")
	for _, detail := range wire.Details {
		if detail.Subject != "API listOrders · 服务与调用方式" {
			continue
		}
		if detail.After != "无" || detail.Path != "" || detail.Range != nil || detail.Line != 0 || detail.Code != "contract.removed" ||
			!slices.Equal(detail.Affected, []string{"listOrders"}) {
			t.Fatalf("replacement incorrectly presented as evidence for removed method: %+v", detail)
		}
		if !slices.ContainsFunc(report.Unknowns, func(item Unknown) bool { return item.ID == "source-unverified" }) {
			t.Fatal("removed method lacks explicit source uncertainty")
		}
		return
	}
	t.Fatalf("missing removed method change: %+v", wire)
}
