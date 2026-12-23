package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestScalarPresenceUsesOneFieldSwitch(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{"Pair": {"value": 1, "count": 2}}}})
	pair := &ast.ModelDecl{Name: "Pair", Fields: []*ast.FieldDecl{testField("value", "Int"), testField("count", "Int")}}
	for _, single := range []bool{true, false} {
		g.singleObjectDepth = single
		var source strings.Builder
		g.generateReadLuxo(&source, pair, nil)
		code := source.String()
		if strings.Count(code, "switch dec.FieldID()") != 1 || strings.Count(code, "dec.RequireFields(") != 1 {
			t.Fatalf("scalar input and response need one decoding loop and an input-only presence check: %s", code)
		}
	}
}

func TestSaveInputReusesLoadedColumns(t *testing.T) {
	var src strings.Builder
	src.WriteString("model Ledger @noTime {\nfirst: Int\nsecret: Int @hidden\n")
	fields := map[string]int{"first": 65535, "secret": 1, "last": 9, "id": 8, "delta": 2}
	for index := 2; index < 63; index++ {
		name := fmt.Sprintf("optional%d", index)
		fields[name] = 200 - index
		fmt.Fprintf(&src, "%s: Int?\n", name)
	}
	src.WriteString("last: Int\nid: Int @id\ndelta: Int\n}\nfn record(item: Ledger): Ledger { return item.save() }\n")
	result := analyzePermissionFixture(t, src.String())
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Ledger": fields}}
	g := mustNewGenerator(t, GeneratorConfig{IDs: ids})
	generated, err := g.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(generated.Files["writejson.gen.go"]), "_inputSeen") {
		t.Error("save input should reuse the loaded columns instead of maintaining a second presence mask")
	}
	runGeneratedCompilation(t, generated, saveColumnPresence)
}

const saveColumnPresence = `package generated

import (
	"strings"
	"testing"
	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestLoadedColumns(t *testing.T) {
	var value Ledger
	for _, sample := range []struct {
		patch bool
		fields []int
		missing string
	}{
		{false, []int{2,8,9,65535}, ""},
		{false, []int{8,9,65535}, "delta"},
		{false, []int{2,8,65535}, "last"},
		{false, []int{2,9,65535}, "id"},
		{false, []int{8,2,9}, "first"},
		{true, []int{8}, ""},
		{true, []int{2,9,65535}, "id"},
	}{
		enc:=codec.NewEncoder([]byte{0})
		for _, id:=range sample.fields{enc.WriteFieldInt(id,0)}
		enc.WriteEnd()
		dec:=codec.NewDecoder(enc.Bytes())
		if sample.patch {value.ReadLuxoPatch(dec)} else {value.ReadLuxoInput(dec)}
		err:=dec.Finish()
		if sample.missing=="" {
			if err!=nil{t.Fatal(err)}
			want:=[2]uint64{1<<63|1,3}
			if sample.patch {want=[2]uint64{0,1}}
			if value._luxoSaveLoaded!=want || value._luxoSaveExplicit!=want {t.Fatalf("loaded %v, explicit %v, want %v", value._luxoSaveLoaded, value._luxoSaveExplicit, want)}
		} else if err==nil || !strings.Contains(err.Error(),"Ledger."+sample.missing+":") {
			t.Fatalf("expected missing %s for %v, got %v", sample.missing, sample.fields,err)
		}
	}
}
`

func TestGeneratedStructuredInputPresence(t *testing.T) {
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"Stock":   {"id": 1, "count": 23, "restock": 41, "memo": 43},
		"Draft":   {"id": 1, "memo": 2},
		"Line":    {"quantity": 65535, "note": 11, "price": 4, "active": 5, "discount": 6, "comment": 8},
		"Order":   {"line": 2, "extras": 20, "gift": 3},
		"Guarded": {"quantity": 1, "document": 2, "adjustment": 3, "zero": 4, "secret": 5, "internalValue": 6},
		"Pair":    {"left": 1, "right": 2},
		"Wide":    {},
	}}
	var wide strings.Builder
	wide.WriteString("type Wide {\n")
	for index := range 66 {
		name := fmt.Sprintf("field%d", index)
		ids.ModelFields["Wide"][name] = index*991 + 1
		fmt.Fprintf(&wide, "%s: Int\n", name)
	}
	wide.WriteString("}\n")
	runGeneratedFixture(t, inputPresenceSource+wide.String(), inputPresenceAssertions+inputPresenceBenchmarks, ids)
	runGeneratedFixture(t, inputPresenceSource+wide.String()+"\nfn persist(value: Stock): Stock { return value.save() }\n", inputPresenceAssertions+inputPresenceBenchmarks, ids)
}

