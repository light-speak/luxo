package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func mutationInputModel() *ast.ModelDecl {
	hook := &ast.Directive{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.CallExpr{
		Func: &ast.Ident{Name: "recordHook"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "it"}}},
	}}}}}
	return &ast.ModelDecl{Name: "Record", Directives: []*ast.Directive{{Name: "crud"}}, Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}, {Name: "auto"}}},
		{Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "notBlank"}, hook}},
		{Name: "score", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "range", Args: []*ast.NamedArg{
			{Value: &ast.Literal{Kind: token.Int, Value: "0"}}, {Value: &ast.Literal{Kind: token.Int, Value: "100"}},
		}}}},
		{Name: "note", Type: &ast.TypeRef{Name: "String", Nullable: true}, Directives: []*ast.Directive{hook}},
		{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true, Nullable: true}},
		{Name: "state", Type: &ast.TypeRef{Name: "State"}, Default: &ast.MemberExpr{Object: &ast.Ident{Name: "State"}, Field: "OPEN"}},
		{Name: "frozen", Type: &ast.TypeRef{Name: "String"}, Default: &ast.Literal{Kind: token.String, Value: "fixed"}, Directives: []*ast.Directive{{Name: "immutable"}}},
	}}
}

func TestMutationInputApplyRequiresSaveModel(t *testing.T) {
	field := mutationInputModel().Fields[1]
	if !fallibleSave(field) {
		t.Fatal("existing beforeSave fixture lost its fallible call")
	}
	defer func() {
		failure := recover()
		if failure == nil {
			t.Fatal("missing save model context was accepted")
		}
		internal, ok := failure.(*InternalCompilerError)
		if !ok {
			panic(failure)
		}
		if internal.Detail != "missing save model name" {
			t.Fatalf("unexpected internal error context: %v", internal)
		}
	}()
	var source strings.Builder
	generateMutationInputApply(&source, mutationInputField{field: field}, "SetName", "")
}

func TestGeneratedMutationInputOrder(t *testing.T) {
	var source strings.Builder
	source.WriteString(mutationInputFixture)
	enums := map[string]bool{"State": true}
	generateEnum(&source, &ast.EnumDecl{Name: "State", Values: []string{"OPEN", "CLOSED"}})
	model := mutationInputModel()
	generateCheckedSave(&source, model.Name, model.Fields[1])
	generateCheckedSave(&source, model.Name, model.Fields[2])
	generateCreateHandler(&source, model, "createRecord", enums, false, nil)
	defaultGenerator().generateUpdateHandler(&source, model, "updateRecord", "int64", enums, false, nil)
	single := *model
	single.Fields = []*ast.FieldDecl{modelField(model, "id"), modelField(model, "note")}
	defaultGenerator().generateUpdateHandler(&source, &single, "updateNote", "int64", enums, false, nil)
	generatePreviousCreateHandler(&source, model, "previousCreateRecord", enums, false, nil)
	generatePreviousUpdateHandler(&source, model, "previousUpdateRecord", "int64", enums, false, nil)
	runGeneratedProtocolPackage(t, source.String(), mutationInputAssertions+mutationInputBenchmarks)
}

func TestGeneratedCRUDUpdateWithoutChanges(t *testing.T) {
	runGeneratedFixture(t, `
model Task @crud @noTime {
 id: Int @id @auto
 priority: Int
 done: Boolean
 note: String?
 comments: [Comment] @by(id -> taskId)
 val commentCount: Int get @count(comments)
}
model Comment @noTime { id: Int @id taskId: Int }
interface Timing { val updatedAt: DateTime get { now() } }
model Ticket : Timing @crud { ticketKey: Int @serial }
model Timed @crud { id: Int @id updatedAt: DateTime }
`, updateWithoutChangesAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Task":    {"id": 1, "priority": 2, "done": 3, "note": 4, "comments": 5, "commentCount": 6},
		"Comment": {"id": 1, "taskId": 2},
		"Ticket":  {"ticketKey": 1, "updatedAt": 2},
		"Timed":   {"id": 1, "updatedAt": 2},
	}})
}

