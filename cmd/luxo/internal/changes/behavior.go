package changes

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/semantic"
)

func inspectBehavior(target snapshot, result *semantic.Result, catalog wire.Catalog, selector string) (*behavior.Report, error) {
	graph := behavior.Build(result, catalog)
	if err := graph.Bind(target.contracts); err != nil {
		return nil, err
	}
	return graph.Query(selector)
}

// Never infer a behavioral change from a filename, an unchecked parse or
// stale generated artifacts. Keep the original file evidence in every case.
func (r *Report) compareBehavior(before, after snapshot, baseSource, targetSource *snapshotSource, refs []string) {
	// Changed wire declarations can drift even when both snapshots have the same source.
	wireChanged := slices.ContainsFunc(r.Changes, func(c Change) bool { return c.ID == "wire-contract" })
	if !wireChanged && !snapshotSourcesChanged(before, after) && before.files[contractsPath] == after.files[contractsPath] {
		return
	}
	var failures []string
	if baseSource.verify(before) == nil {
		failures = append(failures, baseSource.unverified("基线"))
	}
	if targetSource.verify(after) == nil {
		failures = append(failures, targetSource.unverified("候选"))
	}
	if len(failures) != 0 {
		summary := strings.Join(failures, "。") + "。无法确认后端行为差异。"
		r.Unknowns = append(r.Unknowns, Unknown{"behavior-unverified", summary, refs})
		return
	}
	old := behavior.Build(baseSource.result, before.lock.Catalog)
	current := behavior.Build(targetSource.result, after.lock.Catalog)
	r.comparePermissionUnknowns(old, current)
	oldErr, nextErr := old.Bind(before.contracts), current.Bind(after.contracts)
	if oldErr != nil || nextErr != nil {
		r.Unknowns = append(r.Unknowns, Unknown{"behavior-references", "存在无效的约定文件或失效的引用，影响范围只列能核实的关联。", refs})
	} else if before.files[contractsPath] != after.files[contractsPath] {
		r.compareReferences(old, current, before, after)
	}
	diff := old.Diff(current)
	// The wire report already locates omitted-input defaults. Keep a
	// separate behavior detail only if it adds implementation or contract
	// evidence. The full graph remains available to the test planner.
	if wireChanged {
		diff = slices.DeleteFunc(diff, inputDefaultsOnly)
	}
	if len(diff) == 0 {
		return
	}
	r.compareOpaqueEntries(old, current)
	change := Change{ID: "behavior", Area: "后端行为", Impact: "静态执行路径变化",
		Summary: "列出两版实现中的判断、调用和副作用差异。影响范围合并新旧入口和相关约定。",
		Action:  "核对变更条件的边界值和关联用例。静态结果不证明实际执行，未运行测试。"}
	seen := make(map[string]bool)
	for _, item := range diff {
		change.Details = append(change.Details, r.behaviorDetail(item, &change, seen))
	}
	r.Changes = append(r.Changes, change)
}

func inputDefaultsOnly(d behavior.Change) bool {
	other := func(s behavior.Step) bool { return s.Kind != "if-omitted" }
	return len(d.Contracts) == 0 && !slices.ContainsFunc(d.Before, other) && !slices.ContainsFunc(d.After, other)
}

// Opaque entries can traverse edges outside the source graph. Keep them
// separate from the callers we can attribute to a particular change.
func (r *Report) compareOpaqueEntries(before, after *behavior.Graph) {
	var gaps, refs []string
	for _, snapshot := range []struct {
		side, label string
		graph       *behavior.Graph
	}{
		{"baseline", "基线", before},
		{"target", "候选", after},
	} {
		entries := snapshot.graph.UnresolvedEntries()
		if len(entries) == 0 {
			continue
		}
		gaps = append(gaps, snapshot.label+" "+strings.Join(entries, "、"))
		for _, id := range entries {
			at := snapshot.graph.Declaration(id)
			refs = append(refs, r.record(snapshot.side, "source_location", at.File, "入口待核对", at.Line))
		}
	}
	if len(gaps) != 0 {
		slices.Sort(refs)
		r.Unknowns = append(r.Unknowns, Unknown{
			"behavior-unresolved-entries",
			"以下入口存在无法静态追踪的步骤，需另行验证其影响。" + strings.Join(gaps, "。"),
			slices.Compact(refs),
		})
	}
}