const inputPresenceSource = `
model Stock @noTime { id: Int @id count: Int restock: Boolean = true memo: String? }
model Draft @noTime { id: Int @id @serial memo: String? }
type Pair { left: Int right: Int? }
type Line { quantity: Int note: String? price: Int = 9 active: Boolean = true discount: Int? = 7 comment: String? = null }
type Order { line: Line extras: [Line] gift: Line? }
type Guarded { quantity: Int document: JSON adjustment: Int? = 7 zero: Int? = 0 secret: Int = 9 @hidden internalValue: Int = 5 @internal }
api checkLine(item: Line): Int { return item.quantity + item.price + (item.discount ?: 0) + (when { item.active -> 1 else -> 0 }) }
api checkList(item: [Line]): Int { return item.size() }
api checkOrder(item: Order): Int { return item.line.quantity }
api checkGuarded(item: Guarded): Int { return item.quantity + (item.adjustment ?: 0) + (item.zero ?: -100) + item.secret + item.internalValue }
api checkStock(item: Stock): Int { return item.count + (when { item.restock -> 100 else -> 0 }) }
api checkStockList(item: [Stock]): Int { return item.size() }
api checkWide(item: Wide): Int { return item.field64 }
api projected(): [Line] { return [Line { quantity: 12, note: null }] }
`