const updateWithoutChangesAssertions = `package generated
import (
 "context"
 "encoding/json"
 "os"
 "strings"
 "testing"
 "github.com/jackc/pgx/v5"
 "github.com/jackc/pgx/v5/pgxpool"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
 "github.com/light-speak/luxo/pkg/lux/pg"
)
type deleteBeforeUpdate struct{db *pg.DB;read bool;deleted int64;err error}
func (d *deleteBeforeUpdate) TraceQueryStart(ctx context.Context,_ *pgx.Conn,data pgx.TraceQueryStartData)context.Context{
 if strings.HasPrefix(data.SQL,"SELECT "){d.read=true}
 if d.read&&strings.HasPrefix(data.SQL,"UPDATE "){
  // Commit on a separate connection after the read and before the UPDATE reaches PostgreSQL.
  d.deleted,d.err=pg.Exec(ctx,d.db,"DELETE FROM tasks WHERE id=41")
 }
 return ctx
}
func (*deleteBeforeUpdate) TraceQueryEnd(context.Context,*pgx.Conn,pgx.TraceQueryEndData){}

func TestUpdateWithoutChanges(t *testing.T) {
 connection:=os.Getenv("LUXO_TEST_DATABASE_URL");if connection==""{t.Skip("requires isolated LUXO_TEST_DATABASE_URL")}
 db,err:=pg.NewDB(t.Context(),connection);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,
  "CREATE TABLE tasks(id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, priority bigint NOT NULL, done boolean NOT NULL, note text);"+
  "INSERT INTO tasks(priority,done,note) VALUES (7,true,'original');"+
  "CREATE TABLE comments(id bigint PRIMARY KEY,task_id bigint NOT NULL);INSERT INTO comments VALUES (1,1),(2,1);"+
  "CREATE TABLE tickets(ticket_key serial PRIMARY KEY);INSERT INTO tickets DEFAULT VALUES;"+
  "CREATE TABLE timeds(id bigint PRIMARY KEY,updated_at timestamptz NOT NULL);INSERT INTO timeds VALUES(1,'2000-01-01')");err!=nil{t.Fatal(err)}
 app:=NewFromDB(db)
 for _,sample:=range []struct{name string;handler api.HandlerFunc;fields byte;operations string}{
  {"existing",handleUpdateTask(app),3,"SELECT"},
  {"computed",handleUpdateTask(app),35,"SELECT SELECT"},
  {"onlyKey",handleUpdateTicket(app),1,"SELECT"},
  {"automaticTimestamp",handleUpdateTimed(app),3,"SELECT UPDATE"},
 }{t.Run(sample.name,func(t *testing.T){
  mask,err:=codec.AppendSelectionMask(nil,[]byte{sample.fields},nil);if err!=nil{t.Fatal(err)}
  req:=&api.Request{Params:map[string]json.RawMessage{"id":[]byte("1")},FieldMask:mask,Buf:&api.ResponseBuf{}}
  ctx,trace:=api.WithDebugTrace(t.Context(),"update")
  err=sample.handler(ctx,req)
  var operations,statements []string
  for _,span:=range trace.Snapshot().Spans{if span.Name=="database.query"{operations=append(operations,span.DatabaseOperation);statements=append(statements,span.Statement)}}
  if err!=nil||strings.Join(operations," ")!=sample.operations{t.Fatalf("update error=%v SQL=%v",err,statements)}
  dec:=codec.NewDecoder(req.Buf.B)
  switch sample.name{
  case "onlyKey":
   var row Ticket;row.ReadLuxo(dec);if row.TicketKey!=1{t.Fatal(row)}
  case "automaticTimestamp":
   var row Timed;row.ReadLuxo(dec);if row.UpdatedAt.Year()<=2000{t.Fatal(row)}
  default:
   var row Task;row.ReadLuxo(dec);count:=int64(0);if sample.name=="computed"{count=2}
   if row.Id!=1||row.Priority!=7||row.Done||row.Note!=nil||row.CommentCount!=count{t.Fatal("wrong projection",row)}
  }
  if err:=dec.Finish();err!=nil{t.Fatal(err)}
 })}
 t.Run("explicitZeroFalseAndNull",func(t *testing.T){
  req:=&api.Request{Params:map[string]json.RawMessage{"id":[]byte("1"),"priority":[]byte("0"),"done":[]byte("false"),"note":[]byte("null")},Buf:&api.ResponseBuf{}}
  if err:=handleUpdateTask(app)(t.Context(),req);err!=nil{t.Fatal(err)}
  row,err:=app.Task.Find(t.Context(),1);if err!=nil||row==nil||row.Priority!=0||row.Done||row.Note!=nil{t.Fatal(row,err)}
 })
 t.Run("deletedAfterRead",func(t *testing.T){
  if _,err:=pg.Exec(t.Context(),db,"INSERT INTO tasks(id,priority,done) VALUES(41,7,true)");err!=nil{t.Fatal(err)}
  gate:=&deleteBeforeUpdate{db:db}
  config:=db.Pool().Config();config.ConnConfig.Tracer=gate
  pool,err:=pgxpool.NewWithConfig(t.Context(),config);if err!=nil{t.Fatal(err)}
  traced:=pg.NewDBFromPool(pool);t.Cleanup(traced.Close)
  mask,err:=codec.AppendSelectionMask(nil,[]byte{1},nil);if err!=nil{t.Fatal(err)}
  want:=luxerrors.ResourceError{Resource:"Task",ID:luxerrors.IntID(41)}
  for _,sample:=range []struct{name string;app *App}{{"deleted during update",NewFromDB(traced)},{"missing at lookup",app}}{
   req:=&api.Request{Params:map[string]json.RawMessage{"id":[]byte("41"),"priority":[]byte("8")},FieldMask:mask,Buf:&api.ResponseBuf{}}
   err:=handleUpdateTask(sample.app)(t.Context(),req)
   missing,ok:=err.(*luxerrors.AppError)
   if !ok||missing.Code!=404||missing.Name!=luxerrors.NotFound.Name||missing.Data!=want||len(req.Buf.B)!=0{t.Fatalf("%s: got %#v, body %x",sample.name,err,req.Buf.B)}
  }
  if gate.err!=nil||gate.deleted!=1{t.Fatal("concurrent deletion did not commit",gate.deleted,gate.err)}
 })
}
`