func (s *snapshotSource) unverified(side string) string {
	if s.result == nil {
		return "当前编译器无法分析" + side + "源码，" + s.issue.Error()
	}
	return side + "源码未能通过当前编译器的契约编译和锁校验"
}

func (r *Report) behaviorDetail(d behavior.Change, c *Change, seen map[string]bool) Detail {
	entry := Detail{Subject: d.ID, Before: describe(d.Before, d.Prefix), After: describe(d.After, d.Prefix), Affected: d.Entries, Code: "behavior.changed"}
	if entry.Before == entry.After {
		entry.After += "（隐藏的字面量已改变）"
	}
	for _, name := range d.Contracts {
		entry.Affected = append(entry.Affected, "contract:"+name)
	}
	for _, side := range []struct {
		name, label string
		steps       []behavior.Step
	}{
		{"baseline", "原行为", d.Before}, {"target", "候选行为", d.After},
	} {
		for _, s := range side.steps {
			pos := s.At
			if pos.Line == 0 || pos.File == "" {
				continue
			}
			if side.name == "target" && entry.Path == "" {
				entry.Path, entry.Line = pos.File, pos.Line
			}
			ref := r.record(side.name, "source_location", pos.File, side.label, pos.Line)
			if !seen[ref] {
				seen[ref] = true
				c.Evidence = append(c.Evidence, ref)
			}
		}
	}
	return entry
}

func describe(steps, prefix []behavior.Step) string {
	if len(steps) == 0 {
		return "无"
	}
	var text strings.Builder
	for i, s := range steps {
		if i != 0 {
			text.WriteByte('\n')
		}
		if s.Within > 0 {
			// A call moved out of a conditional can have the same arguments.
			text.WriteByte('#')
			text.WriteString(strconv.Itoa(s.Within))
			if s.Within <= len(prefix) && (i == 0 || steps[i-1].Within != s.Within) {
				text.WriteByte(' ')
				describeStep(&text, prefix[s.Within-1])
			}
			text.WriteString(" → ")
		}
		describeStep(&text, s)
	}
	return text.String()
}

func describeStep(text *strings.Builder, s behavior.Step) {
	text.WriteString(s.Kind)
	if s.Target != "" {
		text.WriteByte(' ')
		text.WriteString(s.Target)
	}
	if s.Value != "" {
		text.WriteByte(' ')
		text.WriteString(s.Value)
	}
}

func referenceFacts(g *behavior.Graph) facts {
	f := make(facts, len(g.Contracts()))
	for _, c := range g.Contracts() {
		text := c.Source + " · " + strings.Join(c.Subjects, ", ")
		if len(c.Tests) > 0 {
			text += " · " + strings.Join(c.Tests, ", ")
		}
		f.set("contract:"+c.ID, text, binding{})
	}
	return f
}

func (r *Report) compareReferences(old, current *behavior.Graph, before, after snapshot) {
	details := compareFacts(referenceFacts(old), referenceFacts(current))
	if len(details) == 0 {
		return
	}
	c := Change{ID: "business-contract", Area: "业务约定", Impact: "引用变化",
		Summary: "需求出处、适用对象或验收用例的引用发生变化。", Action: "核对原文并运行相关用例。此处未读取外部文件或执行测试。", Details: details}
	if before.contracts != nil {
		c.Evidence = append(c.Evidence, r.record("baseline", "contract_references", contractsPath, "原约定引用", 0))
	}
	if after.contracts != nil {
		c.Evidence = append(c.Evidence, r.record("target", "contract_references", contractsPath, "候选约定引用", 0))
	}
	for i := range c.Details {
		d := &c.Details[i]
		for _, g := range []*behavior.Graph{old, current} {
			if report, err := g.Query(d.Subject); err == nil {
				for _, entry := range report.Entries {
					d.Affected = append(d.Affected, entry.ID)
				}
			}
		}
		slices.Sort(d.Affected)
		d.Affected = slices.Compact(d.Affected)
	}
	r.Changes = append(r.Changes, c)
}