const inputPresenceAssertions = `package generated

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/rpc"
)

func inputPresenceRouter(t testing.TB) *api.Router {
	t.Helper()
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := RegisterHandlers(router, &App{}); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }
	return router
}

func inputPresenceClient(t *testing.T, router *api.Router) *rpc.Client {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	server := rpc.NewServer(router)
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	client := rpc.NewClient(listener.Addr().String(), router.Schema)
	t.Cleanup(func() {
		client.Close()
		server.Close()
		if err := <-stopped; err != nil { t.Error(err) }
	})
	return client
}

func inputPresenceHTTP(router *api.Router, body []byte, binary bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if binary {
		request.Header.Set("Content-Type", "application/x-luxo")
		request.Header.Set("X-Luxo-Mode", "binary")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func inputPresenceEncode(t testing.TB, router *api.Router, name, objectType, raw string, list bool) []byte {
	t.Helper()
	var value any
	if list {
		var rawItems []json.RawMessage
		if err := json.Unmarshal([]byte(raw), &rawItems); err != nil { t.Fatal(err) }
		items := make(api.BinaryMessages, len(rawItems))
		for index, rawItem := range rawItems {
			message, err := router.Schema.JSONToBinary(objectType, rawItem)
			if err != nil { t.Fatal(err) }
			items[index] = message
		}
		value = items
	} else {
		message, err := router.Schema.JSONToBinary(objectType, []byte(raw))
		if err != nil { t.Fatal(err) }
		value = api.BinaryMessage(message)
	}
	wire, err := api.EncodeBinaryRequest(router.Schema.APIs[name].ID, nil, map[string]any{"item":value}, router.Registry.ParamOrder(name))
	if err != nil { t.Fatal(err) }
	return wire
}

func inputPresenceCall(client *rpc.Client, id int, wire []byte) ([]byte, error) {
	_, idSize := codec.ReadVarint(wire, 0)
	maskSize, lengthSize := codec.ReadVarint(wire, idSize)
	return client.Call(id, wire[idSize+lengthSize+int(maskSize):])
}

func checkInputPresenceRPCError(t *testing.T, rpcResponse []byte, rpcErr error, path string) {
	t.Helper()
	rpcError, ok := errors.AsType[*luxerrors.AppError](rpcErr)
	if !ok || rpcError.Code != 400 || rpcError.Name != "BadRequest" || rpcError.Data == nil {
		t.Errorf("LRPC body %x error %v, expected bad request for %s", rpcResponse, rpcErr, path)
	} else if detail, _ := rpcError.Data.AppendText(nil, "error"); !bytes.Contains(detail, []byte(path)) {
		t.Errorf("LRPC detail %q, expected %s", detail, path)
	}
}

func inputPresenceWide(omitted int) string {
	var json strings.Builder
	json.WriteByte('{')
	for index := 65; index >= 0; index-- {
		if index == omitted { continue }
		if json.Len() > 1 { json.WriteByte(',') }
		fmt.Fprintf(&json, "\"field%d\":%d", index, index)
	}
	json.WriteByte('}')
	return json.String()
}

func TestStructuredInputPresence(t *testing.T) {
	router := inputPresenceRouter(t)
	if router.Schema.Models["Stock"].FieldByName("count").HasDefault {
		t.Error("instance save made Stock.count optional in the registered schema")
	}
	client := inputPresenceClient(t, router)
	for _, sample := range []struct {
		name, api, objectType, raw, missing string
		list bool
		want int64
	}{
		{name:"missing scalar", api:"checkLine", objectType:"Line", raw:"{\"note\":null}", missing:"Line.quantity"},
		{name:"missing nullable", api:"checkLine", objectType:"Line", raw:"{\"quantity\":0}", missing:"Line.note"},
		{name:"present zero and null", api:"checkLine", objectType:"Line", raw:"{\"quantity\":0,\"note\":null}", want:17},
		{name:"defaults overridden", api:"checkLine", objectType:"Line", raw:"{\"quantity\":0,\"note\":\"\",\"price\":0,\"active\":false,\"discount\":null,\"comment\":\"\"}"},
		{name:"empty list", api:"checkList", objectType:"Line", raw:"[]", list:true},
		{name:"later list row invalid", api:"checkList", objectType:"Line", raw:"[{\"quantity\":0,\"note\":null},{\"note\":null}]", list:true, missing:"Line.quantity"},
		{name:"valid list", api:"checkList", objectType:"Line", raw:"[{\"quantity\":0,\"note\":null}]", list:true, want:1},
		{name:"nested row invalid", api:"checkOrder", objectType:"Order", raw:"{\"line\":{\"note\":null},\"extras\":[],\"gift\":null}", missing:"Line.quantity"},
		{name:"nested later list row invalid", api:"checkOrder", objectType:"Order", raw:"{\"line\":{\"quantity\":0,\"note\":null},\"extras\":[{\"quantity\":0,\"note\":null},{\"note\":null}],\"gift\":null}", missing:"Line.quantity"},
		{name:"missing nested list", api:"checkOrder", objectType:"Order", raw:"{\"line\":{\"quantity\":0,\"note\":null},\"gift\":null}", missing:"Order.extras"},
		{name:"missing nullable object", api:"checkOrder", objectType:"Order", raw:"{\"line\":{\"quantity\":0,\"note\":null},\"extras\":[]}", missing:"Order.gift"},
		{name:"nested present", api:"checkOrder", objectType:"Order", raw:"{\"line\":{\"quantity\":1,\"note\":null},\"extras\":[],\"gift\":null}", want:1},
		{name:"missing ordinary model column", api:"checkStock", objectType:"Stock", raw:"{\"id\":1}", missing:"Stock.count"},
		{name:"explicit zero model column", api:"checkStock", objectType:"Stock", raw:"{\"id\":1,\"count\":0}"},
		{name:"missing model column in list", api:"checkStockList", objectType:"Stock", raw:"[{\"id\":1,\"count\":0},{\"id\":2}]", list:true, missing:"Stock.count"},
		{name:"model database default stays unloaded", api:"checkStock", objectType:"Stock", raw:"{\"id\":1,\"count\":2}", want:2},
		{name:"model nullable column explicit null", api:"checkStock", objectType:"Stock", raw:"{\"id\":1,\"count\":2,\"memo\":null}", want:2},
		{name:"model nullable column provided", api:"checkStock", objectType:"Stock", raw:"{\"id\":1,\"count\":2,\"memo\":\"present\"}", want:2},
		{name:"required JSON null and zero nullable default", api:"checkGuarded", objectType:"Guarded", raw:"{\"quantity\":0,\"document\":null}", want:21},
		{name:"required JSON missing", api:"checkGuarded", objectType:"Guarded", raw:"{\"quantity\":0}", missing:"Guarded.document"},
		{name:"explicit null replaces zero default", api:"checkGuarded", objectType:"Guarded", raw:"{\"quantity\":0,\"document\":null,\"zero\":null,\"adjustment\":0}", want:-86},
		{name:"sparse present", api:"checkWide", objectType:"Wide", raw:inputPresenceWide(-1), want:64},
		{name:"sparse missing in second word", api:"checkWide", objectType:"Wide", raw:inputPresenceWide(64), missing:"Wide.field64"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			jsonBody := []byte(fmt.Sprintf("{\"$api\":%q,\"item\":%s}", sample.api, sample.raw))
			wire := inputPresenceEncode(t, router, sample.api, sample.objectType, sample.raw, sample.list)
			id := router.Schema.APIs[sample.api].ID
			jsonResponse := inputPresenceHTTP(router, jsonBody, false)
			binaryResponse := inputPresenceHTTP(router, wire, true)
			rpcResponse, rpcErr := inputPresenceCall(client, id, wire)
			if sample.missing != "" {
				if jsonResponse.Code != 400 || !strings.Contains(jsonResponse.Body.String(), sample.missing) { t.Errorf("JSON status %d body %s, expected missing %s", jsonResponse.Code, jsonResponse.Body, sample.missing) }
				if binaryResponse.Code != 400 || !bytes.Contains(binaryResponse.Body.Bytes(), []byte(sample.missing)) { t.Errorf("Binary status %d body %x, expected missing %s", binaryResponse.Code, binaryResponse.Body, sample.missing) }
				checkInputPresenceRPCError(t, rpcResponse, rpcErr, sample.missing)
				return
			}
			if jsonResponse.Code != 200 || jsonResponse.Body.String() != fmt.Sprintf("{\"data\":%d}", sample.want) { t.Errorf("JSON status %d body %s, want %d", jsonResponse.Code, jsonResponse.Body, sample.want) }
			if binaryResponse.Code != 200 { t.Errorf("Binary status %d body %x", binaryResponse.Code, binaryResponse.Body) }
			if rpcErr != nil { t.Errorf("LRPC %v", rpcErr) }
			for _, data := range [][]byte{binaryResponse.Body.Bytes(), rpcResponse} {
				decoder := codec.NewDecoder(data)
				if value := decoder.ReadInt(); value != sample.want || decoder.Finish() != nil { t.Errorf("Binary decoded %d from %x, want %d", value, data, sample.want) }
			}
		})
	}
}

func TestPrivateStructuredInputFields(t *testing.T) {
	router := inputPresenceRouter(t)
	if fields := router.Schema.Types["Guarded"].Fields; len(fields) != 4 {
		t.Fatalf("expected four public fields in the registered schema, got %+v", fields)
	}
	client := inputPresenceClient(t, router)
	id := router.Schema.APIs["checkGuarded"].ID
	for _, field := range []struct { name string; id int }{{"secret", 5}, {"internalValue", 6}} {
		t.Run(field.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf("{\"$api\":\"checkGuarded\",\"item\":{\"quantity\":0,\"document\":null,%q:12}}", field.name))
			jsonResponse := inputPresenceHTTP(router, body, false)
			if jsonResponse.Code != 400 || !strings.Contains(jsonResponse.Body.String(), field.name) {
				t.Errorf("JSON accepted private field: %d %s", jsonResponse.Code, jsonResponse.Body)
			}

			public, err := router.Schema.JSONToBinary("Guarded", []byte("{\"quantity\":0,\"document\":null}"))
			if err != nil { t.Fatal(err) }
			enc := codec.NewEncoder(public[:len(public)-1])
			enc.WriteFieldInt(field.id, 12)
			enc.WriteEnd()
			wire, err := api.EncodeBinaryRequest(id, nil, map[string]any{"item":api.BinaryMessage(enc.Bytes())}, router.Registry.ParamOrder("checkGuarded"))
			if err != nil { t.Fatal(err) }
			want := fmt.Sprintf("unknown field %d", field.id)
			binaryResponse := inputPresenceHTTP(router, wire, true)
			if binaryResponse.Code != 400 || !bytes.Contains(binaryResponse.Body.Bytes(), []byte(want)) {
				t.Errorf("Binary accepted private field: %d %x", binaryResponse.Code, binaryResponse.Body.Bytes())
			}
			payload, err := inputPresenceCall(client, id, wire)
			checkInputPresenceRPCError(t, payload, err, want)
		})
	}
}

func TestReusedObjectInput(t *testing.T) {
	router := inputPresenceRouter(t)
	var binaryStock, jsonStock Stock
	for _, raw := range []string{
		"{\"id\":1,\"count\":5,\"restock\":true,\"memo\":\"first\"}",
		"{\"id\":2,\"count\":0}",
	} {
		wire, err := router.Schema.JSONToBinary("Stock", []byte(raw))
		if err != nil { t.Fatal(err) }
		dec := codec.NewDecoder(wire)
		binaryStock.ReadLuxoInput(dec)
		if err := dec.Finish(); err != nil { t.Fatal(err) }
		if err := jsonStock.ReadJSONInput([]byte(raw)); err != nil { t.Fatal(err) }
		if binaryStock.Id != jsonStock.Id || binaryStock.Count != jsonStock.Count || binaryStock.Restock != jsonStock.Restock ||
		    (binaryStock.Memo == nil) != (jsonStock.Memo == nil) || binaryStock.Memo != nil && *binaryStock.Memo != *jsonStock.Memo {
			t.Errorf("reused Stock for %s: Binary %+v JSON %+v", raw, binaryStock, jsonStock)
		}
	}
	note := "old"
	draft := Draft{Id: 7, Memo: &note}
	dec := codec.NewDecoder([]byte{0, 0})
	draft.ReadLuxoInput(dec)
	if err := dec.Finish(); err != nil || draft.Id != 0 || draft.Memo != nil { t.Errorf("empty input reused draft %+v: %v", draft, err) }
}

func TestStructuredInputWireErrorsAndOutputSelection(t *testing.T) {
	router := inputPresenceRouter(t)
	var value Line
	broken := codec.AppendVarint([]byte{0}, 65535)
	decoder := codec.NewDecoder(broken)
	value.ReadLuxoInput(decoder)
	if err := decoder.Finish(); err == nil || !strings.Contains(err.Error(), "invalid svarint") { t.Fatalf("lost malformed field error: %v", err) }

	fields, err := codec.FieldMaskSet(nil, 65535)
	if err != nil { t.Fatal(err) }
	mask, err := codec.AppendSelectionMask(nil, fields, nil)
	if err != nil { t.Fatal(err) }
	wire, err := api.EncodeBinaryRequest(router.Schema.APIs["projected"].ID, mask, nil, router.Registry.ParamOrder("projected"))
	if err != nil { t.Fatal(err) }
	response := inputPresenceHTTP(router, wire, true)
	if response.Code != 200 { t.Fatalf("output selection status %d: %x", response.Code, response.Body.Bytes()) }
	rows, err := ReadColumnarLine(response.Body.Bytes())
	if err != nil || len(rows) != 1 || rows[0].Quantity != 12 || rows[0].Price != 0 || rows[0].Active || rows[0].Discount != nil { t.Fatalf("partial columnar response %v: %v", rows, err) }

	row := codec.AppendVarint([]byte{0}, 65535)
	row = codec.AppendSvarint(row, 12)
	row = append(row, 0)
	decoder = codec.NewDecoder(row)
	value.ReadLuxo(decoder)
	if err := decoder.Finish(); err != nil || value.Quantity != 12 || value.Price != 0 || value.Discount != nil { t.Fatalf("partial row response %+v: %v", value, err) }
}
`

