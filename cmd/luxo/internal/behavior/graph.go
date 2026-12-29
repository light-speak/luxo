// Package behavior derives a static, source-located graph for offline inspection.
// No generated service consumes the graph. An edge never asserts execution or delivery.
package behavior

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/light-speak/luxo/pkg/token"
)

// Site uses the same one-based source coordinates as the compiler.
type Site struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

func site(p token.Position) Site { return Site{p.File, p.Line, p.Col} }

// Within is a one-based reference to the enclosing step of the same node.
type Step struct {
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	Value  string `json:"value,omitempty"`
	At     Site   `json:"at"`
	Within int    `json:"within,omitempty"`
	// Tokens omitted from the displayed expression still participate in comparison.
	private string
}

type Node struct {
	ID                  string `json:"id"`
	At                  Site   `json:"at"`
	Origin              string `json:"origin,omitempty"`
	Entry               bool   `json:"entry,omitempty"`
	privateRelation     bool
	schedulingSensitive bool
	Steps               []Step `json:"steps,omitempty"`
}

type Entry struct {
	ID   string   `json:"id"`
	Uses []string `json:"uses"`
}

type Report struct {
	Subject           string     `json:"subject,omitempty"`
	Entries           []Entry    `json:"entries"`
	Nodes             []*Node    `json:"nodes"`
	Incomplete        bool       `json:"incomplete"`
	UnresolvedEntries []string   `json:"unresolvedEntries,omitempty"`
	Contracts         []Contract `json:"contracts,omitempty"`
	TestsRun          bool       `json:"testsRun"`
}

const snapshotProjection = "snapshot-projection"

type edge struct{ from, kind string }

func referencesDeclaration(kind string) bool {
	return kind == "subscribe" || kind == snapshotProjection
}

type Graph struct {
	nodes        map[string]*Node
	indexOnce    sync.Once
	callers      map[string][]edge
	contracts    []Contract
	unknownNodes []string
}

func (g *Graph) add(id string, pos token.Position) *Node {
	n := &Node{ID: id, At: site(pos)}
	g.nodes[id] = n
	return n
}

// An unchanged program needs no reverse edges. Concurrent readers share the
// first traversal after construction and contract binding have finished.
func (g *Graph) index() {
	for id, n := range g.nodes {
		unknown := false
		for _, s := range n.Steps {
			if s.Target != "" && g.nodes[s.Target] != nil {
				if g.callers == nil {
					g.callers = make(map[string][]edge)
				}
				g.callers[s.Target] = append(g.callers[s.Target], edge{id, s.Kind})
			}
			unknown = unknown || s.Kind == "unknown"
		}
		if unknown {
			g.unknownNodes = append(g.unknownNodes, id)
		}
	}
}

// UnresolvedEntries lists the project entry IDs that can reach an unknown step.
func (g *Graph) UnresolvedEntries() []string {
	g.indexOnce.Do(g.index)
	return g.entriesReaching(g.unknownNodes)
}

// Declaration locates an exact node ID without rebuilding its call graph.
// Unknown IDs have no source position.
func (g *Graph) Declaration(id string) Site {
	if n := g.nodes[id]; n != nil {
		return n.At
	}
	return Site{}
}

// RuntimeEntries reports inputs a source snapshot cannot fix. Generating
// a timestamp or UUID uses runtime state. Stored values are stable on read.
// Detached work, parallel await tasks, competing channel receives, and
// event delivery can depend on scheduling or backend state.
func (g *Graph) RuntimeEntries() (clock, random, async []string) {
	var clockRoots, randomRoots, asyncRoots []string
	for id, node := range g.nodes {
		var usesClock, usesRandom bool
		usesAsync := node.schedulingSensitive
		for _, step := range node.Steps {
			switch runtimeStepKind(step) {
			case "clock":
				usesClock = true
			case "random":
				usesRandom = true
			case "async":
				usesAsync = true
			}
			if usesClock && usesRandom && usesAsync {
				break
			}
		}
		if usesClock {
			clockRoots = append(clockRoots, id)
		}
		if usesRandom {
			randomRoots = append(randomRoots, id)
		}
		if usesAsync {
			asyncRoots = append(asyncRoots, id)
		}
	}
	return g.entriesReaching(clockRoots), g.entriesReaching(randomRoots), g.entriesReaching(asyncRoots)
}

