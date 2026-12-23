package rpc

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// ErrContractMismatch means that a local call cannot be matched to the
// implementation registered by the peer. Retrying the call would be unsafe.
var ErrContractMismatch = contract.ErrMismatch

const (
	signatureSize = contract.SignatureSize
	bindingSize   = 4 + signatureSize
	maxBindings   = (maxFrameSize - 12) / bindingSize
	noBinding     = ^uint32(0)
)

// A nil table is reserved for explicitly hand-wired, schema-less peers.
// Generated methods require both a generated signature and a real route.
type serviceMethods map[int]string

// Method is one compiler-generated dependency of a standalone service.
// Its signature already covers the provider, name and ID.
type Method = contract.Method

// NewMethodClient calls only the listed local dependencies. A standalone
// service does not import another service's business logic or router.
func NewMethodClient(name, addr string, methods ...Method) *Client {
	c := NewNamedClient(name, addr)
	c.pool.contract = buildContract(slices.Clone(methods))
	return c
}

func registeredMethods(router *api.Router, handlers map[string]api.HandlerFunc) serviceMethods {
	if router.Schema == nil {
		return nil
	}
	var methods serviceMethods
	for name, method := range router.Schema.APIs {
		if method == nil || method.RPCSignature == "" {
			continue
		}
		if methods == nil {
			methods = make(serviceMethods, len(router.Schema.APIs))
		}
		registered, ok := router.Registry.NameByID(method.ID)
		if !ok || registered != name || method.Name != name || len(method.RPCSignature) != signatureSize {
			continue
		}
		if method.Stream && router.HasStreamHandler(name) || !method.Stream && handlers[name] != nil {
			methods[method.ID] = method.RPCSignature
		}
	}
	return methods
}

// The hello is immutable and shared by all sockets in a pool. Each new
// connection checks the caller's dependencies, not the entire remote service.
type requestContract struct {
	hello []byte
	names map[int]string
	err   error
}

func clientContract(name string, sources []*schema.Schema) *requestContract {
	if len(sources) == 0 {
		return nil
	}
	if len(sources) != 1 || sources[0] == nil {
		return &requestContract{err: ErrContractMismatch}
	}
	var methods []Method
	for key, method := range sources[0].APIs {
		if method == nil || method.Name != key {
			return &requestContract{err: ErrContractMismatch}
		}
		if name == "" || method.Module == name {
			methods = append(methods, contract.FromAPI(method))
		}
	}
	return buildContract(methods)
}

type gatewayBinding struct {
	client  *Client
	target  contract.Target
	binding *requestContract
}

// GatewayStartup holds the clients and schema registrations for a gateway.
type GatewayStartup struct {
	Clients  map[string]*Client
	register []func(*schema.Schema) error
}

// PrepareGateway writes the offline contract when requested. In that mode it
// returns no clients and leaves the configuration unread.
func PrepareGateway(args []string, output io.Writer, envFile, image string, addresses map[string]string, register ...func(*schema.Schema) error) (GatewayStartup, error) {
	if contract.Requested(args) {
		if err := contract.WriteGateway(output, image, addresses, register...); err != nil {
			return GatewayStartup{}, fmt.Errorf("RPC contract: %w", err)
		}
		return GatewayStartup{}, nil
	}
	clients, err := LoadGatewayClients(envFile, addresses)
	if err != nil {
		return GatewayStartup{}, err
	}
	return GatewayStartup{Clients: clients, register: register}, nil
}

// RegisterSchema prepares the API registry and binds the clients before serving.
func (startup GatewayStartup) RegisterSchema(router *api.Router) error {
	if router == nil || router.Schema == nil || router.Registry == nil {
		return fmt.Errorf("register schema: %w: incomplete gateway router", ErrContractMismatch)
	}
	for _, add := range startup.register {
		if add == nil {
			return fmt.Errorf("register schema: %w: missing gateway schema callback", ErrContractMismatch)
		}
		if err := add(router.Schema); err != nil {
			return fmt.Errorf("register schema: %w", err)
		}
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		return fmt.Errorf("register API schema: %w", err)
	}
	if err := BindGatewayClients(startup.Clients, router.Schema); err != nil {
		return fmt.Errorf("register RPC contracts: %w", err)
	}
	return nil
}

