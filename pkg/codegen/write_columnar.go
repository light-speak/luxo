package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type directColumn struct {
	field       *ast.FieldDecl
	id          int
	relation    bool
	targetModel bool
	pointerList bool
	stringValue bool
	visible     bool
}

func (g *GeneratorContext) directColumns(model *ast.ModelDecl, enums map[string]bool, modelProjection bool, modelSets []map[string]bool) []directColumn {
	fields := make([]directColumn, 0, len(model.Fields))
	for _, f := range model.Fields {
		if f.Type == nil || hasDirective(f.Directives, "hidden") || hasDirective(f.Directives, "internal") {
			continue
		}
		id := g.modelFieldID(model.Name, f.Name)
		if id == 0 {
			continue
		}
		relation := isRelationField(f, enums)
		targetModel := modelProjection
		if len(modelSets) > 0 {
			targetModel = modelSets[0][f.Type.Name]
		}
		fields = append(fields, directColumn{
			field: f, id: id, relation: relation, targetModel: targetModel, pointerList: g.isModelReference(f.Type.Name),
			stringValue: !f.Type.IsList && !relation && (f.Type.Name == "String" || f.Type.Name == "Decimal" || enums[f.Type.Name]),
			visible:     hasDirective(f.Directives, "visible"),
		})
	}
	return fields
}

func (g *GeneratorContext) generateDirectColumnar(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool, functionName, itemsType string, modelProjection bool, modelSets []map[string]bool) {
	(&writeJSONContext{GeneratorContext: *g, enums: enums}).generateDirectColumnar(b, model, enums, functionName, itemsType, modelProjection, modelSets)
}

