package changes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

const relationFixture = `model User @noTime {
  id: Int @id
  external: String
  teams: [Team] @via(memberships.team)
  memberships: [Membership] @by(external -> account)
}
model Membership @noTime {
  id: Int @id
  account: String
  otherAccount: String
  teamId: Int?
  otherTeamId: Int?
  team: Team? @by(teamId -> id)
  fallback: Team? @by(teamId -> id)
}
model Team @noTime {
  id: Int @id
  owner: String
  backupOwner: String
}
api lookup(id: Int): User? { return User.find(id) }
`

func TestCompareDistinguishesGeneratedRelationMappings(t *testing.T) {
	direct := strings.Replace(relationFixture, "@via(memberships.team)", "@by(external -> owner)", 1)
	for _, tc := range []struct {
		name, old, next string
		subjects        []string
		before, after   string
	}{
		{"direct mapped key", direct, strings.Replace(direct, "external -> owner", "external -> backupOwner", 1),
			[]string{"User.teams"}, "Team.owner", "Team.backupOwner"},
		{"same target different member", relationFixture, strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1),
			[]string{"User.teams"}, "Membership.team", "Membership.fallback"},
		{"direct to via", direct, relationFixture, []string{"User.teams"}, "Team.owner", "Membership.team"},
		{"only collection mapping", relationFixture, strings.Replace(relationFixture, "external -> account", "external -> otherAccount", 1),
			[]string{"User.memberships", "User.teams"}, "Membership.account", "Membership.otherAccount"},
		{"only member mapping", relationFixture, strings.Replace(relationFixture, "team: Team? @by(teamId", "team: Team? @by(otherTeamId", 1),
			[]string{"Membership.team", "User.teams"}, "Membership.teamId", "Membership.otherTeamId"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, target := compiledProject(t, tc.old), compiledProject(t, tc.next)
			report := compareFixtures(t, base, target)
			change := reportChange(t, report, "relation-mapping")
			if len(change.Details) != len(tc.subjects) {
				t.Fatalf("unexpected relation changes: %+v", change.Details)
			}
			for _, subject := range tc.subjects {
				index := slices.IndexFunc(change.Details, func(detail Detail) bool { return strings.Contains(detail.Subject, subject) })
				if index < 0 {
					t.Fatalf("missing relation change for %s: %+v", subject, change.Details)
				}
				detail := change.Details[index]
				if !strings.Contains(detail.Before, tc.before) || !strings.Contains(detail.After, tc.after) {
					t.Fatalf("missing distinct mapping: %+v", detail)
				}
			}
			if len(change.Evidence) < 2 || report.Evidence[change.Evidence[0]].Path != schemaPath ||
				report.Evidence[change.Evidence[1]].Path != schemaPath {
				t.Fatalf("missing baseline and target Schema evidence: %+v", change)
			}
			if !strings.Contains(change.Summary, "均可由各自源码重生成") ||
				slices.ContainsFunc(report.Unknowns, func(item Unknown) bool { return item.ID == "relation-source-unverified" }) {
				t.Fatalf("generated snapshots did not verify: %+v", report)
			}
		})
	}
}

func TestCompareSeparatesStaleRelationMetadataFromSource(t *testing.T) {
	alternate := strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1)
	for _, tc := range []struct {
		name     string
		schema   string
		current  string
		hasDelta bool
	}{
		{"changed metadata only", alternate, relationFixture, true},
		{"stale unchanged metadata", relationFixture, alternate, false},
		{"missing source", alternate, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, target := compiledProject(t, relationFixture), compiledProject(t, tc.schema)
			writeArtifact(t, target, "origin/shop.luxo", tc.current)
			report := compareFixtures(t, base, target)
			index := slices.IndexFunc(report.Unknowns, func(item Unknown) bool { return item.ID == "relation-source-unverified" })
			if index < 0 || len(report.Unknowns[index].Evidence) != 1 ||
				report.Evidence[report.Unknowns[index].Evidence[0]].Side != "target" {
				t.Fatalf("failed to identify metadata with unverified source: %+v", report)
			}
			index = slices.IndexFunc(report.Changes, func(item Change) bool { return item.ID == "relation-mapping" })
			if (index >= 0) != tc.hasDelta {
				t.Fatalf("misreported the Schema metadata difference: %+v", report)
			}
			if index >= 0 && (strings.Contains(report.Changes[index].Summary, "均可由各自源码重生成") ||
				report.Changes[index].Details[0].Path != "" || report.Changes[index].Details[0].Range != nil) {
				t.Fatalf("attributed stale metadata to candidate source: %+v", report.Changes[index])
			}
		})
	}
}

