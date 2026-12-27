package codegen

import "testing"

func TestGeneratedTypedVisibleClaims(t *testing.T) {
	runGeneratedFixture(t, `
enum Tier { BASIC PRO }
model Account @noTime @withAuth(stores: [id, tag, teams, tier, externalId], default: true) {
 id: Int @id
 tag: String?
 teams: [Int]
 tier: Tier?
 externalId: UUID
}
model Item @noTime {
 id: Int @id
 entered: String? @visible((my.tag ?: "default") == "default")
 joined: String? @visible(4 in my.teams)
 premium: String? @visible((my.tier ?: Tier.BASIC) == Tier.PRO)
 linked: String? @visible(my.externalId == my.externalId)
 skipped: String? @visible(true || my.tag == null)
}
`, `package generated
import (
 "bytes"
 "testing"
 "time"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/auth"
)
func TestTypedFields(t *testing.T) {
 cfg := &auth.Config{Secret:"typed-visibility", Expires:time.Hour}
 markers := []string{"field-A","field-B","field-C","field-D","field-E"}
 row := &Item{Id:1,Entered:&markers[0],Joined:&markers[1],Premium:&markers[2],Linked:&markers[3],Skipped:&markers[4]}
 for _, sample := range []struct{ raw, fields string }{
  {"{\"tag\":null,\"teams\":[3,4],\"tier\":\"PRO\",\"externalId\":\"550e8400-e29b-41d4-a716-446655440000\"}", "ABCDE"},
  {"{\"tag\":\"\",\"teams\":[],\"tier\":null}", "E"},
  {"{\"tag\":\"default\",\"teams\":[4,null],\"tier\":\"OTHER\",\"externalId\":\"invalid\"}", "AE"},
  {"{\"tag\":true,\"teams\":null}", "E"},
  {"{}", "E"},
 } {
  token,err:=auth.SignForSubject(cfg,"Account",func(dst []byte)([]byte,error){return append(dst,sample.raw...),nil})
  if err!=nil{t.Fatal(err)}
  claims,err:=auth.Verify(cfg,token)
  if err!=nil{t.Fatal(err)}
  out:=&api.ResponseBuf{Identity:claims}
  if err:=row.WriteLuxo(out,nil);err!=nil{t.Fatal(err)}
  for i, marker:=range markers{
   want:=bytes.IndexByte([]byte(sample.fields),byte('A'+i))>=0
   if bytes.Contains(out.B,[]byte(marker))!=want{t.Errorf("%s, %s: want visible=%v",sample.raw,marker,want)}
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Account": {"id": 1, "tag": 2, "teams": 3, "tier": 4, "externalId": 5},
		"Item":    {"id": 1, "entered": 2, "joined": 3, "premium": 4, "linked": 5, "skipped": 6},
	}})
}

func TestGeneratedVisibleDateTimeClaim(t *testing.T) {
	runGeneratedFixture(t, `model Account @noTime @withAuth(stores: [id, expiresAt, reviewedAt], default: true) {
  id: Int @id
  expiresAt: DateTime
  reviewedAt: DateTime?
}
model Guest @noTime @withAuth(stores: [id, expiresAt]) {
  id: Int @id
  expiresAt: DateTime
}
model Report @noTime {
  id: Int @id
  active: String? @visible(time.parse("2026-01-02T03:04:05.123456789Z", "2006-01-02T15:04:05.999999999Z07:00").before(my.expiresAt))
  inactive: String? @visible(!(my.expiresAt > time.parse("2026-01-02T03:04:05.123456789Z", "2006-01-02T15:04:05.999999999Z07:00")))
  short: String? @visible(true || my.expiresAt.before(time.parse("bad", "2006")))
  invalidDate: String? @visible(my.expiresAt.before(time.parse("bad", "2006")))
  verified: String? @visible(my.expiresAt == my.expiresAt)
  recent: String? @visible((my.reviewedAt?.year ?: 0) >= 2026)
  pending: String? @visible(my.reviewedAt == null)
}`, `package generated

import (
 "bytes"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/auth"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestVisibleDateTime(t *testing.T) {
 cfg := &auth.Config{Secret: "visible-date-test", Expires: time.Hour}
 claims := func(subject string, write auth.ClaimsWriter) auth.Claims {
  t.Helper()
  token, err := auth.SignForSubject(cfg, subject, write)
  if err != nil { t.Fatal(err) }
  value, err := auth.Verify(cfg, token)
  if err != nil { t.Fatal(err) }
  return value
 }
 raw := func(text string) auth.ClaimsWriter {
  return func(dst []byte) ([]byte, error) { return append(dst, text...), nil }
 }
 cutoff := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
 active, inactive, short, verified := "visible-active", "visible-inactive", "visible-short", "visible-verified"
 recent, pending := "recent-review", "pending-review"
 report := Report{Id: 1, Active: &active, Inactive: &inactive, Short: &short, InvalidDate: &short, Verified: &verified, Recent: &recent, Pending: &pending}
 writers := map[string]func(*api.ResponseBuf, []byte) error{
  "row": report.WriteLuxo,
  "column-pointers": func(out *api.ResponseBuf, mask []byte) error {
   return WriteColumnarReport(out, []*Report{&report}, mask)
  },
  "column-values": func(out *api.ResponseBuf, mask []byte) error {
   return WriteColumnarReportValues(out, []Report{report}, mask)
  },
 }
 normalMask, err := codec.AppendSelectionMask(nil, []byte{47}, nil)
 if err != nil { t.Fatal(err) }
 errorMask, err := codec.AppendSelectionMask(nil, []byte{16}, nil)
 if err != nil { t.Fatal(err) }
 current := claims("Account", (&Account{Id: 1, ExpiresAt: cutoff.Add(time.Nanosecond)}).AppendClaimsJSON)
 // Keep the public id selected even when both optional fields are hidden.
 reviewMask, err := codec.AppendSelectionMask(nil, []byte{193}, nil)
 if err != nil { t.Fatal(err) }
 for _, sample := range []struct{
  name string
  identity any
  recent, pending bool
 }{
  {"valid", claims("Account", (&Account{Id: 1, ExpiresAt: cutoff, ReviewedAt: &cutoff}).AppendClaimsJSON), true, false},
  {"explicit-null", current, false, true},
  {"past", claims("Account", raw("{\"reviewedAt\":\"2025-12-31T23:59:59Z\"}")), false, false},
  {"absent", claims("Account", raw("{\"id\":1}")), false, false},
  {"malformed", claims("Account", raw("{\"reviewedAt\":\"not-a-date\"}")), false, false},
  {"foreign", claims("Guest", raw("{\"reviewedAt\":null}")), false, false},
  {"anonymous", nil, false, false},
 }{
  for name, write := range writers {
   out := &api.ResponseBuf{Identity: sample.identity}
   if err := write(out, reviewMask); err != nil { t.Fatal(name, err) }
   if bytes.Contains(out.B, []byte(recent)) != sample.recent || bytes.Contains(out.B, []byte(pending)) != sample.pending {
    t.Errorf("%s %s unexpected optional claim visibility: %x", sample.name, name, out.B)
   }
  }
 }
 for _, sample := range []struct {
  name string
  identity any
  active, inactive bool
 }{
  {"later-by-one-nanosecond", current, true, false},
  {"same-instant", claims("Account", (&Account{Id: 1, ExpiresAt: cutoff}).AppendClaimsJSON), false, true},
  {"wrong-subject", claims("Guest", (&Guest{Id: 1, ExpiresAt: cutoff}).AppendClaimsJSON), false, false},
  {"missing", claims("Account", raw("{\"id\":1}")), false, false},
  {"null", claims("Account", raw("{\"expiresAt\":null}")), false, false},
  {"wrong-json-type", claims("Account", raw("{\"expiresAt\":42}")), false, false},
  {"invalid-date", claims("Account", raw("{\"expiresAt\":\"not-a-date\"}")), false, false},
  {"no-identity", nil, false, false},
 } {
  t.Run(sample.name, func(t *testing.T) {
   for name, write := range writers {
    out := &api.ResponseBuf{Identity: sample.identity}
    if err := write(out, normalMask); err != nil { t.Fatal(name, err) }
    if bytes.Contains(out.B, []byte(active)) != sample.active ||
     bytes.Contains(out.B, []byte(inactive)) != sample.inactive ||
     bytes.Contains(out.B, []byte(verified)) != (sample.active || sample.inactive) ||
     !bytes.Contains(out.B, []byte(short)) { t.Fatalf("%s unexpected visibility: %x", name, out.B) }
   }
  })
 }
 for name, write := range writers {
  if err := write(&api.ResponseBuf{Identity: current}, errorMask); err == nil {
   t.Fatalf("%s dropped a checked time.parse error", name)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Account": {"id": 1, "expiresAt": 2, "reviewedAt": 3}, "Guest": {"id": 1, "expiresAt": 2},
		"Report": {"id": 1, "active": 2, "inactive": 3, "short": 4, "invalidDate": 5, "verified": 6, "recent": 7, "pending": 8},
	}})
}
