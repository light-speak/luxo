package codegen

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestGeneratedAwaitMutableUpdateSnapshots(t *testing.T) {
	const source = `model Entry @noTime {
 id: Int @id
 numbers: [Int]
 data: Bytes
 chunks: [Bytes]
 optional: Int?
 document: JSON?
}
fn replaceMutableUpdateValues(item: Entry, next: Entry, ready: Channel<Int>): Int {
 item.numbers = next.numbers
 item.data = next.data
 item.chunks = next.chunks
 item.optional = next.optional
 item.document = next.document
 ready <- 1
 return 4
}
fn waitForMutableSetter(seed: Int, ready: Channel<Int>): Result<Bytes> @native
fn nativeMutableUpdate(first: Entry, peer: Entry, next: Entry, ready: Channel<Int>): Int {
 val (rows, written) = await {
  Entry.where(id: first.id).update(numbers: first.numbers, chunks: first.chunks,
   optional: first.optional, document: first.document, data: waitForMutableSetter(first.id, ready)?)
  replaceMutableUpdateValues(peer, next, ready)
 }
 return rows * 10 + written
}
`
	const setters = "numbers: first.numbers, data: first.data, chunks: first.chunks, optional: first.optional, document: first.document"
	cases := []struct {
		name, init, mutation, body string
	}{
		{"destructuredUpdate", "", "Entry.where(id: first.id).update(" + setters + ")", "destructured"},
		{"explicitUpdate", "", "Entry.where(id: first.id).update(" + setters + ")", "declared"},
		{"builderAliasUpdate", "val query = Entry.where(id: first.id) val alias = query", "alias.update(" + setters + ")", "declared"},
		{"shadowedUpdate", "", "Entry.where(id: first.id).update(" + setters + ")", "shadowed"},
		{"literalUpdate", "", "Entry.where(id: first.id).update(" + strings.Replace(setters, "first.numbers", "[first.id, 4]", 1) + ")", "literal"},
		{"instanceUpdate", "", "first.update(" + setters + ")", "destructured"},
		{"batchUpdate", "", "Entry.updateMany(" + setters + ", where: it.id == first.id)", "destructured"},
		{"functionalBatchUpdate", "", "updateMany(Entry, where: it.id == first.id, " + setters + ")", "declared"},
	}
	var program, checks strings.Builder
	program.WriteString(source)
	checks.WriteString(awaitMutableUpdateAssertions)
	for _, sample := range cases {
		fmt.Fprintf(&program, "\nfn %s(first: Entry, peer: Entry, next: Entry, ready: Channel<Int>): Int {\n%s\n", sample.name, sample.init)
		switch sample.body {
		case "declared", "shadowed", "literal":
			fmt.Fprintf(&program, "var score = 0\n await {\n val rows: Int = %s\n", sample.mutation)
			if sample.body == "shadowed" {
				program.WriteString(" val first = next\n")
			}
			program.WriteString(" val written: Int = replaceMutableUpdateValues(peer, next, ready)\n score = rows * 10 + written\n }\n return score\n}\n")
		default:
			fmt.Fprintf(&program, "val (rows, written) = await { %s replaceMutableUpdateValues(peer, next, ready) }\nreturn rows * 10 + written\n}\n", sample.mutation)
		}
		fmt.Fprintf(&checks, "\nfunc Test_%s(t *testing.T) { verifyMutableUpdate(t, (*App).%s, %t) }\n", sample.name, sample.name, sample.body == "literal")
	}
	input := analyzePermissionFixture(t, program.String())
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"Entry": {"id": 1, "numbers": 2, "data": 3, "chunks": 4, "optional": 5, "document": 6},
	}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LUXO_TRANSACTION_RACE") == "1" {
		t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -race")
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), checks.String())
}

