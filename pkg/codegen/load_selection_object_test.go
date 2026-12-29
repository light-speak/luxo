package codegen

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestSelectedQueryReturnedGenericObjectsKeepClientPaths(t *testing.T) {
	for _, sample := range []struct{ name, declarations, result, body, selection string }{
		{"direct", `type Box<T> { value: T }`, "Box<Node?>", `return Box<Node?>(value: Node.first())`, `selection.At(req.Select, "value")`},
		{"alias", `type Box<T> { value: T }`, "Box<Node?>", `val box = Box<Node?>(value: Node.first()) return box`, `selection.At(req.Select, "value")`},
		{"nested", `type Box<T> { value: T }`, "Box<Box<Node?>>", `return Box<Box<Node?>>(value: Box<Node?>(value: Node.first()))`, `selection.At(req.Select, "value", "value")`},
		{"ordinary", `type Box { value: Node? }`, "Box", `return Box { value: Node.first() }`, `selection.At(req.Select, "value")`},
		{"shared", `type Pair<T> { left: T right: T }`, "Pair<Node?>", `val row = Node.first() return Pair<Node?>(left: row, right: row)`, `selection.Merge(selection.At(req.Select, "left"), selection.At(req.Select, "right"))`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := analyzePermissionFixture(t, `model Node @noTime { id: Int @id name: String secret: String } `+sample.declarations+` api page(): `+sample.result+` { `+sample.body+` }`)
			if len(source.Errors) != 0 {
				t.Fatal(source.Errors)
			}
			view, err := semantic.CompilationView(source)
			if err != nil {
				t.Fatal(err)
			}
			models, _ := collectInferredAPIs(view)
			api := view.Files[0].APIs[0]
			projections := analyzeSelectedQueryProjections(api.Body, models, api.ReturnType)
			if len(projections) != 1 {
				t.Fatal("lost the selected model query", len(projections))
			}
			for _, projection := range projections {
				if !projection.client || len(projection.columns) != 0 {
					t.Fatal("wrapping a model made its complete contents a logic requirement", projection)
				}
				compiler := newCompiler(models)
				if selection := compiler.compiledProjectionSelection(projection); selection != sample.selection {
					t.Fatal("client selection was not routed through the returned object", selection)
				}
				if strings.Contains(compiler.compiledQueryColumns("Node", projection, "req.Select"), "secret") {
					t.Fatal("unread secret became a required SQL column")
				}
			}
		})
	}
}

func TestSelectedQueryFunctionObjectsKeepSourceAndResponsePaths(t *testing.T) {
	for _, sample := range []struct{ name, result, body, selection string }{
		{"direct", "Box<Node?>", `return fetchBox()`, `req.Select`},
		{"nested", "Box<Box<Node?>>", `return Box<Box<Node?>>(value: fetchBox())`, `selection.At(req.Select, "value")`},
		{"extracted", "Node?", `return fetchBox().value`, `[]*selection.Field{{Name: "value", Children: req.Select}}`},
		{"alias", "Node?", `val box = fetchBox() return box.value`, `[]*selection.Field{{Name: "value", Children: req.Select}}`},
		{"branch-repacked", "Box<Node?>", `val box = fetchBox() if flag { return box } return Box<Node?>(value: box.value)`, `req.Select`},
		{"branch-same-field", "Node?", `val box = fetchBox() if flag { return box.value } return box.value`, `[]*selection.Field{{Name: "value", Children: req.Select}}`},
		{"business", "Box<Node?>", `val box = fetchBox() val name = (box.value ?: throw error.NotFound).name return box`, `selection.Merge(req.Select, []*selection.Field{{Name: "value", Children: []*selection.Field{{Name: "name"}}}})`},
		{"opaque", "Box<Node?>", `val box = fetchBox() val ignored = inspect(box)? return box`, `selection.Merge(req.Select, nil)`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, `model Node @noTime { id: Int @id name: String secret: String }
type Box<T> { value: T }
fn fetchBox(): Box<Node?> { return Box<Node?>(value: Node.first()) }
fn inspect(box: Box<Node?>): Result<Int> @native
api page(flag: Boolean): `+sample.result+` { `+sample.body+` }`)
			view, err := semantic.CompilationView(input)
			if err != nil {
				t.Fatal(err)
			}
			models, _ := collectInferredAPIs(view)
			functions := collectFunctionDeclarations(view)
			for _, file := range view.Files {
				for _, api := range file.APIs {
					projections := analyzeSelectedQueryProjections(api.Body, models, api.ReturnType, functions)
					var call *ast.CallExpr
					ast.WalkExprs(api.Body, func(expr ast.Expr) {
						if current, ok := expr.(*ast.CallExpr); ok {
							if name, ok := current.Func.(*ast.Ident); ok && name.Name == "fetchBox" {
								call = current
							}
						}
					})
					projection, ok := projections[call]
					if !ok {
						t.Fatal("compiled function lost its structured result origin")
					}
					c := newCompiler(models)
					if got := c.compiledProjectionSelection(projection); got != sample.selection {
						t.Fatalf("selection=%s want=%s", got, sample.selection)
					}
				}
			}
		})
	}
}

func TestSelectedQueryModelIdentityAvoidsDataFields(t *testing.T) {
	for _, sample := range []struct{ name, body, columns string }{
		{"direct", `return row == row`, ""},
		{"sealed", `val left = Holder.Model(value: row) val right = Holder.Model(value: row) return left == right`, ""},
		{"labeled", `val left = Holder.Labeled(value: row, label: row.name) val right = Holder.Labeled(value: row, label: row.name) return left == right`, `, "name"`},
		{"relation", `return row.owner == row.owner`, `, "owner"`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, `model Owner @noTime { id: Int @id name: String secret: String }
model Node @noTime { id: Int @id name: String secret: String ownerId: Int owner: Owner @by(ownerId -> id) }
sealed Holder { Model(value: Node) Labeled(value: Node,label: String) }
api same(): Boolean { val row = Node.first() ?: throw error.NotFound `+sample.body+` }`)
			view, err := semantic.CompilationView(input)
			if err != nil {
				t.Fatal(err)
			}
			models, _ := collectInferredAPIs(view)
			for _, file := range view.Files {
				for _, api := range file.APIs {
					projections := analyzeSelectedQueryProjections(api.Body, models, api.ReturnType)
					if len(projections) != 1 {
						t.Fatal("missing selected model query")
					}
					for _, projection := range projections {
						if got := queryColumnArguments(projection.columns); got != sample.columns {
							t.Fatal("identity comparison requested model data", got, sample.columns)
						}
						if sample.name == "relation" && projection.logic != compileSelectionLiteral([][]string{{"owner", "id"}}) {
							t.Fatal("relation identity comparison lost the owner's primary key", projection.logic)
						}
					}
				}
			}
		})
	}
}

