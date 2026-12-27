package codegen

import "testing"

func TestGeneratedDurationPredicates(t *testing.T) {
	runGeneratedFixture(t, `
model Probe @noTime { id: Int @id elapsed: Duration? @sortable scope elapsedSince = where(it.elapsed == 1ms) }
fn findNamed(input: Duration?): [Probe] { return Probe.findMany(elapsed: input, order: id.asc) }
fn findExpression(input: Duration?): [Probe] { return Probe.findMany(where: it.elapsed == input, order: id.asc) }
api named(elapsed: Duration?): [Probe] { return Probe.where(elapsed: elapsed).orderBy(id.asc).all() }
api expression(elapsed: Duration?): [Probe] { return Probe.where { row -> row.elapsed == elapsed }.orderBy(id.asc).all() }
api different(elapsed: Duration?): [Probe] { return Probe.where(it.elapsed != elapsed).orderBy(id.asc).all() }
api scoped(): [Probe] @scope(elapsedSince) { return Probe.orderBy(id.asc).all() }
api ordered(): [Probe] { return Probe.orderBy(elapsed.asc).all() }
`, durationPredicateAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Probe": {"id": 1, "elapsed": 2},
	}})
}

const durationPredicateAssertions = `package generated
import (
 "bytes"
 "encoding/json"
 "errors"
 "fmt"
 "net/http/httptest"
 "os"
 "slices"
 "testing"
 "time"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestDurationPredicates(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 db, err := pg.NewDB(t.Context(), connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(t.Context(), db, "CREATE TABLE probes(id bigint PRIMARY KEY, elapsed interval); INSERT INTO probes VALUES (1,'10 milliseconds'), (2,'1 milliseconds'), (3,NULL), (4,'-2 milliseconds')"); err != nil { t.Fatal(err) }
 app := NewFromDB(db)
 value := time.Millisecond
 for _, sample := range []struct { operation func(*time.Duration) ([]*Probe,error); input *time.Duration; want []int64 }{
  {func(input *time.Duration)([]*Probe,error){return app.findNamed(t.Context(),nil,input)}, &value, []int64{2}},
  {func(input *time.Duration)([]*Probe,error){return app.findExpression(t.Context(),nil,input)}, nil, []int64{3}},
 } {
  rows, err := sample.operation(sample.input)
  if err != nil || !slices.Equal(durationIDs(rows), sample.want) { t.Fatalf("query got %v, %v, want %v", durationIDs(rows),err,sample.want) }
 }
 inexact := 1001*time.Nanosecond
 if rows, err := app.findNamed(t.Context(), nil, &inexact); rows != nil || !errors.Is(err, pg.ErrDurationPrecision) { t.Fatalf("precision loss: %v %v", rows,err) }
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
 for _, binary := range []bool{false,true} {
  for _, sample := range []struct{ name string; params map[string]any; want []int64 }{
   {"named", map[string]any{"elapsed":time.Millisecond}, []int64{2}},
   {"named", map[string]any{"elapsed":nil}, []int64{3}},
   {"expression", map[string]any{"elapsed":-2*time.Millisecond}, []int64{4}},
   {"expression", map[string]any{"elapsed":nil}, []int64{3}},
   {"different", map[string]any{"elapsed":time.Millisecond}, []int64{1,4}},
   {"different", map[string]any{"elapsed":nil}, []int64{1,2,4}},
   {"scoped", nil, []int64{2}}, {"ordered", nil, []int64{4,2,1,3}},
  } {
   t.Run(fmt.Sprintf("%s/%t/%v",sample.name,binary,sample.params),func(t *testing.T){
    response := groupedResponse(t,router,sample.name,"id",[]byte{1},binary,sample.params)
    if response.Code != 200 { t.Fatalf("HTTP %d: %s",response.Code,response.Body.String()) }
    var rows []*Probe
    if binary { values, decodeErr := ReadColumnarProbe(response.Body.Bytes()); rows, err = referenceProbeList(values), decodeErr } else {
     var envelope struct{ Data []*Probe }; err = json.Unmarshal(response.Body.Bytes(), &envelope); rows = envelope.Data
    }
    if err != nil || !slices.Equal(durationIDs(rows),sample.want) { t.Fatalf("query got %v, %v, want %v",durationIDs(rows),err,sample.want) }
   })
  }
 }
}

func durationIDs(rows []*Probe) []int64 {
 ids := make([]int64, len(rows))
 for index, row := range rows { ids[index] = row.Id }
 return ids
}
`

func TestGeneratedEnumPredicates(t *testing.T) {
	runGeneratedFixture(t, `
enum Stage { ZULU ALPHA MIDDLE }
model Probe @noTime @crud(only: [list]) { id: Int @id stage: Stage? @filterable @sortable elapsed: Duration? @sortable }
api named(stage: Stage?): [Probe] { return Probe.where(stage: stage).orderBy(id.asc).all() }
api expression(stage: Stage?): [Probe] { return Probe.where { row -> row.stage == stage }.orderBy(id.asc).all() }
api byFind(stage: Stage?): [Probe] { return Probe.findMany(stage: stage, order: id.asc) }
api member(stages: [Stage]): [Probe] { return Probe.where(it.stage in stages).orderBy(id.asc).all() }
api ordered(): [Probe] { return Probe.orderBy(stage.asc).all() }
`, enumPredicateAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Probe": {"id": 1, "stage": 2, "elapsed": 3},
	}})
}