const awaitMutableUpdateAssertions = `package generated
import (
 "context"
 "encoding/json"
 "errors"
 "reflect"
 "slices"
 "strings"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux"
)

type Entry struct {
 Id int64
 Numbers []int64
 Data []byte
 Chunks [][]byte
 Optional *int64
 Document *json.RawMessage
}

type App struct { Entry *mutableUpdateClient; Resolver *mutableUpdateResolver }

type mutableUpdateResolver struct {
 payload []byte
 mutate func()
 failure error
}

func (r *mutableUpdateResolver) WaitForMutableSetter(ctx context.Context, _ int64, ready chan int64) ([]byte,error) {
 select {
 case <-ready:
 case <-ctx.Done(): return nil,ctx.Err()
 }
 r.mutate()
 return r.payload,r.failure
}

type mutableUpdateClient struct {
 release chan int64
 mutate func()
 queryArgs []any
 sets []lux.SetField
 failure error
}

type mutableUpdateQuery struct {
 client *mutableUpdateClient
 conditions []lux.Condition
}

var EntryWhere = struct{ Id lux.IntField }{lux.NewIntField("id")}

func (c *mutableUpdateClient) Where(conditions ...lux.Condition) *mutableUpdateQuery {
 return &mutableUpdateQuery{client:c, conditions:conditions}
}

func (q *mutableUpdateQuery) Where(conditions ...lux.Condition) *mutableUpdateQuery {
 q.conditions = append(q.conditions, conditions...)
 return q
}

func (q *mutableUpdateQuery) updatePrepared(ctx context.Context, setters ...lux.SetField) (int64, error) {
 if q.client.release != nil {
  select {
  case <-q.client.release:
  case <-ctx.Done():
   return 0, ctx.Err()
  }
 }
 q.client.mutate()
 _, q.client.queryArgs = lux.BuildUpdateSQL("entries", setters, q.conditions)
 q.client.sets = setters
 if q.client.failure != nil { return 0, q.client.failure }
 return 1, nil
}

func TestMutableSettersKeepSourceOrderAcrossNativeWait(t *testing.T) {
 for _, fail := range []bool{false,true} {
  item, expected, next := testMutableInputs(false), testMutableInputs(false), makeMutableUpdateEntry(9,"after")
  old := *item
  payload := []byte("from-native")
  resolver := &mutableUpdateResolver{payload:payload, mutate:func(){ changeOldUpdateStorage(old) }}
  if fail { resolver.failure = errors.New("fixture preparation failed") }
  client := &mutableUpdateClient{mutate:func(){ payload[0] = 'x' }}
  app := &App{Entry:client, Resolver:resolver}
  ctx,cancel := context.WithTimeout(t.Context(),time.Second)
  got,err := app.nativeMutableUpdate(ctx,item,item,next,make(chan int64,1))
  cancel()
  if err != resolver.failure { t.Fatalf("native error = %v, want %v",err,resolver.failure) }
  if fail {
   if len(client.queryArgs) != 0 { t.Fatalf("failed preparation reached SQL: %+v",client.queryArgs) }
  } else {
   want := []any{expected.Numbers,expected.Chunks,expected.Optional,expected.Document,[]byte("from-native"),int64(3)}
   if got != 14 || !reflect.DeepEqual(client.queryArgs,want) {
    t.Fatalf("native setter or earlier caller storage escaped into SQL: got %d %+v, want 14 %+v",got,client.queryArgs,want)
   }
  }
 }
}

func makeMutableUpdateEntry(id int64, word string) *Entry {
 document := json.RawMessage("\""+word+"\"")
 return &Entry{
  Id:id, Numbers:[]int64{id,id+1}, Data:[]byte(word),
  Chunks:[][]byte{[]byte(word),nil,{}}, Optional:new(id), Document:&document,
 }
}

func testMutableInputs(empty bool) *Entry {
 entry := makeMutableUpdateEntry(3,"before")
 if empty {
  entry.Numbers = nil
  entry.Data = []byte{}
  entry.Chunks = [][]byte{nil,{}}
  entry.Optional = nil
  entry.Document = nil
 }
 return entry
}

// Mutation happens after the generated peer's assignment and before the SQL
// consumer reads the original backing storage. A header copy is insufficient.
func changeOldUpdateStorage(entry Entry) {
 if len(entry.Numbers) != 0 { entry.Numbers[0] = 99 }
 if len(entry.Data) != 0 { entry.Data[0] = 'x' }
 if len(entry.Chunks) != 0 && len(entry.Chunks[0]) != 0 { entry.Chunks[0][0] = 'x' }
 if entry.Optional != nil { *entry.Optional = 99 }
 if entry.Document != nil { (*entry.Document)[1] = 'x' }
}

func verifyMutableUpdate(t *testing.T, call func(*App, context.Context, *Entry, *Entry, *Entry, chan int64)(int64,error), literal bool) {
 t.Helper()
 for _, empty := range []bool{false,true} {
  for _, fail := range []bool{false,true} {
   for range 3 {
    item := testMutableInputs(empty)
    original := *item
    expected := testMutableInputs(empty)
    if literal { expected.Numbers = []int64{3,4} }
    next := makeMutableUpdateEntry(9,"after")
    release := make(chan int64,1)
    client := &mutableUpdateClient{release:release, mutate:func(){ changeOldUpdateStorage(original) }}
    if fail { client.failure = errors.New("fixture database error") }
    app := &App{Entry:client}
    ctx,cancel := context.WithTimeout(t.Context(),time.Second)
    got,err := call(app,ctx,item,item,next,release)
    cancel()
    if err != client.failure || !fail && got != 14 || !reflect.DeepEqual(item.Numbers,next.Numbers) {
     t.Fatalf("empty=%t fail=%t result=%d error=%v peer=%+v",empty,fail,got,err,item)
    }
    if len(client.sets)!=5 || len(client.queryArgs)!=6 || client.queryArgs[5]!=int64(3) {
     t.Fatalf("unexpected update SQL bindings: %+v / %v",client.sets,client.queryArgs)
    }
    names := []string{"numbers","data","chunks","optional","document"}
    want := []any{expected.Numbers,expected.Data,expected.Chunks,expected.Optional,expected.Document}
    for index,set := range client.sets {
     if strings.Trim(set.Col,"\"") != names[index] || !reflect.DeepEqual(client.queryArgs[index], want[index]) {
      t.Errorf("setter %d (%s) = %#v, want %s = %#v",index,set.Col,client.queryArgs[index],names[index],want[index])
     }
    }
    if !slices.Equal(item.Data,next.Data) {
     t.Fatalf("binding preparation changed the peer's new data: %v/%v",item.Data,next.Data)
    }
   }
  }
 }
}
`