func TestGeneratedGenericFunctionSelectionSQL(t *testing.T) {
	runGeneratedFixture(t, `model Node @noTime { id: Int @id name: String secret: String }
type Box<T> { value: T }
sealed Holder { Model(value: Node) Labeled(value: Node,label: String) }
fn fetchBox(): Box<Node?> { return Box<Node?>(value: Node.first()) }
fn readName(row: Node): String { return row.name }
fn checkNode(row: Node): Result<String> @native
fn readThenWrite(): Int {
 val target = Node.where(id: 2)
 val first = target.first() ?: throw error.NotFound
 val allRows = target.all()
 val matched = allRows.any { it.secret == "!" }
 if !matched { throw error.NotFound }
 val value = first.name + "!"
 return target.update(name: value)
}
api distinctReads(): String {
 val query = Node.where(id: 1)
 val first = query.first() ?: throw error.NotFound
 val second = query.first() ?: throw error.NotFound
 val third = query.first() ?: throw error.NotFound
 return readName(first) + "|" + checkNode(second)? + "|" + third.secret
}
api direct(): Box<Node?> { return fetchBox() }
api nested(): Box<Box<Node?>> { return Box<Box<Node?>>(value: fetchBox()) }
api extracted(): Node? { val box = fetchBox() return box.value }
api destructuredCopy(): Node? {
 val (left, right) = Box<Node?>(value: Node.first())
 left.value = null
 return right.value
}
api destructuredAwait(): Node? {
 val (row, _) = await { Node.first() 42 }
 return row
}
api earlyAwait(): Node? {
 val row = await {
  val early = Node.where(id: 1).first()
  if early != null { return early }
  Node.where(id: 2).first()
 }
 return row
}
api same(): Boolean { val row = Node.first() ?: throw error.NotFound val left = Holder.Model(value: row) val right = Holder.Model(value: row) return left == right }
api sameLabeled(): Boolean { val row = Node.first() ?: throw error.NotFound val left = Holder.Labeled(value: row,label: row.name) val right = Holder.Labeled(value: row,label: row.name) return left == right }
`, genericFunctionSelectionAssertions, StableIDs{ModelFields: map[string]map[string]int{"Node": {"id": 1, "name": 2, "secret": 3}, "Box": {"value": 1}, "Holder": {"Model": 1, "Labeled": 2}, "Holder.Model": {"value": 1}, "Holder.Labeled": {"value": 1, "label": 2}}})
}

const queryTraceAssertions = `type genericFunctionTrace struct{statements []string}
func(*genericFunctionTrace)DatabaseTraceDetails()bool{return true}
func(s *genericFunctionTrace)StartDatabaseQuery(ctx context.Context,meta lux.DatabaseTraceMeta)context.Context{
 if meta.Operation=="SELECT"{s.statements=append(s.statements,meta.Statement)};return ctx
}
func(*genericFunctionTrace)FinishDatabaseQuery(context.Context,lux.DatabaseTraceResult){}
func(*genericFunctionTrace)StartDatabaseAcquire(ctx context.Context,_ lux.DatabasePoolTraceMeta)context.Context{return ctx}
func(*genericFunctionTrace)FinishDatabaseAcquire(context.Context,error){}
`

const genericFunctionSelectionAssertions = `package generated
import("bytes";"context";"encoding/json";"fmt";"net/http/httptest";"strings";"testing";
"github.com/light-speak/luxo/pkg/lux";
"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec";"github.com/light-speak/luxo/pkg/lux/pg";
"github.com/light-speak/luxo/pkg/lux/schema";"github.com/light-speak/luxo/pkg/lux/selection")
type columnResolver struct{}
func(columnResolver)CheckNode(_ context.Context,row Node)(string,error){return fmt.Sprintf("%d:%s:%s",row.Id,row.Name,row.Secret),nil}
` + queryTraceAssertions + `func TestGenericFunctionSelectionSQL(t *testing.T){
 db,err:=pg.NewDB(t.Context(),fixturePostgresConnection(t));if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE nodes(id bigint PRIMARY KEY,name text NOT NULL,secret text NOT NULL); INSERT INTO nodes VALUES(1,'Ada','private')");err!=nil{t.Fatal(err)}
 router:=api.NewRouter();if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 app:=NewFromDB(db);app.Resolver=columnResolver{}
 if err:=RegisterHandlers(router,app);err!=nil{t.Fatal(err)};if err:=router.Prepare();err!=nil{t.Fatal(err)}
 t.Run("distinctReads",func(t *testing.T){
  sink:=&genericFunctionTrace{}
  ctx:=lux.WithDatabaseTraceSink(t.Context(),sink)
  body,err:=json.Marshal(map[string]string{"$api":"distinctReads"});if err!=nil{t.Fatal(err)}
  request:=httptest.NewRequest("POST","/",bytes.NewReader(body)).WithContext(ctx)
  request.Header.Set("Content-Type","application/json")
  response:=httptest.NewRecorder();router.ServeHTTP(response,request)
  var result struct{Data string}
  if err:=json.Unmarshal(response.Body.Bytes(),&result);err!=nil||response.Code!=200||result.Data!="Ada|1:Ada:private|private"{t.Fatal(err,response.Code,response.Body.String(),sink.statements)}
  if len(sink.statements)!=3{t.Fatal(sink.statements)}
  for i,sql:=range sink.statements{
   if strings.Contains(sql,"*")||strings.Contains(sql,"name")!=(i!=2)||strings.Contains(sql,"secret")!=(i!=0){t.Fatal("incorrect read for reused builder",i,sql)}
  }
 })
 for _,sample:=range []struct{name,fields,want string}{{"direct","value{name}",` + "`" + `{"value":{"name":"Ada"}}` + "`" + `},{"nested","value{value{name}}",` + "`" + `{"value":{"value":{"name":"Ada"}}}` + "`" + `},{"extracted","name",` + "`" + `{"name":"Ada"}` + "`" + `},{"destructuredCopy","name",` + "`" + `{"name":"Ada"}` + "`" + `},{"destructuredAwait","name",` + "`" + `{"name":"Ada"}` + "`" + `},{"earlyAwait","name",` + "`" + `{"name":"Ada"}` + "`" + `}}{for _,binary:=range []bool{false,true}{
  t.Run(fmt.Sprintf("%s/%t",sample.name,binary),func(t *testing.T){
   declaration:=router.Schema.APIs[sample.name];model:=router.Schema.LookupModel(declaration.ReturnType)
   body,err:=json.Marshal(map[string]string{"$api":sample.name,"$select":sample.fields});if err!=nil{t.Fatal(err)}
   if binary{fields,err:=selection.Parse(sample.fields);if err!=nil{t.Fatal(err)};mask,err:=schema.SelectToFieldMask(fields,model,router.Schema);if err!=nil{t.Fatal(err)};body,err=api.EncodeBinaryRequest(declaration.ID,mask,nil,router.Registry.ParamOrder(sample.name));if err!=nil{t.Fatal(err)}}
   trace:=&genericFunctionTrace{};request:=httptest.NewRequest("POST","/",bytes.NewReader(body)).WithContext(lux.WithDatabaseTraceSink(t.Context(),trace))
   if binary{request.Header.Set("X-Luxo-Mode","binary")}else{request.Header.Set("Content-Type","application/json")}
   response:=httptest.NewRecorder();router.ServeHTTP(response,request)
   if response.Code!=200{t.Fatal(response.Code,response.Body.String())}
   if len(trace.statements)!=1||strings.Contains(trace.statements[0],"secret")||!strings.Contains(trace.statements[0],` + "`" + `"name"` + "`" + `){t.Fatal("incorrect projected SQL",trace.statements)}
   data:=response.Body.Bytes()
   if binary{if declaration.ReturnNullable{var null bool;data,null,err=codec.UnwrapNullableRoot(data);if err!=nil||null{t.Fatal("expected present response",null,err)}};data,err=schema.BinaryToJSON(nil,data,model,router.Schema);if err!=nil{t.Fatal(err)}}else{var envelope struct{Data json.RawMessage};if err:=json.Unmarshal(data,&envelope);err!=nil{t.Fatal(err)};data=envelope.Data}
   if string(data)!=sample.want{t.Fatalf("got=%s want=%s",data,sample.want)}
  })
 }}
 for _,name:=range []string{"same","sameLabeled"}{for _,binary:=range []bool{false,true}{t.Run(fmt.Sprintf("%s/%t",name,binary),func(t *testing.T){
  body,err:=json.Marshal(map[string]string{"$api":name});if err!=nil{t.Fatal(err)}
  if binary{body,err=api.EncodeBinaryRequest(router.Schema.APIs[name].ID,nil,nil,nil);if err!=nil{t.Fatal(err)}}
  trace:=&genericFunctionTrace{};request:=httptest.NewRequest("POST","/",bytes.NewReader(body)).WithContext(lux.WithDatabaseTraceSink(t.Context(),trace))
  if binary{request.Header.Set("X-Luxo-Mode","binary")}else{request.Header.Set("Content-Type","application/json")}
  response:=httptest.NewRecorder();router.ServeHTTP(response,request);if response.Code!=200{t.Fatal(response.Code,response.Body.String())}
  if len(trace.statements)!=1||strings.Contains(trace.statements[0],"secret")||strings.Contains(trace.statements[0],` + "`" + `"name"` + "`" + `)!=(name=="sameLabeled"){t.Fatal("identity requested unrelated data",trace.statements)}
  if binary{dec:=codec.NewDecoder(response.Body.Bytes());if !dec.ReadBool(){t.Fatal("identical model payloads differ")};if err:=dec.Finish();err!=nil{t.Fatal(err)}}else{var envelope struct{Data bool};if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil||!envelope.Data{t.Fatal(response.Body.String(),err)}}
 })}}
 t.Run("readThenWrite",func(t *testing.T){
  if _,err:=pg.Exec(t.Context(),db,"INSERT INTO nodes VALUES(2,'Bea','!')");err!=nil{t.Fatal(err)}
  sink:=&genericFunctionTrace{}
  rows,err:=app.readThenWrite(lux.WithDatabaseTraceSink(t.Context(),sink))
  if err!=nil||rows!=1||len(sink.statements)!=2{t.Fatal(rows,err,sink.statements)}
  if strings.Contains(sink.statements[0],"secret")||strings.Contains(sink.statements[1],"name"){t.Fatal(sink.statements)}
  names,err:=pg.QueryScalar[string](t.Context(),db,"SELECT string_agg(name,',' ORDER BY id) FROM nodes")
  if err!=nil||names!="Ada,Bea!"{t.Fatal(names,err)}
 })
}
`

