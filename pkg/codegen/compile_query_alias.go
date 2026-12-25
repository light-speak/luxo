package codegen

import (
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (c *compiler) queryAliasModel(name string) string {
	value := c.vars[name]
	if !value.isBuilder || value.isList {
		return ""
	}
	model, ok := strings.CutSuffix(value.name, ast.QueryBuilderTypeSuffix)
	if !ok || c.models[model] == nil {
		return ""
	}
	return model
}

func (c *compiler) queryRootModel(name string) string {
	if _, local := c.vars[name]; local {
		return c.queryAliasModel(name)
	}
	if c.models[name] != nil {
		return name
	}
	return c.queryAliasModel(name)
}

func (c *compiler) compileQueryAlias(name, model string, links []chainLink) string {
	var b strings.Builder
	b.WriteString(c.bindings.name(name))
	suspending := len(links) > 0 && c.awaitPhasePrefix.splitsQuery(links[len(links)-1].expr)
	for i, link := range links {
		// A later argument can emit code that mutates an earlier bound or
		// predicate even outside await. Evaluate the receiver first.
		if len(link.args) != 0 && inferred.ModelTerminalType(link.method) == "" {
			c.captureQueryReceiver(&b, link.args)
		}
		if !suspending && i == len(links)-1 {
			if _, read := c.querySelections[link.expr]; read {
				switch link.method {
				case "find", "findMany", "findFirst":
					c.compileFindChain(&b, model, link, true)
					return b.String()
				default:
					beginQueryReadCopy(&b)
					b.WriteByte(')')
				}
			}
		}
		if c.compileTerminalMethod(&b, model, link) {
			return b.String()
		}
		c.compileModifierMethod(&b, model, link, i, len(links), true)
	}
	return b.String()
}

// Keep the copy in the read expression to preserve short-circuiting.
func beginQueryReadCopy(b *strings.Builder) {
	receiver := b.String()
	b.Reset()
	b.Grow(len(receiver) + len("selection.ForRead().Select().First(ctx)"))
	b.WriteString("selection.ForRead(")
	b.WriteString(receiver)
}