const enumPredicateAssertions = `package generated
import (
 "bytes"
 "encoding/json"
 "fmt"
 "net/http/httptest"
 "os"
 "slices"
 "testing"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
 "github.com/light-speak/luxo/pkg/lux/schema"
)

func TestEnumPredicates(t *testing.T) {
 connection := os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection == "" { t.Skip("requires isolated LUXO_TEST_DATABASE_URL") }
 db, err := pg.NewDB(t.Context(), connection)
 if err != nil { t.Fatal(err) }
 t.Cleanup(db.Close)
 if _, err := pg.Exec(t.Context(), db, "CREATE TABLE probes(id bigint PRIMARY KEY, stage text, elapsed interval); INSERT INTO probes VALUES (1,'ZULU','10 milliseconds'),(2,'ALPHA','1 milliseconds'),(3,NULL,NULL),(4,'MIDDLE','-2 milliseconds')"); err != nil { t.Fatal(err) }
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, NewFromDB(db)); err != nil { t.Fatal(err) }
 for _, binary := range []bool{false,true} {
  for _, sample := range []struct{ name string; params map[string]any; want []int64; status int }{
   {"named", map[string]any{"stage":"ALPHA"}, []int64{2}, 200},
   {"named", map[string]any{"stage":nil}, []int64{3}, 200},
   {"expression", map[string]any{"stage":"MIDDLE"}, []int64{4}, 200},
   {"expression", map[string]any{"stage":nil}, []int64{3}, 200},
   {"byFind", map[string]any{"stage":"ZULU"}, []int64{1}, 200},
   {"member", map[string]any{"stages":[]string{"MIDDLE","ZULU"}}, []int64{1,4}, 200},
   {"member", map[string]any{"stages":[]string{"FUTURE"}}, nil, 400},
   {"ordered", nil, []int64{2,4,1,3}, 200},
   {"listProbes", map[string]any{"$filters":[]api.Filter{{Field:"stage",Operator:"eq",Value:"ALPHA"}}}, []int64{2}, 200},
   {"listProbes", map[string]any{"$filters":[]api.Filter{{Field:"stage",Operator:"ne",Value:"ALPHA"}},"$sorters":[]api.Sorter{{Field:"stage",Order:"asc"}}}, []int64{4,1}, 200},
   {"listProbes", map[string]any{"$sorters":[]api.Sorter{{Field:"elapsed",Order:"asc"}}}, []int64{4,2,1,3}, 200},
   {"listProbes", map[string]any{"$filters":[]api.Filter{{Field:"stage",Operator:"eq",Value:"FUTURE"}}}, nil, 400},
   {"listProbes", map[string]any{"$filters":[]api.Filter{{Field:"stage",Operator:"contains",Value:"ALPHA"}}}, nil, 400},
   {"listProbes", map[string]any{"$filters":[]api.Filter{{Field:"elapsed",Operator:"eq",Value:"1000"}}}, nil, 400},
  } {
   t.Run(fmt.Sprintf("%s/%t/%v",sample.name,binary,sample.params),func(t *testing.T){
    response := groupedResponse(t,router,sample.name,"id",[]byte{1},binary,sample.params)
    if response.Code != sample.status { t.Fatalf("HTTP %d: %s",response.Code,response.Body.String()) }
    if sample.status != 200 { return }
    rows := decodeEnumPredicateRows(t,router,response.Body.Bytes(),sample.name,binary)
    ids := make([]int64,len(rows)); for index,row := range rows { ids[index] = row.Id }
    if !slices.Equal(ids,sample.want) { t.Fatalf("query got %v, want %v",ids,sample.want) }
   })
  }
 }
}

func decodeEnumPredicateRows(t *testing.T, router *api.Router, body []byte, name string, binary bool) []*Probe {
 t.Helper()
 if binary && name != "listProbes" {
  rows, err := ReadColumnarProbe(body); if err != nil { t.Fatal(err) }; return referenceProbeList(rows)
 }
 if binary {
  var err error
  body, err = schema.BinaryPaginatedListToJSON(nil,body,router.Schema.Models["Probe"],router.Schema)
  if err != nil { t.Fatal(err) }
  var page struct { Items []*Probe }; if err := json.Unmarshal(body,&page); err != nil { t.Fatal(err) }; return page.Items
 }
 if name == "listProbes" {
  var page struct { Data struct { Items []*Probe } }; if err := json.Unmarshal(body,&page); err != nil { t.Fatal(err) }; return page.Data.Items
 }
 var response struct { Data []*Probe }; if err := json.Unmarshal(body,&response); err != nil { t.Fatal(err) }; return response.Data
}
`