func TestSelectedQueryObjectStorage(t *testing.T) {
	for _, sample := range []struct {
		name, body, columns string
		client              bool
	}{
		{"direct", `return Box { rows: Node.all() }.rows`, "", true},
		{"alias", `val box = Box { rows: Node.all() } return box.rows`, "", true},
		{"nested", `val box = Outer { box: Box { rows: Node.all() } } return box.box.rows`, "", true},
		{"assignment", `val box = Box { rows: [] } box.rows = Node.all() return box.rows`, "", true},
		{"copy", `val box = Box { rows: Node.all() } val copy = box box.rows = [] return copy.rows`, "", true},
		{"destructured_copy", `val (left, right) = Box { rows: Node.all() } left.rows = [] return right.rows`, "", true},
		{"destructured_many_with_discards", `val (_, left, _, middle, right) = Box { rows: Node.all() } left.rows = [] right.rows = [] return middle.rows`, "", true},
		{"destructured_existing_copy", `val box = Box { rows: Node.all() } val (left, right) = box right.rows = [] return left.rows`, "", true},
		{"destructured_discard", `val (_, box) = Box { rows: Node.all() } return box.rows`, "", true},
		{"destructured_nullable", `val (left, right): Box? = Box { rows: Node.all() } return (right ?: throw error.NotFound).rows`, "", true},
		{"await_scalar_copy", `val (left, right) = await { Box { rows: Node.all() } } left.rows = [] return right.rows`, "", true},
		{"await_scalar_discard", `val (_, box) = await { Box { rows: Node.all() } } return box.rows`, "", true},
		{"await_scalar", `val box = await { Box { rows: Node.all() } } return box.rows`, "", true},
		{"await_tuple_first", `val (rows, count) = await { Node.all() 42 } return rows`, "", true},
		{"await_tuple_last", `val (_, box) = await { 42 Box { rows: Node.all() } } return box.rows`, "", true},
		{"await_tuple_third", `val (_, _, rows) = await { 42 false Node.all() } return rows`, "", true},
		{"await_tuple_discard", `val (_, box) = await { Node.all() Box { rows: [] } } return box.rows`, "", false},
		{"nested_copy", `val outer = Outer { box: Box { rows: Node.all() } } val copy = outer.box outer.box.rows = [] return copy.rows`, "", true},
		{"nested_shared", `val outer = Outer { box: Box { rows: Node.all() } } val copy = outer copy.box.rows = [] return outer.box.rows`, "", false},
		{"destructured_nested_shared", `val (left, right) = Outer { box: Box { rows: Node.all() } } left.box.rows = [] return right.box.rows`, "", false},
		{"destructured_nested_replaced", `val (left, right) = Outer { box: Box { rows: Node.all() } } left.box = Box { rows: [] } return right.box.rows`, "", true},
		{"reference", `val holder = Holder { id: 1, rows: [] } val alias = holder holder.rows = Node.all() return alias.rows`, "", true},
		{"reference_empty", `val holder = Holder { id: 1, rows: Node.all() } val alias = holder holder.rows = [] return alias.rows`, "", false},
		{"destructured_reference", `val (holder, alias) = Holder { id: 1, rows: Node.all() } holder.rows = [] return alias.rows`, "", false},
		{"cycle", `val holder = Holder { id: 1, rows: Node.all() } holder.parent = holder return holder.parent?.rows ?: []`, "", true},
		{"function_reference", `val holder = makeHolder() val alias = holder holder.rows = Node.all() return alias.rows`, "", true},
		{"nullable_copy", `val box: Box? = Box { rows: Node.all() } val copy = box ?: throw error.NotFound copy.rows = [] return (box ?: throw error.NotFound).rows`, "", true},
		{"nullable_alias", `var box: Box? = Box { rows: [] } box = Box { rows: Node.all() } val alias = box val present = box ?: throw error.NotFound present.rows = [] return (alias ?: throw error.NotFound).rows`, "", true},
		{"input", `val alias = input input.box.rows = Node.all() return alias.box.rows`, "", true},
		{"input_copy", `val copy = input.box input.box.rows = Node.all() return copy.rows`, "", false},
		{"input_reference", `val alias = inputHolder inputHolder.rows = Node.all() return alias.rows`, "", true},
		{"input_rebind", `val alias = inputHolder inputHolder = Holder { id: 2, rows: Node.all() } return alias.rows`, "", false},
		{"stored", `val rows = Node.all() val box = Box { rows: [] } box.rows = rows return rows`, "", true},
		{"business_field", `val box = Box { rows: Node.all() } return box.rows.filter { it.name != "" }`, `, "name"`, true},
		{"opaque", `val box = Box { rows: Node.all() } val count = inspect(box)? return box.rows`, `, "id", "name"`, true},
		{"conditional", `val box = Box { rows: Node.all() } if flag { box.rows = [] } return box.rows`, "", true},
		{"loop", `val box = Box { rows: Node.all() } for id in ids { box.rows = [] } return box.rows`, "", true},
		{"manual_and_selected", `val box = Box { rows: [] } return [Node.first() ?: throw error.NotFound]`, "", true},
		{"nested_business", `val box = Outer { box: Box { rows: Node.all() } } return box.box.rows.filter { it.name != "" }`, `, "name"`, true},
		{"copy_business", `val box = Box { rows: Node.all() } val copy = box box.rows = [] return copy.rows.filter { it.name != "" }`, `, "name"`, true},
		{"opaque_cycle", `val holder = Holder { id: 1, rows: Node.all() } holder.parent = holder val count = inspectHolder(holder)? return holder.rows`, `, "id", "name"`, true},
		{"conditional_callback", `val box = Box { rows: Node.all() } ids.forEach { box.rows = [] } return box.rows`, "", true},
		{"conditional_when", `val box = Box { rows: Node.all() } val ignored = when { flag -> { box.rows = [] 1 } else -> 0 } return box.rows`, "", true},
		{"async", `val box = Box { rows: Node.all() } async { box.rows = [] } return box.rows`, "", true},
		{"value_loop", `val box = Box { rows: Node.all() } return for row in box.rows { row }`, "", true},
		{"opaque_input", `val old = input.box input.box.rows = Node.all() val count = inspectOuter(input)? return input.box.rows`, `, "id", "name"`, true},
		{"opaque_input_override", `val old = input.box input.box = Box { rows: Node.all() } val count = inspectOuter(input)? return input.box.rows`, `, "id", "name"`, true},
		{"conditional_binding", `var box = Box { rows: Node.all() } if flag { box = Box { rows: [] } } return box.rows`, "", true},
		{"conditional_null", `var holder: Holder? = Holder { id: 1, rows: Node.all() } if flag { holder = null } return (holder ?: throw error.NotFound).rows`, "", true},
		{"compound_field", `val row = Node.first() ?: throw error.NotFound val counter = Counter { total: row.id } counter.total += 1 return [row]`, `, "id"`, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			projections := selectedObjectProjections(t, sample.body, "[Node]")
			for _, projection := range projections {
				if columns := queryColumnArguments(projection.columns); columns != sample.columns || projection.client != sample.client {
					t.Errorf("columns=%q client=%t; want columns=%q client=%t", columns, projection.client, sample.columns, sample.client)
				}
			}
			if len(projections) != 1 {
				t.Fatalf("expected one selected Node source, got %d", len(projections))
			}
		})
	}
}

