package codegen

import (
	"encoding/hex"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

const embeddedTypeExportPrefix = "LuxoEmbeddedType_"

func embeddedBindingFieldName(name string) string {
	const prefix = "LuxoEmbeddedSlot_"
	if normalizedGoNameIsExported(name) && !strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + hex.EncodeToString([]byte(name))
}

func (ctx *EventContext) recordEmbeddedTypeExports(files []*ast.File) {
	if len(ctx.embeddedModels) == 0 {
		return
	}
	var names map[string]bool
	add := func(name string) {
		if normalizedGoNameIsExported(name) {
			return
		}
		if names == nil {
			names = make(map[string]bool)
		}
		names[name] = true
	}
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		for _, extension := range file.Extends {
			if owner := ctx.ModelModule[extension.Name]; owner == "" || owner == module {
				continue
			}
			add(extension.Name)
			for _, field := range extension.Fields {
				if field.Type != nil && ctx.Enums[field.Type.Name] != nil {
					add(field.Type.Name)
				}
			}
		}
	}
	if len(names) == 0 {
		return
	}
	reserved := ctx.embeddedTypeExportReservations()
	for name := range names {
		public := embeddedTypeExportPrefix + hex.EncodeToString([]byte(name))
		for reserved[public] {
			public += "_"
		}
		projection := ctx.embeddedModels[name]
		projection.publicType = public
		ctx.embeddedModels[name] = projection
	}
}

func (ctx *EventContext) embeddedTypeExportReservations() map[string]bool {
	reserved := make(map[string]bool)
	for _, declarations := range [...]map[string]string{ctx.ModelModule, ctx.TypeModule, ctx.EnumModule} {
		for name := range declarations {
			if strings.HasPrefix(name, embeddedTypeExportPrefix) {
				reserved[name] = true
			}
		}
	}
	// The hex suffix cannot match generated function, error, or event names.
	// An enum constant may share the prefix even when its type does not.
	for _, declaration := range ctx.Enums {
		if !strings.HasPrefix(declaration.Name, embeddedTypeExportPrefix) && !strings.HasPrefix(embeddedTypeExportPrefix, declaration.Name) {
			continue
		}
		for _, member := range declaration.Values {
			name := declaration.Name + member
			if strings.HasPrefix(name, embeddedTypeExportPrefix) {
				reserved[name] = true
			}
		}
	}
	return reserved
}

func (g *GeneratorContext) writeEmbeddedTypeExport(b *strings.Builder, name string) {
	if g.events == nil {
		return
	}
	if public := g.events.embeddedModels[name].publicType; public != "" {
		writeStringParts(b, "type ", public, " = ", name, "\n")
	}
}
