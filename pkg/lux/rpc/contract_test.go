package rpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
	"github.com/light-speak/luxo/pkg/lux/rpc/internal/idleprobe"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func branchSchema(t testing.TB, name string, extra bool) *schema.Schema {
	t.Helper()
	s := schema.New()
	methods := []*schema.API{
		{ID: 2, Module: "shop", Name: name, Internal: true, ReturnType: "Int"},
	}
	if extra {
		methods = append(methods, &schema.API{ID: 3, Module: "shop", Name: "svc:unrelated", Internal: true, ReturnType: "Int"})
	}
	for _, method := range methods {
		digest := sha256.Sum256([]byte(method.Module + "/" + method.Name))
		method.RPCSignature = string(digest[:])
		if err := s.RegisterAPI(method); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func branchService(t testing.TB, s *schema.Schema, calls *atomic.Int32) string {
	t.Helper()
	rt := api.NewRouter()
	for _, method := range s.APIs {
		if err := rt.Schema.RegisterAPI(method); err != nil {
			t.Fatal(err)
		}
		if err := rt.Registry.Register(method.Name, method.ID); err != nil {
			t.Fatal(err)
		}
		rt.HandleInternal(method.Name, func(_ context.Context, req *api.Request) error {
			calls.Add(1)
			req.Buf.B = append(req.Buf.B, 24)
			return nil
		})
	}
	if err := rt.Prepare(); err != nil {
		t.Fatal(err)
	}
	return startTestRPCServer(t, NewServer(rt))
}

func TestRPCClientRequiresMatchingLocalMethod(t *testing.T) {
	var calls atomic.Int32
	tax := branchSchema(t, "svc:previewTax", true)
	addr := branchService(t, tax, &calls)
	// The caller's intent cannot be reconstructed from "shop" and the shared ID.
	client := NewNamedClient("shop", addr)
	defer client.Close()
	if got, err := client.Call(2, []byte{0}); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("unbound request dispatched to %s: %x, error: %v", tax.APIs["svc:previewTax"].Name, got, err)
	}
	price := branchSchema(t, "svc:previewPrice", false)
	wrong := NewNamedClient("shop", addr, price)
	defer wrong.Close()
	for _, check := range []func() error{
		func() error { return CheckClientReady(t.Context(), wrong, idleprobe.SocketIdle) },
		func() error { _, err := wrong.Call(2, []byte{0}); return err },
		func() error { _, err := wrong.SubscribeContext(t.Context(), "", 2, nil, []byte{0}); return err },
	} {
		if err := check(); !errors.Is(err, ErrContractMismatch) || !strings.Contains(err.Error(), "previewPrice") {
			t.Fatalf("wrong service method: %v", err)
		}
		if wrong.pool.open.Load() != 0 || wrong.pool.streams.Load() != 0 {
			t.Fatal("rejection leaked a pool reservation")
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("rejected call executed %d times", n)
	}
	other := NewNamedClient("shop", addr, branchSchema(t, "svc:previewTax", false))
	defer other.Close()
	for range 2 {
		if got, err := other.Call(2, []byte{0}); err != nil || string(got) != "\x18" {
			t.Fatalf("unrelated new method broke existing call: %x, %v", got, err)
		}
	}
	if _, err := other.Call(3, []byte{0}); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("unbound ID on a verified socket: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("expected two successful calls, got %d", n)
	}
}

func TestGatewayUsesLocalRoutesOnly(t *testing.T) {
	var calls atomic.Int32
	expected := branchSchema(t, "svc:resolve:Product:tag", true)
	remote := branchSchema(t, "svc:resolve:Product:tag", false)
	addr := branchService(t, remote, &calls)
	clients := map[string]*Client{"shop": NewNamedClient("shop", addr)}
	defer clients["shop"].Close()
	if err := BindGatewayClients(clients, expected); err != nil {
		t.Fatal(err)
	}
	if _, err := clients["shop"].Call(2, []byte{0}); err != nil {
		t.Fatal(err)
	}
	if _, err := clients["shop"].Call(3, []byte{0}); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("invalid gateway dispatch count")
	}
}

func TestPrepareGatewaySelectsOfflineBeforeEnvironment(t *testing.T) {
	const methodName = "svc:resolve:Product:tag"
	definition := branchSchema(t, methodName, false).APIs[methodName]
	callback := func(local *schema.Schema) error { return local.RegisterAPI(definition) }
	addresses := map[string]string{"shop": "unused", "idle": "unused"}
	const invalidEnvPath = "\x00"
	t.Setenv("LRPC_MAX_OPEN", "invalid")
	var output bytes.Buffer
	startup, err := PrepareGateway([]string{"gateway", "--rpc-contract"}, &output, invalidEnvPath, "", addresses, callback)
	if err != nil || startup.Clients != nil || !strings.Contains(output.String(), methodName) || !strings.Contains(output.String(), "idle") {
		t.Fatalf("offline export consulted startup configuration: clients=%v, error=%v, output=%s", startup.Clients, err, &output)
	}
	output.Reset()
	startup, err = PrepareGateway([]string{"gateway", "other", "--rpc-contract"}, &output, invalidEnvPath, "", addresses, callback)
	if err == nil || !strings.HasPrefix(err.Error(), "load "+invalidEnvPath+":") || startup.Clients != nil || output.Len() != 0 {
		t.Fatalf("a later argument selected the offline export: clients=%v, error=%v, output=%s", startup.Clients, err, &output)
	}
	refused := errors.New("fixture output failure")
	reject := func(*schema.Schema) error { return refused }
	if _, err := PrepareGateway([]string{"gateway", "--rpc-contract"}, &output, invalidEnvPath, "", addresses, reject); !errors.Is(err, refused) || !strings.HasPrefix(err.Error(), "RPC contract: ") {
		t.Fatalf("offline export lost its failure context: %v", err)
	}
}

func TestPrepareGatewayDefersSchemaRegistrationUntilRouterIsReady(t *testing.T) {
	const methodName = "svc:resolve:Product:tag"
	definition := branchSchema(t, methodName, false).APIs[methodName]
	additions := 0
	callback := func(local *schema.Schema) error {
		additions++
		return local.RegisterAPI(definition)
	}
	t.Setenv("LRPC_MAX_OPEN", "32")
	t.Setenv("LRPC_UNARY_RESERVE", "8")
	startup, err := PrepareGateway([]string{"gateway"}, io.Discard, os.DevNull, "", map[string]string{"shop": "unused"}, callback)
	if err != nil || startup.Clients["shop"] == nil || additions != 0 {
		t.Fatalf("gateway initialized its schema early or missed a client: clients=%v, error=%v, registrations=%d", startup.Clients, err, additions)
	}
	defer startup.Clients["shop"].Close()
	router := api.NewRouter()
	if err := startup.RegisterSchema(router); err != nil || additions != 1 {
		t.Fatalf("gateway failed to register once: %v, registrations=%d", err, additions)
	}
}

func TestGatewayStartupRegisterSchema(t *testing.T) {
	const methodName = "svc:resolve:Product:tag"
	for _, stage := range []string{"", "schema", "API schema", "RPC contracts"} {
		t.Run("register "+stage, func(t *testing.T) {
			router := api.NewRouter()
			client := NewNamedClient("shop", "unused")
			defer client.Close()
			clients := map[string]*Client{"shop": client}
			definition := branchSchema(t, methodName, false).APIs[methodName]
			badSchema := errors.New("failed fixture registration")
			if stage == "API schema" {
				if err := router.Registry.Register("conflicting", definition.ID); err != nil {
					t.Fatal(err)
				}
			}
			register := func(local *schema.Schema) error {
				if local != router.Schema {
					t.Fatal("gateway registered the wrong schema")
				}
				switch stage {
				case "schema":
					return badSchema
				case "RPC contracts":
					definition.RPCSignature = ""
				}
				return local.RegisterAPI(definition)
			}
			startup := GatewayStartup{Clients: clients, register: []func(*schema.Schema) error{register}}
			err := startup.RegisterSchema(router)
			if stage == "" {
				name, ok := router.Registry.NameByID(definition.ID)
				if err != nil || !ok || name != methodName || client.pool.contract == nil || !client.pool.contract.allows(definition.ID) {
					t.Fatalf("registration failed, route=%q exists=%t error=%v", name, ok, err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), "register "+stage+": ") || client.pool.contract != nil {
				t.Fatalf("registration failure at %s: %v", stage, err)
			}
			if stage == "schema" && !errors.Is(err, badSchema) || stage == "RPC contracts" && !errors.Is(err, ErrContractMismatch) {
				t.Fatalf("registration hid the cause: %v", err)
			}
		})
	}
}

func TestGatewayStartupRequiresRouterAndCallbacks(t *testing.T) {
	var startup GatewayStartup
	for _, router := range []*api.Router{nil, {}, {Schema: schema.New()}, {Registry: api.NewRouter().Registry}} {
		if err := startup.RegisterSchema(router); !errors.Is(err, ErrContractMismatch) {
			t.Fatalf("accepted incomplete router: %v", err)
		}
	}
	startup.register = []func(*schema.Schema) error{nil}
	if err := startup.RegisterSchema(api.NewRouter()); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("accepted nil schema callback: %v", err)
	}
}

func TestMethodClientAndUnregisteredIDs(t *testing.T) {
	var calls atomic.Int32
	source := branchSchema(t, "svc:load:Note:author", true)
	addr := branchService(t, source, &calls)
	method := contract.FromAPI(source.APIs["svc:load:Note:author"])
	c := NewMethodClient("shop", addr, method)
	defer c.Close()
	if _, err := c.Call(2, nil); err != nil {
		t.Fatal(err)
	}
	traced, _ := api.WithDebugTrace(t.Context(), "valid")
	if _, err := c.CallWithMaskContext(traced, "", 3, nil, nil); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if _, err := c.SubscribeContext(t.Context(), "", 3, nil, nil); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("undeclared method invoked")
	}
	methods := []Method{contract.FromAPI(source.APIs["svc:unrelated"]), method}
	all := NewMethodClient("shop", addr, methods...)
	defer all.Close()
	if methods[0].ID != 3 {
		t.Fatal("sorted caller-owned slice")
	}
	if _, err := all.Call(3, nil); err != nil {
		t.Fatal(err)
	}
	method.Signature = strings.Repeat("z", 32)
	other := NewMethodClient("shop", addr, method)
	defer other.Close()
	if _, err := other.Call(2, nil); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
}