func selectedObjectProjections(t *testing.T, body, result string) []loadProjection {
	t.Helper()
	input := analyzePermissionFixture(t, `model Node @noTime { id: Int @id name: String }
model Holder @noTime { id: Int @id rows: [Node] @by(id -> id) parent: Holder? @by(id -> id) }
type Box { rows: [Node] }
type Outer { box: Box }
type Counter { total: Int }
fn inspect(box: Box): Result<Int> @native
fn inspectHolder(holder: Holder): Result<Int> @native
fn inspectOuter(outer: Outer): Result<Int> @native
fn makeHolder(): Holder { return Holder { id: 1, rows: [] } }
api page(input: Outer, inputHolder: Holder, flag: Boolean, ids: [Int]): `+result+` { `+body+` }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	declaration := input.Files[0].APIs[0]
	projections := analyzeSelectedQueryProjections(declaration.Body, models, declaration.ReturnType, collectFunctionDeclarations(input))
	var ordered []loadProjection
	ast.WalkExprs(declaration.Body, func(expression ast.Expr) {
		if call, ok := expression.(*ast.CallExpr); ok && selectedQueryModel(call, models) == "Node" {
			ordered = append(ordered, projections[call])
		}
	})
	return ordered
}

func TestSelectedQueryObjectSourcesStayIndependent(t *testing.T) {
	for _, sample := range []struct {
		name, body  string
		first, last loadProjection
	}{
		{"copy", `val box = Box { rows: Node.all() } val copy = box box.rows = Node.all() val names = copy.rows.map { it.name } return box.rows`, loadProjection{columns: [][]string{{"name"}}}, loadProjection{client: true}},
		{"await_tuple", `val (left, right) = await { Node.all() Node.all() } val names = left.map { it.name } return right`, loadProjection{columns: [][]string{{"name"}}}, loadProjection{client: true}},
		{"await_local_scope", `val rows = Node.all()
val result = await {
 val rows = Node.all()
 rows
}
val names = rows.map { it.name }
return result`, loadProjection{columns: [][]string{{"name"}}}, loadProjection{client: true}},
		{"await_local_scalar_aliases", `val rows = Node.all()
val (_, result) = await {
 val rows = Node.all()
 rows
}
val names = rows.map { it.name }
return result`, loadProjection{columns: [][]string{{"name"}}}, loadProjection{client: true}},
		{"await_tuple_outer_scope", `val rows = Node.all() if flag { val (rows, old) = await { Node.all() rows } return old } return rows`, loadProjection{client: true}, loadProjection{}},
		{"reference", `val holder = Holder { id: 1, rows: Node.all() } val alias = holder holder.rows = Node.all() val names = alias.rows.map { it.name } return holder.rows`, loadProjection{}, loadProjection{client: true, columns: [][]string{{"name"}}}},
		{"nested_shared", `val outer = Outer { box: Box { rows: Node.all() } } val copy = outer copy.box.rows = Node.all() val names = outer.box.rows.map { it.name } return copy.box.rows`, loadProjection{}, loadProjection{client: true, columns: [][]string{{"name"}}}},
		{"nested_copy", `val outer = Outer { box: Box { rows: Node.all() } } val copy = outer.box outer.box.rows = Node.all() val names = copy.rows.map { it.name } return outer.box.rows`, loadProjection{columns: [][]string{{"name"}}}, loadProjection{client: true}},
		{"conditional", `val box = Box { rows: Node.all() } if flag { box.rows = Node.all() } return box.rows`, loadProjection{client: true}, loadProjection{client: true}},
		{"opaque_copy", `val box = Box { rows: Node.all() } val copy = box box.rows = Node.all() val size = inspect(copy)? return box.rows`, loadProjection{columns: [][]string{{"id"}, {"name"}}}, loadProjection{client: true}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			projections := selectedObjectProjections(t, sample.body, "[Node]")
			if len(projections) != 2 {
				t.Fatalf("sources=%d", len(projections))
			}
			for index, want := range []loadProjection{sample.first, sample.last} {
				got := projections[index]
				if got.client != want.client || queryColumnArguments(got.columns) != queryColumnArguments(want.columns) {
					t.Errorf("source%d=%+v want=%+v", index, got, want)
				}
			}
		})
	}
}

func TestSelectedQueryAwaitConditionalScopeKeepsEffect(t *testing.T) {
	projections := selectedObjectProjections(t, `val result = await {
 if flag {
  val rows = Node.all()
  val names = rows.map { it.name }
 }
 Node.all()
}
return result`, "[Node]")
	if len(projections) != 2 || projections[0].client || queryColumnArguments(projections[0].columns) != `, "name"` || !projections[1].client {
		t.Fatalf("conditional await lost its local effect or result projection: %+v", projections)
	}
}

func TestSelectedQueryAwaitLocalConditionalAssignment(t *testing.T) {
	projections := selectedObjectProjections(t, `val result = await {
 var local = Node.all()
 if flag {
  local = Node.all()
 }
 local
}
return result`, "[Node]")
	if len(projections) != 2 || !projections[0].client || !projections[1].client {
		t.Fatalf("conditional local assignment lost a returned query source: %+v", projections)
	}
}

func TestSelectedQueryEmptyAwaitBindingShadowsOuterBinding(t *testing.T) {
	outer := []loadOrigin{{demand: &loadDemand{model: "Node"}}}
	for _, await := range []*ast.AwaitExpr{
		{},
		{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{}}}},
		{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ValStmt{Name: "local", Value: &ast.Literal{}}, nil, &ast.ExprStmt{}}}},
	} {
		analysis := loadDemandAnalysis{scopes: []map[string][]loadOrigin{{"row": outer}, {}}}
		analysis.statement(&ast.ValStmt{Name: "row", Value: await}, false)
		if _, exists := analysis.lookup("local"); exists || len(analysis.scopes) != 2 || analysis.controlDepth != 0 {
			t.Fatal("partial await body leaked its scope")
		}
		if origins, exists := analysis.lookup("row"); !exists || len(origins) != 0 {
			t.Fatal("invalid await binding inherited an outer query", origins)
		}
	}
}

func TestProjectionRecordCopyAllocations(t *testing.T) {
	source := newLoadObject(nil)
	row := newLoadObject(nil)
	source.set("row", []loadOrigin{loadObjectOrigin(row)})
	origins := []loadOrigin{loadObjectOrigin(source)}
	var result []loadOrigin
	// After the first copy, the original fields are shared. One more
	// receiver needs just its own private slots and the binding to them.
	n := testing.AllocsPerRun(50, func() {
		result = copyLoadObjectSlots(origins, true)
	})
	if n > 1 {
		t.Fatalf("copying a record with shared initial fields allocated %g times", n)
	}
	analysis := loadDemandAnalysis{}
	member := &ast.MemberExpr{Field: "row"}
	receiver := result[0].demand.object
	if receiver == source || analysis.objectField(receiver, member)[0].demand.object != row {
		t.Fatal("received value lost its independent storage or its original reference")
	}
	receiver.set("row", nil)
	if analysis.objectField(source, member)[0].demand.object != row {
		t.Fatal("the receiver replaced the sender's field")
	}
}

func TestSelectedQueryAliasCopyPreservesDirectOrigins(t *testing.T) {
	object := newLoadObject(nil)
	direct := loadOrigin{demand: &loadDemand{model: "Node"}, path: []string{"name"}}
	origins := []loadOrigin{loadObjectOrigin(object), direct}
	bound := copyLoadObjectSlots(origins, true)
	if bound[0].demand.object == object || origins[0].demand.object != object {
		t.Fatal("copy did not preserve independent object slots")
	}
	if bound[1].demand != direct.demand || len(bound[1].path) != 1 || bound[1].path[0] != "name" {
		t.Fatal("copy lost a direct query origin", bound[1])
	}
}

func TestSelectedQueryReturnedObjectContract(t *testing.T) {
	for _, sample := range []struct{ body, result, selection string }{
		{`return Box { rows: Node.all() }`, "Box", `selection.At(req.Select, "rows")`},
		{`return Outer { box: Box { rows: Node.all() } }`, "Outer", `selection.At(req.Select, "box", "rows")`},
	} {
		projections := selectedObjectProjections(t, sample.body, sample.result)
		if len(projections) != 1 || len(projections[0].columns) != 0 || !projections[0].client || (&compiler{}).compiledProjectionSelection(projections[0]) != sample.selection {
			t.Fatal("returned wrapper lost its client selection path", projections)
		}
	}
}

func TestProjectionLoopCarriedSlots(t *testing.T) {
	const declarations = `
model Article @noTime { id: Int @id title: String body: String }
type Previous { row: Article? }
model Holder @noTime { id: Int @id row: Article? @by(id -> id) }
`
	for _, tc := range []struct {
		name, loop, columns string
	}{
		{"loop", `for id in [1, 2] {
			val row = state.row
			if row != null { label = row.title }
			state.row = Article.find(id: id)
		}`, `, "title"`},
		{"callback", `[1, 2].forEach { id ->
			val row = state.row
			if row != null { label = row.title }
			state.row = Article.where(id: id).first()
		}`, `, "title"`},
		{"binding", `var previous = Previous { row: null }
		for id in [1, 2] {
			val row = previous.row
			if row != null { label = row.title }
			previous = Previous { row: Article.find(id: id) }
		}`, `, "title"`},
		{"collection_binding", `for previous in [Holder { id: 1, row: null }] {
			for row in records { label = row.title }
			previous.row = Article.find(id: previous.id)
			val row = previous.row
			if row != null { label = row.title }
		}`, `, "title"`},
		{"local", `for id in [1, 2] {
			val local = Previous { row: null }
			local.row = Article.find(id: id)
			val row = local.row
			if row != null { label = row.title }
		}`, `, "title"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, declarations+`
api previousTitle(records: [Article]): String {
	val state = Previous { row: null }
	var label = ""
	`+tc.loop+`
	return label
}`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			api := input.Files[0].APIs[0]
			assertArticleProjection(t, analyzeQueryDemand(api.Body, api.ReturnType,
				map[string]*ast.ModelDecl{"Article": input.Files[0].Models[0], "Holder": input.Files[0].Models[1]}, nil), tc.columns)
		})
	}
}

