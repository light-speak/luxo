package codegen

import (
	"strings"
	"testing"
)

func TestGeneratedAcrossTransportWireSemantics(t *testing.T) {
	const source = `
enum CardState { OPEN CLOSED }
model Card @noTime { id: Int @id state: CardState secret: Int @hidden }
api browse(state: CardState = CardState.OPEN): [Card] @paginate(defaultPageSize: 2) {
 return [Card { id: 11, state: state, secret: 7 }, Card { id: 22, state: state, secret: 7 }, Card { id: 33, state: state, secret: 7 }]
}
api follow(state: CardState? = CardState.OPEN): CardState? @stream @native
`
	var proxy strings.Builder
	writeGatewayRPCStreamProxy(&proxy, []moduleInfo{{nativeStreams: []string{"follow"}}})
	runGeneratedFixture(t, source, generatedWireSemanticsAssertions+proxy.String(), StableIDs{
		ModelFields: map[string]map[string]int{"Card": {"id": 1, "state": 9, "secret": 17}},
		APIs:        map[string]int{"browse": 37, "follow": 143},
		APIParams:   map[string]map[string]int{"browse": {"state": 7, "page": 18, "pageSize": 43}, "follow": {"state": 7}},
	})
}

const generatedWireSemanticsAssertions = `package generated

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "net"
 "net/http/httptest"
 "strings"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
 "github.com/light-speak/luxo/pkg/lux/luvia"
 "github.com/light-speak/luxo/pkg/lux/rpc"
 "github.com/light-speak/luxo/pkg/lux/schema"
 "github.com/light-speak/luxo/pkg/lux/selection"
 "nhooyr.io/websocket"
)

type wireSemanticsResolver struct{}

func (wireSemanticsResolver) HandleFollow(_ context.Context, params *FollowStreamParams, _ any, stream *api.TypedStream[*CardState]) error {
 return stream.Send(params.State)
}

func wireSemanticsDeployment(t *testing.T) (*api.Router, *api.Router, *rpc.Client) {
 t.Helper()
 service := api.NewRouter()
 if err := RegisterSchema(service.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(service, &App{}); err != nil { t.Fatal(err) }
 if err := RegisterStreams(service, nil, wireSemanticsResolver{}); err != nil { t.Fatal(err) }
 if err := service.Prepare(); err != nil { t.Fatal(err) }
 listener, err := net.Listen("tcp", "127.0.0.1:0")
 if err != nil { t.Fatal(err) }
 server := rpc.NewServer(service)
 stopped := make(chan error, 1)
 go func() { stopped <- server.Serve(listener) }()
 t.Cleanup(func() { server.Close(); if err := <-stopped; err != nil { t.Error(err) } })
 caller := api.NewRouter()
 if err := RegisterSchema(caller.Schema); err != nil { t.Fatal(err) }
 if err := caller.Registry.RegisterSchemaAPIs(caller.Schema); err != nil { t.Fatal(err) }
 if err := RegisterStreams(caller, nil, nil); err != nil { t.Fatal(err) }
 client := rpc.NewClient(listener.Addr().String(), caller.Schema)
 t.Cleanup(client.Close)
 caller.HandleRPCStreamForwarded("follow", rpcStreamProxy(client, caller, "follow"))
 if err := caller.Prepare(); err != nil { t.Fatal(err) }
 return service, caller, client
}

func wireSemanticsMask(t *testing.T, ids []int) []byte {
 t.Helper()
 if len(ids) == 0 { return nil }
 var fields []byte
 for _, id := range ids {
  var err error
  fields, err = codec.FieldMaskSet(fields, id)
  if err != nil { t.Fatal(err) }
 }
 mask, err := codec.AppendSelectionMask(nil, fields, nil)
 if err != nil { t.Fatal(err) }
 return mask
}

func wireSemanticsBody(t *testing.T, params map[string]any, control map[string]any) []byte {
 t.Helper()
 for name, value := range params { control[name] = value }
 raw, err := json.Marshal(control)
 if err != nil { t.Fatal(err) }
 return raw
}

func TestCrossTransportPage(t *testing.T) {
 service, caller, client := wireSemanticsDeployment(t)
 for _, sample := range []struct {
  name, selection string
  fields []int
  params map[string]any
  want string
  invalidSelection bool
 }{
  {name:"declared defaults", selection:"id,state", fields:[]int{1,9}, want:"{\"items\":[{\"id\":11,\"state\":\"OPEN\"},{\"id\":22,\"state\":\"OPEN\"}],\"total\":3,\"page\":1,\"pageSize\":2}"},
  {name:"explicit page and projection",selection:"state",fields:[]int{9},params:map[string]any{"state":"CLOSED","page":int64(2),"pageSize":int64(1)},want:"{\"items\":[{\"state\":\"CLOSED\"}],\"total\":3,\"page\":2,\"pageSize\":1}"},
  {name:"empty page retains metadata",selection:"id",fields:[]int{1},params:map[string]any{"page":int64(5)},want:"{\"items\":[],\"total\":3,\"page\":5,\"pageSize\":2}"},
  {name:"unknown enum",selection:"id",fields:[]int{1},params:map[string]any{"state":"FUTURE"}},
  {name:"enum spelling is exact",selection:"id",fields:[]int{1},params:map[string]any{"state":"open"}},
  {name:"unknown parameter",selection:"id",fields:[]int{1},params:map[string]any{"extra":int64(1)}},
  {name:"unknown field selection",selection:"missing",fields:[]int{16},invalidSelection:true},
  {name:"hidden field selection",selection:"secret",fields:[]int{17},invalidSelection:true},
  {name:"internal call can omit selection",want:"{\"items\":[{\"id\":11,\"state\":\"OPEN\"},{\"id\":22,\"state\":\"OPEN\"}],\"total\":3,\"page\":1,\"pageSize\":2}"},
 } {
  t.Run(sample.name, func(t *testing.T) {
   definition := caller.Schema.APIs["browse"]
   mask := wireSemanticsMask(t, sample.fields)
   if sample.selection != "" {
    selected, err := selection.Parse(sample.selection)
    if err != nil { t.Fatal(err) }
    clientMask, err := schema.SelectToFieldMask(selected, caller.Schema.Models["Card"], caller.Schema)
    if sample.invalidSelection {
     if err == nil { t.Fatal("client accepted unrecognized field selection") }
    } else if err != nil || !bytes.Equal(clientMask,mask) { t.Fatalf("client selection encoded %x, want %x: %v", clientMask,mask,err) }
   }
   metadata := caller.Registry.ParamOrder("browse")
   if _,hasExtra := sample.params["extra"]; hasExtra {
    if _,err := api.EncodeBinaryRequest(definition.ID, mask, sample.params, metadata); err == nil { t.Fatal("client accepted unrecognized parameter name") }
    metadata = append(append([]api.ParamMeta(nil),metadata...),api.ParamMeta{Name:"extra",Type:"Int",FieldID:61})
   }
   wire, err := api.EncodeBinaryRequest(definition.ID, mask, sample.params, metadata)
   if err != nil { t.Fatal(err) }
   for _, binary := range []bool{false,true} {
    controls := map[string]any{"$api":"browse"}
    if sample.selection != "" { controls["$select"] = sample.selection }
    body := wireSemanticsBody(t, sample.params, controls)
    if binary { body = wire }
    request := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
    if binary { request.Header.Set("X-Luxo-Mode", "binary") }
    response := httptest.NewRecorder()
    service.ServeHTTP(response, request)
    if sample.want == "" || sample.selection == "" {
     if response.Code != 400 { t.Errorf("HTTP binary=%t: expected 400, got %d %q",binary,response.Code,response.Body.Bytes()) }
     continue
    }
    if response.Code != 200 { t.Fatalf("HTTP binary=%t: status=%d body=%q",binary,response.Code,response.Body.Bytes()) }
    var data json.RawMessage
    if binary { data, err = caller.StreamPayloadJSON("browse", response.Body.Bytes()) } else {
     var envelope struct{ Data json.RawMessage }
     err = json.Unmarshal(response.Body.Bytes(), &envelope)
     data = envelope.Data
    }
    if err != nil || string(data) != sample.want { t.Errorf("HTTP binary=%t: got %s, want %s: %v",binary,data,sample.want,err) }
   }
   _, idSize := codec.ReadVarint(wire, 0)
   maskSize, maskSizeBytes := codec.ReadVarint(wire, idSize)
   params := wire[idSize+maskSizeBytes+int(maskSize):]
   data, err := client.CallWithMaskContext(t.Context(), "", definition.ID, mask, params)
   if sample.want == "" {
    rejection, ok := errors.AsType[*luxerrors.AppError](err)
    if !ok || rejection.Code != 400 || rejection.Name != "BadRequest" || data != nil { t.Errorf("LRPC: expected BadRequest, got %q / %v",data,err) }
    return
   }
   if err != nil { t.Fatal(err) }
   data, err = caller.StreamPayloadJSON("browse", data)
   if err != nil || string(data) != sample.want { t.Errorf("LRPC: got %s, want %s: %v",data,sample.want,err) }
  })
 }
}

func TestGeneratedForwardedEnumStream(t *testing.T) {
 _,caller,_ := wireSemanticsDeployment(t)
 server := httptest.NewServer(caller)
 t.Cleanup(server.Close)
 for _, sample := range []struct{name,want string; params map[string]any}{
  {name:"declared default",want:"\"OPEN\""},
  {name:"explicit member",want:"\"CLOSED\"",params:map[string]any{"state":"CLOSED"}},
  {name:"null is a message",want:"null",params:map[string]any{"state":nil}},
  {name:"unknown member is rejected before ACK",params:map[string]any{"state":"FUTURE"}},
 } {
  for _,binary := range []bool{false,true} {
   t.Run(fmt.Sprintf("%s/binary=%t",sample.name,binary),func(t *testing.T){
    ctx,cancel := context.WithTimeout(t.Context(),5*time.Second)
    defer cancel()
    conn,_,err := websocket.Dial(ctx,"ws"+strings.TrimPrefix(server.URL,"http"),nil)
    if err != nil { t.Fatal(err) }
    defer conn.CloseNow()
    kind := websocket.MessageText
    frame := wireSemanticsBody(t,sample.params,map[string]any{"$sub":"follow","$id":1})
    if binary {
     kind = websocket.MessageBinary
     wire,err := api.EncodeBinaryRequest(caller.Schema.APIs["follow"].ID,nil,sample.params,caller.Registry.ParamOrder("follow"))
     if err != nil { t.Fatal(err) }
     frame = append([]byte{api.BinaryFrameSubscribe,1},wire...)
    }
    if err := conn.Write(ctx,kind,frame); err != nil { t.Fatal(err) }
    read := func() []byte {
     _, body, err := conn.Read(ctx)
     if err != nil { t.Fatal(err) }
     return body
    }
    ack := read()
    if sample.want == "" {
     if binary {
      if len(ack)<3 || ack[0]!=api.BinaryFrameSubscribeError || ack[1]!=1 { t.Fatalf("subscription accepted invalid enum: %x",ack) }
      failure,err := api.DecodeBinaryError(ack[2:],0)
      if err!=nil || failure.Code!=400 { t.Fatalf("subscription failure %v: %v",failure,err) }
     } else if !bytes.Contains(ack,[]byte("\"code\":400")) { t.Fatalf("subscription accepted invalid enum: %s",ack) }
     return
    }
    data, end := read(), read()
    if binary {
     if !bytes.Equal(ack,[]byte{api.BinaryFrameSubscribeSuccess,1}) || len(data)<3 || data[0]!=api.BinaryFrameStream || data[1]!=1 || !bytes.Equal(end,[]byte{api.BinaryFrameStreamComplete,1}) { t.Fatalf("frames %x %x %x",ack,data,end) }
     decoded,err := caller.StreamPayloadJSON("follow",data[2:])
     if err != nil || string(decoded)!=sample.want { t.Fatalf("message %q: %v",decoded,err) }
    } else {
     if !bytes.Contains(ack,[]byte("\"ok\":true")) || !bytes.Contains(data,[]byte("\"data\":"+sample.want)) || string(end)!="{\"$end\":1,\"ok\":true}" { t.Fatalf("frames %q %q %q",ack,data,end) }
    }
   })
  }
 }
}
`