const inputPresenceBenchmarks = `
func BenchmarkReusedModelInput(b *testing.B) {
	router := inputPresenceRouter(b)
	for _, sample := range []struct{name, raw string}{
		{"omitted", "{\"id\":2,\"count\":0}"},
		{"provided", "{\"id\":1,\"count\":5,\"restock\":true,\"memo\":\"first\"}"},
	} {
		wire, err := router.Schema.JSONToBinary("Stock", []byte(sample.raw))
		if err != nil { b.Fatal(err) }
		b.Run(sample.name, func(b *testing.B) {
			var value Stock
			b.ReportAllocs()
			for b.Loop() {
				dec := codec.NewDecoder(wire)
				value.ReadLuxoInput(dec)
				if err := dec.Finish(); err != nil { b.Fatal(err) }
			}
		})
	}
}

func BenchmarkStructuredInputPresence(b *testing.B) {
	router := inputPresenceRouter(b)
	for _, sample := range []struct{ name, typ, raw string }{
		{"scalar", "Line", "{\"quantity\":0,\"note\":null,\"price\":0,\"active\":false,\"discount\":null,\"comment\":null}"},
		{"nested", "Order", "{\"line\":{\"quantity\":0,\"note\":null},\"extras\":[],\"gift\":null}"},
		{"wide", "Wide", inputPresenceWide(-1)},
		{"pair", "Pair", "{\"left\":1,\"right\":null}"},
	} {
		wire, err := router.Schema.JSONToBinary(sample.typ, []byte(sample.raw))
		if err != nil {
			b.Fatal(err)
		}
		b.Run("json/"+sample.name, func(b *testing.B) {
			raw := []byte(sample.raw)
			b.ReportAllocs()
			for b.Loop() {
				var err error
				switch sample.typ {
				case "Line":
					var value Line
					err = value.ReadJSONInput(raw)
				case "Order":
					var value Order
					err = value.ReadJSONInput(raw)
				case "Wide":
					var value Wide
					err = value.ReadJSONInput(raw)
				case "Pair":
					var value Pair
					err = value.ReadJSONInput(raw)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("response/"+sample.name, func(b *testing.B) {
			var buf api.ResponseBuf
			var err error
			switch sample.typ {
			case "Line":
				var value Line
				err = value.ReadJSONInput([]byte(sample.raw))
				if err == nil {
					err = value.WriteLuxo(&buf, nil)
				}
			case "Order":
				var value Order
				err = value.ReadJSONInput([]byte(sample.raw))
				if err == nil {
					err = value.WriteLuxo(&buf, nil)
				}
			case "Wide":
				var value Wide
				err = value.ReadJSONInput([]byte(sample.raw))
				if err == nil {
					err = value.WriteLuxo(&buf, nil)
				}
			case "Pair":
				var value Pair
				err = value.ReadJSONInput([]byte(sample.raw))
				if err == nil {
					err = value.WriteLuxo(&buf, nil)
				}
			}
			if err != nil || len(buf.B) == 0 {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				dec := codec.NewDecoder(buf.B)
				switch sample.typ {
				case "Line":
					var value Line
					value.ReadLuxo(dec)
				case "Order":
					var value Order
					value.ReadLuxo(dec)
				case "Wide":
					var value Wide
					value.ReadLuxo(dec)
				case "Pair":
					var value Pair
					value.ReadLuxo(dec)
				}
				if err := dec.Finish(); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("request/"+sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				dec := codec.NewDecoder(wire)
				switch sample.typ {
				case "Line":
					var value Line
					value.ReadLuxoInput(dec)
				case "Order":
					var value Order
					value.ReadLuxoInput(dec)
				case "Wide":
					var value Wide
					value.ReadLuxoInput(dec)
				case "Pair":
					var value Pair
					value.ReadLuxoInput(dec)
				}
				if err := dec.Finish(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
`