func TestProjectionNestedLoopCarriesRelation(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Author @noTime { id: Int @id name: String email: String }
model Article @noTime { id: Int @id title: String authorId: Int author: Author? @by(authorId -> id) }
type Previous { row: Article? }
api previousAuthor(): String {
	val state = Previous { row: null }
	var name = ""
	for batch in [1, 2] {
		for id in [1, 2] {
			val row = state.row
			if row != null {
				val author = row.author ?: throw error.NotFound
				name = author.name
			}
			state.row = Article.find(id: id + batch)
		}
	}
	return name
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := map[string]*ast.ModelDecl{"Author": input.Files[0].Models[0], "Article": input.Files[0].Models[1]}
	api := input.Files[0].APIs[0]
	demands := analyzeQueryDemand(api.Body, api.ReturnType, models, nil)
	assertArticleProjection(t, demands, `, "author"`)
	relations := demands.relations(models)
	if len(relations) != 1 {
		t.Fatalf("wanted one hydration, got %v", relations)
	}
	for _, projection := range relations {
		if len(projection.columns) != 1 || strings.Join(projection.columns[0], ".") != "author.name" {
			t.Fatalf("unexpected relation fields: %v", projection.columns)
		}
	}
}

func TestProjectionNestedLoopCarriesLocalRelation(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Author @noTime { id: Int @id name: String email: String }
model Article @noTime { id: Int @id title: String authorId: Int author: Author? @by(authorId -> id) }
type Previous { row: Article? }
api previousAuthor(): String {
	var name = ""
	for batch in [1, 2] {
		val state = Previous { row: null }
		for id in [1, 2] {
			val row = state.row
			if row != null {
				val author = row.author ?: throw error.NotFound
				name = author.name
			}
			state.row = Article.find(id: id + batch)
		}
	}
	return name
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := map[string]*ast.ModelDecl{"Author": input.Files[0].Models[0], "Article": input.Files[0].Models[1]}
	api := input.Files[0].APIs[0]
	demands := analyzeQueryDemand(api.Body, api.ReturnType, models, nil)
	assertArticleProjection(t, demands, `, "author"`)
	relations := demands.relations(models)
	if len(relations) != 1 {
		t.Fatalf("wanted one hydration, got %v", relations)
	}
	for _, projection := range relations {
		if len(projection.columns) != 1 || strings.Join(projection.columns[0], ".") != "author.name" {
			t.Fatalf("unexpected relation fields: %v", projection.columns)
		}
	}
}

func TestProjectionLoopCarriesTwoSlots(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Publisher @noTime { id: Int @id name: String other: String }
model Author @noTime { id: Int @id publisherId: Int publisher: Publisher? @by(publisherId -> id) }
model Article @noTime { id: Int @id title: String authorId: Int author: Author? @by(authorId -> id) }
type Previous { oldest: Article? newest: Article? }
api previousPublisher(): String {
	val state = Previous { oldest: null, newest: null }
	var name = ""
	for id in [1, 2, 3] {
		val row = state.oldest
		if row != null {
			val author = row.author ?: throw error.NotFound
			val publisher = author.publisher ?: throw error.NotFound
			name = publisher.name
		}
		state.oldest = state.newest
		state.newest = Article.find(id: id)
	}
	return name
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := make(map[string]*ast.ModelDecl)
	for _, model := range input.Files[0].Models {
		models[model.Name] = model
	}
	api := input.Files[0].APIs[0]
	demands := analyzeQueryDemand(api.Body, api.ReturnType, models, nil)
	assertArticleProjection(t, demands, `, "author"`)
	relations := demands.relations(models)
	if len(relations) != 1 {
		t.Fatalf("wanted one hydration, got %v", relations)
	}
	for _, projection := range relations {
		if len(projection.columns) != 1 || strings.Join(projection.columns[0], ".") != "author.publisher.name" {
			t.Fatalf("unexpected relation fields: %v", projection.columns)
		}
	}
}

func TestProjectionFunctionWritesToCaller(t *testing.T) {
	const declarations = `
model Article @noTime { id: Int @id title: String body: String }
model Holder @noTime { id: Int @id rows: [Article] @by(id -> id) }
type Box { holder: Holder }
type Rows { rows: [Article] }
fn aliasHolder(holder: Holder): Holder { return holder }
fn populate(holder: Holder): Boolean {
	holder.rows = Article.all()
	return true
}
fn populateNested(box: Box): Boolean {
	val copy = box
	val holder = copy.holder
	holder.rows = Article.all()
	return true
}
fn populateAlias(holder: Holder): Boolean {
	val alias = aliasHolder(holder)
	alias.rows = Article.all()
	return true
}
fn populateList(holders: [Holder]): Boolean {
	for holder in holders {
		holder.rows = Article.all()
	}
	return true
}
fn populateValue(rows: Rows): Boolean {
	rows.rows = Article.all()
	return rows.rows.any { it.title != "" }
}
fn populateLocal(): Boolean {
	val holder = Holder { id: 1, rows: [] }
	holder.rows = Article.all()
	return holder.rows.any { it.title != "" }
}
api titles(): [String] {
	val holder = Holder { id: 1, rows: [] }
	val ready = populate(holder)
	val box = Box { holder: holder }
	val nestedReady = populateNested(box)
	return holder.rows.map { it.title }
}
`
	input := analyzePermissionFixture(t, declarations)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	stable := StableIDs{ModelFields: map[string]map[string]int{
		"Article": {"id": 1, "title": 2, "body": 3},
		"Holder":  {"id": 1, "rows": 2},
		"Box":     {"holder": 1},
		"Rows":    {"rows": 1},
	}}
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, stable)})
	if err != nil {
		t.Fatal(err)
	}
	source := string(generated.Files["handler.gen.go"])
	for _, tc := range []struct{ name, columns string }{
		{"populate", `.Select("\"body\"", "\"id\"", "\"title\"").All(ctx)`},
		{"populateNested", `.Select("\"body\"", "\"id\"", "\"title\"").All(ctx)`},
		{"populateAlias", `.Select("\"body\"", "\"id\"", "\"title\"").All(ctx)`},
		{"populateList", `.Select("\"body\"", "\"id\"", "\"title\"").All(ctx)`},
		{"populateValue", `.Select("\"title\"", "\"id\"").All(ctx)`},
		{"populateLocal", `.Select("\"title\"", "\"id\"").All(ctx)`},
	} {
		_, rest, ok := strings.Cut(source, "func (app *App) "+tc.name+"(")
		if !ok {
			t.Errorf("missing function %s", tc.name)
			continue
		}
		body, _, _ := strings.Cut(rest, "\n}\n")
		if !strings.Contains(body, tc.columns) {
			t.Errorf("%s projection missing %s:\n%s", tc.name, tc.columns, body)
		}
	}
}