func runtimeStepKind(step Step) string {
	switch step.Kind {
	case "clock", "random", "async":
		return step.Kind
	case "emit", "subscribe":
		// Event delivery depends on the current queues, broker, and subscribers.
		return "async"
	case "visibility-claim":
		return "clock"
	case "create":
		switch step.Value {
		case "automatic UUID":
			return "random"
		case "application clock":
			return "clock"
		}
	case "write":
		if step.Value == "application clock" || step.Value == "soft delete clock" {
			return "clock"
		}
	case "default":
		if step.Value == "database clock" {
			return "clock"
		}
	}
	return ""
}

// Runtime and unknown roots need only a set of reachable entries. A usage
// path would allocate a separate list for each caller without changing it.
func (g *Graph) entriesReaching(roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	g.indexOnce.Do(g.index)
	seen := make(map[string]bool, len(roots))
	for _, id := range roots {
		seen[id] = true
	}
	var local [8]string
	pending := append(local[:0], roots...)
	var entries []string
	for len(pending) != 0 {
		last := len(pending) - 1
		id := pending[last]
		pending = pending[:last]
		if g.nodes[id].Entry {
			entries = append(entries, id)
		}
		for _, edge := range g.callers[id] {
			if !referencesDeclaration(edge.kind) && !seen[edge.from] {
				seen[edge.from] = true
				pending = append(pending, edge.from)
			}
		}
	}
	slices.Sort(entries)
	return entries
}