// BindGatewayClients freezes the gateway's own generated routes before any
// client is used. Non-forwarded methods are never made callable.
func BindGatewayClients(clients map[string]*Client, local *schema.Schema) error {
	if local == nil {
		return ErrContractMismatch
	}
	index := make(map[string]int, len(clients))
	var small [8]gatewayBinding
	pending := small[:0]
	if len(clients) > cap(pending) {
		pending = make([]gatewayBinding, 0, len(clients))
	}
	for name, c := range clients {
		if c == nil || c.name != name || c.pool.contract != nil {
			return fmt.Errorf("%w: invalid gateway client %q", ErrContractMismatch, name)
		}
		index[name] = len(pending)
		pending = append(pending, gatewayBinding{client: c})
	}
	if err := collectGatewayMethods(pending, index, local); err != nil {
		return err
	}
	for i := range pending {
		binding := gatewayContract(pending[i].target)
		if err := binding.err; err != nil {
			return err
		}
		pending[i].binding = binding
	}
	// Binding happens before startup. Only publish a complete snapshot.
	for i := range pending {
		pending[i].client.pool.contract = pending[i].binding
	}
	return nil
}

func collectGatewayMethods(pending []gatewayBinding, index map[string]int, local *schema.Schema) error {
	probes := len(pending)
	for name, method := range local.APIs {
		if method == nil || method.Name != name {
			return ErrContractMismatch
		}
		if !contract.Forwarded(method) {
			continue
		}
		i, ok := index[method.Module]
		if !ok {
			return fmt.Errorf("%w: missing gateway target %q for %q", ErrContractMismatch, method.Module, name)
		}
		target := &pending[i].target
		if !target.Forwarded {
			probes--
		}
		target.Add(contract.FromAPI(method), true)
	}
	// Only collect private signatures for targets with no callable methods.
	if probes > 0 {
		for _, method := range local.APIs {
			if i, ok := index[method.Module]; ok {
				pending[i].target.Add(contract.FromAPI(method), false)
			}
		}
	}
	return nil
}

func gatewayContract(target contract.Target) *requestContract {
	if len(target.Methods) == 0 {
		hello := protocolPreface()
		return &requestContract{hello: hello[:]}
	}
	return buildBinding(target.Methods, target.Forwarded)
}

func buildContract(methods []Method) *requestContract {
	return buildBinding(methods, true)
}

func buildBinding(methods []Method, callable bool) *requestContract {
	if len(methods) == 0 || len(methods) > maxBindings {
		return &requestContract{err: ErrContractMismatch}
	}
	slices.SortFunc(methods, func(a, b Method) int { return cmp.Compare(a.ID, b.ID) })
	hello := protocolPreface()
	binary.BigEndian.PutUint32(hello[4:], uint32(len(methods)))
	c := &requestContract{hello: make([]byte, 0, len(hello)+bindingSize*len(methods))}
	if callable {
		c.names = make(map[int]string, len(methods))
	}
	c.hello = append(c.hello, hello[:]...)
	previous := 0
	for _, method := range methods {
		id := method.ID
		if id <= previous || id > codec.MaxAPIID || method.Name == "" || len(method.Signature) != signatureSize {
			return &requestContract{err: fmt.Errorf("%w: invalid local method %q (%d)", ErrContractMismatch, method.Name, id)}
		}
		previous = id
		if callable {
			c.names[id] = method.Name
		}
		c.hello = binary.BigEndian.AppendUint32(c.hello, uint32(id))
		c.hello = append(c.hello, method.Signature...)
	}
	return c
}

func (c *requestContract) allows(id int) bool {
	return c == nil || c.names[id] != ""
}

func (c *requestContract) mismatch(id uint32) error {
	if c != nil {
		if name := c.names[int(id)]; name != "" {
			return fmt.Errorf("%w: method %q (%d)", ErrContractMismatch, name, id)
		}
	}
	return ErrContractMismatch
}

var bindingScratch = sync.Pool{New: func() any { return new([bindingSize * 32]byte) }}

// Read in bounded chunks even if the peer claims a very large method set.
// Consume a valid-sized hello before replying so the caller sees the first
// specific mismatch instead of a reset while it is still writing the hello.
func (methods serviceMethods) compare(r io.Reader, count uint32) (uint32, error) {
	if count == 0 {
		if methods != nil {
			return noBinding, nil
		}
		return 0, nil
	}
	if count > maxBindings {
		return 0, ErrContractMismatch
	}
	buf := bindingScratch.Get().(*[bindingSize * 32]byte)
	defer bindingScratch.Put(buf)
	var previous, mismatch uint32
	for count > 0 {
		n := min(count, 32)
		chunk := buf[:n*bindingSize]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return 0, err
		}
		for len(chunk) > 0 && mismatch == 0 {
			id := binary.BigEndian.Uint32(chunk)
			if id <= previous || id > codec.MaxAPIID {
				mismatch = noBinding
			} else if methods[int(id)] != string(chunk[4:bindingSize]) {
				mismatch = id
			}
			previous = id
			chunk = chunk[bindingSize:]
		}
		count -= n
	}
	return mismatch, nil
}