func assertArticleProjection(t *testing.T, demands queryDemands, want string) {
	t.Helper()
	projections := demands.columns()
	if len(projections) != 1 {
		t.Fatalf("wanted one query, got %v", projections)
	}
	for _, projection := range projections {
		if got := queryColumnArguments(projection.columns); got != want || projection.client {
			t.Fatalf("wanted %q, got %q (client=%t)", want, got, projection.client)
		}
	}
}

func TestProjectionFunctionWritebackKeepsNestedCallerRelations(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Publisher @noTime { id: Int @id name: String unrelated: String }
model Author @noTime {
	id: Int @id publisherId: Int publisher: Publisher? @by(publisherId -> id)
}
model Article @noTime {
	id: Int @id authorId: Int author: Author? @by(authorId -> id)
}
model Holder @noTime {
	id: Int @id article: Article? @by(id -> id)
}
fn alias(holder: Holder): Holder { return holder }
fn populate(holder: Holder): Boolean {
	holder.article = Article.where(id: holder.id).first()
	return true
}
fn forward(holder: Holder, again: Boolean = true): Boolean {
	if again { return forward(holder: holder, again: false) }
	return populate(holder: alias(holder))
}
fn populateLoop(holder: Holder, ...unused: Int): Boolean {
	for offset in [0] {
		holder.article = Article.where(id: holder.id + offset).first()
	}
	return true
}
fn attach(holder: Holder, article: Article?): Boolean {
	holder.article = article
	return true
}
fn other(holder: Holder): Boolean {
	holder.article = Article.where(id: holder.id).first()
	return true
}
api publisherName(id: Int): String {
	val holder = Holder { id: id, article: null }
	if forward(holder) {
		val article = holder.article ?: throw error.NotFound
		val author = article.author ?: throw error.NotFound
		val publisher = author.publisher ?: throw error.NotFound
		return publisher.name
	}
	return ""
}
api publisherNameInLoop(id: Int): String {
	val holder = Holder { id: id, article: null }
	var name = ""
	for step in [1, 2] {
		val article = holder.article
		if article != null {
			val author = article.author ?: throw error.NotFound
			val publisher = author.publisher ?: throw error.NotFound
			name = publisher.name
		}
		populateLoop(holder)
	}
	return name
}
event Inspect(id: Int)
event Inspected(name: String)
on Inspect {
	val holder = Holder { id: it.id, article: null }
	val queried = Article.where(id: it.id).first()
	if attach(holder, queried) {
		val article = holder.article ?: throw error.NotFound
		val author = article.author ?: throw error.NotFound
		val publisher = author.publisher ?: throw error.NotFound
		emit Inspected(name: publisher.name)
	}
}
fn servicePublisher(id: Int): String @service {
	val holder = Holder { id: id, article: null }
	val queried = Article.where(id: id).first()
	if attach(holder, queried) {
		val article = holder.article ?: throw error.NotFound
		val author = article.author ?: throw error.NotFound
		val publisher = author.publisher ?: throw error.NotFound
		return publisher.name
	}
	return ""
}
api unrelated(id: Int): Int {
	val holder = Holder { id: id, article: null }
	if other(holder) {
		val article = holder.article ?: throw error.NotFound
		return article.id
	}
	return 0
}
api noWriteback(): Int { return 7 }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	stable := StableIDs{ModelFields: map[string]map[string]int{
		"Publisher": {"id": 1, "name": 2, "unrelated": 3},
		"Author":    {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":   {"id": 1, "authorId": 2, "author": 3},
		"Holder":    {"id": 1, "article": 2},
	}, EventFields: map[string]map[string]int{"Inspect": {"id": 1}, "Inspected": {"name": 1}}}
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, stable)})
	if err != nil {
		t.Fatal(err)
	}
	source := string(generated.Files["handler.gen.go"])
	want := `{Name: "publisher", Children: []*selection.Field{{Name: "name"}}}`
	for _, name := range []string{"populate", "populateLoop"} {
		populate := generatedWritebackFunction(t, source, name)
		if !strings.Contains(populate, want) || strings.Contains(populate, `{Name: "unrelated"}`) {
			t.Errorf("%s lost the caller's publisher name projection:\n%s", name, populate)
		}
	}
	_, service, ok := strings.Cut(source, "func _handleService_servicePublisher(")
	if !ok {
		t.Fatal("missing servicePublisher")
	}
	service, _, _ = strings.Cut(service, "\n}\n")
	if !strings.Contains(service, want) {
		t.Errorf("service lost its publisher name projection:\n%s", service)
	}
	if event := string(generated.Files["event.gen.go"]); !strings.Contains(event, want) {
		t.Errorf("listener lost its publisher name projection:\n%s", event)
	}
	other := generatedWritebackFunction(t, source, "other")
	if strings.Contains(other, `{Name: "publisher"}`) || strings.Contains(other, `{Name: "publisher", Children:`) {
		t.Errorf("a different destination received publisher data:\n%s", other)
	}
}

