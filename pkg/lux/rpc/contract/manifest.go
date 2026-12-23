package contract

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// The offline document uses printable digests. Raw signatures are binary
// strings and would lose bytes if written directly as JSON.
type contractManifest struct {
	Protocol uint32           `json:"protocol"`
	Entry    string           `json:"entry"`
	Service  string           `json:"service,omitempty"`
	Methods  []contractMethod `json:"methods"`
	Requires []contractMethod `json:"requires"`
	Probes   []readinessProbe `json:"probes,omitempty"`
}

const (
	gatewayEntry = "gateway"
	serviceEntry = "service"
	appEntry     = "app"
)

type contractMethod struct {
	Service   string `json:"service"`
	Name      string `json:"name"`
	ID        int    `json:"id"`
	Signature string `json:"signature"`
}

func printableMethod(service string, method Method) contractMethod {
	return contractMethod{service, method.Name, method.ID, hex.EncodeToString([]byte(method.Signature))}
}

// Requested reports whether the first argument after the executable requests
// an offline RPC contract export.
func Requested(args []string) bool {
	return len(args) > 1 && args[1] == "--rpc-contract"
}

// WriteService exports the service's own declarations and remote loaders.
func WriteService(w io.Writer, image, service string, dependencies map[string][]Method, register ...func(*schema.Schema) error) error {
	doc := newManifest(serviceEntry)
	doc.Service = service
	doc.Requires = appendMethods(doc.Requires, dependencies)
	return doc.writeRegistered(w, image, nil, register)
}

// WriteApplication exports the combined declarations as a comparison baseline.
// They do not prove that an independently deployable RPC listener exists.
func WriteApplication(w io.Writer, register ...func(*schema.Schema) error) error {
	return newManifest(appEntry).writeRegistered(w, "", nil, register)
}

// WriteGateway uses the startup address table, including services with no
// methods. Only the service names enter the manifest.
func WriteGateway(w io.Writer, image string, addresses map[string]string, register ...func(*schema.Schema) error) error {
	targets := make(GatewayTargets, len(addresses))
	for name := range addresses {
		targets[name] = Target{}
	}
	return newManifest(gatewayEntry).writeRegistered(w, image, targets, register)
}

func (doc contractManifest) writeRegistered(w io.Writer, image string, targets GatewayTargets, register []func(*schema.Schema) error) error {
	s := schema.New()
	for _, add := range register {
		if err := add(s); err != nil {
			return err
		}
	}
	for name, a := range s.APIs {
		if a == nil || a.Name != name {
			return ErrMismatch
		}
		if doc.Entry == gatewayEntry {
			target, ok := targets[a.Module]
			if !ok {
				return fmt.Errorf("%w: missing gateway target %q for %q", ErrMismatch, a.Module, name)
			}
			target.Add(FromAPI(a), Forwarded(a))
			targets[a.Module] = target
		} else {
			doc.Methods = append(doc.Methods, printableMethod(a.Module, FromAPI(a)))
		}
	}
	doc.addTargets(targets)
	return doc.export(w, image)
}

func newManifest(kind string) contractManifest {
	return contractManifest{Protocol: ProtocolVersion, Entry: kind, Methods: []contractMethod{}, Requires: []contractMethod{}}
}

func appendMethods(dst []contractMethod, services map[string][]Method) []contractMethod {
	n := 0
	for _, methods := range services {
		n += len(methods)
	}
	dst = slices.Grow(dst, n)
	for service, methods := range services {
		for _, method := range methods {
			dst = append(dst, printableMethod(service, method))
		}
	}
	return dst
}

func (doc contractManifest) writeTo(w io.Writer) error {
	for _, methods := range [][]contractMethod{doc.Methods, doc.Requires} {
		slices.SortFunc(methods, func(a, b contractMethod) int { return cmp.Compare(a.ID, b.ID) })
	}
	if err := doc.validate(); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(doc)
}