func TestGeneratedCreateMultipleFallibleSaveFields(t *testing.T) {
	runGeneratedFixture(t, `
fn normalizeRequired(value: String): String {
  if value == "bad" { throw error.NotFound }
  return value.trim()
}
model User @noTime @crud {
  id: Int @id
  first: String @beforeSave { normalizeRequired(it) }
  second: String @beforeSave { normalizeRequired(it) }
}
`, `package generated
import("encoding/json";"errors";"testing";"github.com/light-speak/luxo/pkg/lux/api";luxerrors "github.com/light-speak/luxo/pkg/lux/errors")
func TestRequiredSaveFailure(t *testing.T) {
  handler:=handleCreateUser(&App{User:&UserClient{}})
  for _, values:=range [][2]string{{"bad","second"},{" first ","bad"}} {
    first,_:=json.Marshal(values[0])
    second,_:=json.Marshal(values[1])
    request:=&api.Request{Params:map[string]json.RawMessage{
      "id":json.RawMessage("1"),"first":first,"second":second,
    },Buf:&api.ResponseBuf{}}
    if err:=handler(t.Context(),request);!errors.Is(err,luxerrors.NotFound){t.Fatal(values,err)}
    if len(request.Buf.B)!=0{t.Fatal("failed save wrote a success response")}
  }
}
`, StableIDs{ModelFields: map[string]map[string]int{"User": {"id": 1, "first": 2, "second": 3}}})
}

func TestGeneratedLocalCRUDRegistration(t *testing.T) {
	code := string(generateHandlerFile(result(&ast.File{Models: []*ast.ModelDecl{mutationInputModel()}}), "generated", map[string]bool{"State": true}))
	for _, name := range []string{"getRecord", "listRecords", "createRecord", "updateRecord", "deleteRecord", "deleteRecords"} {
		if !strings.Contains(code, `router.HandleLocal("`+name+`",`) {
			t.Errorf("CRUD %s is not registered as local input", name)
		}
	}
}