func TestCompareRejectsDamagedRelationMetadata(t *testing.T) {
	direct := strings.Replace(relationFixture, "@via(memberships.team)", "@by(external -> owner)", 1)
	for _, tc := range []struct {
		name, source string
		edit         func(*schema.Model)
	}{
		{"missing member", relationFixture, func(user *schema.Model) {
			user.ViaPaths["teams"] = schema.ViaPath{Collection: "memberships", Member: "absent"}
		}},
		{"missing public relation", direct, func(user *schema.Model) {
			user.Fields = slices.DeleteFunc(user.Fields, func(field schema.Field) bool { return field.Name == "teams" })
		}},
		{"misnumbered relation", direct, func(user *schema.Model) {
			user.FieldByName("teams").ID = 200
		}},
		{"missing direct join key", direct, func(user *schema.Model) {
			user.FieldByName("teams").RemoteKey = ""
		}},
		{"unknown relation kind", direct, func(user *schema.Model) {
			user.FieldByName("teams").RelationKind = "unknown"
		}},
		{"unlocked public relation", direct, func(user *schema.Model) {
			extra := *user.FieldByName("teams")
			extra.ID, extra.Name = 201, "extra"
			user.Fields = append(user.Fields, extra)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, target := compiledProject(t, tc.source), compiledProject(t, tc.source)
			raw, err := os.ReadFile(filepath.Join(target, schemaPath))
			if err != nil {
				t.Fatal(err)
			}
			var doc schema.Schema
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			if err := doc.Prepare(); err != nil {
				t.Fatal(err)
			}
			tc.edit(doc.Models["User"])
			altered, err := doc.ToJSON()
			if err != nil {
				t.Fatal(err)
			}
			writeArtifact(t, target, schemaPath, string(altered))
			_, err = Compare(t.Context(), Input{Directory: base}, Input{Directory: target})
			if err == nil || !strings.Contains(err.Error(), "Schema") {
				t.Fatalf("damaged metadata accepted: %v", err)
			}
		})
	}
}

func TestCompareShowsAddedAndRemovedRelationsSeparately(t *testing.T) {
	current := strings.Replace(relationFixture, "teams: [Team]", "renamed: [Team]", 1)
	base, target := compiledProject(t, relationFixture), compiledProject(t, current)
	details := reportChange(t, compareFixtures(t, base, target), "relation-mapping").Details
	if len(details) != 2 || details[0].Subject != "关系 User.renamed" || details[0].Before != "无" ||
		details[1].Subject != "关系 User.teams" || details[1].After != "无" {
		t.Fatalf("incorrect added or removed relation: %+v", details)
	}
}

func TestCompareVerifiesRelationsDespiteUnrelatedSourceEdit(t *testing.T) {
	base := compiledProject(t, relationFixture)
	if report := compareFixtures(t, base, base); len(report.Changes) != 0 {
		t.Fatalf("identical project yielded differences: %+v", report)
	}
	next := compiledProject(t, relationFixture+"// source comment\n")
	report := compareFixtures(t, base, next)
	if len(report.Changes) != 1 || report.Changes[0].ID != "implementation" ||
		slices.ContainsFunc(report.Unknowns, func(item Unknown) bool { return item.ID == "relation-source-unverified" }) {
		t.Fatalf("unrelated change affected relation metadata: %+v", report)
	}
}

func TestCompareIdentifiesStaleBaselineRelations(t *testing.T) {
	base := compiledProject(t, relationFixture)
	target := compiledProject(t, relationFixture)
	writeArtifact(t, base, "origin/shop.luxo", strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1))
	report := compareFixtures(t, base, target)
	for _, issue := range report.Unknowns {
		if issue.ID == "relation-source-unverified" && len(issue.Evidence) == 1 && report.Evidence[issue.Evidence[0]].Side == "baseline" {
			return
		}
	}
	t.Fatalf("expected stale base metadata only: %+v", report.Unknowns)
}

func TestRelationDisplayIncludesRemoteResolverIdentity(t *testing.T) {
	mapping := relationMapping{target: "Customer", localKey: "customerId", remoteKey: "id", module: "billing", targetModule: "accounts", foreignKey: "uuid"}
	line := mapping.display(relationName{"Order", "customer"}, false)
	for _, part := range []string{"Order.customerId", "Customer.id", "billing", "accounts", "uuid"} {
		if !strings.Contains(line, part) {
			t.Errorf("missing %s in %s", part, line)
		}
	}
}

