// Package contract describes LRPC methods without linking the transport.
// Generated applications can export them even when they have no RPC server.
package contract

import (
	"errors"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

// ProtocolVersion and SignatureSize are shared by manifests and the handshake.
const (
	ProtocolVersion uint32 = 5
	SignatureSize          = 32
)

// ErrMismatch signals incompatible caller and provider declarations.
var ErrMismatch = errors.New("rpc: incompatible service contract")

// Method identifies a compiled route. Signature holds raw bytes, not hex text.
type Method struct {
	ID        int
	Name      string
	Signature string
}

// FromAPI returns the method declared by the generated schema.
func FromAPI(a *schema.API) Method {
	return Method{ID: a.ID, Name: a.Name, Signature: a.RPCSignature}
}

// Forwarded reports whether a gateway calls the provider for this route.
func Forwarded(method *schema.API) bool {
	if method.Internal {
		return strings.HasPrefix(method.Name, "svc:resolve:")
	}
	return !method.Stream || slices.Contains(method.Directives, "native")
}

// GatewayTargets selects the same bindings for generation, export and startup.
// A service with no forwarded calls still receives a readiness handshake.
type GatewayTargets map[string]Target

// Target contains either callable methods or readiness-only signatures.
type Target struct {
	Methods   []Method
	Forwarded bool
}

// Add is independent of schema iteration order. Once a service has a route,
// only the forwarded methods participate in its handshake.
func (target *Target) Add(method Method, forwarded bool) {
	if forwarded != target.Forwarded {
		if !forwarded {
			return
		}
		target.Forwarded = true
		target.Methods = target.Methods[:0]
	}
	target.Methods = append(target.Methods, method)
}