func TestGeneratedMutationHash(t *testing.T) {
	var source strings.Builder
	source.WriteString(`package generated
import("fmt";"github.com/light-speak/luxo/pkg/lux/api";luxocrypto "github.com/light-speak/luxo/pkg/lux/crypto")
type capture struct{value string;set bool}
func(c *capture)setPrepared(value string){c.value=value;c.set=true}
func hashInput(req *api.Request,builder *capture)error{
`)
	field := &ast.FieldDecl{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}}
	generateParamSet(&source, field, "Set", "", nil)
	source.WriteString("return nil\n}\n")
	runGeneratedProtocolPackage(t, source.String(), `package generated
import("encoding/json";"strings";"testing";"github.com/light-speak/luxo/pkg/lux/api")
func TestHashAfterRead(t *testing.T){
    for _,value:=range []string{"short",strings.Repeat("x",73)}{
        raw:=[]byte("\""+value+"\"");out:=&capture{}
        err:=hashInput(&api.Request{Params:map[string]json.RawMessage{"password":raw}},out)
        if len(value)>72 {if err==nil||out.set{t.Fatal("hash failure reached setter")};continue}
        if err!=nil||!out.set||out.value==value||!strings.HasPrefix(out.value,"$2"){t.Fatalf("hash not applied: %v %v",out,err)}
    }
}
`)
}

// Existing scalar fixtures exercise the same read/apply helpers in isolation.
func generateParamSet(b *strings.Builder, field *ast.FieldDecl, setter, indent string, enums map[string]bool) {
	input := mutationInputField{field: field}
	generateMutationInputRead(b, input, indent, enums, false, "Record")
	generateMutationInputApply(b, input, setter, indent)
}

const mutationInputFixture = `package generated
import("context";"fmt";"strings";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec";"github.com/light-speak/luxo/pkg/lux/errors")
type App struct{Record *recordClient}
type mutationProbe struct{effects []string;values map[string]any;missing bool}
var activeProbe *mutationProbe
func recordHook(value string)string{activeProbe.effects=append(activeProbe.effects,"hook");return strings.TrimSpace(value)}
// This ordering fixture supplies the fallible helper boundary; formal generation is tested separately.
func prepareSave6RecordNameBody(value string)(string,error){return recordHook(value),nil}
func prepareSave6RecordNoteBody(value string)(string,error){return recordHook(value),nil}
type recordClient struct{db *mutationProbe}
func(c *recordClient)Create()*recordBuilder{c.db.effects=append(c.db.effects,"create");return &recordBuilder{c.db,recordSets{c.db.values}}}
func(c *recordClient)Find(context.Context,int64)(*Record,error){c.db.effects=append(c.db.effects,"find");if c.db.missing{return nil,errors.NotFound};return &Record{},nil}
func newRecordUpdateBuilder(db *mutationProbe,_ string,_ int64)*recordBuilder{db.effects=append(db.effects,"update");return &recordBuilder{db,recordSets{db.values}}}
type recordSets struct{Sets map[string]any}
type recordBuilder struct{db *mutationProbe;storage recordSets}
func(b *recordBuilder)setPreparedName(v string){b.SetName(v)}
func(b *recordBuilder)setPreparedScore(v int64){b.SetScore(v)}
func(b *recordBuilder)setPreparedNote(v *string){b.SetNote(v)}
func(b *recordBuilder)SetName(v string){b.storage.Sets["name"]=v}
func(b *recordBuilder)SetScore(v int64){b.storage.Sets["score"]=v}
func(b *recordBuilder)SetNote(v *string){b.storage.Sets["note"]=v}
func(b *recordBuilder)SetTags(v []string){b.storage.Sets["tags"]=v}
func(b *recordBuilder)SetState(v State){b.storage.Sets["state"]=v}
func(b *recordBuilder)SetFrozen(v string){b.storage.Sets["frozen"]=v}
func(b *recordBuilder)Exec(context.Context)(*Record,error){b.db.effects=append(b.db.effects,"exec");return &Record{},nil}
type Record struct{}
// The fixture isolates input ordering; response-model encoding is tested elsewhere.
func(*Record)WriteLuxo(buf *api.ResponseBuf,_ []byte)error{buf.B=codec.AppendSvarint(buf.B,1);return nil}
`

