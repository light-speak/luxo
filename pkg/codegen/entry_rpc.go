package codegen

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
)

const entryLuviaImport = "\t\"github.com/light-speak/luxo/pkg/lux/luvia\"\n"
const entryProtocolImports = entryLuviaImport + "\t\"github.com/light-speak/luxo/pkg/lux/rpc/contract\"\n"

type compiledRPCMethod struct {
	id                      int
	module, name, signature string
	forwarded               bool
	handlers                uint32
}

func (m compiledRPCMethod) method() contract.Method {
	return contract.Method{ID: m.id, Name: m.name, Signature: m.signature}
}

type compiledRPCModules map[string]map[string]compiledRPCMethod

// WithRPCModules links standalone loaders against the exact outputs produced by
// Generate. Projecting remote models cannot recover the owner's complete layout.
func (selection EntryBackends) WithRPCModules(modules map[string]*GenerateResult) EntryBackends {
	compiled := make(compiledRPCModules, len(modules))
	for name, generated := range modules {
		if generated != nil {
			compiled[name] = generated.rpcMethods
		}
	}
	selection.rpc = &compiled
	return selection
}

func (m *moduleInfo) expectLoader(owner, method string) {
	if m.remoteMethods == nil {
		m.remoteMethods = make(map[string][]string)
	}
	if !slices.Contains(m.remoteMethods[owner], method) {
		m.remoteMethods[owner] = append(m.remoteMethods[owner], method)
	}
}

func (modules *compiledRPCModules) validateLoaders(entries []moduleInfo) error {
	for _, caller := range entries {
		for service, methods := range caller.remoteMethods {
			for _, name := range methods {
				if modules == nil || (*modules)[service][name].module != service {
					return fmt.Errorf("codegen: %s needs compiled RPC method %s.%s (use WithRPCModules)", caller.name, service, name)
				}
			}
		}
	}
	return nil
}

func (modules *compiledRPCModules) image(entries []moduleInfo, gateway bool) (string, error) {
	if modules == nil {
		return "", nil
	}
	if gateway {
		targets := make(contract.GatewayTargets, len(entries))
		for _, entry := range entries {
			methods, err := modules.declarations(entry)
			if err != nil {
				return "", err
			}
			var target contract.Target
			for _, method := range methods {
				target.Add(method.method(), method.forwarded)
			}
			targets[entry.name] = target
		}
		return targets.EncodeImage()
	}
	offers := make(map[string][]contract.Method, len(entries))
	requires := make(map[string][]contract.Method)
	for _, entry := range entries {
		methods, err := modules.declarations(entry)
		if err != nil {
			return "", err
		}
		offers[entry.name] = make([]contract.Method, 0, len(methods))
		for _, method := range methods {
			offers[entry.name] = append(offers[entry.name], method.method())
		}
		for service, names := range entry.remoteMethods {
			for _, name := range names {
				requires[service] = append(requires[service], (*modules)[service][name].method())
			}
		}
	}
	return contract.EncodeImage(offers, requires)
}

func (modules *compiledRPCModules) declarations(entry moduleInfo) (map[string]compiledRPCMethod, error) {
	methods, ok := (*modules)[entry.name]
	if !ok && entry.hasSchema {
		return nil, fmt.Errorf("codegen: missing compiled RPC declarations for %s", entry.name)
	}
	return methods, nil
}

// The same method literals feed the offline manifest and the live client.
// No foreign service code or schema file is needed at startup.
func (modules *compiledRPCModules) writeLoaderMethods(b *bytes.Buffer, caller moduleInfo, entries []moduleInfo) string {
	if len(caller.remoteMethods) == 0 {
		return "nil"
	}
	var dependencies strings.Builder
	dependencies.WriteString("map[string][]rpc.Method{")
	for i, provider := range entries {
		methods := caller.remoteMethods[provider.name]
		if len(methods) == 0 {
			continue
		}
		fmt.Fprintf(b, "\trpcMethods%d := []rpc.Method{\n", i)
		for _, name := range methods {
			method := (*modules)[provider.name][name]
			fmt.Fprintf(b, "\t\t{ID: %d, Name: %q, Signature: %+q},\n", method.id, method.name, method.signature)
		}
		b.WriteString("\t}\n")
		fmt.Fprintf(&dependencies, "%q:rpcMethods%d,", provider.name, i)
	}
	dependencies.WriteByte('}')
	return dependencies.String()
}

func writeLoaderClients(b *bytes.Buffer, caller moduleInfo, entries []moduleInfo) {
	for i, provider := range entries {
		if len(caller.remoteMethods[provider.name]) == 0 {
			continue
		}
		fmt.Fprintf(b, "\trpcClients[%q] = rpc.NewMethodClient(%q, env.GetOrDefault(%q, %q), rpcMethods%d...)\n", provider.name, provider.name, strings.ToUpper(provider.name)+"_SERVICE_ADDR", provider.name+":9000", i)
	}
}

type rpcEntry uint8

const (
	rpcApplication rpcEntry = iota
	rpcService
)

// Export only compiled metadata. In particular, avoid loading .env, running
// migrations or dialing a remote service just to check a rollout.
func writeContractExport(b *bytes.Buffer, modules []moduleInfo, entry rpcEntry, dependencies, image string) {
	b.WriteString("\tif contract.Requested(os.Args) {\n")
	b.WriteString("\t\tentrypoint.ExitOnError(\"fatal: RPC contract:\", contract.")
	switch entry {
	case rpcService:
		b.WriteString("WriteService(os.Stdout, ")
		writeEntryStringLiteral(b, image)
		b.WriteString(", ")
		writeEntryStringLiteral(b, modules[0].name)
		b.WriteString(", ")
		b.WriteString(dependencies)
	case rpcApplication:
		b.WriteString("WriteApplication(os.Stdout")
	}
	writeEntrySchemaCallbacks(b, modules)
	b.WriteString("))\n\t\treturn\n\t}\n")
}

func writeEntrySchemaCallbacks(b *bytes.Buffer, modules []moduleInfo) {
	for _, m := range modules {
		if m.hasSchema {
			b.WriteString(", ")
			b.WriteString(m.name)
			b.WriteString("_luxo.RegisterSchema")
		}
	}
}

func writeEntryStringLiteral(b *bytes.Buffer, value string) {
	b.Write(strconv.AppendQuote(b.AvailableBuffer(), value))
}