func TestContractInvalidLocalMethods(t *testing.T) {
	local := branchSchema(t, "svc:previewPrice", false)
	if _, err := NewNamedClientWithOptions("other", "unused", DefaultPoolOptions(), local); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	rt := api.NewRouter()
	rt.Schema = local
	if methods := registeredMethods(rt, nil); methods == nil || len(methods) != 0 {
		t.Fatal("metadata was mistaken for a route")
	}
	if err := rt.Registry.Register("svc:previewPrice", 2); err != nil {
		t.Fatal(err)
	}
	if methods := registeredMethods(rt, nil); methods == nil || len(methods) != 0 {
		t.Fatal("unimplemented method advertised")
	}
	first := contract.FromAPI(local.APIs["svc:previewPrice"])
	for _, input := range [][]Method{nil, {first, first}, {{Name: "missing", ID: 3}}, {{Name: "zero", Signature: first.Signature}}, {{ID: 1, Signature: first.Signature}}} {
		if !errors.Is(buildContract(input).err, ErrContractMismatch) {
			t.Fatalf("accepted %v", input)
		}
	}
	local.APIs["bad"] = nil
	for _, schemas := range [][]*schema.Schema{{nil}, {local, local}, {local}} {
		c := clientContract("shop", schemas)
		client, peer := net.Pipe()
		if err := c.handshake(t.Context(), client, time.Second); !errors.Is(err, ErrContractMismatch) {
			t.Fatal(err)
		}
		client.Close()
		peer.Close()
	}
	delete(local.APIs, "bad")
	local.APIs["svc:previewPrice"].Name = "svc:previewTax"
	if !errors.Is(clientContract("shop", []*schema.Schema{local}).err, ErrContractMismatch) {
		t.Fatal("accepted a stale method index")
	}
}