func generatedWritebackFunction(t *testing.T, source, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(source, "func (app *App) "+name+"(")
	if !ok {
		t.Fatalf("missing function %s", name)
	}
	body, _, _ := strings.Cut(rest, "\n}\n")
	return body
}

func TestProjectionWritebackSkipsFunctionsWithoutModelEffects(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Node @noTime { id: Int @id parent: Node? @by(id -> id) }
fn pass(node: Node): Node { return node }
api check(): Node { return pass(Node.find(id: 1)) }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	for _, writebacks := range []*loadWritebacks{
		analyzeQueryWritebacks(input, models, nil),
		analyzeQueryWritebacks(input, nil, functions),
		analyzeQueryWritebacks(input, models, functions),
	} {
		if writebacks != nil {
			t.Fatal("analyzed writebacks in a module without writeback effects")
		}
		writebacks.merge(nil, nil, nil)
	}
}

func TestProjectionWritebackKeepsUnresolvedArgumentDemand(t *testing.T) {
	source := &loadDemand{model: "Node"}
	analysis := loadDemandAnalysis{
		models: map[string]*ast.ModelDecl{"Node": testModel("Node", nil, []*ast.FieldDecl{
			testField("id", "Int", directive("id")), testField("name", "String"),
		})},
		scopes: []map[string][]loadOrigin{{"node": {{demand: source}}}},
	}
	call := &ast.CallExpr{Args: []*ast.NamedArg{{Name: "unknown", Value: &ast.Ident{Name: "node"}}}}
	decl := &ast.FnDecl{Params: []*ast.ParamDecl{{Name: "other", Type: &ast.TypeRef{Name: "Node"}}}}
	analysis.writebackArguments(call, decl)
	if len(source.paths) != 2 {
		t.Fatalf("the unresolved argument lost its contract: %v", source.paths)
	}
}

func TestProjectionWritebackMergeSkipsOtherQueryOrigins(t *testing.T) {
	body := &ast.Block{}
	models := map[string]*ast.ModelDecl{"Plain": testModel("Plain", nil, []*ast.FieldDecl{
		testField("id", "Int", directive("id")),
	})}
	unrelated, plain := &ast.CallExpr{}, &ast.CallExpr{}
	writebacks := loadWritebacks{bodies: map[*ast.Block]queryDemands{body: {
		unrelated: {model: "Article", paths: [][]string{{"author", "publisher", "name"}}},
		plain:     {model: "Plain", paths: [][]string{{"author", "publisher", "name"}}},
	}}}
	demand := &loadDemand{model: "Plain", paths: [][]string{{"id"}}}
	writebacks.merge(body, queryDemands{plain: demand}, models)
	if len(demand.paths) != 1 || demand.paths[0][0] != "id" {
		t.Fatalf("unrelated demands reached a query with no relations: %v", demand.paths)
	}
}

