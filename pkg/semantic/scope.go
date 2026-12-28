package semantic

import "github.com/light-speak/luxo/pkg/token"

// SymbolKind represents the kind of a symbol.
type SymbolKind int

const (
	SymModel SymbolKind = iota
	SymInterface
	SymEnum
	SymSealed
	SymType
	SymApi
	SymFn
	SymError
	SymField
	SymParam
	SymVariable
	SymMiddleware
	SymScope
	SymEvent
	SymQueryRow
)

var symbolKindNames = map[SymbolKind]string{
	SymModel: "model", SymInterface: "interface", SymEnum: "enum",
	SymSealed: "sealed", SymType: "type", SymApi: "api", SymFn: "fn",
	SymError: "error", SymField: "field", SymParam: "param",
	SymVariable: "variable", SymMiddleware: "middleware", SymScope: "scope",
	SymEvent:    "event",
	SymQueryRow: "query row",
}

func (k SymbolKind) String() string {
	if s, ok := symbolKindNames[k]; ok {
		return s
	}
	return "unknown"
}

// Symbol represents a named declaration in the program.
type Symbol struct {
	Name    string
	Kind    SymbolKind
	Type    *ResolvedType
	Pos     token.Position
	Doc     string
	Module  string // which module this belongs to
	Mutable bool   // true for var, false for val
	Used    bool   // true if referenced after declaration
	// An RPC-only declaration keeps its boundary even if an API shares its name.
	serviceFunction bool
	// An immutable alias of a model literal has no query to widen.
	constructedModel bool
	// A limit cannot be unset. An offset can be replaced through a shared builder.
	queryBounds writeBounds
}

// Scope represents a lexical scope with symbols.
type Scope struct {
	parent   *Scope
	symbols  map[string]*Symbol
	narrowed map[string]*ResolvedType // type narrowing: T? → T after ?: check
}

// NewScope creates a new root scope.
func NewScope() *Scope {
	return &Scope{
		symbols: make(map[string]*Symbol),
	}
}

// Child creates a child scope.
func (s *Scope) Child() *Scope {
	return &Scope{parent: s}
}

// Define adds a symbol to this scope. Returns false if already defined.
func (s *Scope) Define(sym *Symbol) bool {
	if s.symbols == nil {
		s.symbols = make(map[string]*Symbol)
	} else if _, exists := s.symbols[sym.Name]; exists {
		return false
	}
	s.symbols[sym.Name] = sym
	if s.narrowed != nil {
		delete(s.narrowed, sym.Name)
	}
	return true
}

// Lookup looks up a symbol by name, walking up the scope chain.
// Successful lookup marks the resolved symbol as used.
func (s *Scope) Lookup(name string) *Symbol {
	sym := s.LookupReadOnly(name)
	if sym != nil {
		sym.Used = true
	}
	return sym
}

// Resolve a value binding and its narrowing in the same scope walk.
func (s *Scope) lookupBinding(name string) (*Symbol, *ResolvedType) {
	for current := s; current != nil; current = current.parent {
		if current.narrowed != nil {
			if narrowed, exists := current.narrowed[name]; exists {
				// The proof, including a nil invalidation, can belong to a
				// different scope from the symbol it describes.
				return current.Lookup(name), narrowed
			}
		}
		if symbol, exists := current.symbols[name]; exists {
			if symbol == nil {
				// An incomplete binding blocks the outer narrowing only.
				return current.Lookup(name), nil
			}
			symbol.Used = true
			return symbol, nil
		}
	}
	return nil, nil
}

// LookupReadOnly resolves a name through its scope chain without marking usage.
func (s *Scope) LookupReadOnly(name string) *Symbol {
	for {
		if sym := s.symbols[name]; sym != nil {
			return sym
		}
		if s.parent == nil {
			return nil
		}
		s = s.parent
	}
}

// LookupLocal looks up a symbol in this scope only, not parents.
func (s *Scope) LookupLocal(name string) *Symbol {
	return s.symbols[name]
}

// Narrow records a type narrowing (e.g., T? → T after ?:).
func (s *Scope) Narrow(name string, typ *ResolvedType) {
	if s.narrowed == nil {
		s.narrowed = make(map[string]*ResolvedType)
	}
	s.narrowed[name] = typ
}

// Assignment invalidates facts about the same binding, including outer guards.
func (s *Scope) invalidateNarrowing(name string) {
	for current := s; current != nil; current = current.parent {
		delete(current.narrowed, name)
		if _, owns := current.symbols[name]; owns {
			return
		}
	}
}

// LookupNarrowed returns the narrowed type for a variable, if any.
func (s *Scope) LookupNarrowed(name string) *ResolvedType {
	if s.narrowed != nil {
		if t, ok := s.narrowed[name]; ok {
			return t
		}
	}
	if _, shadows := s.symbols[name]; shadows {
		return nil
	}
	if s.parent != nil {
		return s.parent.LookupNarrowed(name)
	}
	return nil
}

// ResolvedTypeOf returns the effective type of a variable, considering narrowing.
func (s *Scope) ResolvedTypeOf(name string) *ResolvedType {
	if t := s.LookupNarrowed(name); t != nil {
		return t
	}
	if sym := s.Lookup(name); sym != nil {
		return sym.Type
	}
	return nil
}

// AllSymbols returns all symbols in this scope (not parents).
func (s *Scope) AllSymbols() []*Symbol {
	result := make([]*Symbol, 0, len(s.symbols))
	for _, sym := range s.symbols {
		result = append(result, sym)
	}
	return result
}

// LookupPrefix returns all symbols whose name starts with the given prefix.
// Used for auto-completion.
func (s *Scope) LookupPrefix(prefix string) []*Symbol {
	var result []*Symbol
	for name, sym := range s.symbols {
		if len(name) >= len(prefix) && name[:len(prefix)] == prefix {
			result = append(result, sym)
		}
	}
	if s.parent != nil {
		result = append(result, s.parent.LookupPrefix(prefix)...)
	}
	return result
}

// FindAllReferences returns all positions where the given symbol name is referenced.
// This is populated by the analyzer during analysis.
type Reference struct {
	Pos  token.Position
	Kind string // "definition", "read", "write"
}

// Reuse only finished query boundaries. A nested block never sees an active scope.
func (a *Analyzer) takeQueryScope(parent *Scope) *Scope {
	child := a.spareQueryScope
	if child == nil {
		return parent.Child()
	}
	a.spareQueryScope = nil
	child.parent = parent
	return child
}

func (a *Analyzer) releaseQueryScope(child *Scope) {
	// Do not retain large tables for the rest of a compilation.
	if len(child.symbols) > 8 {
		return
	}
	clear(child.symbols)
	*child = Scope{symbols: child.symbols}
	a.spareQueryScope = child
}