const mutationInputAssertions = `package generated
import("bytes";"context";"encoding/json";"fmt";"net/http/httptest";"os";"reflect";"testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/schema")
func mutationApp()(*App,*mutationProbe){p:=&mutationProbe{values:map[string]any{}};activeProbe=p;return &App{Record:&recordClient{db:p}},p}
func TestSingleUpdateInputPresence(t *testing.T){
    for _,sample:=range []struct{note string;effects []string}{
        {"",[]string{"find"}},
        {"null",[]string{"find","update","exec"}},
        {"\" text \"",[]string{"find","update","hook","exec"}},
    }{
        app,probe:=mutationApp()
        req:=&api.Request{Buf:&api.ResponseBuf{},Params:map[string]json.RawMessage{"id":[]byte("42")}}
        if sample.note!=""{req.Params["note"]=[]byte(sample.note)}
        if err:=handleUpdateNote(app)(t.Context(),req);err!=nil{t.Fatal(err)}
        if !reflect.DeepEqual(probe.effects,sample.effects){t.Fatalf("note=%q effects=%v want=%v",sample.note,probe.effects,sample.effects)}
    }
}
func TestMutationReadsAllInputBeforeEffects(t *testing.T){
    for _,update:=range []bool{false,true}{
        for _,binary:=range []bool{false,true}{
            for _,sample:=range []struct{raw string;value any}{
                {"\"bad\"","bad"},{"-1",int64(-1)},{"101",int64(101)},{"null",nil},
            }{
                app,probe:=mutationApp();handler:=handleCreateRecord(app);if update{handler=handleUpdateRecord(app)}
                req:=&api.Request{Buf:&api.ResponseBuf{},Params:map[string]json.RawMessage{"id":[]byte("42"),"name":[]byte("\" valid \""),"score":[]byte(sample.raw)}}
                if binary{req.SetBinaryParams([]string{"id","name","score"},3);req.SetParamSlot(0,int64(42));req.SetParamSlot(1," valid ");req.SetParamSlot(2,sample.value)}
                err:=handler(context.Background(),req)
                if err==nil{t.Fatal("invalid mutation input accepted")}
                if len(probe.effects)!=0{t.Errorf("update=%v binary=%v score=%s ran effects before rejection: %v",update,binary,sample.raw,probe.effects)}
            }
        }
    }
}
func TestPreviousMutationReferenceStillReproducesOrderingBug(t *testing.T){
    for _,update:=range []bool{false,true}{
        app,probe:=mutationApp();handler:=handlePreviousCreateRecord(app);if update{handler=handlePreviousUpdateRecord(app)}
        req:=&api.Request{Buf:&api.ResponseBuf{},Params:map[string]json.RawMessage{"id":[]byte("42"),"name":[]byte("\"valid\""),"score":[]byte("-1")}}
        if err:=handler(context.Background(),req);err==nil||len(probe.effects)==0{t.Fatalf("reference lost original ordering: %v %v",err,probe.effects)}
    }
}
func mutationRouter(t testing.TB,update bool)(*api.Router,*mutationProbe){
    t.Helper();router,probe:=mutationPolicyRouter(t,update,"local")
    handler:=router.ExportHandlers()["mutate"]
    router.HandleLocal("mutate",func(ctx context.Context,req *api.Request)error{
        if req.Params!=nil&&len(req.BinaryParams())!=0{t.Fatal("local mutation created intermediate Binary")};return handler(ctx,req)
    })
    return router,probe
}
func mutationPolicyRouter(t testing.TB,update bool,policy string)(*api.Router,*mutationProbe){
    t.Helper();app,probe:=mutationApp();router:=api.NewRouter()
    params:=[]schema.Param{{Name:"name",ID:1,Type:schema.FieldString},{Name:"score",ID:2,Type:schema.FieldInt},
        {Name:"note",ID:3,Type:schema.FieldString,Nullable:true,HasDefault:true},{Name:"tags",ID:4,Type:schema.FieldString,IsList:true,Nullable:true,HasDefault:true},
        {Name:"state",ID:5,Type:schema.FieldString,TypeName:"State",HasDefault:true}}
    handler:=handleCreateRecord(app)
    if update{handler=handleUpdateRecord(app);for i:=range params{params[i].HasDefault=true};params=append(params,schema.Param{Name:"id",ID:6,Type:schema.FieldInt})
    }else{params=append(params,schema.Param{Name:"frozen",ID:6,Type:schema.FieldString,HasDefault:true})}
    router.Schema.RegisterEnum(&schema.Enum{Name:"State",Values:[]string{"OPEN","CLOSED"}})
    router.Schema.RegisterAPI(&schema.API{Name:"mutate",ID:1,ReturnType:"Int",Params:params});router.Registry.RegisterSchemaAPIs(router.Schema)
    if policy=="previous"{handler=handlePreviousCreateRecord(app);if update{handler=handlePreviousUpdateRecord(app)}}
    if policy=="local"{router.HandleLocal("mutate",handler)}else{router.Handle("mutate",handler)}
    if err:=router.Prepare();err!=nil{t.Fatal(err)};return router,probe
}
func TestMutationLocalJSONPresenceAndValidation(t *testing.T){
    for _,update:=range []bool{false,true}{
        for _,sample:=range []struct{extra string;status int}{
            {"",200},{",\"note\":null,\"tags\":null",200},{",\"note\":\" text \",\"tags\":[]",200},
            {",\"state\":\"CLOSED\"",200},{",\"state\":\"FUTURE\"",400},{",\"state\":null",400},
            {",\"tags\":[1]",400},{",\"note\":1",400},{",\"unknown\":1",400},
        }{
            router,probe:=mutationRouter(t,update)
            id:="";if update{id=",\"id\":42"}
            raw:=fmt.Sprintf("{\"$api\":\"mutate\",\"name\":\" valid \",\"score\":42%s%s}",id,sample.extra)
            request:=httptest.NewRequest("POST","/",bytes.NewBufferString(raw));request.Header.Set("Content-Type","application/json")
            response:=httptest.NewRecorder();router.ServeHTTP(response,request)
            if response.Code!=sample.status{t.Fatalf("%s got %d: %s",raw,response.Code,response.Body.String())}
            if sample.status!=200{if len(probe.effects)!=0{t.Errorf("invalid local input ran effects: %v",probe.effects)};continue}
            if probe.values["name"]!="valid"||probe.values["score"]!=int64(42){t.Fatalf("incorrect setters: %v",probe.values)}
            switch sample.extra{
            case "":if _,ok:=probe.values["note"];ok{t.Fatal("missing field assigned")};if _,ok:=probe.values["state"];ok{t.Fatal("missing field overrode builder default")}
            case ",\"note\":null,\"tags\":null":if !reflect.DeepEqual(probe.values["note"],(*string)(nil))||!reflect.DeepEqual(probe.values["tags"],[]string(nil)){t.Fatal("null lost")}
            case ",\"note\":\" text \",\"tags\":[]":if *probe.values["note"].(*string)!="text"||!reflect.DeepEqual(probe.values["tags"],[]string{}){t.Fatal("empty/non-null lost")}
            }
        }
    }
}
func TestMutationPartialAndMissingInput(t *testing.T){
    for _,sample:=range []struct{update,missing bool;params string;status int;effects []string}{
        {false,false,"",400,nil},
        {false,false,"\"name\":\"ok\"",400,nil},
        {true,false,"\"id\":42",200,[]string{"find","update"}},
        {true,true,"\"id\":42",404,[]string{"find"}},
        {true,false,"\"id\":42,\"score\":0",200,[]string{"find","update","exec"}},
        {true,false,"\"id\":42,\"frozen\":\"change\"",400,nil},
        {true,true,"\"id\":42,\"name\":\"ok\"",404,[]string{"find"}},
        {true,true,"\"id\":42,\"name\":\"ok\",\"score\":-1",400,nil},
        {false,false,"\"name\":\"ok\",\"score\":0,\"frozen\":\"chosen\"",200,[]string{"create","hook","exec"}},
    }{
        router,probe:=mutationRouter(t,sample.update);probe.missing=sample.missing
        raw:="{\"$api\":\"mutate\"";if sample.params!=""{raw+=","+sample.params};raw+="}"
        request:=httptest.NewRequest("POST","/",bytes.NewBufferString(raw));request.Header.Set("Content-Type","application/json")
        response:=httptest.NewRecorder();router.ServeHTTP(response,request)
        if response.Code!=sample.status||!reflect.DeepEqual(probe.effects,sample.effects){t.Fatalf("%s got status=%d effects=%v body=%s",raw,response.Code,probe.effects,response.Body.String())}
        if sample.update {if _,ok:=probe.values["name"];ok{t.Fatal("absent name was assigned")}}
        if !sample.update&&sample.status==200&&probe.values["frozen"]!="chosen"{t.Fatal("immutable field missing on create")}
    }
}

func mutationBody(t testing.TB,router *api.Router,params map[string]any,binary bool)[]byte{
    t.Helper();var body []byte;var err error
    if binary {body,err=api.EncodeBinaryRequest(1,nil,params,router.Registry.ParamOrder("mutate"))
    }else{envelope:=map[string]any{"$api":"mutate"};for key,value:=range params{envelope[key]=value};body,err=json.Marshal(envelope)}
    if err!=nil{t.Fatal(err)};return body
}
func mutationParams(update bool,shape string)map[string]any{
    params:=map[string]any{"name":" value ","score":int64(42)}
    if update{params["id"]=int64(42)}
    switch shape{
    case "null":params["note"]=nil;params["tags"]=nil
    case "values":params["note"]=" note ";params["tags"]=[]string{"one","two"};params["state"]="CLOSED"
    }
    return params
}
func TestMutationMatchesPreviousValidInput(t *testing.T){
    for _,update:=range []bool{false,true}{
        for _,binary:=range []bool{false,true}{
            for _,shape:=range []string{"required","null","values"}{
                var want *mutationProbe
                for _,policy:=range []string{"previous","canonical","local"}{
                    router,probe:=mutationPolicyRouter(t,update,policy)
                    body:=mutationBody(t,router,mutationParams(update,shape),binary)
                    request:=httptest.NewRequest("POST","/",bytes.NewReader(body));request.Header.Set("Content-Type","application/json")
                    if binary{request.Header.Set("X-Luxo-Mode","binary")}
                    response:=httptest.NewRecorder();router.ServeHTTP(response,request)
                    if response.Code!=200{t.Fatalf("update=%v binary=%v %s/%s: %d %s",update,binary,shape,policy,response.Code,response.Body.String())}
                    if want==nil{want=probe}else if !reflect.DeepEqual(probe,want){t.Fatalf("mutation differs from reference: %#v %#v",probe,want)}
                }
            }
        }
    }
}
func TestMutationAbsentNullableDoesNotAllocateSnapshot(t *testing.T){
    for _,update:=range []bool{false,true}{
        for _,null:=range []bool{false,true}{
            var previous float64
            for _,old:=range []bool{true,false}{
                app,probe:=mutationApp();handler:=handleCreateRecord(app)
                if update{handler=handleUpdateRecord(app)}
                if old{handler=handlePreviousCreateRecord(app);if update{handler=handlePreviousUpdateRecord(app)}}
                req:=&api.Request{Buf:&api.ResponseBuf{},Params:map[string]json.RawMessage{"id":[]byte("42"),"name":[]byte("\"valid\""),"score":[]byte("42")}}
                if null{req.Params["note"]=[]byte("null")}
                allocations:=testing.AllocsPerRun(100,func(){
                    probe.effects=probe.effects[:0];req.Buf.B=req.Buf.B[:0]
                    if err:=handler(context.Background(),req);err!=nil{t.Fatal(err)}
                })
                if old{previous=allocations}else if allocations>previous{t.Errorf("update=%v null=%v: %.0f allocations, previous %.0f",update,null,allocations,previous)}
            }
        }
    }
}
`