func (doc contractManifest) validate() error {
	if doc.Protocol != ProtocolVersion || doc.Methods == nil || doc.Requires == nil {
		return fmt.Errorf("%w: invalid manifest or protocol %d (expected %d)", ErrMismatch, doc.Protocol, ProtocolVersion)
	}
	switch doc.Entry {
	case gatewayEntry:
		if doc.Service != "" || len(doc.Methods) != 0 {
			return fmt.Errorf("%w: gateway cannot provide RPC methods", ErrMismatch)
		}
	case appEntry:
		if doc.Service != "" || len(doc.Requires) != 0 {
			return fmt.Errorf("%w: expected combined application declarations", ErrMismatch)
		}
	case serviceEntry:
		if doc.Service == "" {
			return fmt.Errorf("%w: expected one named service", ErrMismatch)
		}
		for _, m := range doc.Methods {
			if m.Service != doc.Service {
				return fmt.Errorf("%w: unexpected provider %q for %s", ErrMismatch, m.Service, m.Name)
			}
		}
	default:
		return fmt.Errorf("%w: unknown RPC entry %q; regenerate and rebuild", ErrMismatch, doc.Entry)
	}
	for _, methods := range [][]contractMethod{doc.Methods, doc.Requires} {
		previous := 0
		seen := make(map[string]bool, len(methods))
		for _, method := range methods {
			if method.Service == "" || method.Name == "" || seen[method.Name] || method.ID <= previous || method.ID > codec.MaxAPIID ||
				!validSignatureText(method.Signature) {
				return fmt.Errorf("%w: invalid method %s.%s (%d)", ErrMismatch, method.Service, method.Name, method.ID)
			}
			previous = method.ID
			seen[method.Name] = true
		}
	}
	return doc.validateProbes()
}

func validSignatureText(s string) bool {
	if len(s) != 2*SignatureSize {
		return false
	}
	var signature [SignatureSize]byte
	_, err := hex.Decode(signature[:], []byte(s))
	return err == nil
}

func parseContract(data []byte) (contractManifest, error) {
	var doc contractManifest
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("%w: %v", ErrMismatch, err)
	}
	// These documents are machine generated. Disallow repeated or unknown
	// fields that would silently disappear in a permissive JSON decoder.
	canonical, err := json.Marshal(doc)
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, data) != nil || !bytes.Equal(compact.Bytes(), canonical) {
		return doc, fmt.Errorf("%w: expected original --rpc-contract output", ErrMismatch)
	}
	return doc, doc.validate()
}

// Verify checks a gateway's dependencies or a baseline service's
// methods against the proposed service binaries. Provider additions are fine.
// Also check each binary's own remote dependencies against the same set.
func Verify(expected []byte, providers ...[]byte) error {
	if len(providers) == 0 {
		return ErrMismatch
	}
	baseline, err := parseContract(expected)
	if err != nil {
		return fmt.Errorf("expected: %w", err)
	}
	required := append(baseline.Methods, baseline.Requires...)
	available := providersByService{
		methods: make(map[int]contractMethod), names: make(map[string]bool),
		empty: make(map[string]bool, len(providers)),
	}
	for index, data := range providers {
		candidate, err := parseContract(data)
		if err != nil {
			return fmt.Errorf("provider %d: %w", index+1, err)
		}
		if err := available.add(candidate, index+1); err != nil {
			return err
		}
		required = append(required, candidate.Requires...)
	}
	// A caller with only remote dependencies can be checked against just
	// those providers. A completely empty baseline still names a service.
	if _, found := available.empty[baseline.Service]; baseline.Service != "" && !found && len(baseline.Methods)+len(baseline.Requires) == 0 {
		return fmt.Errorf("%w: missing service %s", ErrMismatch, baseline.Service)
	}
	for _, want := range required {
		got, ok := available.methods[want.ID]
		if !ok {
			return fmt.Errorf("%w: missing %s.%s (%d)", ErrMismatch, want.Service, want.Name, want.ID)
		}
		if want != got {
			return fmt.Errorf("%w: ID %d requires %s.%s [%s], got %s.%s [%s]", ErrMismatch, want.ID, want.Service, want.Name, want.Signature, got.Service, got.Name, got.Signature)
		}
	}
	return baseline.checkProbes(available.methods, available.empty)
}

// A connection handshakes with one service build. A union of two partial
// builds cannot satisfy that contract, even if no method IDs overlap.
type providersByService struct {
	methods map[int]contractMethod
	names   map[string]bool
	empty   map[string]bool // One entry per provider. True denotes a zero-method handshake.
}

func (p providersByService) add(doc contractManifest, index int) error {
	if doc.Entry != serviceEntry {
		return fmt.Errorf("%w: provider %d is a %s, expected a service", ErrMismatch, index, doc.Entry)
	}
	if _, exists := p.empty[doc.Service]; exists {
		return fmt.Errorf("%w: duplicate service %s", ErrMismatch, doc.Service)
	}
	p.empty[doc.Service] = len(doc.Methods) == 0
	for _, m := range doc.Methods {
		if _, exists := p.methods[m.ID]; exists || p.names[m.Name] {
			return fmt.Errorf("%w: duplicate provider for %s.%s (%d)", ErrMismatch, m.Service, m.Name, m.ID)
		}
		p.names[m.Name] = true
		p.methods[m.ID] = m
	}
	return nil
}
