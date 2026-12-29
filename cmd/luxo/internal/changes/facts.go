package changes

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

type binding struct {
	path string
	code string
}

type fact struct {
	raw, display string
	binding      binding
}

type facts map[string]fact

func (f facts) set(subject, value string, source binding) {
	f[subject] = fact{value, value, source}
}

func (f facts) number(subject string, number int64) {
	f.set(subject, strconv.FormatInt(number, 10), binding{})
}

func lockFacts(lf *lockfile.LockFile) (facts, facts) {
	wire, numbers := make(facts), make(facts)
	numbers.number("编号空间 · API · 下一个方法编号", lf.NextAPIID)
	for name, method := range lf.APIs {
		prefix := "API " + safeName(name)
		path := "api " + name
		numbers.number(prefix, int64(method.ID))
		numbers.number("编号空间 · "+prefix+" · 下一个参数编号", method.NextID)
		wire.set(prefix+" · 服务与调用方式", safeName(method.Service)+" · "+method.Mode+" · "+method.Access, binding{path, "contract.method_changed"})
		wire.set(prefix+" · 返回类型", safeName(method.Result), binding{path + " return", "contract.return_changed"})
		for field, filters := range method.Filters {
			wire[prefix+" · 过滤 "+safeName(field)] = listFact(filters, binding{path + " filter " + field, "contract.query_changed"})
		}
		if len(method.Sorters) > 0 {
			wire[prefix+" · 排序字段"] = listFact(method.Sorters, binding{path + " sorters", "contract.query_changed"})
		}
		addFields(wire, numbers, prefix+" · 参数 ", path, method.Params)
	}
	for name, next := range lf.RetiredParams {
		numbers.number("编号空间 · 已退役 API "+safeName(name)+" · 下一个参数编号", next)
	}
	for name, values := range lf.Enums {
		wire["枚举 "+safeName(name)+" · 可选值"] = listFact(values, binding{"enum " + name, "contract.enum_changed"})
	}
	addObjects(wire, numbers, "模型", "model", lf.Models)
	addObjects(wire, numbers, "类型", "type", lf.Types)
	addObjects(wire, numbers, "事件", "event", lf.Events)
	return wire, numbers
}

func addObjects(wire, numbers facts, label, kind string, objects map[string]*lockfile.ModelLock) {
	for name, object := range objects {
		prefix := label + " " + safeName(name)
		path := kind + " " + name
		numbers.number("编号空间 · "+prefix+" · 下一个字段编号", object.NextID)
		if object.Service == "" {
			continue
		}
		wire.set(prefix+" · 服务", safeName(object.Service), binding{path + " service", "contract.service_changed"})
		wire.set(prefix+" · 声明形态", valueOr(safeName(object.Kind), "type"), binding{path + " kind", "contract.kind_changed"})
		addFields(wire, numbers, prefix+" · 字段 ", path, object.Fields)
	}
}

func addFields(wire, numbers facts, prefix, path string, fields map[string]lockfile.Field) {
	for name, field := range fields {
		key := prefix + safeName(name)
		member := path + "." + name
		numbers.number(key, int64(field.ID))
		wire.set(key+" · 类型", safeName(field.Type), binding{member, "contract.type_changed"})
		defaultBinding := binding{member + " default", "contract.default_changed"}
		missing := field.Missing()
		switch {
		case missing.Default != "":
			// Compare exact literals privately. Missing.String redacts string values.
			wire[key+" · 缺省规则"] = fact{"default " + missing.Default, "有默认值（内容略）", defaultBinding}
		case missing.Optional():
			wire.set(key+" · 缺省规则", missing.String(), defaultBinding)
		default:
			wire.set(key+" · 缺省规则", "必填", defaultBinding)
		}
		scope := valueOr(field.Access().String(), "public") + " · " + valueOr(field.Role().String(), "column")
		if field.Source() != "" {
			scope += " · " + safeName(field.Source())
		}
		wire.set(key+" · 字段元数据", scope, binding{member, "contract.field_scope_changed"})
	}
}