const mutationInputBenchmarks = `
func BenchmarkMutationInput(b *testing.B){
    policies:=[]string{"previous","canonical","local"}
    if os.Getenv("LUXO_CRUD_INPUT_BENCHMARK_REVERSE")=="1"{policies[0],policies[2]=policies[2],policies[0]}
    for _,update:=range []bool{false,true}{
        for _,binary:=range []bool{false,true}{
            for _,shape:=range []string{"required","null","values"}{
                operation,mode:="create","json";if update{operation="update"};if binary{mode="binary"}
                for _,policy:=range policies{
                    b.Run(operation+"/"+mode+"/"+shape+"/"+policy,func(b *testing.B){
                        router,probe:=mutationPolicyRouter(b,update,policy)
                        body:=mutationBody(b,router,mutationParams(update,shape),binary)
                        b.ReportAllocs();b.ResetTimer()
                        for b.Loop(){
                            probe.effects=probe.effects[:0]
                            request:=httptest.NewRequest("POST","/",bytes.NewReader(body));request.Header.Set("Content-Type","application/json")
                            if binary{request.Header.Set("X-Luxo-Mode","binary")}
                            response:=httptest.NewRecorder();router.ServeHTTP(response,request)
                            if response.Code!=200{b.Fatalf("%d %s",response.Code,response.Body.String())}
                        }
                        if probe.values["name"]!="value"||probe.values["score"]!=int64(42){b.Fatal("mutation not executed")}
                    })
                }
            }
        }
    }
}
`