func (g *writeJSONContext) generateDirectColumnar(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool, functionName, itemsType string, modelProjection bool, modelSets []map[string]bool) {
	fields := g.directColumns(model, enums, modelProjection, modelSets)
	if len(fields) == 0 {
		if len(model.Fields) == 0 {
			g.generateEmptyValueColumnar(b, functionName, itemsType)
		}
		return
	}
	writeStringParts(b, "// ", functionName, " appends columnar values directly to the response buffer.\n")
	writeStringParts(b, "func ", functionName, "(buf *api.ResponseBuf, items ", itemsType, ", mask []byte) error {\n")
	if !g.singleObjectDepth {
		depthFn := g.depthColumnarFunction(functionName)
		writeStringParts(b, "\treturn ", depthFn, "(buf, items, mask, 1)\n}\n\n")
		writeStringParts(b, "func ", depthFn, "(buf *api.ResponseBuf, items ", itemsType, ", mask []byte, depth int) error {\n")
	}
	b.WriteString("\tif len(items) == 0 { buf.B = append(buf.B, 0, 0, 0); return nil }\n")
	if !g.singleObjectDepth {
		writeModelDepthGuard(b, "return codec.ErrModelDepth")
	}
	if strings.HasPrefix(itemsType, "[]*") {
		b.WriteString("\tfor _, item := range items { if item == nil { return codec.ErrNullModelElement } }\n")
	}
	if store := g.embeddedModels[model.Name]; store != "" {
		writeStringParts(b, "\t_embeddedPolicies := ", store, ".Load()\n")
	}
	hasStrings, hasVisibility := false, false
	for _, field := range fields {
		hasStrings = hasStrings || field.stringValue
		hasVisibility = hasVisibility || field.visible || g.embeddedOutput[field.field].visibility
	}
	if g.hasWriteRelation(model, enums) || hasVisibility {
		b.WriteString("\tselectionMask := mask\n")
	}
	b.WriteString("\tmask = codec.SelectionMaskFields(mask)\n\t_arenaMark := buf.BeginColumns(len(items))\n")
	if hasStrings {
		b.WriteString("\tvar _arenaSize int\n")
	}
	if hasVisibility {
		b.WriteString("\tvar _deniedColumns int\n")
	}
	for _, field := range fields {
		g.writeDirectColumn(b, field, enums, modelProjection)
	}
	if hasVisibility {
		b.WriteString("\tif !buf.EndColumns(_arenaMark) { return api.EmptyColumnarProjectionError(selectionMask, _deniedColumns) }\n")
	} else {
		b.WriteString("\tif !buf.EndColumns(_arenaMark) { return codec.ErrEmptyColumnarProjection }\n")
	}
	if hasStrings {
		b.WriteString("\tbuf.EndArenaHeader(_arenaMark, _arenaSize)\n")
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func (g *GeneratorContext) generateEmptyValueColumnar(b *strings.Builder, functionName, itemsType string) {
	fmt.Fprintf(b, "func %s(buf *api.ResponseBuf, items %s, mask []byte) error {\n", functionName, itemsType)
	if !g.singleObjectDepth {
		fmt.Fprintf(b, "return %s(buf, items, mask, 1)\n}\n\n", g.depthColumnarFunction(functionName))
		fmt.Fprintf(b, "func %s(buf *api.ResponseBuf, items %s, mask []byte, depth int) error {\n", g.depthColumnarFunction(functionName), itemsType)
	}
	b.WriteString("if len(items) != 0 { return codec.ErrEmptyColumnarProjection }\nbuf.B = append(buf.B, 0, 0, 0)\nreturn nil\n}\n\n")
}

func writeDirectColumn(b *strings.Builder, column directColumn, enums map[string]bool, modelProjection bool) {
	defaultGenerator().writeDirectColumn(b, column, enums, modelProjection)
}

func (g *GeneratorContext) writeDirectColumn(b *strings.Builder, column directColumn, enums map[string]bool, modelProjection bool) {
	(&writeJSONContext{GeneratorContext: *g, enums: enums}).writeDirectColumn(b, column, enums, modelProjection)
}

// Plain signed columns can keep the append cursor local. Policy checks,
// transforms, nullable markers and nested frames use the general writer.
func (g *writeJSONContext) plainSignedColumn(column directColumn) bool {
	f := column.field
	return (f.Type.Name == "Int" || f.Type.Name == "Duration") && !f.Type.Nullable && !f.Type.IsList &&
		!column.visible && !g.embeddedOutput[f].visibility && !g.embeddedOutput[f].value &&
		g.fieldTransforms[f] == "" && !hasDirective(f.Directives, "mask") && !hasDirective(f.Directives, "transform")
}

func (g *writeJSONContext) writeDirectColumn(b *strings.Builder, column directColumn, enums map[string]bool, modelProjection bool) {
	if g.plainSignedColumn(column) {
		f := column.field
		value := "items[_row]." + str.Capitalize(f.Name)
		if f.Type.Name == "Duration" {
			value = "int64(" + value + ")"
		}
		fmt.Fprintf(b, "\tfor _row, _write := range buf.SignedColumn(mask, %d, len(items)) { _write(%s) }\n", column.id, value)
		return
	}
	if column.relation && modelProjection {
		fmt.Fprintf(b, "\tif len(selectionMask) > 0 && codec.FieldMaskHas(mask, %d) {\n", column.id)
	} else {
		fmt.Fprintf(b, "\tif codec.FieldMaskHas(mask, %d) {\n", column.id)
	}
	visible := g.writeVisibleConditionAt(b, column.field, enums, "\t\t")
	visible = g.writeProjectedVisibility(b, column.field, visible, "\t\t", "")
	if visible != "" {
		fmt.Fprintf(b, "\t\tif %s {\n", visible)
	}
	writeBinaryFieldID(b, "\t\t", column.id)
	childMask := ""
	if column.relation {
		childMask = fmt.Sprintf("_childMask%d", column.id)
		fmt.Fprintf(b, "\t\t%s, _ := codec.SelectionMaskNested(selectionMask, %d)\n", childMask, column.id)
	}
	if g.columnUsesRow(column) || g.embeddedOutput[column.field].value {
		b.WriteString("\t\tfor _row := range items {\n")
	} else {
		b.WriteString("\t\tfor range items {\n")
	}
	source := g.writeProjectedValue(b, column.field, "items[_row]."+str.Capitalize(column.field.Name), "\t\t\t", "items[_row]")
	g.writeDirectColumnValue(b, column, enums, childMask, source)
	b.WriteString("\t\t}\n")
	if visible != "" {
		b.WriteString("\t\t} else { _deniedColumns++ }\n")
	}
	b.WriteString("\t}\n")
}

// A non-null scalar with an inline transform may ignore the row entirely.
// Inspect its binding, since a string literal can contain the index expression.
func (g *GeneratorContext) columnUsesRow(column directColumn) bool {
	f := column.field
	if column.relation || f.Type.Nullable || f.Type.IsList || g.fieldTransforms[f] != "" {
		return true
	}
	transform := findDirective(f.Directives, "transform")
	if transform == nil {
		return true
	}
	usesRow := false
	ast.WalkExpr(transform.SingleExpression(), func(expr ast.Expr) {
		if id, ok := expr.(*ast.Ident); ok && id.Name == "it" {
			usesRow = true
		}
	})
	return usesRow
}

func (g *GeneratorContext) writeDirectColumnValue(b *strings.Builder, column directColumn, enums map[string]bool, childMask, source string) {
	f := column.field
	if f.Type.IsList && !column.relation {
		g.writeDirectArrayColumn(b, f, source, enums)
		return
	}
	if f.Type.Nullable {
		fmt.Fprintf(b, "\t\t\tif %s == nil { buf.WriteLuxoNull(); continue }\n", source)
		if f.Type.Name != "JSON" {
			b.WriteString("\t\t\tbuf.WriteLuxoPresent()\n")
		}
	}
	if column.relation {
		b.WriteString("\t\t\t_frame := buf.BeginMessage()\n")
		if f.Type.IsList {
			writeBinaryCall(b, "\t\t\t", fmt.Sprintf("%s(buf, %s, %s, depth+1)", g.depthColumnarFunction(nestedColumnarWriter(f.Type.Name, column.targetModel, column.pointerList)), source, childMask), "return err")
		} else {
			writeBinaryCall(b, "\t\t\t", fmt.Sprintf("%s.%s(buf, %s, depth+1)", source, g.valueDepthMethod(f.Type.Name, "writeLuxoDepth"), childMask), "return err")
		}
		b.WriteString("\t\t\tbuf.EndMessage(_frame)\n")
		return
	}
	if f.Type.Nullable {
		source = "*" + source
	}
	value := source
	if helper := g.fieldTransforms[f]; helper != "" {
		writeFieldTransformCall(b, helper, "_transformed", source, "\t\t\t")
		value = "_transformed"
	} else {
		value = compileTransformDirectiveExpr(f, source)
	}
	value = compileMaskDirectiveExpr(f, value, f.Type.Name)
	writeDirectScalarColumn(b, column, value, enums[f.Type.Name])
}

func writeDirectScalarColumn(b *strings.Builder, column directColumn, value string, isEnum bool) {
	if column.stringValue {
		expression := "codec.AppendString(buf.B, v)"
		switch {
		case isEnum:
			value = column.field.Type.Name + "(" + value + ")"
			expression = enumAppendExpression(column.field.Type.Name, "buf.B", "v")
		case column.field.Type.Name == "Decimal":
			value = "lux.FormatDecimal(" + value + ")"
		}
		writeStringParts(b, "\t\t\tv := ", value, "\n")
		writeBufferedBinaryAppend(b, "\t\t\t", expression)
		b.WriteString("\t\t\t_arenaSize += len(v)\n")
		return
	}
	if column.field.Type.Name == "JSON" && column.field.Type.Nullable {
		writeStringParts(b, "\t\t\tv := ", value, "\n")
		b.WriteString("\t\t\tif codec.IsJSONNull(v) { buf.WriteLuxoNull(); continue }\n\t\t\tbuf.WriteLuxoPresent()\n")
		value = "v"
	}
	if column.field.Type.Name == "UUID" {
		value = "[16]byte(" + value + ")"
	}
	expression, _ := binaryScalarAppend(column.field.Type.Name, "buf.B", value, isEnum)
	writeBufferedBinaryAppend(b, "\t\t\t", expression)
}

func writeDirectArrayColumn(b *strings.Builder, f *ast.FieldDecl, source string, enums map[string]bool) {
	defaultGenerator().writeDirectArrayColumn(b, f, source, enums)
}

func (g *GeneratorContext) writeDirectArrayColumn(b *strings.Builder, f *ast.FieldDecl, source string, enums map[string]bool) {
	value := source
	if helper := g.fieldTransforms[f]; helper != "" {
		if f.Type.Nullable {
			fmt.Fprintf(b, "\t\t\tif %s == nil { buf.WriteLuxoNull(); continue }\n", source)
		}
		writeFieldTransformCall(b, helper, "_transformed", source, "\t\t\t")
		value = "_transformed"
	} else {
		value = compileTransformDirectiveExpr(f, source)
	}
	fmt.Fprintf(b, "\t\t\tvalues := %s\n", value)
	if f.Type.Nullable {
		b.WriteString("\t\t\tif values == nil { buf.WriteLuxoNull(); continue }\n\t\t\tbuf.WriteLuxoPresent()\n")
	}
	b.WriteString("\t\t\t_frame := buf.BeginMessage()\n")
	writeScalarArrayItems(b, f.Type.Name, enums[f.Type.Name], "values", "\t\t\t")
	b.WriteString("\t\t\tbuf.EndMessage(_frame)\n")
}
