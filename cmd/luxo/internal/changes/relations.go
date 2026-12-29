package changes

import (
	"cmp"
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

type relationName struct {
	model string
	field string
}

func (n relationName) display() string {
	return safeName(n.model) + "." + safeName(n.field)
}

type relationMapping struct {
	kind                 schema.RelationKind
	target               string
	localKey, remoteKey  string
	module, targetModule string
	foreignKey           string
}

type relationGraph struct {
	mappings map[relationName]relationMapping
	paths    map[relationName]schema.ViaPath
}

func schemaRelations(doc *schema.Schema) relationGraph {
	var graph relationGraph
	for name, model := range doc.Models {
		for _, field := range model.Fields {
			if !field.Relation || field.Type != schema.FieldModel {
				continue
			}
			if graph.mappings == nil {
				graph.mappings = make(map[relationName]relationMapping)
			}
			graph.mappings[relationName{name, field.Name}] = relationMapping{
				kind: field.RelationKind, target: field.TypeName, localKey: field.LocalKey,
				remoteKey: field.RemoteKey, module: valueOr(field.Module, model.Module), targetModule: field.TargetModule,
				foreignKey: field.ForeignKey,
			}
		}
		for field, path := range model.ViaPaths {
			if graph.paths == nil {
				graph.paths = make(map[relationName]schema.ViaPath)
			}
			graph.paths[relationName{name, field}] = path
		}
	}
	return graph
}

func (g relationGraph) equal(other relationGraph) bool {
	return maps.Equal(g.mappings, other.mappings) && maps.Equal(g.paths, other.paths)
}

type relationDefinition struct {
	mapping            relationMapping
	path               schema.ViaPath
	collection, member relationMapping
}

func (g relationGraph) define(name relationName, mapping relationMapping) relationDefinition {
	definition := relationDefinition{mapping: mapping}
	if mapping.kind == schema.RelationVia {
		definition.path = g.paths[name]
		definition.collection = g.mappings[relationName{name.model, definition.path.Collection}]
		definition.member = g.mappings[relationName{definition.collection.target, definition.path.Member}]
	}
	return definition
}

func (d relationDefinition) display(name relationName, moved bool) string {
	if d.mapping.kind != schema.RelationVia {
		return d.mapping.display(name, moved)
	}
	collection := relationName{name.model, d.path.Collection}
	member := relationName{d.collection.target, d.path.Member}
	return "via · " + collection.display() + " → " + member.display() + " · " +
		d.collection.display(collection, moved) + "；" + d.member.display(member, moved)
}

func (m relationMapping) display(name relationName, moved bool) string {
	local, remote := relationName{name.model, m.localKey}, relationName{m.target, m.remoteKey}
	result := valueOr(safeName(string(m.kind)), "关系") + " · " +
		local.display() + " → " + remote.display()
	if m.module != m.targetModule {
		result += " · 模块 " + valueOr(safeName(m.module), "未声明") + " → " + valueOr(safeName(m.targetModule), "未声明")
	} else if moved {
		result += " · 模块 " + valueOr(safeName(m.module), "未声明")
	}
	if m.foreignKey != "" {
		result += " · 远端解析键 " + safeName(m.foreignKey)
	}
	return result
}

func (r *Report) compareRelations(before, after snapshot, refs []string, baseSource, targetSource *snapshotSource) {
	sameSchema := before.schema == after.schema
	if sameSchema && !snapshotSourcesChanged(before, after) {
		return
	}
	old := schemaRelations(before.schema)
	next, changed := old, false
	if !sameSchema {
		next = schemaRelations(after.schema)
		changed = !old.equal(next)
	}
	if len(old.mappings) == 0 && len(next.mappings) == 0 {
		return
	}
	if !sameSchema && !changed && !snapshotSourcesChanged(before, after) {
		return
	}
	var unverified []string
	if !matchesSourceRelations(baseSource.verify(before), old) {
		unverified = append(unverified, refs[0])
	}
	if !matchesSourceRelations(targetSource.verify(after), next) {
		unverified = append(unverified, refs[1])
	}
	summary := "公开 Schema 记录的直接关联键或两段关系路径发生变化。"
	if len(unverified) == 0 {
		summary += "两版关系元数据均可由各自源码重生成。"
	} else {
		r.Unknowns = append(r.Unknowns, Unknown{
			"relation-source-unverified", "所列 Schema 的关系元数据与该快照源码未能互证。请核对同版生成产物。", unverified,
		})
	}
	if changed {
		r.Changes = append(r.Changes, Change{
			"relation-mapping", "关系映射", "快照关系元数据变化", summary,
			"核对相关选择、关联读取及缓存失效。", changedRelations(old, next), refs,
		})
	}
}

func snapshotSourcesChanged(a, b snapshot) bool {
	if len(a.sources) == 0 || len(a.sources) != len(b.sources) || a.files[cachepolicy.Filename] != b.files[cachepolicy.Filename] {
		return true
	}
	for path := range a.sources {
		if a.files[path] != b.files[path] {
			return true
		}
	}
	return false
}

func matchesSourceRelations(compiled *compilerdiag.CompiledSnapshot, expected relationGraph) bool {
	if compiled == nil {
		return false
	}
	regenerated, err := compiled.Schema()
	return err == nil && expected.equal(schemaRelations(regenerated))
}

func changedRelations(before, after relationGraph) []Detail {
	var details []Detail
	for name, mapping := range before.mappings {
		old := before.define(name, mapping)
		if next, found := after.mappings[name]; found {
			current := after.define(name, next)
			if old != current {
				moved := mapping.module != next.module || mapping.targetModule != next.targetModule
				details = append(details, Detail{Subject: "关系 " + name.display(), Before: old.display(name, moved), After: current.display(name, moved)})
			}
		} else {
			details = append(details, Detail{Subject: "关系 " + name.display(), Before: old.display(name, false), After: "无"})
		}
	}
	for name, next := range after.mappings {
		if _, found := before.mappings[name]; !found {
			current := after.define(name, next)
			details = append(details, Detail{Subject: "关系 " + name.display(), Before: "无", After: current.display(name, false)})
		}
	}
	slices.SortFunc(details, func(a, b Detail) int {
		return cmp.Or(cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Before, b.Before), cmp.Compare(a.After, b.After))
	})
	return details
}
