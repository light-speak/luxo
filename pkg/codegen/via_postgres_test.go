package codegen

import (
	"strings"
	"testing"
)

func TestGeneratedViaPostgres(t *testing.T) {
	ids := viaIDs()
	ids.ModelFields["Membership"]["deletedAt"] = 6
	ids.ModelFields["Team"]["deletedAt"] = 5
	ids.ModelFields["Membership"]["tags"] = 7
	ids.ModelFields["Membership"]["tagCount"] = 8
	ids.ModelFields["Tag"] = map[string]int{"id": 1, "membershipId": 2}
	src := strings.NewReplacer(
		"model Membership @noTime", "model Membership @noTime @soft",
		"model Team @noTime", "model Team @noTime @soft",
		"external: String", "external: String @hidden",
		"role: String", "role: String tags: [Tag] val tagCount: Int get @count(tags)",
		"teamId: Int?", "teamId: Int? @internal",
	).Replace(viaSource)
	src += `
model Tag @noTime { id: Int @id membershipId: Int }
api roster(): [User] { return User.orderBy(id.asc).all() }
api firstTeamName(id: Int): String {
  val user = User.where(id: id).first() ?: throw error.NotFound
  for team in user.teams { return team.name }
  return "none"
}
`
	runGeneratedFixture(t, src, viaPostgresAssertions, ids)
}