func schemaFacts(doc *schema.Schema) facts {
	data := make(facts)
	for name, api := range doc.APIs {
		prefix := "API " + safeName(name)
		if api.DefaultPageSize != 0 {
			data.number(prefix+" · 默认页大小", int64(api.DefaultPageSize))
		}
		if api.Deprecated {
			data.set(prefix+" · 已弃用", "是", binding{})
		}
	}
	return data
}

// The lock represents added and removed declarations. Compare Schema metadata
// on declarations present on both sides.
func compareSchemaDeclarations(before, after *schema.Schema, old, next facts) {
	recordUsage := func(kind, name string, a, b schema.TypeUsage) {
		if a == b {
			return
		}
		subject := kind + " " + safeName(name) + " · 类型用途"
		old[subject] = usageFact(a)
		next[subject] = usageFact(b)
	}
	// Even an empty query object creates a named builder in the SDK.
	for name, previous := range before.APIs {
		current := after.APIs[name]
		if current == nil || (previous.Query == nil) == (current.Query == nil) {
			continue
		}
		subject := "API " + safeName(name) + " · 查询构建器"
		if previous.Query != nil {
			old.set(subject, "有", binding{})
		} else {
			next.set(subject, "有", binding{})
		}
	}
	for name, m := range before.Models {
		if other := after.Models[name]; other != nil {
			recordUsage("模型", name, m.Usage, other.Usage)
			previous, current := publicPrimaryKey(m), publicPrimaryKey(other)
			if previous != current {
				subject := "模型 " + safeName(name) + " · 公开主键"
				old[subject] = fact{raw: previous, display: safeName(previous)}
				next[subject] = fact{raw: current, display: safeName(current)}
			}
		}
	}
	for name, t := range before.Types {
		if other := after.Types[name]; other != nil {
			recordUsage("类型", name, t.Usage, other.Usage)
		}
	}
	for name, s := range before.Sealeds {
		if other := after.Sealeds[name]; other != nil {
			recordUsage("sealed", name, s.Usage, other.Usage)
		}
	}
}

func publicPrimaryKey(model *schema.Model) string {
	for i := range model.Fields {
		if model.Fields[i].PrimaryKey {
			return model.Fields[i].Name
		}
	}
	return ""
}

func usageFact(usage schema.TypeUsage) fact {
	value := fact{raw: string(usage)}
	switch usage {
	case schema.TypeUsageInput, schema.TypeUsageOutput, schema.TypeUsageInputOutput, schema.TypeUsageUnused:
		value.display = value.raw
	case "":
		value.display = "未声明"
	default:
		value.display = "未知（值略）"
	}
	return value
}

func listFact(items []string, source binding) fact {
	return fact{strings.Join(items, "\x00"), fmt.Sprintf("%d 项（值略）", len(items)), source}
}

func safeName(name string) string {
	if len(name) > 160 || strings.IndexFunc(name, func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c) && !unicode.IsMark(c) && !strings.ContainsRune("_:.?()[],<>-", c)
	}) >= 0 {
		return fmt.Sprintf("（名称略 %x）", sha256.Sum256([]byte(name)))
	}
	return name
}

func compareFacts(before, after facts) []Detail {
	details := make([]Detail, 0)
	for _, subject := range sortedUnion(before, after) {
		old, presentBefore := before[subject]
		next, presentAfter := after[subject]
		if presentBefore && presentAfter && old.raw == next.raw {
			continue
		}
		a, b := valueOr(old.display, "无"), valueOr(next.display, "无")
		if a == b {
			a, b = "旧版 "+a, "新版 "+b
		}
		source := next.binding
		if !presentAfter {
			source = old.binding
		}
		switch {
		case !presentAfter && (source.code == "contract.type_changed" || source.code == "contract.method_changed" || source.code == "contract.enum_changed"):
			source.code = "contract.removed"
		case !presentBefore && source.code == "contract.type_changed":
			source.code = "contract.required_added"
		}
		details = append(details, Detail{Subject: subject, Before: a, After: b, binding: source})
	}
	return details
}