func TestProjectionReplayedParentChainKeepsStoredSource(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Node @noTime { id: Int @id name: String spare: String parentId: Int? parent: Node? @by(parentId -> id) }
type State { node: Node? }
api previousName(): String {
	val state = State { node: Node.find(id: 1) }
	for step in [1, 2] {
		val row = state.node ?: throw error.NotFound
		state.node = row.parent
	}
	val row = state.node ?: throw error.NotFound
	return row.name
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	api := input.Files[0].APIs[0]
	queries := analyzeQueryDemand(api.Body, api.ReturnType, models, nil)
	if len(queries) != 1 {
		t.Fatalf("expected one source: %v", queries)
	}
	for _, query := range queries {
		if !slices.ContainsFunc(query.paths, func(path []string) bool {
			return strings.Join(path, ".") == "parent.spare"
		}) {
			t.Fatalf("growing paths should keep the stored source: %v", query.paths)
		}
		if !slices.ContainsFunc(query.paths, func(path []string) bool {
			return strings.Join(path, ".") == "parent.parent.name"
		}) {
			t.Fatalf("lost the known second iteration's relation: %v", query.paths)
		}
	}
}

func TestProjectionRepeatedStorageTraversesExplicitOverrideCycle(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Node @noTime { id: Int @id name: String spare: String parentId: Int? parent: Node? @by(parentId -> id) }
type State { node: Node? }
api loopName(): String {
	val state = State { node: null }
	var name = ""
	for id in [1, 2] {
		val previous = state.node
		if previous != null {
			val parent = previous.parent ?: throw error.NotFound
			name = parent.name
		}
		val node = Node.find(id: id)
		node.parent = node
		state.node = node
	}
	return name
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	api := input.Files[0].APIs[0]
	queries := analyzeQueryDemand(api.Body, api.ReturnType, models, nil)
	if len(queries) != 1 {
		t.Fatalf("expected one source: %v", queries)
	}
	for _, query := range queries {
		if cols := queryColumnArguments(query.paths); !strings.Contains(cols, `"name"`) || strings.Contains(cols, `"spare"`) {
			t.Fatalf("the explicit parent alias lost the required name: %v", query.paths)
		}
	}
}

func TestProjectionExternalStorageTraversesNestedAliases(t *testing.T) {
	external := newLoadObject(nil)
	analysis := loadDemandAnalysis{}
	analysis.markExternal(external, false)
	insideBase := newLoadObject([]loadOrigin{loadObjectOrigin(external)})
	cyclic := newLoadObject(nil)
	cyclic.set("self", []loadOrigin{loadObjectOrigin(cyclic)})
	cyclic.set("target", []loadOrigin{loadObjectOrigin(insideBase)})
	cyclic.set("later", []loadOrigin{loadObjectOrigin(newLoadObject(nil))})
	if !analysis.hasExternalStorage([]loadOrigin{loadObjectOrigin(cyclic)}) {
		t.Fatal("aliased storage was lost inside nested slots and a base")
	}
	if analysis.hasExternalStorage([]loadOrigin{loadObjectOrigin(newLoadObject(nil))}) {
		t.Fatal("independent storage unexpectedly aliases a caller")
	}
}

func TestProjectionRelationPresenceRequiresOnlyMissingIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, use string
		want      [][]string
	}{
		{"check only", "return article.author != null", [][]string{{"author", "id"}}},
		{"checked then read", "val author = article.author ?: throw error.NotFound return author.name == \"ok\"", [][]string{{"author", "name"}}},
		{"read then checked", "val name = article.author?.name return name != null && article.author != null", [][]string{{"author", "name"}}},
		{"also reads id", "val author = article.author ?: throw error.NotFound return author.name == \"ok\" && author.id == 1", [][]string{{"author", "id"}, {"author", "name"}}},
		{"nested check", "val author = article.author ?: throw error.NotFound return author.publisher != null", [][]string{{"author", "publisher", "id"}}},
		{"two branches", "return article.author != null && article.editor?.name == \"ok\"", [][]string{{"author", "id"}, {"editor", "name"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, `
model Publisher @noTime { id: Int @id name: String }
model Author @noTime { id: Int @id name: String publisherId: Int publisher: Publisher? @by(publisherId -> id) }
model Article @noTime {
  id: Int @id
  authorId: Int
  editorId: Int
  author: Author? @by(authorId -> id)
  editor: Author? @by(editorId -> id)
}
api probe(): Boolean {
  val article = Article.find(id: 1)
  `+tc.use+`
}`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			models, _ := collectInferredAPIs(input)
			api := input.Files[0].APIs[0]
			relations := analyzeQueryDemand(api.Body, api.ReturnType, models, nil).relations(models)
			if len(relations) != 1 {
				t.Fatalf("expected one relation projection, got %v", relations)
			}
			for _, relation := range relations {
				if !slices.EqualFunc(relation.columns, tc.want, slices.Equal[[]string]) {
					t.Fatalf("relation paths = %v, want %v", relation.columns, tc.want)
				}
			}
		})
	}
}

func TestProjectionIdentityArgumentAllocations(t *testing.T) {
	input := analyzePermissionFixture(t, writebackArticleModels+`
fn keepRow(value: Article): Article { return value }
fn returnRow(row: Article): Article { return keepRow(value: row) }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	functions := collectFunctionDeclarations(input)
	models, _ := collectInferredAPIs(input)
	call := functions["returnRow"].Body.Stmts[0].(*ast.ReturnStmt).Value
	source := &newLoadObject([]loadOrigin{{demand: &loadDemand{model: "Article"}}}).origin
	analysis := loadDemandAnalysis{objectStorage: true, models: models, functions: functions, scopes: []map[string][]loadOrigin{{"row": {{demand: source}}}}}
	var got []loadOrigin
	allocs := testing.AllocsPerRun(50, func() { got = analysis.expression(call) })
	if len(got) != 1 || got[0].demand != source || len(got[0].path) != 0 {
		t.Fatal("returning the argument changed its source")
	}
	if allocs != 0 {
		t.Fatalf("tracing an unchanged model argument made %g allocations", allocs)
	}
}

func TestForwardedModelArgumentRequiresExactIdentity(t *testing.T) {
	article := &ast.TypeRef{Name: "Article"}
	argument := &ast.Ident{Name: "row"}
	for _, tc := range []struct {
		name   string
		change func(*ast.CallExpr, *ast.FnDecl)
	}{
		{"missing input", func(c *ast.CallExpr, f *ast.FnDecl) { c.Args = nil }},
		{"wrong named input", func(c *ast.CallExpr, f *ast.FnDecl) { c.Args[0].Name = "other" }},
		{"second parameter", func(c *ast.CallExpr, f *ast.FnDecl) { f.Params = append(f.Params, &ast.ParamDecl{Name: "extra"}) }},
		{"spread", func(c *ast.CallExpr, f *ast.FnDecl) { f.Params[0].Spread = true }},
		{"changed shape", func(c *ast.CallExpr, f *ast.FnDecl) { f.ReturnType = &ast.TypeRef{Name: "Article", Nullable: true} }},
		{"extra operation", func(c *ast.CallExpr, f *ast.FnDecl) { f.Body.Stmts = append(f.Body.Stmts, &ast.ReturnStmt{}) }},
		{"throw", func(c *ast.CallExpr, f *ast.FnDecl) { f.Body.Stmts[0] = &ast.ThrowStmt{} }},
		{"different name", func(c *ast.CallExpr, f *ast.FnDecl) {
			f.Body.Stmts[0] = &ast.ReturnStmt{Value: &ast.Ident{Name: "other"}}
		}},
		{"non identifier", func(c *ast.CallExpr, f *ast.FnDecl) { f.Body.Stmts[0] = &ast.ReturnStmt{Value: &ast.CallExpr{}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &ast.CallExpr{Args: []*ast.NamedArg{{Value: argument}}}
			f := &ast.FnDecl{Params: []*ast.ParamDecl{{Name: "value", Type: article}}, ReturnType: article, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.Ident{Name: "value"}}}}}
			if forwardedModelArgument(c, f) != argument {
				t.Fatal("positional identity lost")
			}
			tc.change(c, f)
			if forwardedModelArgument(c, f) != nil {
				t.Fatal("unexpected forwarding")
			}
		})
	}
}

func TestProjectionSlotStorage(t *testing.T) {
	article := []loadOrigin{{demand: &loadDemand{model: "Article"}}}
	updated := []loadOrigin{{demand: &loadDemand{model: "Author"}}}
	row := newLoadObject(nil)
	initial := row.initialFields()
	initial.set("first", article)
	initial.set("extra", article)
	// An explicit empty value must shadow the initial value even if lookup
	// changes representation as more properties become known.
	row.set("first", nil)
	for _, name := range strings.Fields("a b c d e f g h i j k l m n o p") {
		row.set(name, article)
	}
	row.set("first", nil)
	row.set("d", updated)
	row.set("p", updated)
	var names []string
	row.eachNamedField(func(name string, values []loadOrigin) {
		names = append(names, name)
		switch name {
		case "first":
			if values != nil {
				t.Fatalf("explicit empty field inherited %v", values)
			}
		case "d", "p":
			if len(values) != 1 || values[0].demand != updated[0].demand {
				t.Fatalf("%s lost its replacement", name)
			}
		default:
			if len(values) != 1 || values[0].demand != article[0].demand {
				t.Fatalf("incorrect source for %s", name)
			}
		}
	})
	if got := strings.Join(names, " "); got != "first a b c d e f g h i j k l m n o p extra" {
		t.Fatalf("field order: %s", got)
	}
}

func TestProjectionOneSlotAllocations(t *testing.T) {
	fields := []loadOrigin{{demand: &loadDemand{model: "Article"}}}
	var got loadObjectFields
	n := testing.AllocsPerRun(50, func() {
		got = loadObjectFields{}
		got.set("article", fields)
		got.set("article", nil)
	})
	if n > 1 {
		t.Fatalf("one field allocated %g times", n)
	}
}

func BenchmarkProjectionSlotStorage(b *testing.B) {
	for _, width := range []int{1, 4, 8, 16, 128} {
		b.Run(strconv.Itoa(width), func(b *testing.B) {
			keys := make([]string, width)
			for i := range keys {
				keys[i] = "article" + strconv.Itoa(i)
			}
			values := []loadOrigin{{demand: &loadDemand{model: "Article"}}}
			b.ReportAllocs()
			for b.Loop() {
				var row loadObject
				for _, key := range keys {
					row.set(key, values)
				}
				for _, key := range keys {
					row.set(key, values)
				}
				total := 0
				row.eachField(func(fields []loadOrigin) { total += len(fields) })
				if total != width {
					b.Fatal(total)
				}
			}
		})
	}
}