func TestGatewayContractsRejectIncompleteSnapshot(t *testing.T) {
	client := NewNamedClient("shop", "unused")
	defer client.Close()
	clients := map[string]*Client{"shop": client}
	local := branchSchema(t, "svc:resolve:Product:tag", false)
	if err := BindGatewayClients(nil, local); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if err := BindGatewayClients(map[string]*Client{"shop": client, "bad": nil}, schema.New()); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if err := BindGatewayClients(clients, nil); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	local.APIs["bad"] = nil
	if err := BindGatewayClients(clients, local); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	delete(local.APIs, "bad")
	local.APIs["svc:resolve:Product:tag"].RPCSignature = ""
	bad := NewNamedClient("shop", "unused")
	defer bad.Close()
	if err := BindGatewayClients(map[string]*Client{"shop": bad}, local); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
	if bad.pool.contract != nil || client.pool.contract != nil {
		t.Fatal("failed bind published a partial contract")
	}
	local.APIs["svc:resolve:Product:tag"].RPCSignature = strings.Repeat("x", signatureSize)
	if err := BindGatewayClients(clients, local); err != nil {
		t.Fatal(err)
	}
	if err := BindGatewayClients(clients, local); !errors.Is(err, ErrContractMismatch) {
		t.Fatal("rebound a client with a live contract")
	}
}

