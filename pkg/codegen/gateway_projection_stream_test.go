package codegen

import (
	"strings"
	"testing"
)

func TestGeneratedGatewayForwardsSparseStreamProjection(t *testing.T) {
	var proxy strings.Builder
	writeGatewayRPCStreamProxy(&proxy, []moduleInfo{{nativeStreams: []string{"watchWide"}}})
	runGeneratedFixture(t, `
model WideParent @noTime {
	id: Int @id
	childId: Int
	one: WideChild? @by(childId -> id)
	two: WideChild? @by(childId -> id)
	three: WideChild? @by(childId -> id)
}
model WideChild @noTime { id: Int @id name: String secret: String @hidden }
api watchWide(id: Int): WideParent @stream @native
`, sparseStreamProjectionAssertions+projectionRPCServiceHelper+proxy.String(), StableIDs{
		ModelFields: map[string]map[string]int{
			"WideParent": {"id": 1, "childId": 2, "one": 3, "two": 4, "three": 5},
			"WideChild":  {"id": 1, "name": 32768, "secret": 2},
		},
		APIParams: map[string]map[string]int{"watchWide": {"id": 1}},
	})
}

const sparseStreamProjectionAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/luvia"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
	"nhooyr.io/websocket"
)

type sparseStreamResolver struct{}

func (sparseStreamResolver) HandleWatchWide(_ context.Context, params *WatchWideStreamParams, _ any, stream *api.TypedStream[WideParent]) error {
	child := &WideChild{Id: params.Id, Name: "public", Secret: "private"}
	return stream.Send(WideParent{Id: 1, ChildId: child.Id, One: child, Two: child, Three: child})
}

func newSparseStreamRouter(t *testing.T) *api.Router {
	t.Helper()
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterStreams(router, nil, nil); err != nil {
		t.Fatal(err)
	}
	return router
}

func observeSparseStreamRequest(router *api.Router, wireMask []byte) api.StreamPrepareFunc {
	return func(_ context.Context, req *api.Request, identity any) (api.PreparedStreamHandler, error) {
		wire := req.WireFieldMask()
		if !req.Internal || !bytes.Equal(wire, wireMask) {
			return nil, fmt.Errorf("service received mask %x, want %x (internal=%t)", wire, wireMask, req.Internal)
		}
		const want = "one{id,name},two{id,name},three{id,name}"
		if got := selection.Format(req.Select); got != want || len(req.FieldMask) <= 10*1024 {
			return nil, fmt.Errorf("service effective mask has %d bytes and selection %s, want %s", len(req.FieldMask), got, want)
		}
		var params WatchWideStreamParams
		if err := params.readRequest(req); err != nil {
			return nil, err
		}
		return func(ctx context.Context, stream *api.Stream) error {
			return handleStreamWatchWide(ctx, &params, identity, stream, router, sparseStreamResolver{})
		}, nil
	}
}

func TestSparseStreamProjectionThroughGateway(t *testing.T) {
	// A one-byte root bitmap selects three bare relations. Their effective
	// child masks exceed the request limit when sent as a single wire mask.
	wireMask := []byte{1, 0b00011100}
	backend := newSparseStreamRouter(t)
	backend.HandleStreamPrepared("watchWide", observeSparseStreamRequest(backend, wireMask))
	if err := backend.Prepare(); err != nil {
		t.Fatal(err)
	}
	client := startProjectionService(t, backend)
	gateway := newSparseStreamRouter(t)
	gateway.HandleRPCStreamForwarded("watchWide", rpcStreamProxy(client, gateway, "watchWide"))
	if err := gateway.Prepare(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gateway)
	t.Cleanup(server.Close)

	const want = "{\"one\":{\"id\":7,\"name\":\"public\"},\"two\":{\"id\":7,\"name\":\"public\"},\"three\":{\"id\":7,\"name\":\"public\"}}"
	t.Run("json", func(t *testing.T) {
		request := []byte("{\"$id\":1,\"$sub\":\"watchWide\",\"$select\":\"one,two,three\",\"id\":7}")
		ack := []byte("{\"$sub\":1,\"ok\":true}")
		frame := readSparseStreamProjection(t, server.URL, websocket.MessageText, request, ack)
		var result struct {
			Stream int ` + "`json:\"$stream\"`" + `
			Data json.RawMessage
		}
		if err := json.Unmarshal(frame, &result); err != nil || result.Stream != 1 || string(result.Data) != want {
			t.Fatalf("JSON stream data = %s, %v", frame, err)
		}
	})
	t.Run("binary", func(t *testing.T) {
		params := map[string]any{"id": int64(7)}
		definition := gateway.Schema.APIs["watchWide"]
		body, err := api.EncodeBinaryRequest(definition.ID, wireMask, params, gateway.Registry.ParamOrder(definition.Name))
		if err != nil {
			t.Fatal(err)
		}
		request := append([]byte{api.BinaryFrameSubscribe, 1}, body...)
		ack := []byte{api.BinaryFrameSubscribeSuccess, 1}
		frame := readSparseStreamProjection(t, server.URL, websocket.MessageBinary, request, ack)
		if !bytes.HasPrefix(frame, []byte{api.BinaryFrameStream, 1}) {
			t.Fatalf("Binary stream data has unexpected header: %x", frame)
		}
		data, err := schema.BinaryToJSON(nil, frame[2:], gateway.Schema.Models[definition.ReturnType], gateway.Schema)
		if err != nil || string(data) != want {
			t.Fatalf("Binary stream data decoded as %s, %v", data, err)
		}
	})
}

func readSparseStreamProjection(t *testing.T, url string, mode websocket.MessageType, request, ack []byte) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/luvia", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, mode, request); err != nil {
		t.Fatal(err)
	}
	kind, frame, err := conn.Read(ctx)
	if err != nil || kind != mode || !bytes.Equal(frame, ack) {
		if mode == websocket.MessageBinary && bytes.HasPrefix(frame, []byte{api.BinaryFrameSubscribeError, 1}) {
			failure, decodeErr := api.DecodeBinaryError(frame[2:], 0)
			t.Fatalf("Binary subscription rejected: %+v, %v", failure, decodeErr)
		}
		t.Fatalf("subscription acknowledgement = %q, %v, want %q", frame, err, ack)
	}
	kind, frame, err = conn.Read(ctx)
	if err != nil || kind != mode {
		t.Fatalf("stream frame = %q, %v", frame, err)
	}
	return frame
}
`