func TestChangedRelationsIdentifyModuleMove(t *testing.T) {
	name := relationName{"Order", "customer"}
	graph := func(module string) relationGraph {
		return relationGraph{mappings: map[relationName]relationMapping{
			name: {target: "Customer", localKey: "customerId", remoteKey: "id", module: module, targetModule: module},
		}}
	}
	details := changedRelations(graph("shop"), graph("billing"))
	if len(details) != 1 || details[0].Before == details[0].After ||
		!strings.Contains(details[0].Before, "shop") || !strings.Contains(details[0].After, "billing") {
		t.Fatalf("module move must identify both endpoints: %+v", details)
	}
}

func TestCompareRejectsDirectRelationMetadataContradictingLock(t *testing.T) {
	direct := strings.Replace(relationFixture, "@via(memberships.team)", "@by(external -> owner)", 1)
	base := compiledProject(t, direct)
	for _, tc := range []struct {
		name, model, field string
		edit               func(*schema.Field)
	}{
		{"unknown local key", "User", "teams", func(field *schema.Field) { field.LocalKey = "missing" }},
		{"unknown remote key", "User", "teams", func(field *schema.Field) { field.RemoteKey = "missing" }},
		{"different key types", "User", "teams", func(field *schema.Field) { field.RemoteKey = "id" }},
		{"a relation is not a key", "User", "teams", func(field *schema.Field) { field.LocalKey = "memberships" }},
		{"wrong target service", "User", "teams", func(field *schema.Field) { field.TargetModule = "wrong" }},
		{"missing target service", "User", "teams", func(field *schema.Field) { field.TargetModule = "" }},
		{"unrelated resolver", "User", "teams", func(field *schema.Field) { field.ForeignKey = "owner" }},
		{"single kind on list", "User", "teams", func(field *schema.Field) { field.RelationKind = schema.RelationHasOne }},
		{"list kind on single", "Membership", "team", func(field *schema.Field) { field.RelationKind = schema.RelationHasMany }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := compiledProject(t, direct)
			editPublicModelSchema(t, target, func(doc *schema.Schema) {
				tc.edit(doc.Models[tc.model].FieldByName(tc.field))
			})
			for _, pair := range [][2]string{{base, target}, {target, base}, {target, target}} {
				report, err := Compare(t.Context(), Input{Directory: pair[0]}, Input{Directory: pair[1]})
				if err == nil || !strings.Contains(err.Error(), tc.model+"."+tc.field) || report.FormatVersion != 0 {
					t.Fatalf("inconsistent direct relation yielded report %+v / %v", report, err)
				}
			}
		})
	}
}

func TestCompareChecksStoredRelationKeysIncludingHiddenColumns(t *testing.T) {
	const src = `model Item @noTime {
  id: Int @id
  code: String @hidden
  weight: Float
  val entryCount: Int get @count(entries)
  entries: [Entry] @by(code -> parent)
}
model Entry @noTime {
  id: Int @id
  parent: String? @hidden
  quantity: Float
}`
	base := compiledProject(t, src)
	if report := compareFixtures(t, base, base); len(report.Changes) != 0 {
		t.Fatal("hidden stored keys must be checked against the lock")
	}
	for _, tc := range []struct{ local, remote string }{
		{"entryCount", "id"},
		{"weight", "quantity"},
	} {
		bad := compiledProject(t, src)
		editPublicModelSchema(t, bad, func(doc *schema.Schema) {
			field := doc.Models["Item"].FieldByName("entries")
			field.LocalKey, field.RemoteKey = tc.local, tc.remote
		})
		report, err := Compare(t.Context(), Input{Directory: bad}, Input{Directory: bad})
		if err == nil || !strings.Contains(err.Error(), "Item.entries") || report.FormatVersion != 0 {
			t.Fatalf("accepted non-key columns %s -> %s: %v", tc.local, tc.remote, err)
		}
	}
}