func TestGeneratedSavePreparationOwnsNullableValues(t *testing.T) {
	runGeneratedFixture(t, `
model Record @noTime {
 id: Int @id
 amount: Int @beforeSave { it += 2 it *= 3 }
 optional: Int? @beforeSave { it += 2 it *= 3 }
 text: String @beforeSave { it.trim() }
 timestamp: DateTime @beforeSave { it += 1s }
}
`, `package generated
import("testing";"time")
func TestPreparation(t *testing.T){
 if got,err:=prepareSave6RecordAmount(4);err!=nil||got!=18{t.Fatal(got,err)}
 input:=int64(4);got,err:=prepareSave6RecordOptional(&input)
 if err!=nil||got==nil||*got!=18||input!=4||got==&input{t.Fatal(got,input,err)}
 if got,err:=prepareSave6RecordOptional(nil);err!=nil||got!=nil{t.Fatal("null changed",got,err)}
 if got:=prepareSave6RecordText(" value ");got!="value"{t.Fatal(got)}
 original:=int64(4)
 create:=(&RecordClient{}).Create().SetOptional(&original)
 stored,ok:=create.Vals[0].(*int64);if !ok||stored==nil||*stored!=18||original!=4||stored==&original{t.Fatal(create.Vals,original)}
 update:=newRecordUpdateBuilder(nil,"records",1).SetOptional(&original)
 updated,ok:=update.Sets[0].Val.(*int64);if !ok||updated==nil||*updated!=18||original!=4||updated==&original{t.Fatal(update.Sets,original)}
 batch:=(&RecordClient{}).CreateMany().Add(RecordCreateInput{Optional:&original})
 original=99
 if batch.rows[0].Optional==nil||*batch.rows[0].Optional!=18||*stored!=18||*updated!=18{t.Fatal("caller mutation reached prepared values")}
 empty:=(&RecordClient{}).Create().SetOptional(nil)
 if null,ok:=empty.Vals[0].(*int64);!ok||null!=nil{t.Fatal(empty.Vals)}
 instant:=time.Unix(42,123);if got,err:=prepareSave6RecordTimestamp(instant);err!=nil||!got.Equal(instant.Add(time.Second)){t.Fatal(got,err)}
}
`, StableIDs{ModelFields: map[string]map[string]int{"Record": {"id": 1, "amount": 2, "optional": 3, "text": 4, "timestamp": 5}}})
}

func TestSavePreparationNamesDoNotMergeModelAndField(t *testing.T) {
	if savePreparationName("A", "bC") == savePreparationName("AB", "c") {
		t.Fatal("distinct model/field pairs share a generated function name")
	}
}

func TestSavePreparationInternalFieldImports(t *testing.T) {
	field := &ast.FieldDecl{Name: "recordedAt", Type: &ast.TypeRef{Name: "DateTime"}, Directives: []*ast.Directive{{Name: "internal"}, {Name: "beforeSave"}}}
	var needs dbImportNeeds
	scanDBFieldImports(field, &needs)
	if !needs.time {
		t.Fatal("internal save preparation signature is missing time import")
	}
}