const viaPostgresAssertions = `package generated
import (
 "bytes"
 "context"
 "encoding/json"
 "fmt"
 "net/http/httptest"
 "os"
 "strings"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/pg"
 "github.com/light-speak/luxo/pkg/lux/schema"
 "github.com/light-speak/luxo/pkg/lux/selection"
)
type viaTrace struct { sql []string }
func(*viaTrace)DatabaseTraceDetails()bool{return true}
func(s *viaTrace)StartDatabaseQuery(ctx context.Context,m lux.DatabaseTraceMeta)context.Context{
 if m.Operation=="SELECT"{s.sql=append(s.sql,m.Statement)}
 return ctx
}
func(*viaTrace)FinishDatabaseQuery(context.Context,lux.DatabaseTraceResult){}
func(*viaTrace)StartDatabaseAcquire(ctx context.Context,_ lux.DatabasePoolTraceMeta)context.Context{return ctx}
func(*viaTrace)FinishDatabaseAcquire(context.Context,error){}

func TestViaRealProjection(t *testing.T){
 url:=os.Getenv("LUXO_TEST_DATABASE_URL")
 if url==""{t.Skip("requires isolated LUXO_TEST_DATABASE_URL")}
 db,err:=pg.NewDB(t.Context(),url);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 const sql="CREATE TABLE users(id bigint PRIMARY KEY,external text NOT NULL);"+
 "CREATE TABLE memberships(id bigint PRIMARY KEY,account text NOT NULL,team_id bigint,role text NOT NULL,deleted_at timestamptz);"+
 "CREATE TABLE teams(id bigint PRIMARY KEY,name text NOT NULL,manager_id bigint,deleted_at timestamptz);"+
 "CREATE TABLE managers(id bigint PRIMARY KEY,name text NOT NULL);"+
 "CREATE TABLE tags(id bigint PRIMARY KEY,membership_id bigint NOT NULL);"+
 "INSERT INTO tags VALUES(1,1),(2,1),(3,2);"+
 "INSERT INTO users SELECT n,'u'||n FROM generate_series(1,100) n;"+
 "INSERT INTO teams VALUES (0,'North',1,NULL),(1,'West',NULL,NULL),(2,'Deleted',NULL,now());"+
 "INSERT INTO managers VALUES(1,'Lee');"+
 "INSERT INTO memberships SELECT n,'u'||n,n%2,'member',NULL FROM generate_series(1,98) n;"+
 "INSERT INTO memberships VALUES (101,'u99',0,'former',now()),(102,'u100',2,'deleted',NULL),(103,'u100',NULL,'empty',NULL),(104,'u100',77,'missing',NULL)"
 if _,err=pg.Exec(t.Context(),db,sql);err!=nil{t.Fatal(err)}
 app:=NewFromDB(db);app.SetLoaders(NewDefaultLoaders(app,dataloader.DefaultConfig()))
 router:=api.NewRouter();if err=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err=RegisterHandlers(router,app);err!=nil{t.Fatal(err)};if err=router.Prepare();err!=nil{t.Fatal(err)}
 for _,binary:=range []bool{false,true}{
  for _,sample:=range []struct{fields string; queries int}{
   {"id",1},{"id,teams{name}",3},{"id,teams{name,manager{name}}",4},{"id,memberships{role,team{name}}",3},
   {"id,teams{name},memberships{role,tagCount}",4},
   {"id,teams{name},memberships{role}",3},{"id,memberships{role,team{id}},teams{name}",3},
  }{
   t.Run(fmt.Sprintf("%t/%s",binary,sample.fields),func(t *testing.T){
    data,sql:=viaCall(t,router,binary,sample.fields)
    t.Logf("queries=%d %v",len(sql),sql)
    if len(sql)!=sample.queries{t.Fatalf("expected %d queries",sample.queries)}
    if !strings.Contains(sample.fields,"memberships") && strings.Contains(strings.Join(sql," "),"role"){t.Fatal("unexpected join payload")}
    if sample.fields=="id" && strings.Contains(sql[0],"external"){t.Fatal("unused local key loaded")}
    var rows []struct{Id int; Teams []struct{Name string; Manager *struct{Name string}}; Memberships []struct{ Role string; TagCount *int; Team *struct{Name string} }}
    if err:=json.Unmarshal(data,&rows);err!=nil||len(rows)!=100{t.Fatal(err,len(rows))}
    for i,row:=range rows {
     want:="North";if row.Id%2==1{want="West"}
     if row.Id!=i+1{t.Fatal("owner",row.Id)}
     if strings.Contains(sample.fields,"teams{") && row.Teams==nil {t.Fatalf("selected non-null list missing or null on owner %d",row.Id)}
     if !strings.Contains(sample.fields,"teams{") && row.Teams!=nil {t.Fatalf("unselected teams on owner %d",row.Id)}
     if strings.Contains(sample.fields,"memberships"){
        if strings.Contains(sample.fields,"teams{"){
            if row.Id<=98 && (len(row.Teams)!=1||row.Teams[0].Name!=want||len(row.Memberships)!=1||row.Memberships[0].Role!="member"){t.Fatal(row)}
            if row.Id<=98 {
               count:=row.Memberships[0].TagCount
               if strings.Contains(sample.fields,"tagCount"){
                 expected:=max(3-row.Id,0)
                 if count==nil || *count!=expected{t.Fatalf("owner %d: want tagCount %d, got %v",row.Id,expected,count)}
               }else if count!=nil {t.Fatalf("owner %d: unselected computed field",row.Id)}
            }
            if !strings.Contains(sample.fields,"team{") && row.Id<=98 && row.Memberships[0].Team!=nil{t.Fatal("unselected team under membership",row)}
            if strings.Contains(sample.fields,"team{id}")&&row.Id<=98&&(row.Memberships[0].Team==nil||row.Memberships[0].Team.Name!=""){t.Fatal("alias projection escaped through direct path",row)}
            continue
        }
        if row.Id<=98 && (len(row.Memberships)!=1||row.Memberships[0].Role!="member"||row.Memberships[0].Team==nil||row.Memberships[0].Team.Name!=want){t.Fatal(row)}
        continue
     }
     if bytes.Contains(data,[]byte("memberships"))||bytes.Contains(data,[]byte("external"))||bytes.Contains(data,[]byte("teamId")){t.Fatal("internal link fields escaped")}
     if sample.fields=="id"||row.Id>=99{if len(row.Teams)!=0{t.Fatal(row)};continue}
     if len(row.Teams)!=1||row.Teams[0].Name!=want{t.Fatal(row)}
     if strings.Contains(sample.fields,"manager")&&row.Id%2==0&&(row.Teams[0].Manager==nil||row.Teams[0].Manager.Name!="Lee"){t.Fatal(row)}
    }
   })
  }
  for _,sample:=range []struct{fields string; queries int; direct bool}{
   {"id,teams",3,false},
   {"id,memberships,teams{name}",3,true},
  }{
   t.Run(fmt.Sprintf("%t/%s",binary,sample.fields),func(t *testing.T){
    data,sql:=viaCall(t,router,binary,sample.fields)
    if len(sql)!=sample.queries{t.Fatalf("expected %d queries, got %v",sample.queries,sql)}
    var rows []struct{Teams []struct{Name string; Manager json.RawMessage}; Memberships []struct{Role string; Team json.RawMessage; TagCount json.RawMessage}}
    if err:=json.Unmarshal(data,&rows);err!=nil||len(rows)!=100{t.Fatal(err,len(rows))}
    first:=rows[0]
    if len(first.Teams)!=1||first.Teams[0].Name!="West"||len(first.Teams[0].Manager)!=0{t.Fatalf("default team projection: %+v",first.Teams)}
    if sample.direct {
     if len(first.Memberships)!=1||first.Memberships[0].Role!="member"||len(first.Memberships[0].Team)!=0||len(first.Memberships[0].TagCount)!=0{t.Fatalf("default membership projection: %+v",first.Memberships)}
    }else if first.Memberships!=nil{t.Fatalf("unselected memberships: %+v",first.Memberships)}
   })
  }
  t.Run(fmt.Sprintf("%t/direct-bare-alias-explicit",binary),func(t *testing.T){
   data,sql:=viaCall(t,router,binary,"id,memberships{team},teams{manager{name}}")
   if len(sql)!=4{t.Fatalf("expected four queries, got %v",sql)}
   var rows []struct{
    Teams []struct{ Name json.RawMessage; Manager *struct{Name string} }
    Memberships []struct{ Team *struct{Name string; Manager json.RawMessage} }
   }
   if err:=json.Unmarshal(data,&rows);err!=nil||len(rows)!=100{t.Fatal(err,len(rows))}
   parent:=rows[1]
   if len(parent.Teams)!=1||parent.Teams[0].Manager==nil||parent.Teams[0].Manager.Name!="Lee"||len(parent.Teams[0].Name)!=0{t.Fatalf("alias projection: %+v",parent.Teams)}
   if len(parent.Memberships)!=1||parent.Memberships[0].Team==nil{t.Fatalf("direct membership was omitted: %+v",parent.Memberships)}
   if team:=parent.Memberships[0].Team;team.Name!="North"||len(team.Manager)!=0{t.Fatalf("direct default projection: %+v",team)}
  })
 }
 for _,n:=range []int{1,99}{
    body,err:=json.Marshal(map[string]any{"$api":"firstTeamName","id":n});if err!=nil{t.Fatal(err)}
    response:=httptest.NewRecorder();router.ServeHTTP(response,httptest.NewRequest("POST","/",bytes.NewReader(body)))
    want:="West";if n==99{want="none"}
    if response.Code!=200||!strings.Contains(response.Body.String(),want){t.Fatalf("business path %d: %d %s",n,response.Code,response.Body)}
 }
}

func viaCall(t *testing.T, router *api.Router,binary bool,selected string)([]byte,[]string){
 t.Helper()
 trace:=&viaTrace{}
 model:=router.Schema.Models["User"]
 body,err:=json.Marshal(map[string]string{"$api":"roster","$select":selected});if err!=nil{t.Fatal(err)}
 if binary{
    fields,err:=selection.Parse(selected);if err!=nil{t.Fatal(err)}
    mask,err:=schema.SelectToFieldMask(fields,model,router.Schema);if err!=nil{t.Fatal(err)}
    body,err=api.EncodeBinaryRequest(router.Schema.APIs["roster"].ID,mask,nil,router.Registry.ParamOrder("roster"));if err!=nil{t.Fatal(err)}
 }
 req:=httptest.NewRequest("POST","/",bytes.NewReader(body)).WithContext(lux.WithDatabaseTraceSink(t.Context(),trace))
 if binary{req.Header.Set("X-Luxo-Mode","binary")}else{req.Header.Set("Content-Type","application/json")}
 response:=httptest.NewRecorder();router.ServeHTTP(response,req)
 if response.Code!=200{t.Fatalf("status %d body %s trace %v",response.Code,response.Body,trace.sql)}
 if binary{
    value,err:=schema.BinaryListToJSON(nil,response.Body.Bytes(),model,router.Schema);if err!=nil{t.Fatal(err)}
    return value,trace.sql
 }
 var wrapper struct{Data json.RawMessage}
 if err=json.Unmarshal(response.Body.Bytes(),&wrapper);err!=nil{t.Fatal(err)}
 return wrapper.Data,trace.sql
}
`