func TestCompareChecksFederatedRelationResolver(t *testing.T) {
	makeProject := func() string {
		t.Helper()
		return compiledFiles(t, lockfile.New(),
			sourceFile{"origin/catalog/model.luxo", "model Product @noTime { sku: String @id }"},
			sourceFile{"origin/review/model.luxo", "model Review @noTime { productSku: String }\nextend Product { reviews: [Review] }"})
	}
	base := makeProject()
	target := makeProject()
	if report := compareFixtures(t, base, target); len(report.Changes) != 0 {
		t.Fatal("identical federated projects differ")
	}
	for _, tc := range []struct {
		name string
		edit func(*schema.Field)
	}{
		{"missing resolver", func(f *schema.Field) { f.ForeignKey = "" }},
		{"wrong resolver", func(f *schema.Field) { f.ForeignKey = "productId" }},
		{"wrong remote key", func(f *schema.Field) { f.RemoteKey = "productId" }},
		{"wrong route", func(f *schema.Field) { f.ForeignKey, f.RemoteKey = "other", "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := makeProject()
			editPublicModelSchema(t, bad, func(doc *schema.Schema) {
				f := doc.Models["Product"].FieldByName("reviews")
				if f.Module != "review" || f.RemoteKey != "productSku" || f.ForeignKey != f.RemoteKey {
					t.Fatalf("unexpected generated relationship: %+v", f)
				}
				tc.edit(f)
			})
			report, err := Compare(t.Context(), Input{Directory: bad}, Input{Directory: bad})
			if err == nil || !strings.Contains(err.Error(), "Product.reviews") || report.FormatVersion != 0 {
				t.Fatalf("invalid route yielded report %d: %v", report.FormatVersion, err)
			}
		})
	}
}

func TestCompareRejectsIneligibleSerialOwnerKey(t *testing.T) {
	for _, candidate := range []string{"Int?", "Int", "[Int]", "String"} {
		t.Run(candidate, func(t *testing.T) {
			dir := compiledFiles(t, lockfile.New(),
				sourceFile{"origin/catalog/model.luxo", "model Product @noTime { sku: Int @serial alias: " + candidate + " }"},
				sourceFile{"origin/review/model.luxo", "model Review @noTime { productSku: Int }\nextend Product { reviews: [Review] @by(sku -> productSku) }"})
			editPublicModelSchema(t, dir, func(doc *schema.Schema) {
				model := doc.Models["Product"]
				sku := model.FieldByName("sku")
				sku.Directives, sku.PrimaryKey = nil, false
				model.FieldByName("alias").PrimaryKey = true
				model.FieldByName("reviews").LocalKey = "alias"
			})
			report, err := Compare(t.Context(), Input{Directory: dir}, Input{Directory: dir})
			if err == nil || !strings.Contains(err.Error(), "Product.") || report.FormatVersion != 0 {
				t.Fatalf("accepted %s as an implicit serial owner: %v", candidate, err)
			}
		})
	}
}

func TestCompareChecksFederatedSingleOwnerKey(t *testing.T) {
	for _, key := range []string{"@id", "@serial", "@id @serial"} {
		t.Run(key, func(t *testing.T) {
			makeProject := func() string {
				t.Helper()
				return compiledFiles(t, lockfile.New(),
					sourceFile{"origin/catalog/model.luxo", "model Product @noTime { sku: Int " + key + " legacySku: Int }"},
					sourceFile{"origin/review/model.luxo", "model Review @noTime { owner: Int }\nextend Product { latest: Review? @by(sku -> owner) }"})
			}
			base := makeProject()
			if diff := compareFixtures(t, base, base); len(diff.Changes) != 0 {
				t.Fatal("identical owner keys differ")
			}
			for _, tc := range []struct {
				name string
				edit func(*schema.Field)
			}{
				{"wrong owner key", func(f *schema.Field) { f.LocalKey = "legacySku" }},
				{"wrong direction", func(f *schema.Field) { f.RelationKind = schema.RelationBelongsTo }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					bad := makeProject()
					editPublicModelSchema(t, bad, func(doc *schema.Schema) {
						field := doc.Models["Product"].FieldByName("latest")
						if field == nil || field.LocalKey != "sku" || field.RemoteKey != "owner" || field.RelationKind != schema.RelationHasOne {
							t.Fatalf("unexpected generated relation: %+v", field)
						}
						tc.edit(field)
					})
					for _, pair := range [][2]string{{base, bad}, {bad, base}, {bad, bad}} {
						report, err := Compare(t.Context(), Input{Directory: pair[0]}, Input{Directory: pair[1]})
						if err == nil || !strings.Contains(err.Error(), "Product.latest") || report.FormatVersion != 0 {
							t.Fatalf("invalid join yielded report %d: %v", report.FormatVersion, err)
						}
					}
				})
			}
		})
	}
}
