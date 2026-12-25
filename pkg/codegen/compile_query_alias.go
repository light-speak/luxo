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
		if suspending && inferred.ModelTerminalType(link.method) == "" {
			c.captureQueryReceiver(&b, link.args)
		}
		if c.compileTerminalMethod(&b, model, link) {
			return b.String()
		}
		c.compileModifierMethod(&b, model, link, i, len(links), true)
	}
	return b.String()
}