func TestGatewayMixedAndPrivateBindings(t *testing.T) {
	local := schema.New()
	clients := make(map[string]*Client)
	for _, mod := range []string{"shop", "billing", "events"} {
		clients[mod] = NewNamedClient(mod, "unused")
		defer clients[mod].Close()
	}
	methods, _ := fixtureMethods(4)
	for i, mod := range []string{"shop", "shop", "billing", "billing"} {
		m := methods[i]
		local.APIs[m.Name] = &schema.API{
			Name: m.Name, ID: m.ID, Module: mod, Internal: i > 0, RPCSignature: m.Signature,
		}
	}
	if err := BindGatewayClients(clients, local); err != nil {
		t.Fatal(err)
	}
	for mod, want := range map[string][]Method{"shop": methods[:1], "billing": methods[2:], "events": nil} {
		binding := clients[mod].pool.contract
		for _, m := range methods {
			if binding.allows(m.ID) != (mod == "shop" && m.ID == 1) {
				t.Fatalf("unexpected callable method %s.%s", mod, m.Name)
			}
		}
		preface := protocolPreface()
		expected := preface[:]
		if len(want) > 0 {
			expected = buildContract(want).hello
		}
		if !bytes.Equal(binding.hello, expected) {
			t.Fatalf("readiness mismatch for %s: %x", mod, binding.hello)
		}
	}
}

func TestGatewayProbeWithOneService(t *testing.T) {
	local := branchSchema(t, "svc:private", true)
	client := NewNamedClient("shop", "unused")
	defer client.Close()
	if err := BindGatewayClients(map[string]*Client{"shop": client}, local); err != nil {
		t.Fatal(err)
	}
	if c := client.pool.contract; len(c.hello) != len(protocolPreface())+len(local.APIs)*bindingSize || c.names != nil {
		t.Fatalf("expected a private readiness handshake, got %+v", c)
	}
}

func TestGatewayBindsManyServicesAsOneSnapshot(t *testing.T) {
	local := branchSchema(t, "svc:private", false)
	clients := make(map[string]*Client)
	for _, name := range []string{"shop", "a", "b", "c", "d", "e", "f", "g", "h"} {
		clients[name] = NewNamedClient(name, "unused")
		defer clients[name].Close()
	}
	if err := BindGatewayClients(clients, local); err != nil {
		t.Fatal(err)
	}
	for name, c := range clients {
		if c.pool.contract == nil || c.pool.contract.allows(2) {
			t.Fatalf("wrong probe contract for %s", name)
		}
	}
}

func TestGatewayProbeWithoutForwardedRequests(t *testing.T) {
	if !contract.Forwarded(&schema.API{}) || !contract.Forwarded(&schema.API{Stream: true, Directives: []string{"native"}}) || contract.Forwarded(&schema.API{Stream: true}) {
		t.Fatal("unexpected gateway forwarding rules")
	}
	local := branchSchema(t, "svc:private", false)
	var calls atomic.Int32
	svc := NewNamedClient("shop", branchService(t, local, &calls))
	events := NewNamedClient("events", branchService(t, schema.New(), &calls))
	defer svc.Close()
	defer events.Close()
	clients := map[string]*Client{"shop": svc, "events": events}
	if err := BindGatewayClients(clients, local); err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if err := CheckClientReady(t.Context(), c, idleprobe.SocketIdle); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Call(2, nil); !errors.Is(err, ErrContractMismatch) {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("readiness executed application code")
	}
}

func TestHandshakeContractFraming(t *testing.T) {
	methods, provided := fixtureMethods(70)
	expected := buildContract(methods)
	data := expected.hello[12:]
	changed := slices.Clone(data)
	changed[4] ^= 1
	for _, test := range []struct {
		data      []byte
		count, id uint32
		err       error
	}{
		{data, 70, 0, nil}, {changed, 70, 1, nil}, {data[:30], 1, 0, io.ErrUnexpectedEOF},
		{nil, maxBindings + 1, 0, ErrContractMismatch},
		{make([]byte, bindingSize), 1, noBinding, nil},
		{bytes.Repeat(data[:bindingSize], 2), 2, noBinding, nil},
		{append(bytes.Repeat([]byte{0xff}, 4), data[4:bindingSize]...), 1, noBinding, nil},
	} {
		r := bytes.NewReader(test.data)
		got, err := provided.compare(r, test.count)
		if got != test.id || !errors.Is(err, test.err) || r.Len() != 0 {
			t.Fatalf("%d: mismatch %d err %v, remaining %d", test.count, got, err, r.Len())
		}
	}
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	go func() {
		header := protocolPreface()
		binary.BigEndian.PutUint32(header[4:], maxBindings+1)
		_, _ = peer.Write(header[:])
	}()
	if err := provided.handshake(conn); !errors.Is(err, ErrContractMismatch) {
		t.Fatal(err)
	}
}

func fixtureMethods(n int) ([]Method, serviceMethods) {
	out := make([]Method, n)
	offered := make(serviceMethods, n)
	for i := range out {
		name := fmt.Sprintf("operation%d", i+1)
		digest := sha256.Sum256([]byte(name))
		offered[i+1] = string(digest[:])
		out[i] = Method{ID: i + 1, Name: name, Signature: offered[i+1]}
	}
	return out, offered
}
