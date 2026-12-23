package contract

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

// Keep the readiness handshake separate from callable routes. The gateway
// needs only the ID and signature, never a private method's name.
type readinessProbe struct {
	Service  string         `json:"service"`
	Bindings []probeBinding `json:"bindings"`
}

type probeBinding struct {
	ID        int    `json:"id"`
	Signature string `json:"signature"`
}

func (doc *contractManifest) addTargets(targets GatewayTargets) {
	calls := 0
	for _, target := range targets {
		if target.Forwarded {
			calls += len(target.Methods)
		}
	}
	doc.Requires = slices.Grow(doc.Requires, calls)
	for service, target := range targets {
		if target.Forwarded {
			for _, m := range target.Methods {
				doc.Requires = append(doc.Requires, printableMethod(service, m))
			}
			continue
		}
		bindings := make([]probeBinding, len(target.Methods))
		for i, m := range target.Methods {
			bindings[i] = probeBinding{m.ID, hex.EncodeToString([]byte(m.Signature))}
		}
		slices.SortFunc(bindings, func(a, b probeBinding) int { return cmp.Compare(a.ID, b.ID) })
		doc.Probes = append(doc.Probes, readinessProbe{service, bindings})
	}
	slices.SortFunc(doc.Probes, func(a, b readinessProbe) int { return cmp.Compare(a.Service, b.Service) })
}

func (doc contractManifest) validateProbes() error {
	if len(doc.Probes) == 0 {
		return nil
	}
	if doc.Entry != gatewayEntry {
		return fmt.Errorf("%w: only gateways declare readiness probes", ErrMismatch)
	}
	routed := make(map[string]bool)
	for _, m := range doc.Requires {
		routed[m.Service] = true
	}
	var previous string
	for _, probe := range doc.Probes {
		if probe.Service <= previous || routed[probe.Service] || probe.Bindings == nil {
			return fmt.Errorf("%w: invalid readiness target %q", ErrMismatch, probe.Service)
		}
		previous = probe.Service
		last := 0
		for _, b := range probe.Bindings {
			if b.ID <= last || b.ID > codec.MaxAPIID || !validSignatureText(b.Signature) {
				return fmt.Errorf("%w: invalid readiness binding for %s (%d)", ErrMismatch, probe.Service, b.ID)
			}
			last = b.ID
		}
	}
	return nil
}

func (doc contractManifest) checkProbes(available map[int]contractMethod, empty map[string]bool) error {
	for _, probe := range doc.Probes {
		if len(probe.Bindings) == 0 && !empty[probe.Service] {
			return fmt.Errorf("%w: expected service %s with no RPC methods", ErrMismatch, probe.Service)
		}
		for _, b := range probe.Bindings {
			m := available[b.ID]
			if m.Service != probe.Service || m.Signature != b.Signature {
				return fmt.Errorf("%w: readiness mismatch for %s (%d)", ErrMismatch, probe.Service, b.ID)
			}
		}
	}
	return nil
}