// EntryIDs returns callable roots without traversing every operation.
func (g *Graph) EntryIDs() []string {
	var ids []string
	for id, node := range g.nodes {
		if node.Entry {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// Resolve accepts a qualified ID or an unambiguous module/name or short name.
func (g *Graph) Resolve(selector string) (string, error) {
	if g.nodes[selector] != nil {
		return selector, nil
	}
	var matches []string
	for id := range g.nodes {
		_, qualified, _ := strings.Cut(id, ":")
		_, name, _ := strings.Cut(qualified, "/")
		if qualified == selector || name == selector {
			matches = append(matches, id)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("unknown behavior subject %q / 未知行为查询对象", selector)
	case 1:
		return matches[0], nil
	default:
		slices.Sort(matches)
		return "", fmt.Errorf("ambiguous %q, choose an ID / 请指定完整标识 %s", selector, strings.Join(matches, ", "))
	}
}

// Each pair (node, direct usage) propagates at most once. In particular a
// write in a shared helper does not make every other field it reads a write.
func (g *Graph) upstream(id string) map[string][]string {
	return g.ancestors([]string{id}, "self")
}

func (g *Graph) ancestors(ids []string, kind string) map[string][]string {
	reached := make(map[string][]string, len(ids))
	g.addAncestors(reached, ids, kind)
	return reached
}

func (g *Graph) addAncestors(reached map[string][]string, ids []string, kind string) {
	g.indexOnce.Do(g.index)
	pending := make([]edge, 0, len(ids))
	for _, id := range ids {
		reached[id] = []string{kind}
		pending = append(pending, edge{id, kind})
	}
	for len(pending) > 0 {
		// Reuse the slot for callers. Reports sort entries and uses after traversal.
		last := len(pending) - 1
		current := pending[last]
		pending = pending[:last]
		for _, parent := range g.callers[current.from] {
			// Subscriptions and supplied aggregate values depend on the field
			// or event declaration without executing its associated steps.
			if referencesDeclaration(parent.kind) && current.kind != "self" {
				continue
			}
			use := current.kind
			if use == "self" {
				use = parent.kind
				if use == snapshotProjection {
					use = "projection"
				}
			} else if use == "order" && parent.kind == "unordered-scope" {
				use = "query-reference"
			}
			if !slices.Contains(reached[parent.from], use) {
				reached[parent.from] = append(reached[parent.from], use)
				pending = append(pending, edge{parent.from, use})
			}
		}
	}
}

func (g *Graph) entryPoints(reached map[string][]string) []Entry {
	entries := make([]Entry, 0)
	for id, uses := range reached {
		if g.nodes[id].Entry {
			slices.Sort(uses)
			entries = append(entries, Entry{id, uses})
		}
	}
	slices.SortFunc(entries, func(a, b Entry) int { return cmp.Compare(a.ID, b.ID) })
	return entries
}

func (g *Graph) Query(selector string) (*Report, error) {
	var subject string
	var reached map[string][]string
	if name, ok := strings.CutPrefix(selector, "contract:"); ok {
		i, found := slices.BinarySearchFunc(g.contracts, name, func(c Contract, n string) int { return cmp.Compare(c.ID, n) })
		if !found {
			return nil, fmt.Errorf("unknown contract %q / 未知约定", name)
		}
		subject = selector
		reached = g.ancestors(g.contracts[i].Subjects, "self")
	} else if selector != "" {
		id, err := g.Resolve(selector)
		if err != nil {
			return nil, err
		}
		subject = id
		reached = g.upstream(id)
	} else {
		reached = make(map[string][]string, len(g.nodes))
		for id := range g.nodes {
			reached[id] = []string{"self"}
		}
	}
	report := g.report(subject, reached)
	report.UnresolvedEntries = g.UnresolvedEntries()
	return report, nil
}

func (g *Graph) report(subject string, reached map[string][]string) *Report {
	r := &Report{Subject: subject, Entries: g.entryPoints(reached)}
	// Expand dependencies of the selected nodes, never unrelated callers of
	// those dependencies. For a public API, this is just its forward slice.
	queue := slices.Collect(maps.Keys(reached))
	var declarations []string
	for i := 0; i < len(queue); i++ {
		n := g.nodes[queue[i]]
		r.Nodes = append(r.Nodes, n)
		for _, s := range n.Steps {
			if s.Kind == "unknown" {
				r.Incomplete = true
			}
			if s.Target != "" && g.nodes[s.Target] != nil && reached[s.Target] == nil {
				if referencesDeclaration(s.Kind) {
					declarations = append(declarations, s.Target)
					continue
				}
				reached[s.Target] = []string{"dependency"}
				queue = append(queue, s.Target)
			}
		}
	}
	// A declaration-only edge does not suppress effects reached by any other path.
	for _, id := range declarations {
		if reached[id] == nil {
			declaration := *g.nodes[id]
			declaration.Steps = nil
			r.Nodes = append(r.Nodes, &declaration)
			reached[id] = []string{"dependency"}
		}
	}
	slices.SortFunc(r.Nodes, func(a, b *Node) int { return cmp.Compare(a.ID, b.ID) })
	r.Contracts = g.matchContracts(reached)
	return r
}

func (n *Node) add(kind, target, value string, p token.Position) {
	n.Steps = append(n.Steps, Step{Kind: kind, Target: target, Value: value, At: site(p)})
}

func field(id string) (module, model, name string) {
	path, _ := strings.CutPrefix(id, "field:")
	module, path, _ = strings.Cut(path, "/")
	model, name, _ = strings.Cut(path, ".")
	return
}

// Field identifies an actual model field, never an API argument or a function.
func (n *Node) Field() (module, model, name string, ok bool) {
	if !strings.HasPrefix(n.ID, "field:") {
		return "", "", "", false
	}
	module, model, name = field(n.ID)
	return module, model, name, true
}
